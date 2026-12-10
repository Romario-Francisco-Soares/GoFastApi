package gofast

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// Locais válidos para parâmetros declarativos em structs de entrada.
const (
	ParamInQuery  = "query"
	ParamInPath   = "path"
	ParamInHeader = "header"
	ParamInCookie = "cookie"
	ParamInForm   = "form"
	ParamInFile   = "file"
)

// ParameterSpec descreve um parâmetro de requisição para o OpenAPI.
// É produzido uma única vez no registro da rota, nunca no hot path.
type ParameterSpec struct {
	Name        string
	In          string
	Required    bool
	Description string
	Type        reflect.Type
	HasDefault  bool
	DefaultRaw  string
	Enum        []string
	Minimum     *float64
	Maximum     *float64
	MinLength   *int
	MaxLength   *int
}

// RequestBodySpec descreve o corpo esperado por uma rota. MediaType vazio
// significa application/json; formulários usam application/x-www-form-urlencoded
// ou multipart/form-data e carregam o plano declarativo em Form.
type RequestBodySpec struct {
	Type      reflect.Type
	Required  bool
	MediaType string
	Form      *paramStructPlan
}

// paramFieldPlan é o binding compilado de um campo de struct.
type paramFieldPlan struct {
	index      int
	name       string
	in         string
	file       bool
	required   bool
	hasDefault bool
	defaultRaw string
	typ        reflect.Type
	base       reflect.Type
	pointer    bool
	slice      bool
	slicePtr   bool
	enum       []string
	minimum    *float64
	maximum    *float64
	minLength  *int
	maxLength  *int
	desc       string
}

// paramStructPlan agrega os campos de um struct vinculados a query/path/
// header/cookie/form/file e os respectivos metadados de OpenAPI.
type paramStructPlan struct {
	typ       reflect.Type
	fields    []paramFieldPlan
	specs     []ParameterSpec
	formSpecs []ParameterSpec
	mediaType string
	hasForm   bool
}

// uploadFileType é o tipo aceito em campos com tag file.
var uploadFileType = reflect.TypeOf(UploadFile{})

// compileParamStruct compila um struct de parâmetros. Retorna nil quando o
// tipo não é struct ou não declara nenhum campo com tag de parâmetro.
func compileParamStruct(t reflect.Type) *paramStructPlan {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}

	plan := &paramStructPlan{typ: t}
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}
		in, name, ok := paramFieldTag(field)
		if !ok {
			continue
		}

		fieldPlan := paramFieldPlan{
			index: i,
			name:  name,
			in:    in,
			typ:   field.Type,
			desc:  firstTag(field.Tag, "doc", "description"),
		}

		base := field.Type
		for base.Kind() == reflect.Ptr {
			base = base.Elem()
			fieldPlan.pointer = true
		}
		if base.Kind() == reflect.Slice || base.Kind() == reflect.Array {
			fieldPlan.slice = true
			base = base.Elem()
			for base.Kind() == reflect.Ptr {
				base = base.Elem()
				fieldPlan.slicePtr = true
			}
		}

		if in == ParamInFile {
			if base != uploadFileType {
				// Um campo file: só aceita UploadFile, *UploadFile,
				// []UploadFile ou []*UploadFile. Tipos inválidos caem no
				// binding de corpo JSON para não gerar pânico em runtime.
				return nil
			}
			fieldPlan.file = true
			fieldPlan.base = uploadFileType
		} else {
			fieldPlan.base = base
		}

		if !fieldPlan.file {
			if raw, ok := field.Tag.Lookup("default"); ok {
				fieldPlan.hasDefault = true
				fieldPlan.defaultRaw = raw
			}
			fieldPlan.required = !fieldPlan.pointer
			if fieldPlan.hasDefault {
				fieldPlan.required = false
			}
			if raw, ok := field.Tag.Lookup("required"); ok {
				fieldPlan.required = parseBoolTag(raw)
			}

			if raw := field.Tag.Get("enum"); raw != "" {
				for _, item := range strings.Split(raw, ",") {
					item = strings.TrimSpace(item)
					if item != "" {
						fieldPlan.enum = append(fieldPlan.enum, item)
					}
				}
			}
			fieldPlan.minimum = parseOptionalFloat(firstTag(field.Tag, "min", "minimum"))
			fieldPlan.maximum = parseOptionalFloat(firstTag(field.Tag, "max", "maximum"))
			fieldPlan.minLength = parseOptionalInt(firstTag(field.Tag, "minlength", "minLength"))
			fieldPlan.maxLength = parseOptionalInt(firstTag(field.Tag, "maxlength", "maxLength"))
		} else {
			fieldPlan.required = !fieldPlan.pointer
			if raw, ok := field.Tag.Lookup("required"); ok {
				fieldPlan.required = parseBoolTag(raw)
			}
		}

		plan.fields = append(plan.fields, fieldPlan)
		spec := ParameterSpec{
			Name:        fieldPlan.name,
			In:          fieldPlan.in,
			Required:    fieldPlan.required || fieldPlan.in == ParamInPath,
			Description: fieldPlan.desc,
			Type:        fieldPlan.typ,
			HasDefault:  fieldPlan.hasDefault,
			DefaultRaw:  fieldPlan.defaultRaw,
			Enum:        append([]string(nil), fieldPlan.enum...),
			Minimum:     fieldPlan.minimum,
			Maximum:     fieldPlan.maximum,
			MinLength:   fieldPlan.minLength,
			MaxLength:   fieldPlan.maxLength,
		}
		if fieldPlan.in == ParamInForm || fieldPlan.in == ParamInFile {
			plan.hasForm = true
			if fieldPlan.in == ParamInFile {
				plan.mediaType = MediaTypeMultipart
			} else if plan.mediaType == "" {
				plan.mediaType = MediaTypeForm
			}
			plan.formSpecs = append(plan.formSpecs, spec)
		} else {
			plan.specs = append(plan.specs, spec)
		}
	}

	if len(plan.fields) == 0 {
		return nil
	}
	return plan
}

