package gofast

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestMetricsEndpointHardening garante que a rota Prometheus não é cacheável,
// envia nosniff e rejeita métodos diferentes de GET/HEAD.
func TestMetricsEndpointHardening(t *testing.T) {
	app := New(WithMetrics())
	handler := app.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /metrics: status=%d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); !strings.Contains(got, "text/plain") {
		t.Fatalf("Content-Type=%q, want text/plain", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
	if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options=%q, want nosniff", got)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/metrics", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /metrics: status=%d, want 405", rec.Code)
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, http.MethodGet) {
		t.Fatalf("Allow=%q, want GET", allow)
	}
}

// TestEmptyResponseSemantics documenta o contrato de EmptyResponse: 204, sem
// corpo e sem Content-Type.
func TestEmptyResponseSemantics(t *testing.T) {
	app := New()
	app.GET("/empty", func(ctx *Context) (any, error) {
		return NewEmptyResponse(), nil
	})

	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/empty", nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status=%d, want 204", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("corpo=%q, want vazio", rec.Body.String())
	}
	if got := rec.Header().Get("Content-Type"); got != "" {
		t.Fatalf("Content-Type=%q, want vazio em 204", got)
	}
}

// TestRouteOptionSchemaSemantics documenta como IncludeInSchema/ExcludeInSchema
// interagem: rotas entram no OpenAPI por padrão; ExcludeInSchema desliga e
// vence em caso de conflito.
func TestRouteOptionSchemaSemantics(t *testing.T) {
	app := New()
	okHandler := func(ctx *Context) (any, error) { return OK("ok"), nil }
	app.GET("/default", okHandler)
	app.GET("/excluded", okHandler, RouteOption{ExcludeInSchema: true})
	app.GET("/conflict", okHandler, RouteOption{IncludeInSchema: true, ExcludeInSchema: true})

	paths := app.OpenAPI().Paths
	if _, ok := paths["/default"]; !ok {
		t.Fatal("/default deveria estar no OpenAPI")
	}
	if _, ok := paths["/excluded"]; ok {
		t.Fatal("/excluded não deveria estar no OpenAPI")
	}
	if _, ok := paths["/conflict"]; ok {
		t.Fatal("ExcludeInSchema deveria vencer IncludeInSchema")
	}
}

// TestWebSocketExcludedFromOpenAPI fixa a decisão de não representar rotas
// WebSocket no OpenAPI 3.1, mantendo-as em RoutePaths/CLI.
func TestWebSocketExcludedFromOpenAPI(t *testing.T) {
	app := New()
	app.GET("/http", func(ctx *Context) (any, error) { return OK("ok"), nil })
	app.WebSocket("/ws", func(conn *WebSocketConn) error { return nil })

	paths := app.OpenAPI().Paths
	if _, ok := paths["/http"]; !ok {
		t.Fatal("/http deveria estar no OpenAPI")
	}
	if _, ok := paths["/ws"]; ok {
		t.Fatal("rota WebSocket não deveria aparecer no OpenAPI")
	}
	if !containsString(app.RoutePaths(), "/ws") {
		t.Fatalf("rota WebSocket deveria aparecer em RoutePaths: %v", app.RoutePaths())
	}
}
