package gofast

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	timeType       = reflect.TypeOf(time.Time{})
	durationType   = reflect.TypeOf(time.Duration(0))
	rawMessageType = reflect.TypeOf(json.RawMessage{})
)

// schemaRegistry converte tipos Go em JSON Schema (OpenAPI 3.1) e mantém os
// componentes nomeados referenciados por $ref.
type schemaRegistry struct {
	mu       sync.Mutex
	byType   map[reflect.Type]string
	byName   map[string]reflect.Type
	building map[reflect.Type]bool
	schemas  map[string]any
}

func newSchemaRegistry() *schemaRegistry {
	return &schemaRegistry{
		byType:   make(map[reflect.Type]string),
		byName:   make(map[string]reflect.Type),
		building: make(map[reflect.Type]bool),
		schemas:  make(map[string]any),
	}
}

// schemaFor retorna o schema JSON para t, registrando componentes nomeados.
func (r *schemaRegistry) schemaFor(t reflect.Type) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.schemaForLocked(t)
}

// schemasSnapshot retorna uma cópia dos componentes registrados.
func (r *schemaRegistry) schemasSnapshot() map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[string]any, len(r.schemas))
	for k, v := range r.schemas {
		out[k] = v
	}
	return out
}

func (r *schemaRegistry) schemaForLocked(t reflect.Type) map[string]any {
	for t.Kind() == reflect.Ptr {
		t = t.Elem()
	}

	switch t {
	case timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case durationType:
		return map[string]any{"type": "integer", "format": "int64"}
	case rawMessageType:
		return map[string]any{}
	}

	switch t.Kind() {
	case reflect.Interface:
		return map[string]any{}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32:
		return map[string]any{"type": "integer", "format": "int32"}
	case reflect.Int64:
		return map[string]any{"type": "integer", "format": "int64"}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		schema := map[string]any{"type": "integer", "minimum": 0}
		if t.Kind() == reflect.Uint64 || t.Kind() == reflect.Uint {
			schema["format"] = "int64"
		} else {
			schema["format"] = "int32"
		}
		return schema
	case reflect.Float32:
		return map[string]any{"type": "number", "format": "float"}
	case reflect.Float64:
		return map[string]any{"type": "number", "format": "double"}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		return map[string]any{"type": "array", "items": r.schemaForLocked(t.Elem())}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": r.schemaForLocked(t.Elem())}
	case reflect.Struct:
		if t.Name() == "" {
			return r.inlineStruct(t)
		}
		name := r.nameFor(t)
		if r.building[t] {
			return schemaRef(name)
		}
		if _, ok := r.schemas[name]; ok {
			return schemaRef(name)
		}
		r.building[t] = true
		schema := r.inlineStruct(t)
		delete(r.building, t)
		r.schemas[name] = schema
		return schemaRef(name)
	default:
		return map[string]any{}
	}
}

func (r *schemaRegistry) inlineStruct(t reflect.Type) map[string]any {
	properties := make(map[string]any)
	var required []string
	r.collectFields(t, properties, &required)

	schema := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		sort.Strings(required)
		schema["required"] = required
	}
	return schema
}