// paramFieldTag extrai a localização e o nome de um campo declarativo.
// A ordem de precedência é query, path, header, cookie, form, file.
func paramFieldTag(field reflect.StructField) (string, string, bool) {
	for _, in := range []string{ParamInQuery, ParamInPath, ParamInHeader, ParamInCookie, ParamInForm, ParamInFile} {
		raw, ok := field.Tag.Lookup(in)
		if !ok {
			continue
		}
		raw = strings.TrimSpace(raw)
		if raw == "-" {
			return "", "", false
		}
		name := raw
		if idx := strings.IndexByte(name, ','); idx >= 0 {
			name = name[:idx]
		}
		name = strings.TrimSpace(name)
		if name == "" {
			name = field.Name
		}
		return in, name, true
	}
	return "", "", false
}

func parseBoolTag(raw string) bool {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "true", "1", "yes", "y", "on":
		return true
	default:
		return false
	}
}

func parseOptionalFloat(raw string) *float64 {
	if raw == "" {
		return nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return nil
	}
	return &value
}

func parseOptionalInt(raw string) *int {
	if raw == "" {
		return nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		return nil
	}
	return &value
}

// newBodyValidationError converte uma falha de decodificação do corpo JSON em
// um erro HTTP adequado. Corpo acima do limite (http.MaxBytesReader) vira 413;
// as demais falhas de decodificação viram ValidationError (HTTP 422), evitando
// expor um 500 para entrada inválida.
func newBodyValidationError(err error) error {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		return &HTTPError{
			Status:  http.StatusRequestEntityTooLarge,
			Code:    "request_entity_too_large",
			Message: "request body too large",
			Cause:   err,
		}
	}
	return &ValidationError{Errors: []ValidationErrorDetail{{
		Location: []string{"body"},
		Code:     "value_error.json",
		Message:  "invalid request body: " + err.Error(),
	}}}
}

