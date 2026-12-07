package gofast

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

func TestSharedRefreshTokenStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	store := NewSharedRefreshTokenStore(sharedstate.NewMemoryStore())
	record := OAuth2RefreshToken{
		Token:      "refresh-1",
		Subject:    "user-1",
		Name:       "Ana",
		Scopes:     []string{"read"},
		ClientID:   "client-1",
		AuthTime:   time.Now(),
		Nonce:      "nonce",
		ExpiresAt:  time.Now().Add(time.Hour),
		Attributes: map[string]any{"role": "admin"},
	}
	if err := store.SaveContext(ctx, record); err != nil {
		t.Fatal(err)
	}
	got, ok, err := store.GetContext(ctx, record.Token)
	if err != nil || !ok {
		t.Fatalf("GetContext ok=%v err=%v", ok, err)
	}
	if got.Subject != record.Subject || got.ClientID != record.ClientID || got.Attributes["role"] != "admin" {
		t.Fatalf("registro=%+v", got)
	}
	if err := store.DeleteContext(ctx, record.Token); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.GetContext(ctx, record.Token); err != nil || ok {
		t.Fatalf("após Delete ok=%v err=%v", ok, err)
	}
}

func TestSharedRefreshTokenStoreSkipsExpired(t *testing.T) {
	ctx := context.Background()
	store := NewSharedRefreshTokenStore(sharedstate.NewMemoryStore())
	record := OAuth2RefreshToken{Token: "expired", ExpiresAt: time.Now().Add(-time.Minute)}
	if err := store.SaveContext(ctx, record); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.GetContext(ctx, record.Token); err != nil || ok {
		t.Fatalf("token expirado ok=%v err=%v", ok, err)
	}
}

func TestSharedAuthorizationCodeStoreSingleUse(t *testing.T) {
	ctx := context.Background()
	store := NewSharedOIDCAuthorizationCodeStore(sharedstate.NewMemoryStore())
	code := OIDCAuthorizationCode{
		Code:      "code-1",
		ClientID:  "client-1",
		Subject:   "user-1",
		Scopes:    []string{"openid"},
		ExpiresAt: time.Now().Add(time.Minute),
	}
	if err := store.SaveContext(ctx, code); err != nil {
		t.Fatal(err)
	}
	first, ok, err := store.ConsumeContext(ctx, code.Code)
	if err != nil || !ok || first.Subject != "user-1" {
		t.Fatalf("primeiro Consume ok=%v err=%v record=%+v", ok, err, first)
	}
	if _, ok, err := store.ConsumeContext(ctx, code.Code); err != nil || ok {
		t.Fatalf("segundo Consume ok=%v err=%v", ok, err)
	}
}

func TestRateLimitWithStoreSharesCounter(t *testing.T) {
	store := sharedstate.NewMemoryStore()
	instanceA := RateLimitWithStore("2/minute", store)
	instanceB := RateLimitWithStore("2/minute", store)

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	handlerA := instanceA(okHandler)
	handlerB := instanceB(okHandler)

	serve := func(handler http.Handler) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "203.0.113.10:54321"
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}

	if got := serve(handlerA).Code; got != http.StatusOK {
		t.Fatalf("primeira status=%d", got)
	}
	if got := serve(handlerA).Code; got != http.StatusOK {
		t.Fatalf("segunda status=%d", got)
	}
	blocked := serve(handlerB)
	if blocked.Code != StatusTooManyRequests {
		t.Fatalf("terceira status=%d, want 429", blocked.Code)
	}
	if blocked.Header().Get("Retry-After") == "" {
		t.Fatal("Retry-After ausente")
	}
	if blocked.Header().Get("X-RateLimit-Remaining") != "0" {
		t.Fatalf("X-RateLimit-Remaining=%q", blocked.Header().Get("X-RateLimit-Remaining"))
	}

	// Outro cliente continua livre.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "198.51.100.7:1234"
	recorder := httptest.NewRecorder()
	handlerB.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("outro cliente status=%d", recorder.Code)
	}
}

