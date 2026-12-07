package gofast

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type multipartFormParams struct {
	Name   string        `form:"name" required:"true"`
	Age    int           `form:"age" default:"18"`
	Tags   []string      `form:"tags" required:"false"`
	Avatar UploadFile    `file:"avatar" required:"true"`
	Docs   []*UploadFile `file:"docs" required:"false"`
}

type urlencodedFormParams struct {
	Username string   `form:"username" required:"true" minlength:"3"`
	Remember bool     `form:"remember"`
	Scopes   []string `form:"scope"`
}

func TestMultipartFormBinding(t *testing.T) {
	app := New()
	app.POST("/upload", func(ctx *Context, form multipartFormParams) (any, error) {
		avatar, err := io.ReadAll(&form.Avatar)
		if err != nil {
			return nil, err
		}
		docs := make([]string, 0, len(form.Docs))
		for _, doc := range form.Docs {
			content, err := io.ReadAll(doc)
			if err != nil {
				return nil, err
			}
			docs = append(docs, doc.Filename+":"+string(content))
		}
		return OK(map[string]any{
			"name":          form.Name,
			"age":           form.Age,
			"tags":          form.Tags,
			"avatar":        form.Avatar.Filename,
			"avatarContent": string(avatar),
			"docs":          docs,
		}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	for key, value := range map[string]string{"name": "Ana", "age": "33"} {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	for _, tag := range []string{"go", "api"} {
		if err := writer.WriteField("tags", tag); err != nil {
			t.Fatal(err)
		}
	}
	avatar, err := writer.CreateFormFile("avatar", "avatar.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := avatar.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	for i, content := range []string{"a", "b"} {
		doc, err := writer.CreateFormFile("docs", fmt.Sprintf("doc%d.txt", i))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := doc.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	req, err := client.NewRequest(http.MethodPost, "/upload", &body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())

	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	got := readJSON(t, resp)
	if got["name"] != "Ana" || got["age"] != float64(33) {
		t.Fatalf("campos inesperados: %v", got)
	}
	tags, _ := got["tags"].([]any)
	if len(tags) != 2 || tags[0] != "go" || tags[1] != "api" {
		t.Errorf("tags=%v", got["tags"])
	}
	if got["avatar"] != "avatar.txt" || got["avatarContent"] != "hello" {
		t.Errorf("avatar=%v content=%v", got["avatar"], got["avatarContent"])
	}
	docs, _ := got["docs"].([]any)
	if len(docs) != 2 || docs[0] != "doc0.txt:a" || docs[1] != "doc1.txt:b" {
		t.Errorf("docs=%v", got["docs"])
	}
}

func TestURLEncodedFormBinding(t *testing.T) {
	app := New()
	app.POST("/login", func(ctx *Context, form urlencodedFormParams) (any, error) {
		return OK(map[string]any{
			"username": form.Username,
			"remember": form.Remember,
			"scopes":   form.Scopes,
		}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostForm("/login", url.Values{
		"username": {"ana"},
		"remember": {"on"},
		"scope":    {"read", "write"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}

	got := readJSON(t, resp)
	if got["username"] != "ana" || got["remember"] != true {
		t.Fatalf("campos inesperados: %v", got)
	}
	scopes, _ := got["scopes"].([]any)
	if len(scopes) != 2 || scopes[0] != "read" || scopes[1] != "write" {
		t.Errorf("scopes=%v", got["scopes"])
	}
}

func TestFormBindingValidationErrors(t *testing.T) {
	app := New()
	app.POST("/upload", func(ctx *Context, form multipartFormParams) (any, error) {
		return OK(nil), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostMultipart("/upload", map[string]string{"age": "20"}, nil)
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
	if !locations["form.name"] {
		t.Errorf("faltou erro de campo form.name: %v", payload.Detail)
	}
	if !locations["file.avatar"] {
		t.Errorf("faltou erro de arquivo file.avatar: %v", payload.Detail)
	}
}

func TestUploadFileValueSliceBinding(t *testing.T) {
	app := New()
	app.POST("/gallery", func(ctx *Context, form struct {
		Files []UploadFile `file:"files" required:"false"`
	}) (any, error) {
		names := make([]string, 0, len(form.Files))
		for i := range form.Files {
			names = append(names, form.Files[i].Filename)
		}
		return OK(map[string]any{"names": names}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostMultipart("/gallery", nil, map[string]TestFile{
		"files": {Filename: "a.txt", Content: []byte("a")},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	names, _ := readJSON(t, resp)["names"].([]any)
	if len(names) != 1 || names[0] != "a.txt" {
		t.Fatalf("nomes=%v", names)
	}
}

func TestOptionalUploadFileAbsentIsNil(t *testing.T) {
	app := New()
	app.POST("/optional", func(ctx *Context, form struct {
		Avatar *UploadFile `file:"avatar" required:"false"`
	}) (any, error) {
		return OK(map[string]any{"present": form.Avatar != nil}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostMultipart("/optional", map[string]string{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if got := readJSON(t, resp); got["present"] != false {
		t.Fatalf("arquivo opcional deveria ser nil: %v", got)
	}
}

func TestOpenAPIMultipartRequestBody(t *testing.T) {
	app := New()
	app.POST("/upload", func(ctx *Context, form multipartFormParams) (any, error) {
		return OK(nil), nil
	})

	doc := app.OpenAPI()
	pathItem, ok := doc.Paths["/upload"].(map[string]any)
	if !ok {
		t.Fatalf("path /upload ausente: %v", doc.Paths)
	}
	operation, _ := pathItem["post"].(map[string]any)
	requestBody, _ := operation["requestBody"].(map[string]any)
	content, _ := requestBody["content"].(map[string]any)
	multipartMedia, ok := content[MediaTypeMultipart].(map[string]any)
	if !ok {
		t.Fatalf("content multipart ausente: %v", content)
	}
	schema, _ := multipartMedia["schema"].(map[string]any)
	properties, _ := schema["properties"].(map[string]any)

	avatar, _ := properties["avatar"].(map[string]any)
	if avatar["type"] != "string" || avatar["format"] != "binary" {
		t.Errorf("schema de avatar inesperado: %v", avatar)
	}
	docs, _ := properties["docs"].(map[string]any)
	if docs["type"] != "array" {
		t.Errorf("schema de docs inesperado: %v", docs)
	}
	items, _ := docs["items"].(map[string]any)
	if items["format"] != "binary" {
		t.Errorf("items de docs inesperado: %v", items)
	}
	age, _ := properties["age"].(map[string]any)
	if age["type"] != "integer" || age["default"] != 18 {
		t.Errorf("schema de age inesperado: %v", age)
	}
	required, _ := schema["required"].([]string)
	if !containsString(required, "name") || !containsString(required, "avatar") {
		t.Errorf("required inesperado: %v", schema["required"])
	}
	if containsString(required, "docs") {
		t.Errorf("docs não deveria ser obrigatório: %v", schema["required"])
	}
}

func TestOpenAPIURLEncodedRequestBody(t *testing.T) {
	app := New()
	app.POST("/login", func(ctx *Context, form urlencodedFormParams) (any, error) {
		return OK(nil), nil
	})

	doc := app.OpenAPI()
	pathItem, _ := doc.Paths["/login"].(map[string]any)
	operation, _ := pathItem["post"].(map[string]any)
	requestBody, _ := operation["requestBody"].(map[string]any)
	content, _ := requestBody["content"].(map[string]any)
	if _, ok := content[MediaTypeForm]; !ok {
		t.Fatalf("content urlencoded ausente: %v", content)
	}
	if _, ok := content[MediaTypeJSON]; ok {
		t.Fatalf("content JSON não deveria existir: %v", content)
	}
}