// bindParamStruct materializa um struct de parâmetros a partir da requisição.
// Cada campo ausente/ inválido gera um detalhe de ValidationError (HTTP 422).
func bindParamStruct(ctx *Context, plan *paramStructPlan) (reflect.Value, error) {
	value := reflect.New(plan.typ).Elem()
	var details []ValidationErrorDetail

	if plan.hasForm {
		if err := ctx.ensureFormParsed(); err != nil {
			return reflect.Value{}, &ValidationError{Errors: []ValidationErrorDetail{{
				Location: []string{"body"},
				Code:     "value_error.form",
				Message:  "invalid form body: " + err.Error(),
			}}}
		}
	}

	for _, f := range plan.fields {
		fieldValue := value.Field(f.index)

		if f.file {
			files, err := ctx.uploadFiles(f.name)
			if err != nil {
				details = append(details, ValidationErrorDetail{
					Location: []string{ParamInFile, f.name},
					Field:    f.name,
					Code:     "value_error.file",
					Message:  "could not read uploaded file: " + err.Error(),
				})
				continue
			}
			if len(files) == 0 {
				if f.required {
					details = append(details, missingParamDetail(f))
				}
				continue
			}
			if f.slice {
				slice := reflect.MakeSlice(fieldValue.Type(), 0, len(files))
				for _, file := range files {
					if f.slicePtr {
						slice = reflect.Append(slice, reflect.ValueOf(file))
					} else {
						slice = reflect.Append(slice, reflect.ValueOf(*file))
					}
				}
				fieldValue.Set(slice)
				continue
			}
			if f.pointer {
				fieldValue.Set(reflect.ValueOf(files[0]))
			} else {
				fieldValue.Set(reflect.ValueOf(*files[0]))
			}
			continue
		}

		if f.slice {
			raws, present := paramRawValues(ctx, f.in, f.name)
			if !present {
				if f.hasDefault {
					raws = splitParamList(f.defaultRaw)
					present = true
				} else if f.required {
					details = append(details, missingParamDetail(f))
					continue
				} else {
					continue
				}
			}
			slice := reflect.MakeSlice(fieldValue.Type(), 0, len(raws))
			for _, raw := range raws {
				parsed, err := parseParamValue(raw, f.base)
				if err != nil {
					details = append(details, typeErrorDetail(f, raw, err))
					continue
				}
				if detail := validateParamField(f, parsed, raw); detail != nil {
					details = append(details, *detail)
					continue
				}
				if f.slicePtr {
					ptr := reflect.New(f.base)
					ptr.Elem().Set(parsed)
					slice = reflect.Append(slice, ptr)
				} else {
					slice = reflect.Append(slice, parsed)
				}
			}
			fieldValue.Set(slice)
			continue
		}

		raw, present := paramRaw(ctx, f.in, f.name)
		if !present {
			if f.hasDefault {
				raw = f.defaultRaw
				present = true
			} else if f.required {
				details = append(details, missingParamDetail(f))
				continue
			} else {
				continue
			}
		}

		parsed, err := parseParamValue(raw, f.base)
		if err != nil {
			details = append(details, typeErrorDetail(f, raw, err))
			continue
		}
		if detail := validateParamField(f, parsed, raw); detail != nil {
			details = append(details, *detail)
			continue
		}
		if f.pointer {
			ptr := reflect.New(f.base)
			ptr.Elem().Set(parsed)
			fieldValue.Set(ptr)
		} else {
			fieldValue.Set(parsed)
		}
	}

	if len(details) > 0 {
		return reflect.Value{}, &ValidationError{Errors: details}
	}
	return value, nil
}

func splitParamList(raw string) []string {
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func paramRaw(ctx *Context, in, name string) (string, bool) {
	switch in {
	case ParamInPath:
		value := ctx.Param(name)
		return value, value != ""
	case ParamInQuery:
		return ctx.queryParamValue(name)
	case ParamInHeader:
		values := ctx.req.Header.Values(name)
		if len(values) == 0 {
			return "", false
		}
		return values[0], true
	case ParamInCookie:
		return ctx.Cookie(name)
	case ParamInForm:
		values := ctx.req.PostForm[name]
		if len(values) == 0 {
			return "", false
		}
		return values[0], true
	default:
		return "", false
	}
}

func paramRawValues(ctx *Context, in, name string) ([]string, bool) {
	if in == ParamInForm {
		values := ctx.req.PostForm[name]
		if len(values) == 0 {
			return nil, false
		}
		return values, true
	}
	if in != ParamInQuery {
		raw, ok := paramRaw(ctx, in, name)
		if !ok {
			return nil, false
		}
		return []string{raw}, true
	}
	values, ok := ctx.queryParamValues(name)
	if !ok || len(values) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(values))
	for _, value := range values {
		if strings.Contains(value, ",") {
			out = append(out, strings.Split(value, ",")...)
			continue
		}
		out = append(out, value)
	}
	return out, true
}

