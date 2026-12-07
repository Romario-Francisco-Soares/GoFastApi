package gofast

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

func getStatus(t *testing.T, client *TestClient, path string) (*http.Response, int) {
	t.Helper()
	resp, err := client.Get(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp, resp.StatusCode
}

func TestRateLimitRouteIsolatesBudgets(t *testing.T) {
	store := sharedstate.NewMemoryStore()
	app := New()
	handler := func(ctx *Context) (any, error) {
		return OK(map[string]string{"ok": "yes"}), nil
	}
	app.GET("/a", handler, RateLimitRoute("2/minute", store, "GET /a"))
	app.GET("/b", handler, RateLimitRoute("2/minute", store, "GET /b"))

	client := NewTestClient(app)
	defer client.Close()

	for i := 0; i < 2; i++ {
		resp, status := getStatus(t, client, "/a")
		if status != http.StatusOK {
			t.Fatalf("requisição %d em /a: status=%d", i+1, status)
		}
		if got := resp.Header.Get("X-RateLimit-Limit"); got != "2" {
			t.Fatalf("X-RateLimit-Limit=%q", got)
		}
	}

	resp, status := getStatus(t, client, "/a")
	if status != http.StatusTooManyRequests {
		t.Fatalf("terceira requisição em /a: status=%d, want 429", status)
	}
	if got := resp.Header.Get("X-RateLimit-Remaining"); got != "0" {
		t.Fatalf("X-RateLimit-Remaining=%q", got)
	}
	if got := resp.Header.Get("Retry-After"); got == "" {
		t.Fatal("Retry-After ausente no 429")
	}

	// /b tem orçamento independente e continua disponível.
	if _, status := getStatus(t, client, "/b"); status != http.StatusOK {
		t.Fatalf("/b deveria ter orçamento próprio: status=%d", status)
	}
}

func TestRateLimitRouteOnGroup(t *testing.T) {
	store := sharedstate.NewMemoryStore()
	app := New()
	group := app.Group("/api")
	group.Use(RateLimitRoute("1/minute", store, "api"))
	group.GET("/x", func(ctx *Context) (any, error) {
		return OK(map[string]string{"ok": "yes"}), nil
	})
	app.GET("/free", func(ctx *Context) (any, error) {
		return OK(map[string]string{"ok": "yes"}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	if _, status := getStatus(t, client, "/api/x"); status != http.StatusOK {
		t.Fatalf("primeira requisição no grupo: status=%d", status)
	}
	if _, status := getStatus(t, client, "/api/x"); status != http.StatusTooManyRequests {
		t.Fatalf("segunda requisição no grupo: status=%d, want 429", status)
	}
	// Rota fora do grupo não herda o limite.
	if _, status := getStatus(t, client, "/free"); status != http.StatusOK {
		t.Fatalf("/free deveria passar: status=%d", status)
	}
}

func TestRateLimitWithStoreConfigScopeSeparatesKeys(t *testing.T) {
	store := sharedstate.NewMemoryStore()
	first := RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: "1/minute", Store: store, Scope: "one"})
	second := RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: "1/minute", Store: store, Scope: "two"})

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	firstHandler := first(okHandler)
	secondHandler := second(okHandler)
	newRequest := func() *http.Request {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "10.0.0.1:1234"
		return req
	}

	one := httptest.NewRecorder()
	firstHandler.ServeHTTP(one, newRequest())
	if one.Code != http.StatusOK {
		t.Fatalf("escopo one primeira: status=%d", one.Code)
	}

	two := httptest.NewRecorder()
	secondHandler.ServeHTTP(two, newRequest())
	if two.Code != http.StatusOK {
		t.Fatalf("escopo two deveria ter orçamento próprio: status=%d", two.Code)
	}

	// O mesmo escopo esgota o orçamento na segunda chamada.
	again := httptest.NewRecorder()
	firstHandler.ServeHTTP(again, newRequest())
	if again.Code != http.StatusTooManyRequests {
		t.Fatalf("escopo one segunda: status=%d, want 429", again.Code)
	}
}

func TestConcurrencyLimitWrapperRejectsExcess(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})

	handler := ConcurrencyLimit(1)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-release
		w.WriteHeader(http.StatusOK)
	}))

	go func() {
		defer close(done)
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	}()

	<-started

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("requisição excedente: status=%d, want 503", rec.Code)
	}

	close(release)
	<-done
}
