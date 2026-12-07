package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCORSWildcardMethodsAndHeaders(t *testing.T) {
	middleware := CORS(CORSConfig{
		AllowOrigins:     []string{"https://client.example"},
		AllowMethods:     []string{"*"},
		AllowHeaders:     []string{"*"},
		AllowCredentials: true,
	})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	request := httptest.NewRequest(http.MethodOptions, "/resource", nil)
	request.Header.Set("Origin", "https://client.example")
	request.Header.Set("Access-Control-Request-Method", "PATCH")
	request.Header.Set("Access-Control-Request-Headers", "X-Custom, Content-Type")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status=%d; body=%s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Access-Control-Allow-Methods"); got != "PATCH" {
		t.Fatalf("allow methods=%q", got)
	}
	if got := response.Header().Get("Access-Control-Allow-Headers"); got != "x-custom, content-type" {
		t.Fatalf("allow headers=%q", got)
	}
	if response.Header().Get("Access-Control-Allow-Credentials") != "true" {
		t.Fatal("credentials header missing")
	}
}

func TestCORSRejectsDisallowedOriginAndPreflightMethod(t *testing.T) {
	middleware := CORS(CORSConfig{AllowOrigins: []string{"https://allowed.example"}, AllowMethods: []string{"GET"}})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))

	request := httptest.NewRequest(http.MethodOptions, "/", nil)
	request.Header.Set("Origin", "https://evil.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin status=%d", response.Code)
	}

	request = httptest.NewRequest(http.MethodOptions, "/", nil)
	request.Header.Set("Origin", "https://allowed.example")
	request.Header.Set("Access-Control-Request-Method", "DELETE")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("disallowed method status=%d", response.Code)
	}
}

func TestCORSActualRequestWithCredentials(t *testing.T) {
	middleware := CORS(CORSConfig{
		AllowOrigins:     []string{"https://app.example"},
		AllowCredentials: true,
	})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodGet, "/resource", nil)
	request.Header.Set("Origin", "https://app.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status=%d", response.Code)
	}
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "https://app.example" {
		t.Fatalf("allow origin=%q", got)
	}
	if got := response.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("allow credentials=%q", got)
	}
	if !headerContains(response.Header(), "Vary", "Origin") {
		t.Fatalf("Vary missing Origin: %q", response.Header().Values("Vary"))
	}
}

func TestCORSWildcardWithCredentialsFailsClosed(t *testing.T) {
	middleware := CORS(CORSConfig{
		AllowOrigins:     []string{"*"},
		AllowCredentials: true,
	})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Requisição simples: passa sem headers CORS (não reflete origem arbitrária).
	request := httptest.NewRequest(http.MethodGet, "/resource", nil)
	request.Header.Set("Origin", "https://evil.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("wildcard+credentials não deve refletir origem, obtido %q", got)
	}

	// Preflight: nega explicitamente.
	request = httptest.NewRequest(http.MethodOptions, "/resource", nil)
	request.Header.Set("Origin", "https://evil.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("preflight status=%d, want 403", response.Code)
	}
}

func TestCORSDefaultEmptyDeniesAll(t *testing.T) {
	middleware := CORS(CORSConfig{})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodOptions, "/resource", nil)
	request.Header.Set("Origin", "https://any.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("preflight status=%d, want 403", response.Code)
	}

	request = httptest.NewRequest(http.MethodGet, "/resource", nil)
	request.Header.Set("Origin", "https://any.example")
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("default vazio não deve permitir origem, obtido %q", got)
	}
}

func TestCORSPreflightVaryHeaders(t *testing.T) {
	middleware := CORS(CORSConfig{AllowOrigins: []string{"https://app.example"}})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodOptions, "/resource", nil)
	request.Header.Set("Origin", "https://app.example")
	request.Header.Set("Access-Control-Request-Method", "GET")
	request.Header.Set("Access-Control-Request-Headers", "Content-Type")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusNoContent {
		t.Fatalf("status=%d, want 204", response.Code)
	}
	for _, value := range []string{"Origin", "Access-Control-Request-Method", "Access-Control-Request-Headers"} {
		if !headerContains(response.Header(), "Vary", value) {
			t.Errorf("Vary missing %q: %q", value, response.Header().Values("Vary"))
		}
	}
}

func TestCORSDisallowedOriginKeepsVary(t *testing.T) {
	middleware := CORS(CORSConfig{AllowOrigins: []string{"https://app.example"}})
	handler := middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	request := httptest.NewRequest(http.MethodGet, "/resource", nil)
	request.Header.Set("Origin", "https://evil.example")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)

	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "" {
		t.Fatalf("origem negada não deve receber ACAO, obtido %q", got)
	}
	if !headerContains(response.Header(), "Vary", "Origin") {
		t.Fatalf("Vary missing Origin em resposta negada: %q", response.Header().Values("Vary"))
	}
}

func headerContains(header http.Header, name, value string) bool {
	for _, existing := range header.Values(name) {
		for _, item := range strings.Split(existing, ",") {
			if strings.EqualFold(strings.TrimSpace(item), value) {
				return true
			}
		}
	}
	return false
}