// parseParamValue converte uma string para o tipo base informado.
func parseParamValue(raw string, typ reflect.Type) (reflect.Value, error) {
	for typ.Kind() == reflect.Ptr {
		typ = typ.Elem()
	}
	switch typ {
	case timeType:
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			return reflect.Value{}, err
		}
		return reflect.ValueOf(parsed), nil
	case durationType:
		parsed, err := time.ParseDuration(raw)
		if err != nil {
			return reflect.Value{}, err
		}
		return reflect.ValueOf(parsed), nil
	}

	value := reflect.New(typ).Elem()
	switch typ.Kind() {
	case reflect.String:
		value.SetString(raw)
	case reflect.Bool:
		parsed, err := parseBoolParamValue(raw)
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetBool(parsed)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		parsed, err := strconv.ParseInt(raw, 10, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetInt(parsed)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		parsed, err := strconv.ParseUint(raw, 10, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetUint(parsed)
	case reflect.Float32, reflect.Float64:
		parsed, err := strconv.ParseFloat(raw, typ.Bits())
		if err != nil {
			return reflect.Value{}, err
		}
		value.SetFloat(parsed)
	default:
		// Tipos com UnmarshalText (ex.: enums customizados) são suportados.
		ptr := reflect.New(typ)
		if unmarshaler, ok := ptr.Interface().(textUnmarshaler); ok {
			if err := unmarshaler.UnmarshalText([]byte(raw)); err != nil {
				return reflect.Value{}, err
			}
			return ptr.Elem(), nil
		}
		return reflect.Value{}, fmt.Errorf("unsupported parameter kind %s", typ.Kind())
	}
	return value, nil
}

type textUnmarshaler interface {
	UnmarshalText(text []byte) error
}

// parseBoolParamValue aceita os formatos de bool do Go e também os valores
// enviados por checkboxes/HTML forms ("on"/"off", "yes"/"no").
func parseBoolParamValue(raw string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "yes", "y":
		return true, nil
	case "off", "no", "n":
		return false, nil
	default:
		return strconv.ParseBool(raw)
	}
}

func missingParamDetail(f paramFieldPlan) ValidationErrorDetail {
	return ValidationErrorDetail{
		Location: []string{f.in, f.name},
		Field:    f.name,
		Code:     "value_error.missing",
		Message:  "field required",
	}
}

func typeErrorDetail(f paramFieldPlan, raw string, err error) ValidationErrorDetail {
	return ValidationErrorDetail{
		Location: []string{f.in, f.name},
		Field:    f.name,
		Code:     paramTypeErrorCode(f.base),
		Message:  fmt.Sprintf("value is not a valid %s", paramTypeName(f.base)),
		Rejected: raw,
	}
}

func paramTypeErrorCode(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Bool:
		return "type_error.bool"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "type_error.integer"
	case reflect.Float32, reflect.Float64:
		return "type_error.float"
	case reflect.String:
		return "type_error.string"
	default:
		return "type_error"
	}
}

func paramTypeName(t reflect.Type) string {
	switch t.Kind() {
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "float"
	case reflect.String:
		return "string"
	default:
		return t.String()
	}
}

func validateParamField(f paramFieldPlan, value reflect.Value, raw string) *ValidationErrorDetail {
	if len(f.enum) > 0 && !paramEnumContains(f, value, raw) {
		return &ValidationErrorDetail{
			Location: []string{f.in, f.name},
			Field:    f.name,
			Code:     "value_error.const",
			Message:  "value is not a valid option",
			Rejected: raw,
		}
	}

	if f.minimum != nil || f.maximum != nil {
		if number, ok := numericParamValue(value); ok {
			if f.minimum != nil && number < *f.minimum {
				return &ValidationErrorDetail{
					Location: []string{f.in, f.name},
					Field:    f.name,
					Code:     "value_error.number.not_ge",
					Message:  fmt.Sprintf("value must be greater than or equal to %v", *f.minimum),
					Rejected: raw,
				}
			}
			if f.maximum != nil && number > *f.maximum {
				return &ValidationErrorDetail{
					Location: []string{f.in, f.name},
					Field:    f.name,
					Code:     "value_error.number.not_le",
					Message:  fmt.Sprintf("value must be less than or equal to %v", *f.maximum),
					Rejected: raw,
				}
			}
		}
	}

	if f.minLength != nil || f.maxLength != nil {
		length := paramLength(value)
		if f.minLength != nil && length < *f.minLength {
			return &ValidationErrorDetail{
				Location: []string{f.in, f.name},
				Field:    f.name,
				Code:     "value_error.any_str.min_length",
				Message:  fmt.Sprintf("value must have at least %d characters", *f.minLength),
				Rejected: raw,
			}
		}
		if f.maxLength != nil && length > *f.maxLength {
			return &ValidationErrorDetail{
				Location: []string{f.in, f.name},
				Field:    f.name,
				Code:     "value_error.any_str.max_length",
				Message:  fmt.Sprintf("value must have at most %d characters", *f.maxLength),
				Rejected: raw,
			}
		}
	}
	return nil
}

