package gofast

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDisableDocs(t *testing.T) {
	app := New(DisableDocs())
	app.GET("/", func(ctx *Context) (any, error) {
		return map[string]string{"ok": "true"}, nil
	})
	handler := app.Handler()

	for _, path := range []string{"/openapi.json", "/docs", "/redoc"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status=%d, want 404", path, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Errorf("/: status=%d, want 200", rec.Code)
	}

	// A geração do schema continua disponível para uso programático.
	if app.OpenAPI() == nil {
		t.Error("OpenAPI() should still return the schema when docs are disabled")
	}
}

func TestCustomDocsURLs(t *testing.T) {
	app := New(
		OpenAPIURL("/api/schema.json"),
		DocsURL("/api/docs"),
		RedocURL("/api/redoc"),
	)
	handler := app.Handler()

	for _, path := range []string{"/api/schema.json", "/api/docs", "/api/redoc"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status=%d, want 200", path, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("/docs: status=%d, want 404", rec.Code)
	}
}
