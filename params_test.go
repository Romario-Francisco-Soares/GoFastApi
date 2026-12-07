package gofast

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

type phase3ItemResponse struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type phase3CreateBody struct {
	Name string `json:"name"`
}

func (b *phase3CreateBody) Validate() error {
	if strings.TrimSpace(b.Name) == "" {
		return errPhase3NameRequired
	}
	return nil
}

type phase3NameError struct{}

func (phase3NameError) Error() string { return "name is required" }

var errPhase3NameRequired = phase3NameError{}

type phase3ParamStruct struct {
	Limit int      `query:"limit" default:"10" min:"1" max:"100"`
	Tags  []string `query:"tag"`
	Sort  string   `query:"sort" default:"asc" enum:"asc,desc"`
	Trace string   `header:"X-Trace"`
	Token string   `cookie:"token" required:"true" minlength:"2"`
}

func TestParamStructBindingsQueryPathHeaderCookie(t *testing.T) {
	app := New()
	app.GET("/items/{id}", func(ctx *Context, id int, params phase3ParamStruct) (any, error) {
		return OK(map[string]any{
			"id":    id,
			"limit": params.Limit,
			"tags":  params.Tags,
			"sort":  params.Sort,
			"trace": params.Trace,
			"token": params.Token,
		}), nil
	})

	server := httptest.NewServer(app.Handler())
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/items/42?limit=5&tag=a&tag=b&sort=desc", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Trace", "trace-1")
	req.AddCookie(&http.Cookie{Name: "token", Value: "abc"})

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	if body["id"] != float64(42) {
		t.Errorf("id=%v", body["id"])
	}
	if body["limit"] != float64(5) {
		t.Errorf("limit=%v", body["limit"])
	}
	if body["sort"] != "desc" {
		t.Errorf("sort=%v", body["sort"])
	}
	if body["trace"] != "trace-1" {
		t.Errorf("trace=%v", body["trace"])
	}
	if body["token"] != "abc" {
		t.Errorf("token=%v", body["token"])
	}
	tags, ok := body["tags"].([]any)
	if !ok || len(tags) != 2 || tags[0] != "a" || tags[1] != "b" {
		t.Errorf("tags=%v", body["tags"])
	}
}

