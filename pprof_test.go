package gofast

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func pprofRequest(t *testing.T, app *App, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestPprofDisabledByDefault(t *testing.T) {
	app := New()
	for _, target := range []string{"/debug/pprof/", "/debug/pprof/cmdline", "/debug/pprof/heap"} {
		rec := pprofRequest(t, app, target)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d, esperado 404 (pprof deve ser opt-in)", target, rec.Code)
		}
	}
}

func TestPprofEnabledServesProfiles(t *testing.T) {
	app := New(WithPprof(""))
	cases := []struct {
		target   string
		contains string
	}{
		{"/debug/pprof/", "goroutine"},
		{"/debug/pprof/cmdline", ""},
		{"/debug/pprof/heap?debug=1", "heap"},
		{"/debug/pprof/goroutine?debug=1", "goroutine"},
		{"/debug/pprof/allocs?debug=1", "allocs"},
	}

	for _, tc := range cases {
		rec := pprofRequest(t, app, tc.target)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d, esperado 200", tc.target, rec.Code)
		}
		body := rec.Body.String()
		if body == "" {
			t.Fatalf("%s: corpo vazio", tc.target)
		}
		if tc.contains != "" && !strings.Contains(body, tc.contains) {
			t.Fatalf("%s: corpo não contém %q", tc.target, tc.contains)
		}
	}
}

func TestPprofCustomPath(t *testing.T) {
	app := New(WithPprof("/internal/prof"))

	rec := pprofRequest(t, app, "/internal/prof/")
	if rec.Code != http.StatusOK {
		t.Fatalf("caminho customizado: status=%d, esperado 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "goroutine") {
		t.Fatal("índice customizado não lista perfis")
	}

	rec = pprofRequest(t, app, "/internal/prof/goroutine?debug=1")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "goroutine") {
		t.Fatalf("perfil nomeado em caminho customizado falhou: status=%d", rec.Code)
	}

	if rec := pprofRequest(t, app, "/debug/pprof/"); rec.Code != http.StatusNotFound {
		t.Fatalf("caminho padrão não deveria existir quando WithPprof usa outro caminho: status=%d", rec.Code)
	}
}

func TestPprofDoesNotAppearInOpenAPI(t *testing.T) {
	app := New(WithPprof(""))
	doc := app.OpenAPI()
	for path := range doc.Paths {
		if strings.HasPrefix(path, "/debug/pprof") {
			t.Fatalf("pprof não deveria aparecer no OpenAPI: %s", path)
		}
	}
}
