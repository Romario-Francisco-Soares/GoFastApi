package gofast

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"
)

// OAuth2TokenResponse é a resposta de sucesso do endpoint de token (RFC 6749).
type OAuth2TokenResponse struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Scope        string `json:"scope,omitempty"`
	IDToken      string `json:"id_token,omitempty"`
}

// OAuth2RefreshToken é um refresh token opaco emitido pelo endpoint.
type OAuth2RefreshToken struct {
	Token      string
	Subject    string
	Name       string
	Scopes     []string
	ExpiresAt  time.Time
	ClientID   string
	AuthTime   time.Time
	Nonce      string
	Attributes map[string]any
}

// OAuth2RefreshTokenStore persiste refresh tokens opacos. Implementações devem
// ser seguras para uso concorrente.
type OAuth2RefreshTokenStore interface {
	Save(token OAuth2RefreshToken)
	Get(token string) (OAuth2RefreshToken, bool)
	Delete(token string)
}

// MemoryRefreshTokenStore é um armazenamento em memória para refresh tokens.
// Em produção, use um store compartilhado entre instâncias.
type MemoryRefreshTokenStore struct {
	mu     sync.Mutex
	tokens map[string]OAuth2RefreshToken
}

// NewMemoryRefreshTokenStore cria um store em memória.
func NewMemoryRefreshTokenStore() *MemoryRefreshTokenStore {
	return &MemoryRefreshTokenStore{tokens: make(map[string]OAuth2RefreshToken)}
}

// Save armazena um refresh token, removendo entradas expiradas.
func (s *MemoryRefreshTokenStore) Save(token OAuth2RefreshToken) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, value := range s.tokens {
		if now.After(value.ExpiresAt) {
			delete(s.tokens, key)
		}
	}
	s.tokens[token.Token] = token
}

// Get recupera um refresh token.
func (s *MemoryRefreshTokenStore) Get(token string) (OAuth2RefreshToken, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.tokens[token]
	if ok && time.Now().After(value.ExpiresAt) {
		delete(s.tokens, token)
		return OAuth2RefreshToken{}, false
	}
	return value, ok
}

// Delete remove um refresh token.
func (s *MemoryRefreshTokenStore) Delete(token string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tokens, token)
}

// OAuth2GrantContext transporta informações do grant que devem sobreviver até
// a emissão dos tokens (cliente, nonce, auth_time e ID token).
type OAuth2GrantContext struct {
	ClientID     string
	Nonce        string
	AuthTime     time.Time
	IssueIDToken bool
}

// OAuth2AuthorizationCodeRequest descreve a troca de um authorization code.
type OAuth2AuthorizationCodeRequest struct {
	Code         string
	ClientID     string
	ClientSecret string
	RedirectURI  string
	CodeVerifier string
}

// OAuth2TokenConfig configura um endpoint de token OAuth2. Apenas os grants
// cujos callbacks forem informados ficam habilitados.
type OAuth2TokenConfig struct {
	// JWT assina os access tokens emitidos.
	JWT JWTConfig
	// AccessTokenTTL padrão é 1 hora.
	AccessTokenTTL time.Duration
	// RefreshTokenTTL habilita refresh tokens quando maior que zero.
	RefreshTokenTTL time.Duration
	// Scopes lista os scopes permitidos. Vazio aceita qualquer scope.
	Scopes []string
	// PasswordGrant valida username/password e retorna o principal.
	PasswordGrant func(ctx *Context, username, password string) (*Principal, error)
	// ClientCredentialsGrant valida client_id/client_secret.
	ClientCredentialsGrant func(ctx *Context, clientID, clientSecret string) (*Principal, error)
	// AuthorizationCodeGrant valida e consome um authorization code.
	AuthorizationCodeGrant func(ctx *Context, req OAuth2AuthorizationCodeRequest) (*Principal, *OAuth2GrantContext, error)
	// ClientAuth valida client_id/client_secret nos grants authorization_code e
	// refresh_token. Quando nil, a validação fica a cargo do grant.
	ClientAuth func(ctx *Context, clientID, clientSecret string) bool
	// RefreshGrant valida um refresh token externo. Quando nil, o store interno
	// é usado.
	RefreshGrant func(ctx *Context, refreshToken string) (*Principal, error)
	// RefreshTokens permite compartilhar refresh tokens entre instâncias.
	RefreshTokens OAuth2RefreshTokenStore
	// IDToken habilita a emissão de ID tokens OpenID Connect.
	IDToken *OIDCIDTokenConfig
}

