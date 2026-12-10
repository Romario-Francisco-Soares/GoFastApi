package gofast

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

// ---------- 405 com mount catch-all ----------

func TestMountCatchAllPreservesMethodNotAllowed(t *testing.T) {
	app := New()
	app.GET("/only", func(ctx *Context) (any, error) {
		return OK("ok"), nil
	})
	app.Mount("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	handler := app.Handler()

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/only", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST /only com mount: status=%d, want 405", rec.Code)
	}
	allow := rec.Header().Get("Allow")
	for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodOptions} {
		if !strings.Contains(allow, method) {
			t.Errorf("Allow=%q não contém %s", allow, method)
		}
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/missing", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("POST /missing com mount: status=%d, want 404", rec.Code)
	}

	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/only", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /only: status=%d, want 200", rec.Code)
	}
}

// ---------- BodyLimit 413 ----------

func TestRunHandlerBodyLimitReturns413(t *testing.T) {
	type payload struct {
		Name string `json:"name"`
	}
	app := New()
	app.POST("/echo", func(ctx *Context, input payload) (any, error) {
		return OK(input), nil
	})

	cfg := DefaultServerConfig()
	cfg.MaxBodyBytes = 16
	cfg.AccessLog = false
	handler := app.buildRunHandler(cfg, testRunLogger())

	large := `{"name":"` + strings.Repeat("a", 64) + `"}`
	req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(large))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("corpo acima do limite: status=%d, want 413 (body=%s)", rec.Code, rec.Body.String())
	}

	// JSON inválido pequeno continua sendo erro de validação (422).
	req = httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(`{"name":`))
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("JSON inválido pequeno: status=%d, want 422 (body=%s)", rec.Code, rec.Body.String())
	}
}

// ---------- SignJWT / ParseJWT ----------

func TestSignJWTUsesConfigIssuerAndAudience(t *testing.T) {
	cfg := JWTConfig{
		Algorithm: HS256,
		Secret:    []byte("segredo-de-teste"),
		Issuer:    "https://issuer.example",
		Audience:  []string{"api", "web"},
	}

	token, err := SignJWT(JWTClaims{Subject: "user-1"}, cfg)
	if err != nil {
		t.Fatalf("SignJWT: %v", err)
	}
	claims, err := ParseJWT(token, cfg)
	if err != nil {
		t.Fatalf("ParseJWT com o mesmo cfg: %v", err)
	}
	if claims.Issuer != cfg.Issuer {
		t.Errorf("iss=%q, want %q", claims.Issuer, cfg.Issuer)
	}
	if len(claims.Audience) != 2 || claims.Audience[0] != "api" || claims.Audience[1] != "web" {
		t.Errorf("aud=%v, want %v", claims.Audience, cfg.Audience)
	}

	// Claims explícitas devem prevalecer sobre o cfg.
	explicit, err := SignJWT(JWTClaims{Issuer: "explicit", Audience: []string{"other"}}, cfg)
	if err != nil {
		t.Fatalf("SignJWT explícito: %v", err)
	}
	raw := decodeJWTPayload(t, explicit)
	if raw["iss"] != "explicit" {
		t.Errorf("iss explícito=%v, want explicit", raw["iss"])
	}
	if aud, ok := raw["aud"].(string); !ok || aud != "other" {
		t.Errorf("aud explícito=%v, want other", raw["aud"])
	}
}

func decodeJWTPayload(t *testing.T, token string) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token malformado: %q", token)
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		t.Fatalf("payload base64: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(payload, &raw); err != nil {
		t.Fatalf("payload json: %v", err)
	}
	return raw
}

// ---------- Group em RoutePaths / RoutesCount / CLI ----------

func TestRoutePathsAndRoutesCountIncludeGroups(t *testing.T) {
	app := New()
	group := app.Group("/api")
	group.GET("/todos", func(ctx *Context) (any, error) {
		return OK("ok"), nil
	})

	paths := app.RoutePaths()
	if !containsString(paths, "/api/todos") {
		t.Fatalf("RoutePaths sem rota de Group: %v", paths)
	}
	before := app.RoutesCount()
	_ = app.Handler()
	if after := app.RoutesCount(); after != before {
		t.Fatalf("RoutesCount mudou após Handler: antes=%d depois=%d", before, after)
	}
}

func TestCLIRoutesIncludesGroups(t *testing.T) {
	app := New()
	group := app.Group("/api")
	group.GET("/todos", func(ctx *Context) (any, error) {
		return OK("ok"), nil
	})

	output := captureStdout(t, func() {
		if code := app.RunCLI([]string{"routes", "--json"}); code != 0 {
			t.Fatalf("RunCLI routes retornou %d", code)
		}
	})
	if !strings.Contains(output, "/api/todos") {
		t.Fatalf("saída do CLI routes sem rota de Group:\n%s", output)
	}
}

// ---------- OnError ----------

func TestOnErrorPredicateAndDeterministicOrder(t *testing.T) {
	sentinel := errors.New("sentinel")
	app := New()
	calls := make([]string, 0, 100)

	app.OnError(func(err error) bool { return true }, func(ctx *Context, err error) error {
		calls = append(calls, "predicate")
		return nil
	})
	app.OnError(sentinel, func(ctx *Context, err error) error {
		calls = append(calls, "sentinel")
		return nil
	})
	app.GET("/err", func(ctx *Context) (any, error) {
		return nil, sentinel
	})

	handler := app.Handler()
	for i := 0; i < 100; i++ {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/err", nil))
	}
	if len(calls) != 100 {
		t.Fatalf("handler chamado %d vezes, want 100", len(calls))
	}
	for i, call := range calls {
		if call != "sentinel" {
			t.Fatalf("chamada %d=%q, want sentinel (último registro vence)", i, call)
		}
	}
}

func TestOnErrorPredicateAloneHandlesError(t *testing.T) {
	app := New()
	called := false
	app.OnError(func(err error) bool { return errors.Is(err, errPredicateTest) }, func(ctx *Context, err error) error {
		called = true
		return nil
	})
	app.GET("/err", func(ctx *Context) (any, error) {
		return nil, errPredicateTest
	})

	rec := httptest.NewRecorder()
	app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/err", nil))
	if !called {
		t.Fatal("predicado registrado via OnError não foi chamado")
	}
}

var errPredicateTest = errors.New("predicate test")

// ---------- NewStaticFilesChecked ----------

func TestNewStaticFilesCheckedReturnsError(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	files, err := NewStaticFilesChecked(missing)
	if err == nil {
		t.Fatal("NewStaticFilesChecked deveria falhar para diretório inexistente")
	}
	if files != nil {
		t.Fatalf("NewStaticFilesChecked retornou handler não-nil com erro: %#v", files)
	}

	// Compatibilidade: o construtor antigo continua retornando um handler que
	// responde 404, mas agora há uma alternativa explícita para detectar o erro.
	legacy := NewStaticFiles(missing)
	if legacy == nil {
		t.Fatal("NewStaticFiles não pode retornar nil (compatibilidade)")
	}
	rec := httptest.NewRecorder()
	legacy.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/a.txt", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("handler legado com diretório inválido: status=%d, want 404", rec.Code)
	}
}
