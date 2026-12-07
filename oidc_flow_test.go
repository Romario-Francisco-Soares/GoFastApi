package gofast

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

type oidcTestEnv struct {
	provider     *OIDCProvider
	client       *TestClient
	jwt          JWTConfig
	clientID     string
	clientSecret string
	redirectURI  string
	verifier     string
	challenge    string
}

func newOIDCTestEnv(t *testing.T, mutate func(*OIDCProviderConfig)) *oidcTestEnv {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const (
		clientID     = "client-1"
		clientSecret = "s3cr3t"
		redirectURI  = "https://client.example/cb"
		verifier     = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	)
	challenge, err := PKCEChallenge(verifier, PKCES256)
	if err != nil {
		t.Fatal(err)
	}
	jwtCfg := JWTConfig{
		Algorithm:  RS256,
		PrivateKey: key,
		KeyID:      "kid-1",
		Issuer:     "https://issuer.example",
	}
	cfg := OIDCProviderConfig{
		Issuer:               "https://issuer.example",
		JWT:                  jwtCfg,
		AccessTokenTTL:       time.Hour,
		RefreshTokenTTL:      time.Hour,
		IDTokenTTL:           time.Hour,
		AuthorizationCodeTTL: time.Minute,
		Scopes:               []string{"openid", "profile", "email"},
		Clients: []OIDCClient{{
			ID:           clientID,
			Secret:       clientSecret,
			Name:         "Test client",
			RedirectURIs: []string{redirectURI},
			Scopes:       []string{"openid", "profile", "email"},
		}},
		Authenticate: func(*Context) (*Principal, bool) {
			return &Principal{
				Subject: "user-1",
				Name:    "Ana",
				Attributes: map[string]any{
					"email":          "ana@example.com",
					"email_verified": true,
				},
			}, true
		},
		IDTokenClaims: func(_ *Context, principal *Principal, _ []string, _ *OAuth2GrantContext) map[string]any {
			return map[string]any{
				"email":          principal.Attributes["email"],
				"email_verified": principal.Attributes["email_verified"],
			}
		},
		AuthorizationEndpoint: "https://issuer.example/authorize",
		TokenEndpoint:         "https://issuer.example/token",
		UserinfoEndpoint:      "https://issuer.example/userinfo",
		JWKSURI:               "https://issuer.example/jwks",
		RevocationEndpoint:    "https://issuer.example/revoke",
		IntrospectionEndpoint: "https://issuer.example/introspect",
		JWKS:                  NewJSONWebKeySet(RSAJSONWebKey(&key.PublicKey, "kid-1", "RS256")),
	}
	if mutate != nil {
		mutate(&cfg)
	}
	provider := NewOIDCProvider(cfg)
	app := New()
	app.GET("/authorize", provider.AuthorizationHandler())
	app.POST("/authorize", provider.AuthorizationHandler())
	app.POST("/register", provider.RegistrationHandler())
	app.GET("/register/{client_id}", provider.RegistrationManagementHandler())
	app.DELETE("/register/{client_id}", provider.RegistrationManagementHandler())
	app.POST("/token", provider.TokenHandler())
	app.GET("/userinfo", provider.UserInfoHandler())
	app.POST("/revoke", provider.RevocationHandler())
	app.POST("/introspect", provider.IntrospectionHandler())
	app.GET("/.well-known/openid-configuration", provider.DiscoveryHandler())
	app.GET("/jwks", provider.JWKSHandler())
	client := NewTestClient(app)
	client.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	t.Cleanup(client.Close)
	return &oidcTestEnv{
		provider:     provider,
		client:       client,
		jwt:          jwtCfg,
		clientID:     clientID,
		clientSecret: clientSecret,
		redirectURI:  redirectURI,
		verifier:     verifier,
		challenge:    challenge,
	}
}

func (e *oidcTestEnv) authorizeValues(extra url.Values) url.Values {
	values := url.Values{
		"response_type":         {"code"},
		"client_id":             {e.clientID},
		"redirect_uri":          {e.redirectURI},
		"scope":                 {"openid profile email"},
		"state":                 {"state-123"},
		"nonce":                 {"nonce-abc"},
		"code_challenge":        {e.challenge},
		"code_challenge_method": {PKCES256},
	}
	for key, value := range extra {
		values[key] = value
	}
	return values
}