// OAuth2TokenEndpoint cria um handler para o endpoint de token OAuth2. Ele
// aceita application/x-www-form-urlencoded e autenticação de cliente via
// Authorization: Basic ou campos client_id/client_secret.
func OAuth2TokenEndpoint(cfg OAuth2TokenConfig) func(*Context) (any, error) {
	if cfg.AccessTokenTTL <= 0 {
		cfg.AccessTokenTTL = time.Hour
	}
	if cfg.RefreshTokens == nil {
		cfg.RefreshTokens = NewMemoryRefreshTokenStore()
	}

	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		ctx.SetHeader("Pragma", "no-cache")

		switch grantType := strings.TrimSpace(ctx.FormValue("grant_type")); grantType {
		case "password":
			if cfg.PasswordGrant == nil {
				return oauth2Error(StatusBadRequest, "unsupported_grant_type", "password grant is not enabled"), nil
			}
			principal, err := cfg.PasswordGrant(ctx, ctx.FormValue("username"), ctx.FormValue("password"))
			if err != nil || principal == nil {
				return oauth2Error(StatusBadRequest, "invalid_grant", "invalid resource owner credentials"), nil
			}
			return cfg.issueToken(ctx, principal, ctx.FormValue("scope"), cfg.RefreshGrant == nil, nil), nil
		case "client_credentials":
			if cfg.ClientCredentialsGrant == nil {
				return oauth2Error(StatusBadRequest, "unsupported_grant_type", "client_credentials grant is not enabled"), nil
			}
			clientID, clientSecret, ok := oauth2ClientCredentials(ctx)
			if !ok {
				ctx.SetHeader("WWW-Authenticate", `Basic realm="token"`)
				return oauth2Error(StatusUnauthorized, "invalid_client", "client authentication required"), nil
			}
			principal, err := cfg.ClientCredentialsGrant(ctx, clientID, clientSecret)
			if err != nil || principal == nil {
				ctx.SetHeader("WWW-Authenticate", `Basic realm="token"`)
				return oauth2Error(StatusUnauthorized, "invalid_client", "invalid client credentials"), nil
			}
			if principal.Subject == "" {
				principal.Subject = clientID
			}
			return cfg.issueToken(ctx, principal, ctx.FormValue("scope"), false, nil), nil
		case "authorization_code":
			if cfg.AuthorizationCodeGrant == nil {
				return oauth2Error(StatusBadRequest, "unsupported_grant_type", "authorization_code grant is not enabled"), nil
			}
			clientID, clientSecret, _ := oauth2ClientCredentials(ctx)
			if !cfg.clientAuthenticated(ctx, clientID, clientSecret) {
				ctx.SetHeader("WWW-Authenticate", `Basic realm="token"`)
				return oauth2Error(StatusUnauthorized, "invalid_client", "invalid client credentials"), nil
			}
			principal, grant, err := cfg.AuthorizationCodeGrant(ctx, OAuth2AuthorizationCodeRequest{
				Code:         strings.TrimSpace(ctx.FormValue("code")),
				ClientID:     clientID,
				ClientSecret: clientSecret,
				RedirectURI:  ctx.FormValue("redirect_uri"),
				CodeVerifier: ctx.FormValue("code_verifier"),
			})
			if err != nil || principal == nil {
				if errors.Is(err, ErrSharedState) {
					return oauth2Error(StatusInternalServerError, "server_error", "authorization code store unavailable"), nil
				}
				return oauth2Error(StatusBadRequest, "invalid_grant", "invalid or expired authorization code"), nil
			}
			if grant == nil {
				grant = &OAuth2GrantContext{}
			}
			if grant.ClientID == "" {
				grant.ClientID = clientID
			}
			return cfg.issueToken(ctx, principal, ctx.FormValue("scope"), true, grant), nil
		case "refresh_token":
			refreshToken := strings.TrimSpace(ctx.FormValue("refresh_token"))
			if refreshToken == "" {
				return oauth2Error(StatusBadRequest, "invalid_request", "refresh_token is required"), nil
			}
			clientID, clientSecret, _ := oauth2ClientCredentials(ctx)
			if !cfg.clientAuthenticated(ctx, clientID, clientSecret) {
				ctx.SetHeader("WWW-Authenticate", `Basic realm="token"`)
				return oauth2Error(StatusUnauthorized, "invalid_client", "invalid client credentials"), nil
			}
			principal, grant, ok, refreshErr := cfg.refreshPrincipal(ctx, refreshToken, clientID)
			if refreshErr != nil {
				return oauth2Error(StatusInternalServerError, "server_error", "refresh token store unavailable"), nil
			}
			if !ok {
				return oauth2Error(StatusBadRequest, "invalid_grant", "invalid or expired refresh token"), nil
			}
			return cfg.issueToken(ctx, principal, ctx.FormValue("scope"), cfg.RefreshGrant == nil, grant), nil
		default:
			return oauth2Error(StatusBadRequest, "unsupported_grant_type", "unsupported grant_type"), nil
		}
	}
}

