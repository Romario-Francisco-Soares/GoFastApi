package gofast

import (
	"reflect"
	"strconv"
)

// routeOpenAPIParameters converte especificações declarativas em parâmetros
// OpenAPI, gerando os schemas inline a partir dos tipos Go.
func routeOpenAPIParameters(reg *schemaRegistry, specs []ParameterSpec) []any {
	if len(specs) == 0 {
		return nil
	}
	out := make([]any, 0, len(specs))
	for _, spec := range specs {
		parameter := map[string]any{
			"name":     spec.Name,
			"in":       spec.In,
			"required": spec.Required || spec.In == ParamInPath,
			"schema":   parameterSchema(reg, spec),
		}
		if spec.Description != "" {
			parameter["description"] = spec.Description
		}
		out = append(out, parameter)
	}
	return out
}

// ensurePathParameters garante que todo {param} do caminho esteja declarado,
// mesmo quando o handler lê o valor via ctx.Param em vez de binding tipado.
func ensurePathParameters(params []any, pathParams []string) []any {
	if len(pathParams) == 0 {
		return params
	}
	declared := make(map[string]bool, len(params))
	for _, raw := range params {
		param, ok := raw.(map[string]any)
		if !ok || param["in"] != ParamInPath {
			continue
		}
		if name, ok := param["name"].(string); ok {
			declared[name] = true
		}
	}
	for _, name := range pathParams {
		if declared[name] {
			continue
		}
		declared[name] = true
		params = append(params, map[string]any{
			"name":     name,
			"in":       ParamInPath,
			"required": true,
			"schema":   map[string]any{"type": "string"},
		})
	}
	return params
}

func parameterSchema(reg *schemaRegistry, spec ParameterSpec) map[string]any {
	schema := reg.schemaFor(spec.Type)
	out := make(map[string]any, len(schema)+4)
	if ref, ok := schema["$ref"]; ok {
		// Em OpenAPI 3.1 irmãos de $ref são válidos, mas allOf mantém a
		// compatibilidade com ferramentas que ignoram siblings.
		out["allOf"] = []any{map[string]any{"$ref": ref}}
	} else {
		for key, value := range schema {
			out[key] = value
		}
	}

	if spec.HasDefault {
		out["default"] = parseSchemaValue(spec.DefaultRaw, spec.Type)
	}
	if len(spec.Enum) > 0 {
		values := make([]any, 0, len(spec.Enum))
		for _, item := range spec.Enum {
			values = append(values, parseSchemaValue(item, spec.Type))
		}
		out["enum"] = values
	}
	if spec.Minimum != nil {
		out["minimum"] = *spec.Minimum
	}
	if spec.Maximum != nil {
		out["maximum"] = *spec.Maximum
	}
	if spec.MinLength != nil {
		out["minLength"] = *spec.MinLength
	}
	if spec.MaxLength != nil {
		out["maxLength"] = *spec.MaxLength
	}
	return out
}

// parseSchemaValue converte um valor textual de default/enum para o tipo Go
// correspondente, melhorando a fidelidade do schema gerado.
func parseSchemaValue(raw string, typ reflect.Type) any {
	for typ.Kind() == reflect.Ptr {
		typ = typ.Elem()
	}
	if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
		elem := typ.Elem()
		for elem.Kind() == reflect.Ptr {
			elem = elem.Elem()
		}
		parts := splitParamList(raw)
		values := make([]any, 0, len(parts))
		for _, part := range parts {
			parsed, err := parseParamValue(part, elem)
			if err != nil || !parsed.IsValid() {
				values = append(values, part)
				continue
			}
			values = append(values, parsed.Interface())
		}
		return values
	}
	parsed, err := parseParamValue(raw, typ)
	if err != nil || !parsed.IsValid() {
		return raw
	}
	return parsed.Interface()
}

// formBodySchema gera o schema do corpo de um formulário declarativo a partir
// das tags form/file, usando "format: binary" para arquivos.
func formBodySchema(reg *schemaRegistry, plan *paramStructPlan) map[string]any {
	properties := make(map[string]any, len(plan.formSpecs))
	required := make([]string, 0, len(plan.formSpecs))
	for _, spec := range plan.formSpecs {
		var schema map[string]any
		if spec.In == ParamInFile {
			typ := spec.Type
			for typ.Kind() == reflect.Ptr {
				typ = typ.Elem()
			}
			if typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
				schema = map[string]any{
					"type":  "array",
					"items": map[string]any{"type": "string", "format": "binary"},
				}
			} else {
				schema = map[string]any{"type": "string", "format": "binary"}
			}
		} else {
			schema = parameterSchema(reg, spec)
		}
		if spec.Description != "" {
			schema["description"] = spec.Description
		}
		properties[spec.Name] = schema
		if spec.Required {
			required = append(required, spec.Name)
		}
	}
	out := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		out["required"] = required
	}
	return out
}

// routeOpenAPIResponses mescla respostas explícitas com os modelos tipados e
// adiciona o schema de erro de validação (422) quando há parâmetros/corpo.
func routeOpenAPIResponses(reg *schemaRegistry, route *Route) map[string]any {
	responses := make(map[string]any, len(route.Responses)+2)
	for key, value := range route.Responses {
		responses[key] = value
	}

	addModel := func(status int, model any) {
		key := strconv.Itoa(status)
		if _, exists := responses[key]; exists {
			return
		}
		typ := responseModelType(model)
		if typ == nil {
			return
		}
		responses[key] = map[string]any{
			"description": "Successful response",
			"content": map[string]any{
				MediaTypeJSON: map[string]any{"schema": reg.schemaFor(typ)},
			},
		}
	}

	if route.ResponseModel != nil {
		addModel(route.StatusCode, route.ResponseModel)
	}
	for status, model := range route.ResponseModels {
		addModel(status, model)
	}

	if len(responses) == 0 {
		responses[strconv.Itoa(route.StatusCode)] = map[string]any{"description": "Successful response"}
	}

	if len(route.Parameters) > 0 || route.RequestBody != nil {
		validationKey := strconv.Itoa(StatusUnprocessableEntity)
		if _, exists := responses[validationKey]; !exists {
			responses[validationKey] = map[string]any{
				"description": "Validation Error",
				"content": map[string]any{
					MediaTypeJSON: map[string]any{"schema": schemaRef("HTTPValidationError")},
				},
			}
		}
	}

	return responses
}

func responseModelType(model any) reflect.Type {
	if model == nil {
		return nil
	}
	if typ, ok := model.(reflect.Type); ok {
		return typ
	}
	return reflect.TypeOf(model)
}