func (e *oidcTestEnv) authorize(t *testing.T, extra url.Values) (*url.URL, string) {
	t.Helper()
	resp, err := e.client.Get("/authorize?" + e.authorizeValues(extra).Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("authorize status=%d body=%s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := location.Query().Get("code")
	if code == "" {
		t.Fatalf("authorization code ausente em %s", location)
	}
	return location, code
}

func (e *oidcTestEnv) exchange(t *testing.T, code string, extra url.Values) (*http.Response, map[string]any) {
	t.Helper()
	values := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {e.redirectURI},
		"client_id":     {e.clientID},
		"client_secret": {e.clientSecret},
		"code_verifier": {e.verifier},
	}
	for key, value := range extra {
		values[key] = value
	}
	resp, err := e.client.PostForm("/token", values)
	if err != nil {
		t.Fatal(err)
	}
	return resp, readJSON(t, resp)
}

func (e *oidcTestEnv) postForm(t *testing.T, path string, values url.Values) (*http.Response, map[string]any) {
	t.Helper()
	resp, err := e.client.PostForm(path, values)
	if err != nil {
		t.Fatal(err)
	}
	return resp, readJSON(t, resp)
}

func (e *oidcTestEnv) bearerGet(t *testing.T, path, token string) *http.Response {
	t.Helper()
	req, err := e.client.NewRequest(http.MethodGet, path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestPKCE(t *testing.T) {
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

	got, err := PKCEChallenge(verifier, PKCES256)
	if err != nil {
		t.Fatal(err)
	}
	if got != challenge {
		t.Fatalf("S256=%q, want %q", got, challenge)
	}
	if !VerifyPKCE(verifier, challenge, PKCES256) {
		t.Fatal("VerifyPKCE deveria aceitar o vetor RFC 7636")
	}
	if VerifyPKCE(verifier, challenge, PKCEPlain) {
		t.Fatal("plain não deveria aceitar um challenge S256")
	}
	plain, err := PKCEChallenge(verifier, PKCEPlain)
	if err != nil || plain != verifier {
		t.Fatalf("plain=%q err=%v", plain, err)
	}
	if _, err := PKCEChallenge("curto", PKCES256); err == nil {
		t.Fatal("verifier curto deveria falhar")
	}
	if _, err := PKCEChallenge(verifier, "MD5"); err == nil {
		t.Fatal("método desconhecido deveria falhar")
	}
}

func TestOIDCAuthorizationCodeFlow(t *testing.T) {
	env := newOIDCTestEnv(t, nil)

	location, code := env.authorize(t, nil)
	if location.Query().Get("state") != "state-123" {
		t.Fatalf("state=%q", location.Query().Get("state"))
	}

	resp, body := env.exchange(t, code, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("token status=%d body=%v", resp.StatusCode, body)
	}
	if body["token_type"] != "Bearer" {
		t.Fatalf("token_type=%v", body["token_type"])
	}
	if body["scope"] != "openid profile email" {
		t.Fatalf("scope=%v", body["scope"])
	}
	accessToken, _ := body["access_token"].(string)
	idToken, _ := body["id_token"].(string)
	refreshToken, _ := body["refresh_token"].(string)
	if accessToken == "" || idToken == "" || refreshToken == "" {
		t.Fatalf("tokens ausentes: %v", body)
	}

	claims, err := env.provider.VerifyIDToken(idToken, env.clientID, "nonce-abc")
	if err != nil {
		t.Fatalf("verify ID token: %v", err)
	}
	if claims.Subject != "user-1" || claims.Name != "Ana" {
		t.Fatalf("claims=%+v", claims)
	}
	if claims.Issuer != env.jwt.Issuer || len(claims.Audience) != 1 || claims.Audience[0] != env.clientID {
		t.Fatalf("iss/aud incorretos: %+v", claims)
	}
	if claims.Extra["email"] != "ana@example.com" || claims.Extra["email_verified"] != true {
		t.Fatalf("claims extras=%v", claims.Extra)
	}
	if _, ok := claims.Extra["auth_time"]; !ok {
		t.Fatalf("auth_time ausente: %v", claims.Extra)
	}

	if _, err := env.provider.VerifyIDToken(idToken, env.clientID, "nonce-errado"); err == nil {
		t.Fatal("nonce divergente deveria falhar")
	}
	if _, err := env.provider.VerifyIDToken(idToken, "outro-client", "nonce-abc"); err == nil {
		t.Fatal("audience divergente deveria falhar")
	}

	// Access token não pode ser aceito como ID token.
	if _, err := env.provider.VerifyIDToken(accessToken, env.clientID, ""); err == nil {
		t.Fatal("access token não deveria validar como ID token")
	}

	// UserInfo padrão respeita profile/email.
	infoResp := env.bearerGet(t, "/userinfo", accessToken)
	info := readJSON(t, infoResp)
	if infoResp.StatusCode != http.StatusOK {
		t.Fatalf("userinfo status=%d body=%v", infoResp.StatusCode, info)
	}
	if info["sub"] != "user-1" || info["name"] != "Ana" || info["email"] != "ana@example.com" {
		t.Fatalf("userinfo=%v", info)
	}

	// Introspecção ativa.
	introResp, intro := env.postForm(t, "/introspect", url.Values{"token": {accessToken}})
	if introResp.StatusCode != http.StatusOK || intro["active"] != true {
		t.Fatalf("introspect=%v status=%d", intro, introResp.StatusCode)
	}
	if intro["sub"] != "user-1" || intro["client_id"] != env.clientID {
		t.Fatalf("introspect claims=%v", intro)
	}

	// Revogação do access token.
	revokeResp, _ := env.postForm(t, "/revoke", url.Values{"token": {accessToken}})
	if revokeResp.StatusCode != http.StatusOK {
		t.Fatalf("revoke status=%d", revokeResp.StatusCode)
	}
	_, introRevoked := env.postForm(t, "/introspect", url.Values{"token": {accessToken}})
	if introRevoked["active"] != false {
		t.Fatalf("token revogado ainda ativo: %v", introRevoked)
	}
	userinfoRevoked := env.bearerGet(t, "/userinfo", accessToken)
	defer userinfoRevoked.Body.Close()
	if userinfoRevoked.StatusCode != http.StatusUnauthorized {
		t.Fatalf("userinfo de token revogado status=%d", userinfoRevoked.StatusCode)
	}

	// Refresh rotaciona access, ID e refresh tokens.
	refreshResp, refreshed := env.postForm(t, "/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {env.clientID},
		"client_secret": {env.clientSecret},
	})
	if refreshResp.StatusCode != http.StatusOK {
		t.Fatalf("refresh status=%d body=%v", refreshResp.StatusCode, refreshed)
	}
	newAccess, _ := refreshed["access_token"].(string)
	newID, _ := refreshed["id_token"].(string)
	newRefresh, _ := refreshed["refresh_token"].(string)
	if newAccess == "" || newAccess == accessToken || newID == "" || newID == idToken || newRefresh == "" || newRefresh == refreshToken {
		t.Fatalf("tokens não rotacionados: %v", refreshed)
	}
	if _, err := env.provider.VerifyIDToken(newID, env.clientID, "nonce-abc"); err != nil {
		t.Fatalf("ID token do refresh: %v", err)
	}

	// O refresh antigo não pode ser reutilizado.
	reuseResp, reuse := env.postForm(t, "/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
		"client_id":     {env.clientID},
		"client_secret": {env.clientSecret},
	})
	if reuseResp.StatusCode != http.StatusBadRequest || reuse["error"] != "invalid_grant" {
		t.Fatalf("reuso status=%d body=%v", reuseResp.StatusCode, reuse)
	}

	// Revogação do refresh token impede novo refresh.
	env.postForm(t, "/revoke", url.Values{"token": {newRefresh}})
	revokedRefreshResp, revokedRefresh := env.postForm(t, "/token", url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {newRefresh},
		"client_id":     {env.clientID},
		"client_secret": {env.clientSecret},
	})
	if revokedRefreshResp.StatusCode != http.StatusBadRequest || revokedRefresh["error"] != "invalid_grant" {
		t.Fatalf("refresh revogado status=%d body=%v", revokedRefreshResp.StatusCode, revokedRefresh)
	}
}

