package gofast

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"unicode/utf8"
)

// bodyValidationPlan é o conjunto de regras declarativas de um corpo JSON.
// O plano é compilado no registro da rota; a validação por requisição só
// percorre as regras já resolvidas.
type bodyValidationPlan struct {
	typ    reflect.Type
	fields []bodyFieldRule
}

type bodyFieldRule struct {
	index    []int
	name     string
	required bool
	minimum  *float64
	maximum  *float64
	minLen   *int
	maxLen   *int
	enum     []string
	kind     reflect.Kind
	pointer  bool
	nested   *bodyValidationPlan
	elem     *bodyValidationPlan
	elemPtr  bool
}

// compileBodyValidationPlan é chamado no registro da rota, nunca por
// requisição. O mapa interno existe apenas para interromper ciclos entre
// tipos recursivos.
func compileBodyValidationPlan(t reflect.Type) *bodyValidationPlan {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return compileBodyValidationPlanNode(t, make(map[reflect.Type]*bodyValidationPlan))
}

func compileBodyValidationPlanNode(t reflect.Type, stack map[reflect.Type]*bodyValidationPlan) *bodyValidationPlan {
	if t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	if plan, ok := stack[t]; ok {
		return plan
	}
	plan := &bodyValidationPlan{typ: t}
	stack[t] = plan
	collectBodyFieldRules(t, nil, stack, &plan.fields)
	return plan
}

func collectBodyFieldRules(t reflect.Type, prefix []int, stack map[reflect.Type]*bodyValidationPlan, rules *[]bodyFieldRule) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}

		jsonTag := field.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		name, options := parseJSONTag(jsonTag, field.Name)
		if name == "" {
			name = field.Name
		}

		index := append(append([]int(nil), prefix...), i)

		base := field.Type
		pointer := false
		for base.Kind() == reflect.Ptr {
			base = base.Elem()
			pointer = true
		}

		// Campos embutidos sem nome JSON são promovidos ao objeto pai.
		if field.Anonymous && jsonTag == "" && base.Kind() == reflect.Struct {
			collectBodyFieldRules(base, index, stack, rules)
			continue
		}

		rule := bodyFieldRule{
			index:    index,
			name:     name,
			required: jsonFieldRequired(field, options),
			minimum:  parseOptionalFloat(firstTag(field.Tag, "min", "minimum")),
			maximum:  parseOptionalFloat(firstTag(field.Tag, "max", "maximum")),
			minLen:   parseOptionalInt(firstTag(field.Tag, "minlength", "minLength")),
			maxLen:   parseOptionalInt(firstTag(field.Tag, "maxlength", "maxLength")),
			kind:     base.Kind(),
			pointer:  pointer,
		}
		if raw := field.Tag.Get("enum"); raw != "" {
			for _, item := range strings.Split(raw, ",") {
				item = strings.TrimSpace(item)
				if item != "" {
					rule.enum = append(rule.enum, item)
				}
			}
		}

		switch base.Kind() {
		case reflect.Struct:
			rule.nested = compileBodyValidationPlanNode(base, stack)
		case reflect.Slice, reflect.Array:
			elem := base.Elem()
			for elem.Kind() == reflect.Ptr {
				elem = elem.Elem()
				rule.elemPtr = true
			}
			if elem.Kind() == reflect.Struct {
				rule.elem = compileBodyValidationPlanNode(elem, stack)
			}
		case reflect.Map:
			elem := base.Elem()
			for elem.Kind() == reflect.Ptr {
				elem = elem.Elem()
				rule.elemPtr = true
			}
			if elem.Kind() == reflect.Struct {
				rule.elem = compileBodyValidationPlanNode(elem, stack)
			}
		}

		*rules = append(*rules, rule)
	}
}

// decodeJSONBody lê o corpo uma única vez, decodifica no destino e devolve os
// bytes originais para a validação de presença/campos. Corpo vazio continua
// aceito para destinos sem campos obrigatórios.
func decodeJSONBody(ctx *Context, dst any) (json.RawMessage, error) {
	data, err := ctx.Body()
	if err != nil {
		return nil, err
	}
	trimmed := []byte(strings.TrimSpace(string(data)))
	if len(trimmed) == 0 {
		return nil, nil
	}
	if err := json.Unmarshal(trimmed, dst); err != nil {
		return nil, err
	}
	return json.RawMessage(trimmed), nil
}

func (p *bodyValidationPlan) validate(raw json.RawMessage, value reflect.Value) error {
	if p == nil {
		return nil
	}
	var details []ValidationErrorDetail
	p.validateValue(raw, value, nil, &details)
	if len(details) == 0 {
		return nil
	}
	return &ValidationError{Errors: details}
}

