package gofast

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"testing"
)

type bodyValidationItem struct {
	Name   string             `json:"name" required:"true" minlength:"3" maxlength:"10"`
	Qty    int                `json:"qty" minimum:"1" maximum:"5"`
	Email  string             `json:"email" required:"false"`
	Tags   []string           `json:"tags" required:"false" maxlength:"2"`
	Status string             `json:"status" required:"false" enum:"new,old"`
	Meta   bodyValidationMeta `json:"meta"`
}

type bodyValidationMeta struct {
	Note string `json:"note" required:"true" minlength:"2"`
}

func TestBodyTagsAreEnforced(t *testing.T) {
	app := New(DisableDocs())
	app.POST("/items", func(ctx *Context, body *bodyValidationItem) (any, error) {
		return OK(body), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	tests := []struct {
		name     string
		body     string
		want     int
		wantCode string
		wantLoc  []string
	}{
		{"valid", `{"name":"abc","qty":1,"meta":{"note":"ok"}}`, http.StatusOK, "", nil},
		{"missing required", `{"qty":1,"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "missing", []string{"body", "name"}},
		{"too short", `{"name":"ab","qty":1,"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "min_length", []string{"body", "name"}},
		{"too long", `{"name":"abcdefghijk","qty":1,"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "max_length", []string{"body", "name"}},
		{"below minimum", `{"name":"abc","qty":0,"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "minimum", []string{"body", "qty"}},
		{"above maximum", `{"name":"abc","qty":6,"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "maximum", []string{"body", "qty"}},
		{"bad enum", `{"name":"abc","qty":1,"status":"maybe","meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "enum", []string{"body", "status"}},
		{"too many tags", `{"name":"abc","qty":1,"tags":["a","b","c"],"meta":{"note":"ok"}}`, http.StatusUnprocessableEntity, "max_length", []string{"body", "tags"}},
		{"optional email omitted", `{"name":"abc","qty":1,"meta":{"note":"ok"}}`, http.StatusOK, "", nil},
		{"nested required", `{"name":"abc","qty":1,"meta":{}}`, http.StatusUnprocessableEntity, "missing", []string{"body", "meta", "note"}},
		{"nested too short", `{"name":"abc","qty":1,"meta":{"note":"x"}}`, http.StatusUnprocessableEntity, "min_length", []string{"body", "meta", "note"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := client.PostJSON("/items", []byte(tt.body))
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Fatalf("status=%d, want %d", resp.StatusCode, tt.want)
			}
			if tt.wantCode == "" {
				return
			}
			var payload struct {
				Detail []ValidationErrorDetail `json:"detail"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
				t.Fatalf("decode: %v", err)
			}
			if len(payload.Detail) == 0 {
				t.Fatal("expected validation details")
			}
			got := payload.Detail[0]
			if got.Code != tt.wantCode {
				t.Fatalf("code=%q, want %q (details=%+v)", got.Code, tt.wantCode, payload.Detail)
			}
			if !reflect.DeepEqual(got.Location, tt.wantLoc) {
				t.Fatalf("loc=%v, want %v", got.Location, tt.wantLoc)
			}
		})
	}
}

func TestBodyTagsWorkWithValueStruct(t *testing.T) {
	app := New(DisableDocs())
	app.POST("/items", func(ctx *Context, body bodyValidationItem) (any, error) {
		return OK(body), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostJSON("/items", []byte(`{"name":"ab","qty":1,"meta":{"note":"ok"}}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d, want 422", resp.StatusCode)
	}
}

func TestOpenAPIBodyTagsUseSameContract(t *testing.T) {
	field := reflect.TypeOf(bodyValidationItem{}).Field(0) // Name
	name, options := parseJSONTag(field.Tag.Get("json"), field.Name)
	if name != "name" {
		t.Fatalf("name=%q", name)
	}
	if !jsonFieldRequired(field, options) {
		t.Fatal("required:\"true\" should mark field required")
	}
	schema := map[string]any{}
	applyFieldSchemaTags(schema, field.Tag)
	if schema["minLength"] != 3 || schema["maxLength"] != 10 {
		t.Fatalf("schema=%v, want minLength=3 maxLength=10", schema)
	}

	optional := reflect.TypeOf(bodyValidationItem{}).Field(2) // Email
	_, optionalOptions := parseJSONTag(optional.Tag.Get("json"), optional.Name)
	if jsonFieldRequired(optional, optionalOptions) {
		t.Fatal("required:\"false\" should mark field optional")
	}

	alias := reflect.StructTag(`json:"qty" min:"2" max:"9"`)
	aliasSchema := map[string]any{}
	applyFieldSchemaTags(aliasSchema, alias)
	if aliasSchema["minimum"] != float64(2) || aliasSchema["maximum"] != float64(9) {
		t.Fatalf("alias schema=%v, want minimum=2 maximum=9", aliasSchema)
	}
}

func TestBodyValidationDoesNotLeakInternalError(t *testing.T) {
	app := New(DisableDocs())
	app.POST("/items", func(ctx *Context, body *bodyValidationItem) (any, error) {
		return OK(body), nil
	})
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostJSON("/items", []byte(`{"name":`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d, want 422", resp.StatusCode)
	}
	body, _ := io.ReadAll(resp.Body)
	if len(body) == 0 {
		t.Fatal("expected a JSON validation body")
	}
}
