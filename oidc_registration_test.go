package gofast

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

func newRegistrationTestEnv(t *testing.T, cfg *OIDCRegistrationConfig) *oidcTestEnv {
	t.Helper()
	return newOIDCTestEnv(t, func(providerCfg *OIDCProviderConfig) {
		providerCfg.Registration = cfg
		providerCfg.RegistrationEndpoint = "https://issuer.example/register"
	})
}

func registerOIDCClient(t *testing.T, env *oidcTestEnv, token string, request OIDCClientRegistrationRequest) (*http.Response, map[string]any) {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	req, err := env.client.NewRequest(http.MethodPost, "/register", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := env.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp, readJSON(t, resp)
}

func TestOIDCRegistrationConfidentialClient(t *testing.T) {
	env := newRegistrationTestEnv(t, &OIDCRegistrationConfig{
		InitialAccessToken: "reg-token",
		AllowPublicClients: true,
		DefaultScopes:      []string{"openid", "profile"},
		ClientSecretTTL:    time.Hour,
	})

	resp, body := registerOIDCClient(t, env, "reg-token", OIDCClientRegistrationRequest{
		RedirectURIs: []string{"https://app.example/cb"},
		ClientName:   "Registered app",
		Scope:        "openid profile",
	})
	if resp.StatusCode != StatusCreated {
		t.Fatalf("status=%d body=%v", resp.StatusCode, body)
	}
	clientID, _ := body["client_id"].(string)
	clientSecret, _ := body["client_secret"].(string)
	registrationToken, _ := body["registration_access_token"].(string)
	clientURI, _ := body["registration_client_uri"].(string)
	if clientID == "" || clientSecret == "" || registrationToken == "" {
		t.Fatalf("resposta incompleta: %v", body)
	}
	if clientURI != "https://issuer.example/register/"+clientID {
		t.Fatalf("registration_client_uri=%q", clientURI)
	}
	if body["token_endpoint_auth_method"] != "client_secret_basic" {
		t.Fatalf("auth method=%v", body["token_endpoint_auth_method"])
	}
	if body["client_secret_expires_at"].(float64) <= 0 {
		t.Fatalf("client_secret_expires_at=%v", body["client_secret_expires_at"])
	}

	stored, ok := env.provider.clients.Client(clientID)
	if !ok {
		t.Fatal("cliente não foi persistido")
	}
	if stored.Secret != clientSecret || stored.Public || stored.Name != "Registered app" {
		t.Fatalf("cliente persistido=%+v", stored)
	}
	if stored.RegistrationAccessToken != registrationToken {
		t.Fatal("registration_access_token não confere")
	}

	// Discovery publica o endpoint de registro.
	if got := env.provider.DiscoveryConfig().Document().RegistrationEndpoint; got != "https://issuer.example/register" {
		t.Fatalf("registration_endpoint=%q", got)
	}

	// Gerenciamento (RFC 7592): leitura e remoção com o token de registro.
	getReq, err := env.client.NewRequest(http.MethodGet, "/register/"+clientID, nil)
	if err != nil {
		t.Fatal(err)
	}
	getReq.Header.Set("Authorization", "Bearer "+registrationToken)
	getResp, err := env.client.Do(getReq)
	if err != nil {
		t.Fatal(err)
	}
	getBody := readJSON(t, getResp)
	if getResp.StatusCode != http.StatusOK || getBody["client_id"] != clientID {
		t.Fatalf("management GET status=%d body=%v", getResp.StatusCode, getBody)
	}

	deleteReq, err := env.client.NewRequest(http.MethodDelete, "/register/"+clientID, nil)
	if err != nil {
		t.Fatal(err)
	}
	deleteReq.Header.Set("Authorization", "Bearer "+registrationToken)
	deleteResp, err := env.client.Do(deleteReq)
	if err != nil {
		t.Fatal(err)
	}
	defer deleteResp.Body.Close()
	if deleteResp.StatusCode != http.StatusNoContent {
		body, _ := io.ReadAll(deleteResp.Body)
		t.Fatalf("management DELETE status=%d body=%s", deleteResp.StatusCode, body)
	}
	if _, ok := env.provider.clients.Client(clientID); ok {
		t.Fatal("cliente deveria ter sido removido")
	}
}

func TestOIDCRegistrationPublicClient(t *testing.T) {
	env := newRegistrationTestEnv(t, &OIDCRegistrationConfig{
		AllowPublicClients: true,
		DefaultScopes:      []string{"openid"},
	})
	resp, body := registerOIDCClient(t, env, "", OIDCClientRegistrationRequest{
		RedirectURIs:            []string{"http://127.0.0.1:8080/cb"},
		TokenEndpointAuthMethod: "none",
		ClientName:              "SPA",
	})
	if resp.StatusCode != StatusCreated {
		t.Fatalf("status=%d body=%v", resp.StatusCode, body)
	}
	if _, hasSecret := body["client_secret"]; hasSecret {
		t.Fatalf("cliente público não deveria receber segredo: %v", body)
	}
	if body["token_endpoint_auth_method"] != "none" {
		t.Fatalf("auth method=%v", body["token_endpoint_auth_method"])
	}
	clientID, _ := body["client_id"].(string)
	stored, ok := env.provider.clients.Client(clientID)
	if !ok || !stored.Public || !stored.RequiresPKCE() {
		t.Fatalf("cliente público inválido: %+v ok=%v", stored, ok)
	}
}

func TestOIDCRegistrationRejectsInvalidMetadata(t *testing.T) {
	env := newRegistrationTestEnv(t, &OIDCRegistrationConfig{
		InitialAccessToken: "reg-token",
		AllowPublicClients: false,
	})

	cases := []struct {
		name    string
		token   string
		request OIDCClientRegistrationRequest
		status  int
		error   string
	}{
		{
			name:    "missing token",
			request: OIDCClientRegistrationRequest{RedirectURIs: []string{"https://app.example/cb"}},
			status:  StatusUnauthorized,
			error:   "invalid_token",
		},
		{
			name:    "insecure redirect",
			token:   "reg-token",
			request: OIDCClientRegistrationRequest{RedirectURIs: []string{"http://app.example/cb"}},
			status:  StatusBadRequest,
			error:   "invalid_client_metadata",
		},
		{
			name:  "public not allowed",
			token: "reg-token",
			request: OIDCClientRegistrationRequest{
				RedirectURIs:            []string{"https://app.example/cb"},
				TokenEndpointAuthMethod: "none",
			},
			status: StatusBadRequest,
			error:  "invalid_client_metadata",
		},
		{
			name:  "scope not allowed",
			token: "reg-token",
			request: OIDCClientRegistrationRequest{
				RedirectURIs: []string{"https://app.example/cb"},
				Scope:        "admin",
			},
			status: StatusBadRequest,
			error:  "invalid_client_metadata",
		},
		{
			name:  "missing redirect",
			token: "reg-token",
			request: OIDCClientRegistrationRequest{
				ClientName: "No redirect",
			},
			status: StatusBadRequest,
			error:  "invalid_client_metadata",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, body := registerOIDCClient(t, env, tc.token, tc.request)
			defer resp.Body.Close()
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d body=%v, want %d", resp.StatusCode, body, tc.status)
			}
			if body["error"] != tc.error {
				t.Fatalf("error=%v, want %s", body["error"], tc.error)
			}
		})
	}
}