func TestParamStructDefaultsApplied(t *testing.T) {
	app := New()
	app.GET("/defaults", func(ctx *Context, params struct {
		Limit int    `query:"limit" default:"7"`
		Sort  string `query:"sort" default:"asc"`
	}) (any, error) {
		return OK(map[string]any{"limit": params.Limit, "sort": params.Sort}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/defaults")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d", resp.StatusCode)
	}
	got := readJSON(t, resp)
	if got["limit"] != float64(7) || got["sort"] != "asc" {
		t.Fatalf("defaults não aplicados: %v", got)
	}
}

func TestParamStructValidationReturns422(t *testing.T) {
	app := New()
	app.GET("/items/{id}", func(ctx *Context, id int, params phase3ParamStruct) (any, error) {
		return OK(params), nil
	})

	server := httptest.NewServer(app.Handler())
	defer server.Close()

	req, err := http.NewRequest(http.MethodGet, server.URL+"/items/42?sort=sideways", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.AddCookie(&http.Cookie{Name: "token", Value: "a"})

	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("status=%d, want 422", resp.StatusCode)
	}

	var payload struct {
		Detail []ValidationErrorDetail `json:"detail"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	locations := make(map[string]bool)
	for _, detail := range payload.Detail {
		locations[strings.Join(detail.Location, ".")] = true
	}
	if !locations["query.sort"] {
		t.Errorf("faltou erro de enum em query.sort: %v", payload.Detail)
	}
	if !locations["cookie.token"] {
		t.Errorf("faltou erro de minlength em cookie.token: %v", payload.Detail)
	}
}

func TestTypedBodyMalformedJSONReturns422(t *testing.T) {
	app := New()
	app.POST("/items", func(ctx *Context, body phase3CreateBody) (any, error) {
		return Created(phase3ItemResponse{ID: 1, Name: body.Name}), nil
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
	var payload struct {
		Detail []ValidationErrorDetail `json:"detail"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Detail) == 0 || payload.Detail[0].Location[0] != "body" {
		t.Fatalf("detalhe inesperado: %+v", payload.Detail)
	}

	resp, err = client.PostJSON("/items", []byte(`{"name":"Ada"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status=%d, want 201", resp.StatusCode)
	}
}

func TestOpenAPIDeclarativeParametersAndSchemas(t *testing.T) {
	app := New(Title("Phase 3"))
	app.GET("/items/{id}", func(ctx *Context, id int, params phase3ParamStruct) (any, error) {
		return OK(phase3ItemResponse{}), nil
	}, ResponseModel(phase3ItemResponse{}))
	app.POST("/items", func(ctx *Context, body phase3CreateBody) (any, error) {
		return Created(phase3ItemResponse{}), nil
	}, ResponseFor(http.StatusCreated, phase3ItemResponse{}))

	doc := app.OpenAPI()

	getItem, ok := doc.Paths["/items/{id}"].(map[string]any)
	if !ok {
		t.Fatalf("path /items/{id} ausente: %v", doc.Paths)
	}
	getOp, ok := getItem["get"].(map[string]any)
	if !ok {
		t.Fatalf("operação GET ausente: %v", getItem)
	}
	params, ok := getOp["parameters"].([]any)
	if !ok || len(params) == 0 {
		t.Fatalf("parameters ausente: %v", getOp)
	}
	byKey := make(map[string]map[string]any)
	for _, raw := range params {
		param, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		key := param["in"].(string) + "." + param["name"].(string)
		byKey[key] = param
	}
	if _, ok := byKey["path.id"]; !ok {
		t.Errorf("parâmetro path.id ausente: %v", byKey)
	}
	limit, ok := byKey["query.limit"]
	if !ok {
		t.Fatalf("parâmetro query.limit ausente: %v", byKey)
	}
	schema, _ := limit["schema"].(map[string]any)
	if schema["default"] != 10 {
		t.Errorf("default de limit=%v (%T)", schema["default"], schema["default"])
	}
	if schema["minimum"] != float64(1) || schema["maximum"] != float64(100) {
		t.Errorf("min/max de limit=%v", schema)
	}
	sortParam, ok := byKey["query.sort"]
	if !ok {
		t.Fatalf("parâmetro query.sort ausente: %v", byKey)
	}
	sortSchema, _ := sortParam["schema"].(map[string]any)
	enum, _ := sortSchema["enum"].([]any)
	if len(enum) != 2 || enum[0] != "asc" || enum[1] != "desc" {
		t.Errorf("enum de sort=%v", sortSchema["enum"])
	}

	responses, ok := getOp["responses"].(map[string]any)
	if !ok {
		t.Fatalf("responses ausente: %v", getOp)
	}
	if _, ok := responses["200"]; !ok {
		t.Errorf("resposta 200 ausente: %v", responses)
	}
	if _, ok := responses["422"]; !ok {
		t.Errorf("resposta 422 ausente: %v", responses)
	}

	postItem, _ := doc.Paths["/items"].(map[string]any)
	postOp, _ := postItem["post"].(map[string]any)
	requestBody, ok := postOp["requestBody"].(map[string]any)
	if !ok {
		t.Fatalf("requestBody ausente: %v", postOp)
	}
	content, _ := requestBody["content"].(map[string]any)
	jsonContent, _ := content[MediaTypeJSON].(map[string]any)
	bodySchema, _ := jsonContent["schema"].(map[string]any)
	if _, ok := bodySchema["$ref"]; !ok {
		t.Errorf("requestBody deveria referenciar componente: %v", bodySchema)
	}

	if doc.Components == nil {
		t.Fatal("components ausente")
	}
	for _, name := range []string{"phase3ItemResponse", "phase3CreateBody", "ValidationError", "HTTPValidationError"} {
		if _, ok := doc.Components.Schemas[name]; !ok {
			t.Errorf("schema %q ausente em components", name)
		}
	}
}

func TestOpenAPIAutoDeclaresPathParameters(t *testing.T) {
	app := New()
	app.GET("/users/{id}", func(ctx *Context) (any, error) {
		return OK(map[string]string{"id": ctx.Param("id")}), nil
	})

	doc := app.OpenAPI()
	pathItem, ok := doc.Paths["/users/{id}"].(map[string]any)
	if !ok {
		t.Fatalf("path ausente: %v", doc.Paths)
	}
	operation, _ := pathItem["get"].(map[string]any)
	params, ok := operation["parameters"].([]any)
	if !ok || len(params) != 1 {
		t.Fatalf("parameters inesperado: %v", operation["parameters"])
	}
	param, _ := params[0].(map[string]any)
	if param["name"] != "id" || param["in"] != ParamInPath || param["required"] != true {
		t.Fatalf("path parameter inesperado: %v", param)
	}
}

func TestParameterSchemaSliceDefault(t *testing.T) {
	type query struct {
		IDs []int `query:"ids" default:"1,2"`
	}
	plan := compileParamStruct(reflect.TypeOf(query{}))
	if plan == nil || len(plan.specs) != 1 {
		t.Fatalf("plano de parâmetros inesperado: %+v", plan)
	}
	schema := parameterSchema(newSchemaRegistry(), plan.specs[0])
	values, ok := schema["default"].([]any)
	if !ok || len(values) != 2 || values[0] != 1 || values[1] != 2 {
		t.Fatalf("default de slice inesperado: %#v", schema["default"])
	}
}

func TestParamStructOptionalPointer(t *testing.T) {
	app := New()
	app.GET("/optional", func(ctx *Context, params struct {
		Name *string `query:"name"`
	}) (any, error) {
		if params.Name == nil {
			return OK(map[string]any{"name": nil}), nil
		}
		return OK(map[string]any{"name": *params.Name}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/optional")
	if err != nil {
		t.Fatal(err)
	}
	got := readJSON(t, resp)
	resp.Body.Close()
	if got["name"] != nil {
		t.Fatalf("name deveria ser nil: %v", got)
	}

	resp, err = client.Get("/optional?name=Ada")
	if err != nil {
		t.Fatal(err)
	}
	got = readJSON(t, resp)
	resp.Body.Close()
	if got["name"] != "Ada" {
		t.Fatalf("name=%v", got["name"])
	}
}
