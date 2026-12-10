package gofast

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRouterAutoOPTIONS garante que OPTIONS em um caminho existente responde
// 204 com Allow, mesmo sem rota OPTIONS registrada.
func TestRouterAutoOPTIONS(t *testing.T) {
	app := New()
	app.GET("/only", func(ctx *Context) (any, error) {
		return OK("ok"), nil
	})
	handler := app.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/only", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /only: status=%d, want 204", rec.Code)
	}
	allow := rec.Header().Get("Allow")
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if !strings.Contains(allow, method) {
			t.Errorf("Allow=%q não contém %s", allow, method)
		}
	}
	if rec.Body.Len() != 0 {
		t.Errorf("OPTIONS automático deveria ter corpo vazio, veio %q", rec.Body.String())
	}

	// Caminho inexistente continua 404.
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("OPTIONS /missing: status=%d, want 404", rec.Code)
	}
}

// TestRouterExplicitOptionsWins garante que uma rota OPTIONS registrada
// explicitamente tem precedência sobre o OPTIONS automático.
func TestRouterExplicitOptionsWins(t *testing.T) {
	app := New()
	app.GET("/only", func(ctx *Context) (any, error) {
		return OK("get"), nil
	})
	app.OPTIONS("/only", func(ctx *Context) (any, error) {
		return OK("explicit"), nil
	})

	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/only", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("OPTIONS explícito: status=%d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "explicit") {
		t.Fatalf("OPTIONS explícito não executou a rota: %s", rec.Body.String())
	}
}

// TestRouterAutoOPTIONSWithMount garante que o OPTIONS automático também tem
// precedência sobre um mount catch-all, coerente com o 405 da Fase 2.
func TestRouterAutoOPTIONSWithMount(t *testing.T) {
	app := New()
	app.GET("/only", func(ctx *Context) (any, error) {
		return OK("ok"), nil
	})
	app.Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
	}))

	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, "/only", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS /only com mount: status=%d, want 204", rec.Code)
	}
}