func TestOIDCRegistrationDisabled(t *testing.T) {
	env := newOIDCTestEnv(t, nil)
	resp, body := registerOIDCClient(t, env, "", OIDCClientRegistrationRequest{
		RedirectURIs: []string{"https://app.example/cb"},
	})
	defer resp.Body.Close()
	if resp.StatusCode != StatusNotFound {
		t.Fatalf("status=%d body=%v, want 404", resp.StatusCode, body)
	}
	if got := env.provider.DiscoveryConfig().Document().RegistrationEndpoint; got != "" {
		t.Fatalf("registration_endpoint=%q, want empty", got)
	}
}

func TestSharedOIDCClientStore(t *testing.T) {
	backend := sharedstate.NewMemoryStore()
	first := NewSharedOIDCClientStore(backend)
	second := NewSharedOIDCClientStore(backend)

	client := OIDCClient{
		ID:                      "dynamic-1",
		Secret:                  "s3cr3t",
		Name:                    "Dynamic",
		RedirectURIs:            []string{"https://app.example/cb"},
		Scopes:                  []string{"openid"},
		GrantTypes:              []string{"authorization_code"},
		ResponseTypes:           []string{"code"},
		TokenEndpointAuthMethod: "client_secret_basic",
	}
	if err := first.RegisterClient(client); err != nil {
		t.Fatal(err)
	}
	got, ok := second.Client(client.ID)
	if !ok || got.Secret != client.Secret || got.Name != client.Name {
		t.Fatalf("cliente compartilhado=%+v ok=%v", got, ok)
	}
	if err := second.DeleteClient(client.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok := first.Client(client.ID); ok {
		t.Fatal("remoção não propagou entre instâncias")
	}
}

func TestOIDCRegistrationRejectsUnknownGrantType(t *testing.T) {
	env := newRegistrationTestEnv(t, &OIDCRegistrationConfig{DefaultScopes: []string{"openid"}})
	resp, body := registerOIDCClient(t, env, "", OIDCClientRegistrationRequest{
		RedirectURIs: []string{"https://app.example/cb"},
		GrantTypes:   []string{"implicit"},
	})
	defer resp.Body.Close()
	if resp.StatusCode != StatusBadRequest {
		t.Fatalf("status=%d body=%v", resp.StatusCode, body)
	}
	description, _ := body["error_description"].(string)
	if !strings.Contains(description, "grant_type") {
		t.Fatalf("descrição=%q", description)
	}
}
