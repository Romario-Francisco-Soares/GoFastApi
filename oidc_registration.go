package gofast

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// OIDCClientRegistrar é implementado por stores que aceitam registro dinâmico
// de clientes (RFC 7591).
type OIDCClientRegistrar interface {
	RegisterClient(client OIDCClient) error
}

// OIDCClientDeleter é implementado por stores que permitem remover clientes
// registrados dinamicamente (RFC 7592).
type OIDCClientDeleter interface {
	DeleteClient(clientID string) error
}

// OIDCRegistrationConfig habilita o registro dinâmico de clientes. Um valor
// não nil em OIDCProviderConfig.Registration ativa o endpoint.
type OIDCRegistrationConfig struct {
	// InitialAccessToken exige Authorization: Bearer <token> no registro.
	InitialAccessToken string
	// AllowPublicClients permite token_endpoint_auth_method="none".
	AllowPublicClients bool
	// AllowedRedirectSchemes padrão é ["https"]. HTTP em loopback é sempre
	// aceito; AllowInsecureHTTP libera HTTP para outros hosts.
	AllowedRedirectSchemes []string
	// AllowInsecureHTTP permite redirect_uri http para hosts não loopback.
	AllowInsecureHTTP bool
	// DefaultScopes é usado quando o cliente não informa scope.
	DefaultScopes []string
	// ClientSecretTTL define a expiração do segredo; 0 não expira.
	ClientSecretTTL time.Duration
}

// OIDCClientRegistrationRequest é o corpo de POST /register (RFC 7591).
type OIDCClientRegistrationRequest struct {
	RedirectURIs            []string `json:"redirect_uris"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	GrantTypes              []string `json:"grant_types,omitempty"`
	ResponseTypes           []string `json:"response_types,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	Scope                   string   `json:"scope,omitempty"`
}