func TestRateLimitWithStoreFailOpenAndClosed(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	serve := func(middleware Middleware) int {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "203.0.113.10:1234"
		recorder := httptest.NewRecorder()
		middleware(handler).ServeHTTP(recorder, req)
		return recorder.Code
	}

	open := RateLimitWithStoreConfig(SharedRateLimitConfig{
		Rate:  "1/minute",
		Store: errorStore{},
	})
	if got := serve(open); got != http.StatusOK {
		t.Fatalf("fail-open status=%d, want 200", got)
	}

	closed := RateLimitWithStoreConfig(SharedRateLimitConfig{
		Rate:       "1/minute",
		Store:      errorStore{},
		FailClosed: true,
	})
	if got := serve(closed); got != StatusTooManyRequests {
		t.Fatalf("fail-closed status=%d, want 429", got)
	}
}

func TestOIDCSharedStateAcrossInstances(t *testing.T) {
	store := sharedstate.NewMemoryStore()
	codes := NewSharedOIDCAuthorizationCodeStore(store)
	refreshTokens := NewSharedRefreshTokenStore(store)

	first := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
		cfg.AuthorizationCodes = codes
		cfg.RefreshTokens = refreshTokens
	})

	// Segunda instância: mesmas stores, mesmo JWT, outro App.
	cfg := first.provider.cfg
	secondProvider := NewOIDCProvider(cfg)
	secondApp := New()
	secondApp.POST("/token", secondProvider.TokenHandler())
	secondApp.POST("/revoke", secondProvider.RevocationHandler())
	secondApp.POST("/introspect", secondProvider.IntrospectionHandler())
	secondClient := NewTestClient(secondApp)
	t.Cleanup(secondClient.Close)

	// O código é emitido pela instância 1.
	_, code := first.authorize(t, nil)

	// E trocado com sucesso na instância 2.
	tokenResp, err := secondClient.PostForm("/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {first.redirectURI},
		"client_id":     {first.clientID},
		"client_secret": {first.clientSecret},
		"code_verifier": {first.verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	tokens := readJSON(t, tokenResp)
	if tokenResp.StatusCode != http.StatusOK {
		t.Fatalf("token status=%d body=%v", tokenResp.StatusCode, tokens)
	}
	refreshToken, _ := tokens["refresh_token"].(string)
	if refreshToken == "" {
		t.Fatalf("refresh token ausente: %v", tokens)
	}

	// Uso único compartilhado: a instância 1 também não aceita o código.
	reuseResp, err := first.client.PostForm("/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {first.redirectURI},
		"client_id":     {first.clientID},
		"client_secret": {first.clientSecret},
		"code_verifier": {first.verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reuseResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("reuso status=%d", reuseResp.StatusCode)
	}

	// O refresh emitido pela instância 2 funciona na instância 1.
	refreshResp, err := first.client.PostForm("/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {first.clientID},
		"client_secret": {first.clientSecret},
	})
	if err != nil {
		t.Fatal(err)
	}
	if refreshResp.StatusCode != http.StatusOK {
		body := readJSON(t, refreshResp)
		t.Fatalf("refresh status=%d body=%v", refreshResp.StatusCode, body)
	}

	// Revogação na instância 1 invalida a introspecção na instância 2.
	secondRefresh, _ := readJSON(t, refreshResp)["refresh_token"].(string)
	revokeResp, err := first.client.PostForm("/revoke", url.Values{"token": {secondRefresh}})
	if err != nil {
		t.Fatal(err)
	}
	if revokeResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke status=%d", revokeResp.StatusCode)
	}
	introResp, err := secondClient.PostForm("/introspect", url.Values{"token": {secondRefresh}})
	if err != nil {
		t.Fatal(err)
	}
	if active := readJSON(t, introResp)["active"]; active != false {
		t.Fatalf("token revogado ativo na instância 2: %v", active)
	}
}

// errorStore sempre falha, para testar fail-open/fail-closed do rate limit.
type errorStore struct{}

func (errorStore) Get(context.Context, string) ([]byte, error) {
	return nil, errors.New("store unavailable")
}

func (errorStore) Set(context.Context, string, []byte, time.Duration) error {
	return errors.New("store unavailable")
}

func (errorStore) Delete(context.Context, string) error {
	return errors.New("store unavailable")
}

func (errorStore) Take(context.Context, string) ([]byte, error) {
	return nil, errors.New("store unavailable")
}

func (errorStore) Increment(context.Context, string, int64, time.Duration) (int64, error) {
	return 0, errors.New("store unavailable")
}
