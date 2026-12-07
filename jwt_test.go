package gofast

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestJWTHS256RoundTrip(t *testing.T) {
	cfg := JWTConfig{
		Algorithm: HS256,
		Secret:    []byte("super-secret"),
		Issuer:    "gofastapi",
		Audience:  []string{"tests"},
	}
	claims := JWTClaims{
		Subject:   "user-1",
		Name:      "Ana",
		Scopes:    []string{"read", "write"},
		Issuer:    "gofastapi",
		Audience:  []string{"tests"},
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
		Extra:     map[string]any{"role": "admin"},
	}

	token, err := SignJWT(claims, cfg)
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	parsed, err := ParseJWT(token, cfg)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Subject != "user-1" || parsed.Name != "Ana" {
		t.Fatalf("claims inesperadas: %+v", parsed)
	}
	if len(parsed.Scopes) != 2 || parsed.Scopes[0] != "read" || parsed.Scopes[1] != "write" {
		t.Fatalf("scopes inesperados: %v", parsed.Scopes)
	}
	if parsed.Extra["role"] != "admin" {
		t.Fatalf("claim extra perdida: %v", parsed.Extra)
	}
	if parsed.IssuedAt == 0 {
		t.Fatal("iat deveria ser preenchido")
	}
}

func TestJWTRejectsTamperedToken(t *testing.T) {
	cfg := JWTConfig{Algorithm: HS256, Secret: []byte("super-secret")}
	token, err := SignJWT(JWTClaims{Subject: "user-1"}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(token, ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		t.Fatal(err)
	}
	signature[0] ^= 0xff
	parts[2] = base64.RawURLEncoding.EncodeToString(signature)
	tampered := strings.Join(parts, ".")
	if _, err := ParseJWT(tampered, cfg); !errors.Is(err, ErrJWTInvalid) {
		t.Fatalf("erro=%v, want ErrJWTInvalid", err)
	}
}

func TestJWTRejectsWrongAlgorithm(t *testing.T) {
	token, err := SignJWT(JWTClaims{Subject: "user-1"}, JWTConfig{Algorithm: HS256, Secret: []byte("s")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJWT(token, JWTConfig{Algorithm: HS384, Secret: []byte("s")}); !errors.Is(err, ErrJWTAlgorithm) {
		t.Fatalf("erro=%v, want ErrJWTAlgorithm", err)
	}
}

func TestJWTTimeAndAudienceValidation(t *testing.T) {
	cfg := JWTConfig{Algorithm: HS256, Secret: []byte("s"), Audience: []string{"api"}}

	expired, err := SignJWT(JWTClaims{ExpiresAt: time.Now().Add(-time.Hour).Unix()}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJWT(expired, cfg); !errors.Is(err, ErrJWTExpired) {
		t.Fatalf("erro=%v, want ErrJWTExpired", err)
	}

	future, err := SignJWT(JWTClaims{NotBefore: time.Now().Add(time.Hour).Unix(), Audience: []string{"api"}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJWT(future, cfg); !errors.Is(err, ErrJWTNotYetValid) {
		t.Fatalf("erro=%v, want ErrJWTNotYetValid", err)
	}

	wrongAudience, err := SignJWT(JWTClaims{Audience: []string{"other"}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseJWT(wrongAudience, cfg); !errors.Is(err, ErrJWTInvalid) {
		t.Fatalf("erro=%v, want ErrJWTInvalid", err)
	}
}

func TestJWTRS256RoundTrip(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	claims := JWTClaims{Subject: "service-1", ExpiresAt: time.Now().Add(time.Hour).Unix()}
	token, err := SignJWT(claims, JWTConfig{Algorithm: RS256, PrivateKey: key})
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	if _, err := ParseJWT(token, JWTConfig{Algorithm: RS256, PrivateKey: key}); err != nil {
		t.Fatalf("parse com private key: %v", err)
	}
	parsed, err := ParseJWT(token, JWTConfig{Algorithm: RS256, PublicKey: &key.PublicKey})
	if err != nil {
		t.Fatalf("parse com public key: %v", err)
	}
	if parsed.Subject != "service-1" {
		t.Fatalf("subject=%q", parsed.Subject)
	}
}

func TestJWTRSAKeyPEMHelpers(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	parsedPrivate, err := ParseRSAPrivateKeyPEM(privatePEM)
	if err != nil {
		t.Fatalf("parse private: %v", err)
	}
	if parsedPrivate.N.Cmp(key.N) != 0 {
		t.Fatal("chave privada diferente")
	}

	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
	parsedPublic, err := ParseRSAPublicKeyPEM(publicPEM)
	if err != nil {
		t.Fatalf("parse public: %v", err)
	}
	if parsedPublic.N.Cmp(key.N) != 0 {
		t.Fatal("chave pública diferente")
	}
}

func TestJWTAuthMiddleware(t *testing.T) {
	cfg := JWTConfig{Algorithm: HS256, Secret: []byte("super-secret")}
	app := New()
	app.Use(JWTAuth(JWTAuthConfig{Config: cfg}))
	app.GET("/me", func(ctx *Context) (any, error) {
		principal, ok := ctx.Principal()
		claims, claimsOK := ctx.JWTClaims()
		return OK(map[string]any{
			"principal": ok,
			"claims":    claimsOK,
			"subject":   principal.Subject,
			"name":      principal.Name,
			"scopes":    principal.Scopes,
			"claimSub":  claims.Subject,
		}), nil
	})

	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/me")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status sem token=%d, want 401", resp.StatusCode)
	}

	token, err := SignJWT(JWTClaims{
		Subject: "user-1",
		Name:    "Ana",
		Scopes:  []string{"read"},
	}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	req, err := client.NewRequest(http.MethodGet, "/me", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status com token=%d, want 200", resp.StatusCode)
	}
	got := readJSON(t, resp)
	if got["subject"] != "user-1" || got["name"] != "Ana" || got["claimSub"] != "user-1" {
		t.Fatalf("payload inesperado: %v", got)
	}
	if got["principal"] != true || got["claims"] != true {
		t.Fatalf("contexto ausente: %v", got)
	}
}

func TestOAuth2SchemesOpenAPI(t *testing.T) {
	app := New()
	app.AddSecurityScheme("Password", OAuth2PasswordBearerScheme("/token", map[string]string{"read": "Read access"}))
	app.AddSecurityScheme("ClientCredentials", OAuth2ClientCredentialsScheme("/token", nil))
	app.AddSecurityScheme("AuthorizationCode", OAuth2AuthorizationCodeScheme("/authorize", "/token", nil))
	app.AddSecurityScheme("Implicit", OAuth2ImplicitScheme("/authorize", nil))
	app.AddSecurityScheme("JWT", JWTSecurityScheme("JWT bearer"))

	doc := app.OpenAPI()
	schemes := doc.Components.SecuritySchemes

	password := schemes["Password"]
	if password.Type != "oauth2" || password.Flows == nil || password.Flows.Password == nil {
		t.Fatalf("esquema password inesperado: %+v", password)
	}
	if password.Flows.Password.TokenUrl != "/token" || password.Flows.Password.Scopes["read"] != "Read access" {
		t.Fatalf("fluxo password inesperado: %+v", password.Flows.Password)
	}
	if schemes["ClientCredentials"].Flows.ClientCredentials.TokenUrl != "/token" {
		t.Fatal("fluxo client credentials inesperado")
	}
	code := schemes["AuthorizationCode"].Flows.AuthorizationCode
	if code == nil || code.AuthorizationUrl != "/authorize" || code.TokenUrl != "/token" {
		t.Fatalf("fluxo authorization code inesperado: %+v", code)
	}
	if schemes["Implicit"].Flows.Implicit.AuthorizationUrl != "/authorize" {
		t.Fatal("fluxo implicit inesperado")
	}
	jwt := schemes["JWT"]
	if jwt.Type != "http" || jwt.Scheme != "bearer" || jwt.BearerFormat != "JWT" {
		t.Fatalf("esquema JWT inesperado: %+v", jwt)
	}
}