func (cfg OAuth2TokenConfig) clientAuthenticated(ctx *Context, clientID, clientSecret string) bool {
	if cfg.ClientAuth == nil {
		return true
	}
	return cfg.ClientAuth(ctx, clientID, clientSecret)
}

func (cfg OAuth2TokenConfig) refreshPrincipal(ctx *Context, token, clientID string) (*Principal, *OAuth2GrantContext, bool, error) {
	if cfg.RefreshGrant != nil {
		principal, err := cfg.RefreshGrant(ctx, token)
		if err != nil || principal == nil {
			return nil, nil, false, nil
		}
		return principal, &OAuth2GrantContext{
			ClientID:     clientID,
			AuthTime:     time.Now(),
			IssueIDToken: cfg.IDToken != nil && containsString(principal.Scopes, "openid"),
		}, true, nil
	}
	record, ok, err := refreshTokenGet(ctx.Context(), cfg.RefreshTokens, token)
	if err != nil {
		return nil, nil, false, wrapSharedStateError(err)
	}
	if !ok {
		return nil, nil, false, nil
	}
	if clientID != "" && record.ClientID != "" && clientID != record.ClientID {
		return nil, nil, false, nil
	}
	// Rotação: um refresh token só pode ser usado uma vez.
	if err := refreshTokenDelete(ctx.Context(), cfg.RefreshTokens, token); err != nil {
		return nil, nil, false, wrapSharedStateError(err)
	}
	principal := &Principal{
		Subject:    record.Subject,
		Name:       record.Name,
		Scopes:     append([]string(nil), record.Scopes...),
		Attributes: cloneAnyMap(record.Attributes),
	}
	grant := &OAuth2GrantContext{
		ClientID:     firstNonEmpty(clientID, record.ClientID),
		Nonce:        record.Nonce,
		AuthTime:     record.AuthTime,
		IssueIDToken: cfg.IDToken != nil && containsString(record.Scopes, "openid"),
	}
	return principal, grant, true, nil
}

func (cfg OAuth2TokenConfig) issueToken(ctx *Context, principal *Principal, requestedScope string, allowRefresh bool, grant *OAuth2GrantContext) JSONResponse {
	scopes, ok := resolveOAuth2Scopes(splitOAuth2Scopes(requestedScope), principal.Scopes, cfg.Scopes)
	if !ok {
		return oauth2Error(StatusBadRequest, "invalid_scope", "requested scope is not allowed")
	}

	now := time.Now()
	tokenID, err := newOpaqueToken()
	if err != nil {
		return oauth2Error(StatusInternalServerError, "server_error", "could not issue access token")
	}
	extra := make(map[string]any, len(principal.Attributes)+3)
	for key, value := range principal.Attributes {
		extra[key] = value
	}
	extra["token_use"] = "access"
	if grant != nil && grant.ClientID != "" {
		extra["client_id"] = grant.ClientID
	}

	claims := JWTClaims{
		Subject:   principal.Subject,
		Name:      principal.Name,
		Scopes:    scopes,
		Issuer:    cfg.JWT.Issuer,
		Audience:  append([]string(nil), cfg.JWT.Audience...),
		ExpiresAt: now.Add(cfg.AccessTokenTTL).Unix(),
		IssuedAt:  now.Unix(),
		JWTID:     tokenID,
		Extra:     extra,
	}
	accessToken, err := SignJWT(claims, cfg.JWT)
	if err != nil {
		return oauth2Error(StatusInternalServerError, "server_error", "could not issue access token")
	}

	response := OAuth2TokenResponse{
		AccessToken: accessToken,
		TokenType:   "Bearer",
		ExpiresIn:   int(cfg.AccessTokenTTL.Seconds()),
		Scope:       strings.Join(scopes, " "),
	}
	if cfg.IDToken != nil && grant != nil && grant.IssueIDToken && grant.ClientID != "" {
		idToken, err := cfg.issueIDToken(ctx, principal, scopes, grant)
		if err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "could not issue ID token")
		}
		response.IDToken = idToken
	}
	if allowRefresh && cfg.RefreshTokenTTL > 0 {
		refreshToken, err := newOpaqueToken()
		if err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "could not issue refresh token")
		}
		record := OAuth2RefreshToken{
			Token:      refreshToken,
			Subject:    principal.Subject,
			Name:       principal.Name,
			Scopes:     append([]string(nil), scopes...),
			ExpiresAt:  now.Add(cfg.RefreshTokenTTL),
			ClientID:   grantClientID(grant),
			AuthTime:   grantAuthTime(grant, now),
			Nonce:      grantNonce(grant),
			Attributes: cloneAnyMap(principal.Attributes),
		}
		if err := refreshTokenSave(ctx.Context(), cfg.RefreshTokens, record); err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "could not persist refresh token")
		}
		response.RefreshToken = refreshToken
	}
	return NewJSONResponse(response, StatusOK)
}