func (p *bodyValidationPlan) validateValue(raw json.RawMessage, value reflect.Value, path []string, details *[]ValidationErrorDetail) {
	if p == nil {
		return
	}
	for value.Kind() == reflect.Ptr {
		if value.IsNil() {
			return
		}
		value = value.Elem()
	}
	if value.Kind() != reflect.Struct {
		return
	}

	obj := map[string]json.RawMessage{}
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &obj)
	}

	for _, rule := range p.fields {
		fieldRaw, present := obj[rule.name]
		if present && isJSONNull(fieldRaw) {
			present = false
		}

		fieldValue := fieldByIndex(value, rule.index)
		if !present {
			if rule.required {
				addBodyValidation(details, append(path, rule.name), "missing", "Field required", nil)
			}
			continue
		}

		if !fieldValue.IsValid() {
			continue
		}
		if rule.pointer {
			if fieldValue.IsNil() {
				continue
			}
			fieldValue = fieldValue.Elem()
		}

		switch {
		case rule.nested != nil:
			rule.nested.validateValue(fieldRaw, fieldValue, append(path, rule.name), details)
		case rule.kind == reflect.Slice || rule.kind == reflect.Array:
			validateBodyLength(fieldValue.Len(), rule, append(path, rule.name), details)
			if rule.elem != nil {
				var elems []json.RawMessage
				if err := json.Unmarshal(fieldRaw, &elems); err == nil {
					for i := 0; i < len(elems) && i < fieldValue.Len(); i++ {
						elemValue := fieldValue.Index(i)
						if elemValue.Kind() == reflect.Ptr {
							if elemValue.IsNil() {
								continue
							}
							elemValue = elemValue.Elem()
						}
						rule.elem.validateValue(elems[i], elemValue, append(path, rule.name, strconv.Itoa(i)), details)
					}
				}
			}
		case rule.kind == reflect.Map:
			validateBodyLength(fieldValue.Len(), rule, append(path, rule.name), details)
			if rule.elem != nil {
				var elems map[string]json.RawMessage
				if err := json.Unmarshal(fieldRaw, &elems); err == nil {
					for key, elemRaw := range elems {
						elemValue := fieldValue.MapIndex(reflect.ValueOf(key))
						if !elemValue.IsValid() {
							continue
						}
						if elemValue.Kind() == reflect.Ptr {
							if elemValue.IsNil() {
								continue
							}
							elemValue = elemValue.Elem()
						}
						rule.elem.validateValue(elemRaw, elemValue, append(path, rule.name, key), details)
					}
				}
			}
		default:
			validateBodyScalar(fieldValue, rule, fieldRaw, append(path, rule.name), details)
		}
	}
}

func validateBodyLength(length int, rule bodyFieldRule, path []string, details *[]ValidationErrorDetail) {
	if rule.minLen != nil && length < *rule.minLen {
		addBodyValidation(details, path, "min_length", fmt.Sprintf("Length must be at least %d", *rule.minLen), length)
	}
	if rule.maxLen != nil && length > *rule.maxLen {
		addBodyValidation(details, path, "max_length", fmt.Sprintf("Length must be at most %d", *rule.maxLen), length)
	}
}

func validateBodyScalar(value reflect.Value, rule bodyFieldRule, raw json.RawMessage, path []string, details *[]ValidationErrorDetail) {
	switch value.Kind() {
	case reflect.String:
		str := value.String()
		if rule.minLen != nil && utf8.RuneCountInString(str) < *rule.minLen {
			addBodyValidation(details, path, "min_length", fmt.Sprintf("String should have at least %d characters", *rule.minLen), str)
		}
		if rule.maxLen != nil && utf8.RuneCountInString(str) > *rule.maxLen {
			addBodyValidation(details, path, "max_length", fmt.Sprintf("String should have at most %d characters", *rule.maxLen), str)
		}
		validateBodyEnum(str, rule.enum, path, details)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		number := float64(value.Int())
		validateBodyNumber(number, rule, path, details)
		validateBodyEnum(strconv.FormatInt(value.Int(), 10), rule.enum, path, details)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		number := float64(value.Uint())
		validateBodyNumber(number, rule, path, details)
		validateBodyEnum(strconv.FormatUint(value.Uint(), 10), rule.enum, path, details)
	case reflect.Float32, reflect.Float64:
		number := value.Float()
		validateBodyNumber(number, rule, path, details)
		validateBodyEnum(strconv.FormatFloat(number, 'g', -1, 64), rule.enum, path, details)
	case reflect.Bool:
		validateBodyEnum(strconv.FormatBool(value.Bool()), rule.enum, path, details)
	}
	_ = raw
}

func validateBodyNumber(number float64, rule bodyFieldRule, path []string, details *[]ValidationErrorDetail) {
	if rule.minimum != nil && number < *rule.minimum {
		addBodyValidation(details, path, "minimum", fmt.Sprintf("Input should be greater than or equal to %v", *rule.minimum), number)
	}
	if rule.maximum != nil && number > *rule.maximum {
		addBodyValidation(details, path, "maximum", fmt.Sprintf("Input should be less than or equal to %v", *rule.maximum), number)
	}
}

func validateBodyEnum(value string, enum []string, path []string, details *[]ValidationErrorDetail) {
	if len(enum) == 0 {
		return
	}
	for _, allowed := range enum {
		if value == allowed {
			return
		}
	}
	addBodyValidation(details, path, "enum", "Input should be one of: "+strings.Join(enum, ", "), value)
}

func addBodyValidation(details *[]ValidationErrorDetail, path []string, code, message string, rejected any) {
	location := append([]string{"body"}, path...)
	*details = append(*details, ValidationErrorDetail{
		Location: location,
		Field:    strings.Join(path, "."),
		Code:     code,
		Message:  message,
		Rejected: rejected,
	})
}

func isJSONNull(raw json.RawMessage) bool {
	return string(strings.TrimSpace(string(raw))) == "null"
}

func fieldByIndex(value reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		if value.Kind() == reflect.Ptr {
			if value.IsNil() {
				return reflect.Value{}
			}
			value = value.Elem()
		}
		if value.Kind() != reflect.Struct || i < 0 || i >= value.NumField() {
			return reflect.Value{}
		}
		value = value.Field(i)
	}
	return value
}
