package gofast

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

var oidcConsentCSRFPattern = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func newConsentTestEnv(t *testing.T) *oidcTestEnv {
	t.Helper()
	return newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
		cfg.RequireConsent = true
		cfg.ConsentStore = NewMemoryOIDCConsentStore()
		cfg.ConsentTTL = time.Hour
		cfg.ConsentTitle = "Consent test"
	})
}

func consentCSRFFromPage(t *testing.T, env *oidcTestEnv) string {
	t.Helper()
	resp, err := env.client.Get("/authorize?" + env.authorizeValues(nil).Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("consent page status=%d body=%s", resp.StatusCode, body)
	}
	if !strings.Contains(string(body), "Allow") || !strings.Contains(string(body), "Test client") {
		t.Fatalf("página de consentimento inesperada: %s", body)
	}
	match := oidcConsentCSRFPattern.FindSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("csrf_token ausente: %s", body)
	}
	return string(match[1])
}

func TestOIDCEmbeddedConsentApprovalAndRemember(t *testing.T) {
	env := newConsentTestEnv(t)
	csrf := consentCSRFFromPage(t, env)

	values := env.authorizeValues(nil)
	values.Set("csrf_token", csrf)
	values.Set("consent_decision", "approve")
	resp, err := env.client.PostForm("/authorize", values)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("approve status=%d body=%s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := location.Query().Get("code")
	if code == "" {
		t.Fatalf("authorization code ausente em %s", location)
	}
	tokenResp, tokens := env.exchange(t, code, nil)
	if tokenResp.StatusCode != http.StatusOK {
		t.Fatalf("exchange status=%d body=%v", tokenResp.StatusCode, tokens)
	}

	// O consentimento foi lembrado: a próxima autorização não exibe a página.
	_, secondCode := env.authorize(t, nil)
	if secondCode == "" {
		t.Fatal("segundo code ausente")
	}
}

func TestOIDCEmbeddedConsentDeny(t *testing.T) {
	env := newConsentTestEnv(t)
	csrf := consentCSRFFromPage(t, env)

	values := env.authorizeValues(nil)
	values.Set("csrf_token", csrf)
	values.Set("consent_decision", "deny")
	resp, err := env.client.PostForm("/authorize", values)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("deny status=%d body=%s", resp.StatusCode, body)
	}
	location, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if got := location.Query().Get("error"); got != "access_denied" {
		t.Fatalf("error=%q, want access_denied (%s)", got, location)
	}
	if location.Query().Get("code") != "" {
		t.Fatalf("code não deveria ser emitido: %s", location)
	}
}

func TestOIDCEmbeddedConsentRequiresCSRF(t *testing.T) {
	env := newConsentTestEnv(t)
	values := env.authorizeValues(nil)
	values.Set("csrf_token", "forged-token-forged-token-forged-token")
	values.Set("consent_decision", "approve")
	resp, err := env.client.PostForm("/authorize", values)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		body, _ := io.ReadAll(resp.Body)
		t.Fatalf("status=%d body=%s, want 400", resp.StatusCode, body)
	}
}

func TestOIDCEmbeddedConsentPromptNone(t *testing.T) {
	env := newConsentTestEnv(t)
	resp, err := env.client.Get("/authorize?" + env.authorizeValues(url.Values{"prompt": {"none"}}).Encode())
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
	if got := location.Query().Get("error"); got != "consent_required" {
		t.Fatalf("error=%q, want consent_required (%s)", got, location)
	}
}

func TestOIDCEmbeddedConsentSharedAcrossInstances(t *testing.T) {
	backend := sharedstate.NewMemoryStore()
	consent := NewSharedOIDCConsentStore(backend)
	first := newOIDCTestEnv(t, func(cfg *OIDCProviderConfig) {
		cfg.RequireConsent = true
		cfg.ConsentStore = consent
		cfg.ConsentTTL = time.Hour
	})

	csrf := consentCSRFFromPage(t, first)
	values := first.authorizeValues(nil)
	values.Set("csrf_token", csrf)
	values.Set("consent_decision", "approve")
	resp, err := first.client.PostForm("/authorize", values)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusFound {
		t.Fatalf("approve status=%d", resp.StatusCode)
	}

	// A segunda instância compartilha o consentimento e não exibe a página.
	secondProvider := NewOIDCProvider(first.provider.cfg)
	secondApp := New()
	secondApp.GET("/authorize", secondProvider.AuthorizationHandler())
	secondApp.POST("/authorize", secondProvider.AuthorizationHandler())
	secondClient := NewTestClient(secondApp)
	secondClient.Client().CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}
	t.Cleanup(secondClient.Close)

	secondResp, err := secondClient.Get("/authorize?" + first.authorizeValues(nil).Encode())
	if err != nil {
		t.Fatal(err)
	}
	defer secondResp.Body.Close()
	if secondResp.StatusCode != http.StatusFound {
		body, _ := io.ReadAll(secondResp.Body)
		t.Fatalf("segunda instância status=%d body=%s", secondResp.StatusCode, body)
	}
	location, err := url.Parse(secondResp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if location.Query().Get("code") == "" {
		t.Fatalf("code ausente na segunda instância: %s", location)
	}
}

func TestMemoryOIDCConsentStore(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryOIDCConsentStore()

	if granted, err := store.Granted(ctx, "user", "client", []string{"openid"}); err != nil || granted {
		t.Fatalf("Granted inicial=%v err=%v", granted, err)
	}
	if err := store.Grant(ctx, "user", "client", []string{"openid", "profile"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if granted, err := store.Granted(ctx, "user", "client", []string{"openid"}); err != nil || !granted {
		t.Fatalf("Granted subset=%v err=%v", granted, err)
	}
	if granted, _ := store.Granted(ctx, "user", "client", []string{"openid", "email"}); granted {
		t.Fatal("scope não aprovado deveria exigir consentimento")
	}
	if granted, _ := store.Granted(ctx, "other", "client", []string{"openid"}); granted {
		t.Fatal("outro usuário não deveria herdar consentimento")
	}
	if err := store.Revoke(ctx, "user", "client"); err != nil {
		t.Fatal(err)
	}
	if granted, _ := store.Granted(ctx, "user", "client", []string{"openid"}); granted {
		t.Fatal("consentimento revogado deveria falhar")
	}
}

func TestSharedOIDCConsentStoreAcrossInstances(t *testing.T) {
	ctx := context.Background()
	backend := sharedstate.NewMemoryStore()
	first := NewSharedOIDCConsentStore(backend)
	second := NewSharedOIDCConsentStore(backend)

	if err := first.Grant(ctx, "user", "client", []string{"openid", "profile"}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if granted, err := second.Granted(ctx, "user", "client", []string{"openid"}); err != nil || !granted {
		t.Fatalf("Granted na segunda instância=%v err=%v", granted, err)
	}
	if err := second.Revoke(ctx, "user", "client"); err != nil {
		t.Fatal(err)
	}
	if granted, _ := first.Granted(ctx, "user", "client", []string{"openid"}); granted {
		t.Fatal("revogação não propagou entre instâncias")
	}
}
