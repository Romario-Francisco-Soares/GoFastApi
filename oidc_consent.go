package gofast

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

// OIDCConsentStore lembra consentimentos aprovados por usuário e cliente.
// Implementações devem ser seguras para uso concorrente.
type OIDCConsentStore interface {
	// Granted informa se todos os scopes já foram aprovados.
	Granted(ctx context.Context, subject, clientID string, scopes []string) (bool, error)
	// Grant registra a aprovação dos scopes pelo TTL informado.
	Grant(ctx context.Context, subject, clientID string, scopes []string, ttl time.Duration) error
	// Revoke remove o consentimento do cliente para o usuário.
	Revoke(ctx context.Context, subject, clientID string) error
}

type oidcConsentRecord struct {
	scopes    map[string]struct{}
	expiresAt time.Time
}

// MemoryOIDCConsentStore é um store de consentimentos em memória.
type MemoryOIDCConsentStore struct {
	mu      sync.Mutex
	records map[string]oidcConsentRecord
	now     func() time.Time
}

// NewMemoryOIDCConsentStore cria um store vazio.
func NewMemoryOIDCConsentStore() *MemoryOIDCConsentStore {
	return &MemoryOIDCConsentStore{
		records: make(map[string]oidcConsentRecord),
		now:     time.Now,
	}
}

// Granted verifica se todos os scopes solicitados estão cobertos.
func (s *MemoryOIDCConsentStore) Granted(ctx context.Context, subject, clientID string, scopes []string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	record, ok := s.records[oidcConsentKey(subject, clientID)]
	if !ok {
		return false, nil
	}
	if !record.expiresAt.IsZero() && !s.now().Before(record.expiresAt) {
		delete(s.records, oidcConsentKey(subject, clientID))
		return false, nil
	}
	for _, scope := range scopes {
		if _, ok := record.scopes[scope]; !ok {
			return false, nil
		}
	}
	return true, nil
}

// Grant registra os scopes, preservando aprovações anteriores ainda válidas.
func (s *MemoryOIDCConsentStore) Grant(ctx context.Context, subject, clientID string, scopes []string, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	key := oidcConsentKey(subject, clientID)
	now := s.now()
	record, ok := s.records[key]
	if ok && !record.expiresAt.IsZero() && !now.Before(record.expiresAt) {
		ok = false
	}
	if !ok || record.scopes == nil {
		record = oidcConsentRecord{scopes: make(map[string]struct{}, len(scopes))}
	}
	for _, scope := range scopes {
		if scope != "" {
			record.scopes[scope] = struct{}{}
		}
	}
	if ttl > 0 {
		expiresAt := now.Add(ttl)
		if record.expiresAt.IsZero() || expiresAt.After(record.expiresAt) {
			record.expiresAt = expiresAt
		}
	}
	s.records[key] = record
	return nil
}

// Revoke remove o consentimento do cliente.
func (s *MemoryOIDCConsentStore) Revoke(ctx context.Context, subject, clientID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, oidcConsentKey(subject, clientID))
	return nil
}

func oidcConsentKey(subject, clientID string) string {
	return subject + "\x00" + clientID
}

// SharedOIDCConsentStore persiste consentimentos em um sharedstate.Store,
// compartilhando decisões entre processos e instâncias.
type SharedOIDCConsentStore struct {
	Store  sharedstate.Store
	Prefix string
}

// NewSharedOIDCConsentStore cria o adaptador com o prefixo padrão
// "gofast:oidc:consent:".
func NewSharedOIDCConsentStore(store sharedstate.Store) *SharedOIDCConsentStore {
	return &SharedOIDCConsentStore{Store: store, Prefix: "gofast:oidc:consent:"}
}

type sharedConsentRecord struct {
	Scopes    []string  `json:"scopes"`
	ExpiresAt time.Time `json:"expires_at,omitempty"`
}

// Granted verifica se todos os scopes solicitados estão cobertos.
func (s *SharedOIDCConsentStore) Granted(ctx context.Context, subject, clientID string, scopes []string) (bool, error) {
	if s == nil || s.Store == nil {
		return false, errors.New("gofast: nil shared consent store")
	}
	record, ok, err := s.load(ctx, subject, clientID)
	if err != nil || !ok {
		return false, err
	}
	if !record.ExpiresAt.IsZero() && !time.Now().Before(record.ExpiresAt) {
		return false, nil
	}
	for _, scope := range scopes {
		if !containsString(record.Scopes, scope) {
			return false, nil
		}
	}
	return true, nil
}