// OIDCClientRegistrationResponse é a resposta de registro/gerenciamento.
type OIDCClientRegistrationResponse struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	ClientIDIssuedAt        int64    `json:"client_id_issued_at"`
	ClientSecretExpiresAt   int64    `json:"client_secret_expires_at"`
	ClientName              string   `json:"client_name,omitempty"`
	RedirectURIs            []string `json:"redirect_uris"`
	GrantTypes              []string `json:"grant_types"`
	ResponseTypes           []string `json:"response_types"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	Scope                   string   `json:"scope,omitempty"`
	RegistrationAccessToken string   `json:"registration_access_token,omitempty"`
	RegistrationClientURI   string   `json:"registration_client_uri,omitempty"`
}

// RegistrationHandler retorna o handler POST /register (RFC 7591).
func (p *OIDCProvider) RegistrationHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		cfg := p.cfg.Registration
		if cfg == nil {
			return oauth2Error(StatusNotFound, "not_found", "dynamic client registration is disabled"), nil
		}
		if ctx.Method() != http.MethodPost {
			ctx.SetHeader("Allow", http.MethodPost)
			return oauth2Error(StatusMethodNotAllowed, "invalid_request", "POST is required"), nil
		}
		if cfg.InitialAccessToken != "" {
			kind, token, ok := parseAuthorization(ctx.Header("Authorization"))
			if !ok || !strings.EqualFold(kind, "Bearer") ||
				subtle.ConstantTimeCompare([]byte(token), []byte(cfg.InitialAccessToken)) != 1 {
				ctx.SetHeader("WWW-Authenticate", `Bearer realm="registration"`)
				return oauth2Error(StatusUnauthorized, "invalid_token", "invalid initial access token"), nil
			}
		}
		const maxRegistrationBody = 64 << 10
		body, err := io.ReadAll(io.LimitReader(ctx.Request().Body, maxRegistrationBody+1))
		if err != nil {
			return oauth2Error(StatusBadRequest, "invalid_client_metadata", "could not read request body"), nil
		}
		if len(body) > maxRegistrationBody {
			return oauth2Error(http.StatusRequestEntityTooLarge, "invalid_client_metadata", "request body is too large"), nil
		}
		var request OIDCClientRegistrationRequest
		if err := json.Unmarshal(body, &request); err != nil {
			return oauth2Error(StatusBadRequest, "invalid_client_metadata", "invalid JSON body"), nil
		}
		client, response, err := p.buildRegisteredClient(request)
		if err != nil {
			return oauth2Error(StatusBadRequest, "invalid_client_metadata", err.Error()), nil
		}
		registrar, ok := p.clients.(OIDCClientRegistrar)
		if !ok {
			return oauth2Error(StatusInternalServerError, "server_error", "client store does not support registration"), nil
		}
		if err := registrar.RegisterClient(client); err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "could not persist client"), nil
		}
		return NewJSONResponse(response, StatusCreated), nil
	}
}

// RegistrationManagementHandler retorna o handler GET/DELETE /register/{client_id}
// (RFC 7592), protegido pelo registration_access_token.
func (p *OIDCProvider) RegistrationManagementHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		if p.cfg.Registration == nil {
			return oauth2Error(StatusNotFound, "not_found", "dynamic client registration is disabled"), nil
		}
		clientID := ctx.Param("client_id")
		if clientID == "" {
			return oauth2Error(StatusBadRequest, "invalid_request", "client_id is required"), nil
		}
		client, ok := p.clients.Client(clientID)
		if !ok {
			return oauth2Error(StatusNotFound, "not_found", "unknown client"), nil
		}
		if !validRegistrationToken(ctx, client.RegistrationAccessToken) {
			ctx.SetHeader("WWW-Authenticate", `Bearer realm="registration"`)
			return oauth2Error(StatusUnauthorized, "invalid_token", "invalid registration access token"), nil
		}
		switch ctx.Method() {
		case http.MethodGet:
			return OK(p.registrationResponse(*client)), nil
		case http.MethodDelete:
			deleter, ok := p.clients.(OIDCClientDeleter)
			if !ok {
				return oauth2Error(StatusInternalServerError, "server_error", "client store does not support deletion"), nil
			}
			if err := deleter.DeleteClient(clientID); err != nil {
				return oauth2Error(StatusInternalServerError, "server_error", "could not delete client"), nil
			}
			return NewEmptyResponse(), nil
		default:
			ctx.SetHeader("Allow", http.MethodGet+", "+http.MethodDelete)
			return oauth2Error(StatusMethodNotAllowed, "invalid_request", "method not allowed"), nil
		}
	}
}

func (p *OIDCProvider) buildRegisteredClient(request OIDCClientRegistrationRequest) (OIDCClient, OIDCClientRegistrationResponse, error) {
	var zero OIDCClientRegistrationResponse
	cfg := p.cfg.Registration
	if cfg == nil {
		return OIDCClient{}, zero, errors.New("registration is disabled")
	}
	if len(request.RedirectURIs) == 0 {
		return OIDCClient{}, zero, errors.New("redirect_uris is required")
	}
	redirects := make([]string, 0, len(request.RedirectURIs))
	for _, uri := range request.RedirectURIs {
		uri = strings.TrimSpace(uri)
		if err := p.validateRegistrationRedirect(uri); err != nil {
			return OIDCClient{}, zero, err
		}
		redirects = append(redirects, uri)
	}

	authMethod := strings.ToLower(strings.TrimSpace(request.TokenEndpointAuthMethod))
	if authMethod == "" {
		authMethod = "client_secret_basic"
	}
	switch authMethod {
	case "client_secret_basic", "client_secret_post":
	case "none":
		if !cfg.AllowPublicClients {
			return OIDCClient{}, zero, errors.New("public clients are not allowed")
		}
	default:
		return OIDCClient{}, zero, fmt.Errorf("unsupported token_endpoint_auth_method %q", authMethod)
	}

	grantTypes := append([]string(nil), request.GrantTypes...)
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code"}
	}
	for _, grant := range grantTypes {
		if grant != "authorization_code" && grant != "refresh_token" {
			return OIDCClient{}, zero, fmt.Errorf("unsupported grant_type %q", grant)
		}
	}
	responseTypes := append([]string(nil), request.ResponseTypes...)
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	for _, responseType := range responseTypes {
		if responseType != "code" {
			return OIDCClient{}, zero, fmt.Errorf("unsupported response_type %q", responseType)
		}
	}

	scopes := splitOAuth2Scopes(request.Scope)
	if len(scopes) == 0 {
		scopes = append([]string(nil), cfg.DefaultScopes...)
	}
	if len(scopes) == 0 {
		scopes = append([]string(nil), p.scopes...)
	}
	for _, scope := range scopes {
		if !containsString(p.scopes, scope) {
			return OIDCClient{}, zero, fmt.Errorf("scope %q is not allowed", scope)
		}
	}

	clientID, err := newOpaqueToken()
	if err != nil {
		return OIDCClient{}, zero, err
	}
	now := time.Now()
	client := OIDCClient{
		ID:                      clientID,
		Name:                    strings.TrimSpace(request.ClientName),
		RedirectURIs:            redirects,
		Scopes:                  scopes,
		Public:                  authMethod == "none",
		ClientIDIssuedAt:        now.Unix(),
		TokenEndpointAuthMethod: authMethod,
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
	}
	if !client.Public {
		secret, err := newOpaqueToken()
		if err != nil {
			return OIDCClient{}, zero, err
		}
		client.Secret = secret
		if cfg.ClientSecretTTL > 0 {
			client.ClientSecretExpiresAt = now.Add(cfg.ClientSecretTTL).Unix()
		}
	}
	registrationToken, err := newOpaqueToken()
	if err != nil {
		return OIDCClient{}, zero, err
	}
	client.RegistrationAccessToken = registrationToken
	client.RegistrationClientURI = p.registrationClientURI(clientID)

	return client, p.registrationResponse(client), nil
}

func (p *OIDCProvider) registrationResponse(client OIDCClient) OIDCClientRegistrationResponse {
	grantTypes := append([]string(nil), client.GrantTypes...)
	if len(grantTypes) == 0 {
		grantTypes = []string{"authorization_code"}
	}
	responseTypes := append([]string(nil), client.ResponseTypes...)
	if len(responseTypes) == 0 {
		responseTypes = []string{"code"}
	}
	authMethod := client.TokenEndpointAuthMethod
	if authMethod == "" {
		if client.Public {
			authMethod = "none"
		} else {
			authMethod = "client_secret_basic"
		}
	}
	return OIDCClientRegistrationResponse{
		ClientID:                client.ID,
		ClientSecret:            client.Secret,
		ClientIDIssuedAt:        client.ClientIDIssuedAt,
		ClientSecretExpiresAt:   client.ClientSecretExpiresAt,
		ClientName:              client.Name,
		RedirectURIs:            append([]string(nil), client.RedirectURIs...),
		GrantTypes:              grantTypes,
		ResponseTypes:           responseTypes,
		TokenEndpointAuthMethod: authMethod,
		Scope:                   strings.Join(client.Scopes, " "),
		RegistrationAccessToken: client.RegistrationAccessToken,
		RegistrationClientURI:   client.RegistrationClientURI,
	}
}

func (p *OIDCProvider) validateRegistrationRedirect(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("invalid redirect_uri %q", raw)
	}
	if !parsed.IsAbs() || parsed.Host == "" {
		return fmt.Errorf("redirect_uri %q must be absolute", raw)
	}
	if parsed.Fragment != "" {
		return fmt.Errorf("redirect_uri %q must not contain a fragment", raw)
	}
	if parsed.User != nil {
		return fmt.Errorf("redirect_uri %q must not contain user info", raw)
	}
	scheme := strings.ToLower(parsed.Scheme)
	allowed := p.cfg.Registration.AllowedRedirectSchemes
	if len(allowed) == 0 {
		allowed = []string{"https"}
	}
	for _, candidate := range allowed {
		if strings.EqualFold(scheme, candidate) {
			return nil
		}
	}
	if scheme == "http" && (p.cfg.Registration.AllowInsecureHTTP || isLoopbackHost(parsed.Hostname())) {
		return nil
	}
	return fmt.Errorf("redirect_uri scheme %q is not allowed", scheme)
}

func (p *OIDCProvider) registrationClientURI(clientID string) string {
	base := p.cfg.RegistrationEndpoint
	if base == "" {
		base = strings.TrimSuffix(p.issuer, "/") + "/register"
	}
	return strings.TrimSuffix(base, "/") + "/" + url.PathEscape(clientID)
}

func validRegistrationToken(ctx *Context, expected string) bool {
	if expected == "" {
		return false
	}
	kind, token, ok := parseAuthorization(ctx.Header("Authorization"))
	if !ok || !strings.EqualFold(kind, "Bearer") {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(expected)) == 1
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