func (r *schemaRegistry) collectFields(t reflect.Type, properties map[string]any, required *[]string) {
	for i := 0; i < t.NumField(); i++ {
		field := t.Field(i)
		if field.PkgPath != "" {
			continue
		}

		fieldType := field.Type
		for fieldType.Kind() == reflect.Ptr {
			fieldType = fieldType.Elem()
		}

		// Campos embutidos sem tag JSON são promovidos ao objeto pai.
		if field.Anonymous && field.Tag.Get("json") == "" && fieldType.Kind() == reflect.Struct {
			r.collectFields(fieldType, properties, required)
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

		schema := r.schemaForLocked(field.Type)
		if _, isRef := schema["$ref"]; !isRef {
			applyFieldSchemaTags(schema, field.Tag)
		}
		properties[name] = schema

		if jsonFieldRequired(field, options) {
			*required = append(*required, name)
		}
	}
}

// parseJSONTag extrai nome e opções de uma tag JSON.
func parseJSONTag(tag, fallback string) (string, []string) {
	if tag == "" {
		return fallback, nil
	}
	parts := strings.Split(tag, ",")
	name := parts[0]
	options := parts[1:]
	if name == "" {
		name = fallback
	}
	return name, options
}

func jsonFieldRequired(field reflect.StructField, options []string) bool {
	for _, option := range options {
		if option == "omitempty" || option == "omitzero" {
			return false
		}
	}
	if raw, ok := field.Tag.Lookup("required"); ok {
		return parseBoolTag(raw)
	}
	if field.Type.Kind() == reflect.Ptr {
		return false
	}
	return true
}

// applyFieldSchemaTags aplica doc/example/enum/format/min/max de struct tags.
func applyFieldSchemaTags(schema map[string]any, tag reflect.StructTag) {
	if v := firstTag(tag, "doc", "description"); v != "" {
		schema["description"] = v
	}
	if v := tag.Get("example"); v != "" {
		schema["example"] = schemaExampleValue(schema, v)
	}
	if v := tag.Get("default"); v != "" {
		schema["default"] = schemaExampleValue(schema, v)
	}
	if v := tag.Get("format"); v != "" {
		schema["format"] = v
	}
	if v := tag.Get("enum"); v != "" {
		var values []any
		for _, item := range strings.Split(v, ",") {
			item = strings.TrimSpace(item)
			if item != "" {
				values = append(values, schemaExampleValue(schema, item))
			}
		}
		if len(values) > 0 {
			schema["enum"] = values
		}
	}
	if v := firstTag(tag, "min", "minimum"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			schema["minimum"] = f
		}
	}
	if v := firstTag(tag, "max", "maximum"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			schema["maximum"] = f
		}
	}
	if v := firstTag(tag, "minlength", "minLength"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			schema["minLength"] = n
		}
	}
	if v := firstTag(tag, "maxlength", "maxLength"); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			schema["maxLength"] = n
		}
	}
}

func firstTag(tag reflect.StructTag, names ...string) string {
	for _, name := range names {
		if v := tag.Get(name); v != "" {
			return v
		}
	}
	return ""
}

// schemaExampleValue converte um valor textual para o tipo do schema.
func schemaExampleValue(schema map[string]any, raw string) any {
	switch schema["type"] {
	case "integer":
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return n
		}
	case "number":
		if f, err := strconv.ParseFloat(raw, 64); err == nil {
			return f
		}
	case "boolean":
		if b, err := strconv.ParseBool(raw); err == nil {
			return b
		}
	}
	return raw
}

func schemaRef(name string) map[string]any {
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func sanitizeSchemaName(name string) string {
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func (r *schemaRegistry) nameFor(t reflect.Type) string {
	if name, ok := r.byType[t]; ok {
		return name
	}
	base := sanitizeSchemaName(t.Name())
	if base == "" {
		base = "Object"
	}
	name := base
	if existing, ok := r.byName[name]; ok && existing != t {
		pkg := t.PkgPath()
		if idx := strings.LastIndex(pkg, "/"); idx >= 0 {
			pkg = pkg[idx+1:]
		}
		pkg = sanitizeSchemaName(pkg)
		if pkg == "" {
			pkg = "pkg"
		}
		name = pkg + "_" + base
		for i := 2; ; i++ {
			if existing, ok := r.byName[name]; !ok || existing == t {
				break
			}
			name = fmt.Sprintf("%s_%s_%d", pkg, base, i)
		}
	}
	r.byType[t] = name
	r.byName[name] = t
	return name
}

// ensureValidationSchemas registra os componentes de erro de validação.
func (r *schemaRegistry) ensureValidationSchemas() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.schemas["HTTPValidationError"]; ok {
		return
	}
	r.schemas["ValidationError"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"loc":      map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			"field":    map[string]any{"type": "string"},
			"code":     map[string]any{"type": "string"},
			"message":  map[string]any{"type": "string"},
			"rejected": map[string]any{},
		},
		"required": []string{"loc", "code", "message"},
	}
	r.schemas["HTTPValidationError"] = map[string]any{
		"type": "object",
		"properties": map[string]any{
			"detail": map[string]any{
				"type":  "array",
				"items": schemaRef("ValidationError"),
			},
		},
		"required": []string{"detail"},
	}
}