func TestOIDCPublicClientPKCE(t *testing.T) {
	const (
		clientID    = "public-1"
		redirectURI = "https://public.example/cb"
		verifier    = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-._~"
	)
	challenge, err := PKCEChallenge(verifier, PKCES256)
	if err != nil {
		t.Fatal(err)
	}
	env := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
		cfg.Clients = []OIDCClient{{
			ID:           clientID,
			Public:       true,
			RedirectURIs: []string{redirectURI},
			Scopes:       []string{"openid", "profile"},
		}}
	})

	values := url.Values{
		"response_type":         {"code"},
		"client_id":             {clientID},
		"redirect_uri":          {redirectURI},
		"scope":                 {"openid profile"},
		"state":                 {"public-state"},
		"code_challenge":        {challenge},
		"code_challenge_method": {PKCES256},
	}
	resp, err := env.client.Get("/authorize?" + values.Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("authorize status=%d body=%s", resp.StatusCode, body)
	}
	location, _ := url.Parse(resp.Header.Get("Location"))
	code := location.Query().Get("code")

	tokenResp, err := env.client.PostForm("/token", url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"redirect_uri":  {redirectURI},
		"client_id":     {clientID},
		"code_verifier": {verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	body := readJSON(t, tokenResp)
	if tokenResp.StatusCode != http.StatusOK {
		t.Fatalf("token status=%d body=%v", tokenResp.StatusCode, body)
	}
	if body["access_token"] == nil || body["id_token"] == nil {
		t.Fatalf("tokens ausentes: %v", body)
	}
}

func TestOIDCAuthorizationErrors(t *testing.T) {
	env := newOIDCTestEnv(t, nil)

	t.Run("cliente desconhecido", func(t *testing.T) {
		resp, err := env.client.Get("/authorize?response_type=code&client_id=nope&redirect_uri=" + url.QueryEscape(env.redirectURI))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		if got := readJSON(t, resp)["error"]; got != "invalid_client" {
			t.Fatalf("error=%v", got)
		}
	})

	t.Run("redirect não registrada", func(t *testing.T) {
		resp, err := env.client.Get("/authorize?response_type=code&client_id=" + env.clientID + "&redirect_uri=" + url.QueryEscape("https://evil.example/cb"))
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		if got := readJSON(t, resp)["error"]; got != "invalid_request" {
			t.Fatalf("error=%v", got)
		}
	})

	t.Run("response_type não suportado", func(t *testing.T) {
		location := env.authorizeRedirect(t, url.Values{"response_type": {"token"}})
		if got := location.Query().Get("error"); got != "unsupported_response_type" {
			t.Fatalf("error=%q", got)
		}
		if got := location.Query().Get("state"); got != "state-123" {
			t.Fatalf("state=%q", got)
		}
	})

	t.Run("scope inválido", func(t *testing.T) {
		location := env.authorizeRedirect(t, url.Values{"scope": {"openid admin"}})
		if got := location.Query().Get("error"); got != "invalid_scope" {
			t.Fatalf("error=%q", got)
		}
	})

	t.Run("consentimento negado", func(t *testing.T) {
		denied := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.Consent = func(*Context, OIDCAuthorizationRequest) (bool, error) {
				return false, nil
			}
		})
		location := denied.authorizeRedirect(t, nil)
		if got := location.Query().Get("error"); got != "access_denied" {
			t.Fatalf("error=%q", got)
		}
	})

	t.Run("login necessário", func(t *testing.T) {
		anonymous := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.Authenticate = nil
		})
		resp, err := anonymous.client.Get("/authorize?" + anonymous.authorizeValues(nil).Encode())
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		if got := readJSON(t, resp)["error"]; got != "login_required" {
			t.Fatalf("error=%v", got)
		}
	})

	t.Run("prompt none sem sessão", func(t *testing.T) {
		anonymous := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.Authenticate = nil
		})
		location := anonymous.authorizeRedirect(t, url.Values{"prompt": {"none"}})
		if got := location.Query().Get("error"); got != "login_required" {
			t.Fatalf("error=%q", got)
		}
	})

	t.Run("login redireciona", func(t *testing.T) {
		withLogin := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.Authenticate = nil
			cfg.Login = func(ctx *Context, returnTo string) (any, error) {
				return NewRedirectResponse("/login?returnTo="+url.QueryEscape(returnTo), http.StatusFound), nil
			}
		})
		resp, err := withLogin.client.Get("/authorize?" + withLogin.authorizeValues(nil).Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusFound {
			t.Fatalf("status=%d", resp.StatusCode)
		}
		if got := resp.Header.Get("Location"); !strings.HasPrefix(got, "/login?returnTo=") {
			t.Fatalf("Location=%q", got)
		}
	})

	t.Run("public client sem PKCE", func(t *testing.T) {
		publicEnv := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.Clients = []OIDCClient{{
				ID:           "public-1",
				Public:       true,
				RedirectURIs: []string{"https://public.example/cb"},
				Scopes:       []string{"openid", "profile"},
			}}
		})
		values := url.Values{
			"response_type": {"code"},
			"client_id":     {"public-1"},
			"redirect_uri":  {"https://public.example/cb"},
			"scope":         {"openid profile"},
			"state":         {"s"},
		}
		resp, err := publicEnv.client.Get("/authorize?" + values.Encode())
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		location, _ := url.Parse(resp.Header.Get("Location"))
		if got := location.Query().Get("error"); got != "invalid_request" {
			t.Fatalf("error=%q", got)
		}
	})

	t.Run("endpoint auth protege introspecção", func(t *testing.T) {
		protected := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
			cfg.EndpointAuth = func(*Context) bool { return false }
		})
		resp, body := protected.postForm(t, "/introspect", url.Values{"token": {"x"}})
		if resp.StatusCode != http.StatusUnauthorized || body["error"] != "invalid_client" {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})
}

