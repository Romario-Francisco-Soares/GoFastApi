package gofast

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	defer func() { os.Stdout = old }()
	fn()
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	reader.Close()
	return string(data)
}

func TestCLIHelpAndUnknownCommand(t *testing.T) {
	app := New()

	var helpCode int
	help := captureStdout(t, func() {
		helpCode = NewCLI(app, []string{"help"}).Run()
	})
	if helpCode != 0 {
		t.Fatalf("help code=%d, want 0", helpCode)
	}
	if !strings.Contains(help, "Uso: gofast") || !strings.Contains(help, "openapi --indent") {
		t.Fatalf("ajuda inesperada:\n%s", help)
	}

	var unknownCode int
	unknown := captureStdout(t, func() {
		unknownCode = NewCLI(app, []string{"nope"}).Run()
	})
	if unknownCode != 1 {
		t.Fatalf("unknown code=%d, want 1", unknownCode)
	}
	if !strings.Contains(unknown, "Comando desconhecido") {
		t.Fatalf("mensagem inesperada:\n%s", unknown)
	}
}

func TestCLIRoutesJSON(t *testing.T) {
	app := New()
	app.GET("/users", func(ctx *Context) (any, error) {
		return OK(nil), nil
	}, RouteOption{OperationID: "list_users", Summary: "List users", Tags: []string{"users"}})

	var code int
	out := captureStdout(t, func() {
		code = NewCLI(app, []string{"routes", "--json"}).Run()
	})
	if code != 0 {
		t.Fatalf("code=%d, want 0", code)
	}
	var items []cliRouteInfo
	if err := json.Unmarshal([]byte(out), &items); err != nil {
		t.Fatalf("json inválido: %v\n%s", err, out)
	}
	found := false
	for _, item := range items {
		if item.Path == "/users" && item.Method == "GET" {
			found = true
			if item.OperationID != "list_users" || item.Summary != "List users" {
				t.Fatalf("rota=%+v", item)
			}
			if len(item.Tags) != 1 || item.Tags[0] != "users" {
				t.Fatalf("tags=%v", item.Tags)
			}
		}
	}
	if !found {
		t.Fatalf("rota /users ausente: %+v", items)
	}
}

func TestCLIOpenAPIIndent(t *testing.T) {
	app := New()
	app.GET("/ping", func(ctx *Context) (any, error) {
		return OK(map[string]string{"pong": "true"}), nil
	})

	var code int
	out := captureStdout(t, func() {
		code = NewCLI(app, []string{"openapi", "--indent"}).Run()
	})
	if code != 0 {
		t.Fatalf("code=%d, want 0", code)
	}
	if !strings.Contains(out, "\n  \"openapi\"") {
		t.Fatalf("JSON não está identado:\n%s", out)
	}
	if !json.Valid([]byte(out)) {
		t.Fatal("saída OpenAPI não é JSON válido")
	}
}
