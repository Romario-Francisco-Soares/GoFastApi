package gofast

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestOIDCDiscoveryEndpoint(t *testing.T) {
	issuer := "https://issuer.example"
	app := New()
	app.GET("/.well-known/openid-configuration", OIDCDiscoveryEndpoint(OIDCDiscoveryConfig{
		Issuer:                issuer,
		AuthorizationEndpoint: issuer + "/authorize",
		TokenEndpoint:         issuer + "/token",
		JWKSURI:               issuer + "/jwks",
		ScopesSupported:       []string{"openid", "profile"},
	}))
	client := NewTestClient(app)
	defer client.Close()

	resp, err := client.Get("/.well-known/openid-configuration")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status=%d, want 200", resp.StatusCode)
	}
	if got := resp.Header.Get("Cache-Control"); got != "public, max-age=3600" {
		t.Fatalf("Cache-Control=%q", got)
	}
	var doc OIDCDiscovery
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		t.Fatal(err)
	}
	if doc.Issuer != issuer || doc.JWKSURI != issuer+"/jwks" {
		t.Fatalf("documento=%+v", doc)
	}
	if len(doc.ResponseTypesSupported) != 1 || doc.ResponseTypesSupported[0] != "code" {
		t.Fatalf("response_types_supported=%v", doc.ResponseTypesSupported)
	}
	if len(doc.SubjectTypesSupported) != 1 || doc.SubjectTypesSupported[0] != "public" {
		t.Fatalf("subject_types_supported=%v", doc.SubjectTypesSupported)
	}
	if len(doc.IDTokenSigningAlgValuesSupported) != 1 || doc.IDTokenSigningAlgValuesSupported[0] != "RS256" {
		t.Fatalf("id_token_signing_alg_values_supported=%v", doc.IDTokenSigningAlgValuesSupported)
	}
}

func TestJWKSProviderAndJWTKeyFunc(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	const kid = "kid-1"
	set := NewJSONWebKeySet(RSAJSONWebKey(&key.PublicKey, kid, "RS256"))

	app := New()
	app.GET("/jwks", JWKSHandler(set))
	client := NewTestClient(app)
	defer client.Close()

	provider := NewJWKSProvider(client.URL() + "/jwks")
	provider.CacheTTL = time.Minute

	resolved, err := provider.PublicKey(context.Background(), kid)
	if err != nil {
		t.Fatalf("resolve key: %v", err)
	}
	if resolved.N.Cmp(key.N) != 0 {
		t.Fatal("chave resolvida difere da chave original")
	}

	token, err := SignJWT(JWTClaims{
		Subject:   "user-1",
		ExpiresAt: time.Now().Add(time.Hour).Unix(),
	}, JWTConfig{Algorithm: RS256, PrivateKey: key, KeyID: kid})
	if err != nil {
		t.Fatal(err)
	}
	claims, err := ParseJWT(token, JWTConfig{Algorithm: RS256, KeyFunc: provider.KeyFunc()})
	if err != nil {
		t.Fatalf("parse com JWKS: %v", err)
	}
	if claims.Subject != "user-1" {
		t.Fatalf("subject=%q", claims.Subject)
	}

	// kid desconhecido não deve validar.
	_, err = ParseJWT(token, JWTConfig{Algorithm: RS256, KeyFunc: func(JWTAlgorithm, string) (*rsa.PublicKey, error) {
		return nil, errors.New("not found")
	}})
	if !errors.Is(err, ErrJWTInvalid) {
		t.Fatalf("erro=%v, want ErrJWTInvalid", err)
	}
}

func TestJSONWebKeySetPublicKey(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	single := NewJSONWebKeySet(RSAJSONWebKey(&key.PublicKey, "one", "RS256"))
	got, err := single.PublicKey("")
	if err != nil || got.N.Cmp(key.N) != 0 {
		t.Fatalf("chave única: %v", err)
	}

	second, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	multi := NewJSONWebKeySet(
		RSAJSONWebKey(&key.PublicKey, "one", "RS256"),
		RSAJSONWebKey(&second.PublicKey, "two", "RS256"),
	)
	if _, err := multi.PublicKey(""); err == nil {
		t.Fatal("kid vazio deveria falhar com múltiplas chaves")
	}
	if _, err := multi.PublicKey("missing"); err == nil {
		t.Fatal("kid desconhecido deveria falhar")
	}
	if got, err := multi.PublicKey("two"); err != nil || got.N.Cmp(second.N) != 0 {
		t.Fatalf("chave two: %v", err)
	}
}

func TestFetchOIDCDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		issuer := "http://" + r.Host
		_ = json.NewEncoder(w).Encode(OIDCDiscovery{
			Issuer:                           issuer,
			JWKSURI:                          issuer + "/jwks",
			ResponseTypesSupported:           []string{"code"},
			SubjectTypesSupported:            []string{"public"},
			IDTokenSigningAlgValuesSupported: []string{"RS256"},
		})
	}))
	defer server.Close()

	doc, err := FetchOIDCDiscovery(context.Background(), server.URL, server.Client())
	if err != nil {
		t.Fatalf("fetch discovery: %v", err)
	}
	if doc.JWKSURI != server.URL+"/jwks" {
		t.Fatalf("jwks_uri=%q", doc.JWKSURI)
	}

	mismatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(OIDCDiscovery{
			Issuer:  "https://other.example",
			JWKSURI: "https://other.example/jwks",
		})
	}))
	defer mismatch.Close()
	if _, err := FetchOIDCDiscovery(context.Background(), mismatch.URL, mismatch.Client()); err == nil {
		t.Fatal("issuer divergente deveria falhar")
	}
}