// Grant registra os scopes, preservando aprovações anteriores ainda válidas.
func (s *SharedOIDCConsentStore) Grant(ctx context.Context, subject, clientID string, scopes []string, ttl time.Duration) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared consent store")
	}
	record, ok, err := s.load(ctx, subject, clientID)
	if err != nil {
		return err
	}
	if !ok || (!record.ExpiresAt.IsZero() && !time.Now().Before(record.ExpiresAt)) {
		record = sharedConsentRecord{}
	}
	seen := make(map[string]struct{}, len(record.Scopes))
	for _, scope := range record.Scopes {
		seen[scope] = struct{}{}
	}
	for _, scope := range scopes {
		if scope == "" {
			continue
		}
		if _, exists := seen[scope]; !exists {
			record.Scopes = append(record.Scopes, scope)
			seen[scope] = struct{}{}
		}
	}
	expires := time.Duration(0)
	if !record.ExpiresAt.IsZero() {
		if remaining := time.Until(record.ExpiresAt); remaining > 0 {
			expires = remaining
		}
	}
	if ttl > 0 {
		if candidate := time.Now().Add(ttl); record.ExpiresAt.IsZero() || candidate.After(record.ExpiresAt) {
			record.ExpiresAt = candidate
			expires = ttl
		}
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return s.Store.Set(ctx, s.key(subject, clientID), encoded, expires)
}

// Revoke remove o consentimento do cliente.
func (s *SharedOIDCConsentStore) Revoke(ctx context.Context, subject, clientID string) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared consent store")
	}
	return s.Store.Delete(ctx, s.key(subject, clientID))
}

func (s *SharedOIDCConsentStore) load(ctx context.Context, subject, clientID string) (sharedConsentRecord, bool, error) {
	encoded, err := s.Store.Get(ctx, s.key(subject, clientID))
	if err != nil {
		if errors.Is(err, sharedstate.ErrNotFound) {
			return sharedConsentRecord{}, false, nil
		}
		return sharedConsentRecord{}, false, err
	}
	var record sharedConsentRecord
	if err := json.Unmarshal(encoded, &record); err != nil {
		return sharedConsentRecord{}, false, err
	}
	return record, true, nil
}

func (s *SharedOIDCConsentStore) key(subject, clientID string) string {
	prefix := s.Prefix
	if prefix == "" {
		prefix = "gofast:oidc:consent:"
	}
	sum := sha256.Sum256([]byte(oidcConsentKey(subject, clientID)))
	return prefix + base64.RawURLEncoding.EncodeToString(sum[:])
}

const oidcConsentCSRFCookie = "gofast_oidc_consent"

type oidcConsentHiddenField struct {
	Name  string
	Value string
}

type oidcConsentPageData struct {
	Title      string
	ClientName string
	ClientID   string
	Subject    string
	Scopes     []string
	Action     string
	CSRFToken  string
	Fields     []oidcConsentHiddenField
}