func paramEnumContains(f paramFieldPlan, value reflect.Value, raw string) bool {
	for _, allowed := range f.enum {
		switch value.Kind() {
		case reflect.String:
			if value.String() == allowed {
				return true
			}
		default:
			parsed, err := parseParamValue(allowed, f.base)
			if err == nil && paramsEqual(parsed, value) {
				return true
			}
			if allowed == raw {
				return true
			}
		}
	}
	return false
}

func paramsEqual(a, b reflect.Value) bool {
	if !a.IsValid() || !b.IsValid() || a.Type() != b.Type() {
		return false
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

func numericParamValue(value reflect.Value) (float64, bool) {
	switch value.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(value.Int()), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(value.Uint()), true
	case reflect.Float32, reflect.Float64:
		return value.Float(), true
	default:
		return 0, false
	}
}

func paramLength(value reflect.Value) int {
	switch value.Kind() {
	case reflect.String:
		return len([]rune(value.String()))
	case reflect.Slice, reflect.Array, reflect.Map:
		return value.Len()
	default:
		return 0
	}
}

// handlerParamMetadata infere parâmetros declarativos e corpo JSON de uma
// assinatura de handler, sem executá-lo. Cobre tanto os structs com tags de
// parâmetro quanto os corpos tipados e parâmetros escalares legados.
func handlerParamMetadata(handler any, route *Route) ([]ParameterSpec, *RequestBodySpec) {
	t := reflect.TypeOf(handler)
	if t == nil || t.Kind() != reflect.Func || t.NumIn() == 0 || t.In(0) != reflect.TypeOf((*Context)(nil)) {
		return nil, nil
	}

	var params []ParameterSpec
	var body *RequestBodySpec
	seen := make(map[string]bool)
	pathParamIndex := 0

	addParam := func(spec ParameterSpec) {
		key := spec.In + "\x00" + strings.ToLower(spec.Name)
		if seen[key] {
			return
		}
		seen[key] = true
		params = append(params, spec)
	}

	for i := 1; i < t.NumIn(); i++ {
		typ := t.In(i)
		if route != nil && routeDeclaresDependency(route, typ) {
			continue
		}

		base := typ
		pointer := false
		for base.Kind() == reflect.Ptr {
			base = base.Elem()
			pointer = true
		}

		if base.Kind() == reflect.Struct {
			if plan := compileParamStruct(base); plan != nil {
				for _, spec := range plan.specs {
					addParam(spec)
				}
				if plan.hasForm && body == nil {
					body = &RequestBodySpec{
						Type:      base,
						Required:  !pointer,
						MediaType: plan.mediaType,
						Form:      plan,
					}
				}
				continue
			}
		}

		switch base.Kind() {
		case reflect.Struct, reflect.Map, reflect.Slice, reflect.Interface:
			if body == nil {
				body = &RequestBodySpec{Type: typ, Required: !pointer}
			}
			continue
		}

		if !isScalarKind(base.Kind()) {
			continue
		}

		in, name := ParamInQuery, fmt.Sprintf("arg%d", i-1)
		if pathParamIndex < len(route.PathParams) {
			in = ParamInPath
			name = route.PathParams[pathParamIndex]
			pathParamIndex++
		}
		addParam(ParameterSpec{
			Name:     name,
			In:       in,
			Required: in == ParamInPath && !pointer,
			Type:     typ,
		})
	}

	return params, body
}
