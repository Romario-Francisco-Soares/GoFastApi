package gofast

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func newOAuth2TestApp(t *testing.T) (*App, JWTConfig) {
	t.Helper()
	jwtCfg := JWTConfig{Algorithm: HS256, Secret: []byte("oauth2-secret"), Issuer: "test-issuer"}
	app := New()
	app.POST("/token", OAuth2TokenEndpoint(OAuth2TokenConfig{
		JWT:             jwtCfg,
		AccessTokenTTL:  time.Hour,
		RefreshTokenTTL: time.Hour,
		Scopes:          []string{"read", "write"},
		PasswordGrant: func(ctx *Context, username, password string) (*Principal, error) {
			if username == "ana" && password == "secret" {
				return &Principal{Subject: "user-1", Name: "Ana", Scopes: []string{"read"}}, nil
			}
			return nil, errors.New("invalid credentials")
		},
		ClientCredentialsGrant: func(ctx *Context, clientID, clientSecret string) (*Principal, error) {
			if clientID == "svc" && clientSecret == "s3cr3t" {
				return &Principal{Subject: "service-1", Scopes: []string{"read", "write"}}, nil
			}
			return nil, errors.New("invalid client")
		},
	}))
	return app, jwtCfg
}

func TestOAuth2PasswordGrantAndRefresh(t *testing.T) {
	app, jwtCfg := newOAuth2TestApp(t)
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.PostForm("/token", url.Values{
		"grant_type": {"password"},
		"username":   {"ana"},
		"password":   {"secret"},
		"scope":      {"read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
	body := readJSON(t, resp)
	if body["token_type"] != "Bearer" {
		t.Fatalf("token_type=%v", body["token_type"])
	}
	if expires, _ := body["expires_in"].(float64); expires <= 0 {
		t.Fatalf("expires_in=%v", body["expires_in"])
	}
	accessToken, _ := body["access_token"].(string)
	if accessToken == "" {
		t.Fatal("access_token ausente")
	}
	claims, err := ParseJWT(accessToken, jwtCfg)
	if err != nil {
		t.Fatalf("parse access token: %v", err)
	}
	if claims.Subject != "user-1" || claims.Name != "Ana" {
		t.Fatalf("claims=%+v", claims)
	}
	if len(claims.Scopes) != 1 || claims.Scopes[0] != "read" {
		t.Fatalf("scopes=%v", claims.Scopes)
	}
	if body["scope"] != "read" {
		t.Fatalf("scope=%v", body["scope"])
	}
	refreshToken, _ := body["refresh_token"].(string)
	if refreshToken == "" {
		t.Fatal("refresh_token ausente")
	}

	// Refresh válido: emite novo access token e rotaciona o refresh token.
	resp, err = client.PostForm("/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
	if err != nil {
		t.Fatal(err)
	}
	refreshed := readJSON(t, resp)
	newAccess, _ := refreshed["access_token"].(string)
	if newAccess == "" || newAccess == accessToken {
		t.Fatalf("novo access_token inesperado: %q", newAccess)
	}
	newRefresh, _ := refreshed["refresh_token"].(string)
	if newRefresh == "" || newRefresh == refreshToken {
		t.Fatalf("refresh token não rotacionado: %q", newRefresh)
	}
	newClaims, err := ParseJWT(newAccess, jwtCfg)
	if err != nil {
		t.Fatalf("parse refreshed token: %v", err)
	}
	if newClaims.Subject != "user-1" || len(newClaims.Scopes) != 1 || newClaims.Scopes[0] != "read" {
		t.Fatalf("claims refreshed=%+v", newClaims)
	}

	// O refresh token antigo não pode ser reutilizado.
	resp, err = client.PostForm("/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want 400", resp.StatusCode)
	}
	if got := readJSON(t, resp); got["error"] != "invalid_grant" {
		t.Fatalf("erro=%v", got["error"])
	}
}

func TestOAuth2ClientCredentials(t *testing.T) {
	app, jwtCfg := newOAuth2TestApp(t)
	client := NewTestClient(app)
	defer client.Close()

	form := url.Values{
		"grant_type": {"client_credentials"},
		"scope":      {"read"},
	}
	req, err := client.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", MediaTypeForm)
	req.SetBasicAuth("svc", "s3cr3t")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body := readJSON(t, resp)
	accessToken, _ := body["access_token"].(string)
	claims, err := ParseJWT(accessToken, jwtCfg)
	if err != nil {
		t.Fatalf("parse access token: %v", err)
	}
	if claims.Subject != "service-1" {
		t.Fatalf("subject=%q", claims.Subject)
	}
	if len(claims.Scopes) != 1 || claims.Scopes[0] != "read" {
		t.Fatalf("scopes=%v", claims.Scopes)
	}
	if _, ok := body["refresh_token"]; ok {
		t.Fatal("client_credentials não deve emitir refresh token")
	}

	// Credenciais inválidas retornam invalid_client.
	req, err = client.NewRequest(http.MethodPost, "/token", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", MediaTypeForm)
	req.SetBasicAuth("svc", "wrong")
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status=%d, want 401", resp.StatusCode)
	}
	if got := readJSON(t, resp); got["error"] != "invalid_client" {
		t.Fatalf("erro=%v", got["error"])
	}
}

func TestOAuth2TokenEndpointErrors(t *testing.T) {
	app, _ := newOAuth2TestApp(t)
	client := NewTestClient(app)
	defer client.Close()

	cases := []struct {
		name   string
		values url.Values
		status int
		code   string
	}{
		{
			name:   "credenciais inválidas",
			values: url.Values{"grant_type": {"password"}, "username": {"ana"}, "password": {"wrong"}},
			status: http.StatusBadRequest,
			code:   "invalid_grant",
		},
		{
			name:   "scope não permitido",
			values: url.Values{"grant_type": {"password"}, "username": {"ana"}, "password": {"secret"}, "scope": {"write"}},
			status: http.StatusBadRequest,
			code:   "invalid_scope",
		},
		{
			name:   "grant desconhecido",
			values: url.Values{"grant_type": {"implicit"}},
			status: http.StatusBadRequest,
			code:   "unsupported_grant_type",
		},
		{
			name:   "refresh ausente",
			values: url.Values{"grant_type": {"refresh_token"}},
			status: http.StatusBadRequest,
			code:   "invalid_request",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := client.PostForm("/token", tc.values)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d, want %d", resp.StatusCode, tc.status)
			}
			if got := readJSON(t, resp); got["error"] != tc.code {
				t.Fatalf("erro=%v, want %s", got["error"], tc.code)
			}
		})
	}
}

func TestOAuth2MemoryRefreshTokenStore(t *testing.T) {
	store := NewMemoryRefreshTokenStore()
	record := OAuth2RefreshToken{
		Token:     "abc",
		Subject:   "user-1",
		Scopes:    []string{"read"},
		ExpiresAt: time.Now().Add(time.Hour),
	}
	store.Save(record)
	got, ok := store.Get("abc")
	if !ok || got.Subject != "user-1" {
		t.Fatalf("registro=%+v ok=%v", got, ok)
	}
	store.Delete("abc")
	if _, ok := store.Get("abc"); ok {
		t.Fatal("token deveria ter sido removido")
	}

	expired := OAuth2RefreshToken{Token: "old", ExpiresAt: time.Now().Add(-time.Minute)}
	store.Save(expired)
	if _, ok := store.Get("old"); ok {
		t.Fatal("token expirado não deveria ser retornado")
	}
}