func (e *oidcTestEnv) authorizeRedirect(t *testing.T, extra url.Values) *url.URL {
	t.Helper()
	resp, err := e.client.Get("/authorize?" + e.authorizeValues(extra).Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func TestOIDCTokenErrors(t *testing.T) {
	env := newOIDCTestEnv(t, nil)

	t.Run("code_verifier incorreto", func(t *testing.T) {
		_, code := env.authorize(t, nil)
		resp, body := env.exchange(t, code, url.Values{"code_verifier": {"verifier-errado-mas-com-tamanho-suficiente-1234567890"}})
		if resp.StatusCode != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("redirect_uri divergente", func(t *testing.T) {
		_, code := env.authorize(t, nil)
		resp, body := env.exchange(t, code, url.Values{"redirect_uri": {"https://client.example/outro"}})
		if resp.StatusCode != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("segredo de cliente inválido", func(t *testing.T) {
		_, code := env.authorize(t, nil)
		resp, body := env.exchange(t, code, url.Values{"client_secret": {"errado"}})
		if resp.StatusCode != http.StatusUnauthorized || body["error"] != "invalid_client" {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("code ausente", func(t *testing.T) {
		resp, body := env.exchange(t, "", nil)
		if resp.StatusCode != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("status=%d body=%v", resp.StatusCode, body)
		}
	})

	t.Run("code de uso único", func(t *testing.T) {
		_, code := env.authorize(t, nil)
		first, _ := env.exchange(t, code, nil)
		if first.StatusCode != http.StatusOK {
			t.Fatalf("primeira troca status=%d", first.StatusCode)
		}
		second, body := env.exchange(t, code, nil)
		if second.StatusCode != http.StatusBadRequest || body["error"] != "invalid_grant" {
			t.Fatalf("segunda troca status=%d body=%v", second.StatusCode, body)
		}
	})
}

func TestOIDCDiscoveryAndJWKS(t *testing.T) {
	env := newOIDCTestEnv(t, nil)

	resp, err := env.client.Get("/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var doc OIDCDiscovery
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Issuer != env.provider.cfg.Issuer || doc.JWKSURI != "https://issuer.example/jwks" {
		t.Fatalf("documento=%+v", doc)
	}
	if doc.AuthorizationEndpoint == "" || doc.TokenEndpoint == "" || doc.UserinfoEndpoint == "" {
		t.Fatalf("endpoints ausentes: %+v", doc)
	}
	if doc.RevocationEndpoint == "" || doc.IntrospectionEndpoint == "" {
		t.Fatalf("endpoints de revogação/introspecção ausentes: %+v", doc)
	}
	if !containsString(doc.CodeChallengeMethodsSupported, PKCES256) {
		t.Fatalf("code_challenge_methods=%v", doc.CodeChallengeMethodsSupported)
	}
	if !containsString(doc.GrantTypesSupported, "authorization_code") {
		t.Fatalf("grant_types=%v", doc.GrantTypesSupported)
	}
	if len(doc.ScopesSupported) != 3 {
		t.Fatalf("scopes=%v", doc.ScopesSupported)
	}

	jwksResp, err := env.client.Get("/jwks")
	if err != nil {
		t.Fatal(err)
	}
	defer jwksResp.Body.Close()
	var set JSONWebKeySet
	if err := json.NewDecoder(jwksResp.Body).Decode(&set); err != nil {
		t.Fatal(err)
	}
	if len(set.Keys) != 1 || set.Keys[0].Kid != "kid-1" {
		t.Fatalf("jwks=%+v", set)
	}
}