var oidcConsentTemplate = template.Must(template.New("consent").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<style>
  :root { color-scheme: light dark; }
  body { margin: 0; min-height: 100vh; display: grid; place-items: center; font-family: system-ui, sans-serif; background: #0f172a; color: #e2e8f0; }
  main { width: min(92vw, 26rem); padding: 1.5rem; border-radius: 14px; background: #1e293b; box-shadow: 0 20px 50px rgba(0,0,0,.35); }
  h1 { font-size: 1.15rem; margin: 0 0 .75rem; }
  p { margin: .5rem 0; line-height: 1.45; }
  ul { margin: .75rem 0 1.25rem; padding-left: 1.25rem; }
  li { margin: .25rem 0; }
  .actions { display: flex; gap: .75rem; }
  button { flex: 1; padding: .7rem 1rem; border: 0; border-radius: 9px; font: inherit; cursor: pointer; }
  button[value=approve] { background: #22c55e; color: #052e16; }
  button[value=deny] { background: #334155; color: #e2e8f0; }
  small { display: block; margin-top: 1rem; color: #94a3b8; }
</style>
</head>
<body>
<main>
  <h1>{{.Title}}</h1>
  <p><strong>{{.ClientName}}</strong> requests access to your account.</p>
  {{if .Subject}}<p>Signed in as <strong>{{.Subject}}</strong>.</p>{{end}}
  {{if .Scopes}}<p>Requested scopes:</p>
  <ul>{{range .Scopes}}<li>{{.}}</li>{{end}}</ul>{{end}}
  <form method="post" action="{{.Action}}">
    {{range .Fields}}<input type="hidden" name="{{.Name}}" value="{{.Value}}">
    {{end}}<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">
    <div class="actions">
      <button type="submit" name="consent_decision" value="approve">Allow</button>
      <button type="submit" name="consent_decision" value="deny">Deny</button>
    </div>
  </form>
  <small>Client ID: {{.ClientID}}</small>
</main>
</body>
</html>
`))

func (p *OIDCProvider) consentOrIssue(ctx *Context, req OIDCAuthorizationRequest, principal *Principal) (any, error) {
	decision := strings.TrimSpace(ctx.FormValue("consent_decision"))
	if decision == "" {
		granted := false
		if !promptContains(req.Prompt, "consent") && p.cfg.ConsentStore != nil {
			var err error
			granted, err = p.cfg.ConsentStore.Granted(ctx.Context(), principal.Subject, req.ClientID, req.Scopes)
			if err != nil {
				return p.redirectError(req, "server_error", "consent store unavailable"), nil
			}
		}
		if granted {
			return p.issueAuthorizationCode(ctx, req, principal)
		}
		if promptContains(req.Prompt, "none") {
			return p.redirectError(req, "consent_required", "consent is required"), nil
		}
		if ctx.Method() == http.MethodPost {
			return NewTextResponse("missing consent_decision", StatusBadRequest), nil
		}
		return p.renderConsentPage(ctx, req, principal)
	}
	if !p.validConsentCSRF(ctx) {
		return NewTextResponse("invalid consent request", StatusBadRequest), nil
	}
	switch strings.ToLower(decision) {
	case "approve", "allow", "yes":
		if p.cfg.ConsentStore != nil {
			if err := p.cfg.ConsentStore.Grant(ctx.Context(), principal.Subject, req.ClientID, req.Scopes, p.consentTTL); err != nil {
				return p.redirectError(req, "server_error", "consent store unavailable"), nil
			}
		}
		return p.issueAuthorizationCode(ctx, req, principal)
	case "deny", "reject", "no":
		return p.redirectError(req, "access_denied", "the resource owner denied the request"), nil
	default:
		return NewTextResponse("invalid consent_decision", StatusBadRequest), nil
	}
}

func (p *OIDCProvider) renderConsentPage(ctx *Context, req OIDCAuthorizationRequest, principal *Principal) (any, error) {
	token, err := p.consentCSRFToken(ctx)
	if err != nil {
		return nil, err
	}
	action := ctx.Request().URL.Path
	if action == "" {
		action = "/"
	}
	data := oidcConsentPageData{
		Title:      p.consentTitle,
		ClientName: req.ClientID,
		ClientID:   req.ClientID,
		Scopes:     append([]string(nil), req.Scopes...),
		Action:     action,
		CSRFToken:  token,
		Fields: []oidcConsentHiddenField{
			{Name: "response_type", Value: req.ResponseType},
			{Name: "client_id", Value: req.ClientID},
			{Name: "redirect_uri", Value: req.RedirectURI},
			{Name: "scope", Value: strings.Join(req.Scopes, " ")},
			{Name: "state", Value: req.State},
			{Name: "nonce", Value: req.Nonce},
			{Name: "code_challenge", Value: req.CodeChallenge},
			{Name: "code_challenge_method", Value: req.CodeChallengeMethod},
			{Name: "prompt", Value: req.Prompt},
		},
	}
	if principal != nil {
		data.Subject = firstNonEmpty(principal.Name, principal.Subject)
	}
	if client, ok := p.clients.Client(req.ClientID); ok && client.Name != "" {
		data.ClientName = client.Name
	}
	var buf strings.Builder
	if err := oidcConsentTemplate.Execute(&buf, data); err != nil {
		return nil, err
	}
	return NewHTMLResponse(buf.String()), nil
}

func (p *OIDCProvider) consentCSRFToken(ctx *Context) (string, error) {
	if token, ok := ctx.Cookie(oidcConsentCSRFCookie); ok && len(token) >= 32 {
		return token, nil
	}
	token, err := newOpaqueToken()
	if err != nil {
		return "", err
	}
	http.SetCookie(ctx.ResponseWriter(), &http.Cookie{
		Name:     oidcConsentCSRFCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   600,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   requestIsHTTPS(ctx.Request()),
	})
	return token, nil
}

func (p *OIDCProvider) validConsentCSRF(ctx *Context) bool {
	cookie, ok := ctx.Cookie(oidcConsentCSRFCookie)
	if !ok || len(cookie) < 32 {
		return false
	}
	form := ctx.FormValue("csrf_token")
	if len(form) != len(cookie) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(cookie), []byte(form)) == 1
}

func requestIsHTTPS(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}