func (cfg OAuth2TokenConfig) issueIDToken(ctx *Context, principal *Principal, scopes []string, grant *OAuth2GrantContext) (string, error) {
	idCfg := cfg.IDToken.JWT
	if idCfg.Issuer == "" {
		idCfg.Issuer = cfg.JWT.Issuer
	}
	ttl := cfg.IDToken.TTL
	if ttl <= 0 {
		ttl = cfg.AccessTokenTTL
	}
	now := time.Now()
	authTime := grant.AuthTime
	if authTime.IsZero() {
		authTime = now
	}
	tokenID, err := newOpaqueToken()
	if err != nil {
		return "", err
	}
	extra := map[string]any{
		"auth_time": authTime.Unix(),
		"token_use": "id",
	}
	if grant.Nonce != "" {
		extra["nonce"] = grant.Nonce
	}
	if cfg.IDToken.Claims != nil {
		for key, value := range cfg.IDToken.Claims(ctx, principal, scopes, grant) {
			if _, reserved := extra[key]; reserved {
				continue
			}
			extra[key] = value
		}
	}
	claims := JWTClaims{
		Subject:   principal.Subject,
		Issuer:    idCfg.Issuer,
		Audience:  []string{grant.ClientID},
		ExpiresAt: now.Add(ttl).Unix(),
		IssuedAt:  now.Unix(),
		JWTID:     tokenID,
		Name:      principal.Name,
		Extra:     extra,
	}
	return SignJWT(claims, idCfg)
}

func grantClientID(grant *OAuth2GrantContext) string {
	if grant == nil {
		return ""
	}
	return grant.ClientID
}

func grantNonce(grant *OAuth2GrantContext) string {
	if grant == nil {
		return ""
	}
	return grant.Nonce
}

func grantAuthTime(grant *OAuth2GrantContext, fallback time.Time) time.Time {
	if grant == nil || grant.AuthTime.IsZero() {
		return fallback
	}
	return grant.AuthTime
}

func oauth2Error(status int, code, description string) JSONResponse {
	body := map[string]string{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	return NewJSONResponse(body, status)
}

func oauth2ClientCredentials(ctx *Context) (clientID, clientSecret string, ok bool) {
	if kind, encoded, found := parseAuthorization(ctx.Header("Authorization")); found && strings.EqualFold(kind, "Basic") {
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		if err != nil {
			return "", "", false
		}
		id, secret, found := strings.Cut(string(decoded), ":")
		if !found {
			return "", "", false
		}
		return oauth2Unescape(id), oauth2Unescape(secret), true
	}
	id := ctx.FormValue("client_id")
	secret := ctx.FormValue("client_secret")
	if id == "" && secret == "" {
		return "", "", false
	}
	return id, secret, true
}

// oauth2Unescape aceita credenciais Basic codificadas ou enviadas literalmente.
func oauth2Unescape(value string) string {
	if decoded, err := url.QueryUnescape(value); err == nil {
		return decoded
	}
	return value
}

func splitOAuth2Scopes(raw string) []string {
	return strings.Fields(raw)
}

func resolveOAuth2Scopes(requested, principalScopes, allowed []string) ([]string, bool) {
	base := requested
	if len(base) == 0 {
		base = principalScopes
	}
	if len(base) == 0 {
		base = allowed
	}
	for _, scope := range base {
		if len(allowed) > 0 && !containsString(allowed, scope) {
			return nil, false
		}
		if len(principalScopes) > 0 && !containsString(principalScopes, scope) {
			return nil, false
		}
	}
	seen := make(map[string]bool, len(base))
	out := make([]string, 0, len(base))
	for _, scope := range base {
		if scope == "" || seen[scope] {
			continue
		}
		seen[scope] = true
		out = append(out, scope)
	}
	return out, true
}

func newOpaqueToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

func cloneAnyMap(in map[string]any) map[string]any {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]any, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}
