package gofast

import (
	"context"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// JSONWebKey representa uma chave pública no formato JWK (RFC 7517). Apenas
// chaves RSA são suportadas para validação de JWT RS*.
type JSONWebKey struct {
	Kty string `json:"kty"`
	Use string `json:"use,omitempty"`
	Kid string `json:"kid,omitempty"`
	Alg string `json:"alg,omitempty"`
	N   string `json:"n"`
	E   string `json:"e"`
}

// JSONWebKeySet é o documento JWKS exposto em jwks_uri.
type JSONWebKeySet struct {
	Keys []JSONWebKey `json:"keys"`
}

// RSAJSONWebKey converte uma chave pública RSA em JWK. kid e alg são opcionais.
func RSAJSONWebKey(publicKey *rsa.PublicKey, kid, alg string) JSONWebKey {
	if publicKey == nil {
		return JSONWebKey{}
	}
	return JSONWebKey{
		Kty: "RSA",
		Use: "sig",
		Kid: kid,
		Alg: alg,
		N:   base64.RawURLEncoding.EncodeToString(publicKey.N.Bytes()),
		E:   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(publicKey.E)).Bytes()),
	}
}

// NewJSONWebKeySet cria um JWKS a partir das chaves informadas.
func NewJSONWebKeySet(keys ...JSONWebKey) JSONWebKeySet {
	out := JSONWebKeySet{Keys: make([]JSONWebKey, 0, len(keys))}
	for _, key := range keys {
		if key.Kty == "" {
			continue
		}
		out.Keys = append(out.Keys, key)
	}
	return out
}

// PublicKey resolve a chave pública RSA correspondente ao kid. Quando kid é
// vazio e existe exatamente uma chave, ela é retornada.
func (s JSONWebKeySet) PublicKey(kid string) (*rsa.PublicKey, error) {
	if len(s.Keys) == 0 {
		return nil, errors.New("jwks: empty key set")
	}
	if kid == "" {
		if len(s.Keys) != 1 {
			return nil, errors.New("jwks: kid is required when the key set has multiple keys")
		}
		return s.Keys[0].PublicKey()
	}
	for _, key := range s.Keys {
		if key.Kid == kid {
			return key.PublicKey()
		}
	}
	return nil, fmt.Errorf("jwks: no key for kid %q", kid)
}

// PublicKey converte o JWK em uma chave pública RSA.
func (k JSONWebKey) PublicKey() (*rsa.PublicKey, error) {
	if !strings.EqualFold(k.Kty, "RSA") {
		return nil, fmt.Errorf("jwks: unsupported key type %q", k.Kty)
	}
	nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
	if err != nil {
		return nil, fmt.Errorf("jwks: invalid modulus: %w", err)
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
	if err != nil {
		return nil, fmt.Errorf("jwks: invalid exponent: %w", err)
	}
	if len(nBytes) == 0 || len(eBytes) == 0 {
		return nil, errors.New("jwks: invalid RSA key")
	}
	exponent := new(big.Int).SetBytes(eBytes)
	if !exponent.IsInt64() || exponent.Int64() <= 1 {
		return nil, errors.New("jwks: invalid RSA exponent")
	}
	return &rsa.PublicKey{
		N: new(big.Int).SetBytes(nBytes),
		E: int(exponent.Int64()),
	}, nil
}

// JWKSHandler expõe um JSONWebKeySet como rota HTTP.
func JWKSHandler(set JSONWebKeySet) func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "public, max-age=3600")
		return OK(set), nil
	}
}

// JWKSProvider busca e mantém em cache um JWKS remoto. Ele implementa a
// resolução de chaves usada por JWTConfig.KeyFunc.
type JWKSProvider struct {
	URL      string
	Client   *http.Client
	CacheTTL time.Duration

	mu        sync.Mutex
	keys      JSONWebKeySet
	fetchedAt time.Time
}

// NewJWKSProvider cria um provedor JWKS para a URL informada.
func NewJWKSProvider(url string) *JWKSProvider {
	return &JWKSProvider{URL: url, CacheTTL: 5 * time.Minute}
}

// Keys retorna o JWKS, usando o cache quando ainda válido.
func (p *JWKSProvider) Keys(ctx context.Context) (JSONWebKeySet, error) {
	if p == nil || p.URL == "" {
		return JSONWebKeySet{}, errors.New("jwks: URL is required")
	}
	ttl := p.CacheTTL
	if ttl <= 0 {
		ttl = 5 * time.Minute
	}

	p.mu.Lock()
	if len(p.keys.Keys) > 0 && time.Since(p.fetchedAt) < ttl {
		keys := p.keys
		p.mu.Unlock()
		return keys, nil
	}
	p.mu.Unlock()

	client := p.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.URL, nil)
	if err != nil {
		return JSONWebKeySet{}, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return JSONWebKeySet{}, fmt.Errorf("jwks: fetch failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return JSONWebKeySet{}, fmt.Errorf("jwks: fetch returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var set JSONWebKeySet
	if err := json.NewDecoder(resp.Body).Decode(&set); err != nil {
		return JSONWebKeySet{}, fmt.Errorf("jwks: invalid document: %w", err)
	}
	if len(set.Keys) == 0 {
		return JSONWebKeySet{}, errors.New("jwks: document has no keys")
	}

	p.mu.Lock()
	p.keys = set
	p.fetchedAt = time.Now()
	p.mu.Unlock()
	return set, nil
}

// PublicKey resolve uma chave pública do JWKS pelo kid.
func (p *JWKSProvider) PublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	set, err := p.Keys(ctx)
	if err != nil {
		return nil, err
	}
	return set.PublicKey(kid)
}

// KeyFunc adapta o provedor para JWTConfig.KeyFunc. A busca usa um timeout de
// 10 segundos para não bloquear indefinidamente a validação do token.
func (p *JWKSProvider) KeyFunc() func(JWTAlgorithm, string) (*rsa.PublicKey, error) {
	return func(_ JWTAlgorithm, kid string) (*rsa.PublicKey, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return p.PublicKey(ctx, kid)
	}
}

// OIDCDiscovery descreve o documento de descoberta OpenID Connect.
type OIDCDiscovery struct {
	Issuer                            string   `json:"issuer"`
	AuthorizationEndpoint             string   `json:"authorization_endpoint,omitempty"`
	TokenEndpoint                     string   `json:"token_endpoint,omitempty"`
	UserinfoEndpoint                  string   `json:"userinfo_endpoint,omitempty"`
	JWKSURI                           string   `json:"jwks_uri"`
	RegistrationEndpoint              string   `json:"registration_endpoint,omitempty"`
	RevocationEndpoint                string   `json:"revocation_endpoint,omitempty"`
	IntrospectionEndpoint             string   `json:"introspection_endpoint,omitempty"`
	ScopesSupported                   []string `json:"scopes_supported,omitempty"`
	ResponseTypesSupported            []string `json:"response_types_supported"`
	SubjectTypesSupported             []string `json:"subject_types_supported"`
	IDTokenSigningAlgValuesSupported  []string `json:"id_token_signing_alg_values_supported"`
	TokenEndpointAuthMethodsSupported []string `json:"token_endpoint_auth_methods_supported,omitempty"`
	ClaimsSupported                   []string `json:"claims_supported,omitempty"`
	CodeChallengeMethodsSupported     []string `json:"code_challenge_methods_supported,omitempty"`
	GrantTypesSupported               []string `json:"grant_types_supported,omitempty"`
}

// OIDCDiscoveryConfig configura o documento de descoberta emitido pela
// aplicação. Os campos de capabilities recebem padrões seguros quando vazios.
type OIDCDiscoveryConfig struct {
	Issuer                        string
	AuthorizationEndpoint         string
	TokenEndpoint                 string
	JWKSURI                       string
	UserinfoEndpoint              string
	RegistrationEndpoint          string
	RevocationEndpoint            string
	IntrospectionEndpoint         string
	ScopesSupported               []string
	SigningAlgorithms             []string
	ClaimsSupported               []string
	CodeChallengeMethodsSupported []string
	GrantTypesSupported           []string
	TokenEndpointAuthMethods      []string
}

// Document monta o documento de descoberta com os valores padrão.
func (c OIDCDiscoveryConfig) Document() OIDCDiscovery {
	doc := OIDCDiscovery{
		Issuer:                            c.Issuer,
		AuthorizationEndpoint:             c.AuthorizationEndpoint,
		TokenEndpoint:                     c.TokenEndpoint,
		UserinfoEndpoint:                  c.UserinfoEndpoint,
		JWKSURI:                           c.JWKSURI,
		RegistrationEndpoint:              c.RegistrationEndpoint,
		RevocationEndpoint:                c.RevocationEndpoint,
		IntrospectionEndpoint:             c.IntrospectionEndpoint,
		ScopesSupported:                   append([]string(nil), c.ScopesSupported...),
		ResponseTypesSupported:            []string{"code"},
		SubjectTypesSupported:             []string{"public"},
		IDTokenSigningAlgValuesSupported:  []string{"RS256"},
		ClaimsSupported:                   append([]string(nil), c.ClaimsSupported...),
		CodeChallengeMethodsSupported:     append([]string(nil), c.CodeChallengeMethodsSupported...),
		GrantTypesSupported:               append([]string(nil), c.GrantTypesSupported...),
		TokenEndpointAuthMethodsSupported: append([]string(nil), c.TokenEndpointAuthMethods...),
	}
	if len(doc.TokenEndpointAuthMethodsSupported) == 0 {
		doc.TokenEndpointAuthMethodsSupported = []string{"client_secret_basic", "client_secret_post"}
	}
	if len(c.SigningAlgorithms) > 0 {
		doc.IDTokenSigningAlgValuesSupported = append([]string(nil), c.SigningAlgorithms...)
	}
	return doc
}

// OIDCDiscoveryEndpoint expõe o documento de descoberta OpenID Connect.
func OIDCDiscoveryEndpoint(cfg OIDCDiscoveryConfig) func(*Context) (any, error) {
	doc := cfg.Document()
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "public, max-age=3600")
		return OK(doc), nil
	}
}

// OIDCDiscoveryURL devolve a URL padrão de descoberta para um issuer.
func OIDCDiscoveryURL(issuer string) string {
	return strings.TrimSuffix(issuer, "/") + "/.well-known/openid-configuration"
}

// FetchOIDCDiscovery busca e valida o documento de descoberta de um issuer.
func FetchOIDCDiscovery(ctx context.Context, issuer string, client *http.Client) (*OIDCDiscovery, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, OIDCDiscoveryURL(issuer), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("oidc: discovery failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("oidc: discovery returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var doc OIDCDiscovery
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return nil, fmt.Errorf("oidc: invalid discovery document: %w", err)
	}
	if doc.Issuer == "" {
		return nil, errors.New("oidc: discovery document is missing issuer")
	}
	if strings.TrimSuffix(doc.Issuer, "/") != strings.TrimSuffix(issuer, "/") {
		return nil, fmt.Errorf("oidc: issuer mismatch: got %q, want %q", doc.Issuer, issuer)
	}
	if doc.JWKSURI == "" {
		return nil, errors.New("oidc: discovery document is missing jwks_uri")
	}
	return &doc, nil
}

// Constantes de PKCE (RFC 7636).
const (
	PKCEPlain = "plain"
	PKCES256  = "S256"
)

// PKCEChallenge calcula o code_challenge a partir de um code_verifier. O método
// vazio equivale a "plain"; "S256" usa SHA-256 em base64url sem padding.
func PKCEChallenge(verifier, method string) (string, error) {
	if !validPKCEVerifier(verifier) {
		return "", errors.New("pkce: code_verifier must have 43 to 128 unreserved characters")
	}
	switch strings.ToUpper(method) {
	case "":
		return verifier, nil
	case "PLAIN":
		return verifier, nil
	case "S256":
		sum := sha256.Sum256([]byte(verifier))
		return base64.RawURLEncoding.EncodeToString(sum[:]), nil
	default:
		return "", fmt.Errorf("pkce: unsupported method %q", method)
	}
}

// VerifyPKCE compara o code_verifier com o code_challenge em tempo constante.
func VerifyPKCE(verifier, challenge, method string) bool {
	expected, err := PKCEChallenge(verifier, method)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(challenge)) == 1
}

func validPKCEVerifier(verifier string) bool {
	if len(verifier) < 43 || len(verifier) > 128 {
		return false
	}
	for _, r := range verifier {
		valid := (r >= 'A' && r <= 'Z') ||
			(r >= 'a' && r <= 'z') ||
			(r >= '0' && r <= '9') ||
			strings.ContainsRune("-._~", r)
		if !valid {
			return false
		}
	}
	return true
}

// OIDCClient descreve um cliente OAuth2/OIDC registrado.
type OIDCClient struct {
	ID           string
	Secret       string
	Name         string
	RedirectURIs []string
	Scopes       []string
	// Public indica um cliente público (sem segredo), que deve usar PKCE.
	Public bool
	// ClientIDIssuedAt é o instante Unix de criação do cliente.
	ClientIDIssuedAt int64
	// ClientSecretExpiresAt é o instante Unix de expiração do segredo; 0 não
	// expira. Preenchido pelo registro dinâmico quando ClientSecretTTL > 0.
	ClientSecretExpiresAt int64
	// TokenEndpointAuthMethod, GrantTypes e ResponseTypes preservam os metadados
	// escolhidos no registro dinâmico.
	TokenEndpointAuthMethod string
	GrantTypes              []string
	ResponseTypes           []string
	// RegistrationAccessToken autoriza leitura/remoção via RFC 7592.
	RegistrationAccessToken string
	// RegistrationClientURI é a URI de gerenciamento publicada ao cliente.
	RegistrationClientURI string
}

// AllowsRedirect informa se a redirect_uri foi registrada exatamente.
func (c OIDCClient) AllowsRedirect(uri string) bool {
	for _, allowed := range c.RedirectURIs {
		if allowed == uri {
			return true
		}
	}
	return false
}

// RequiresPKCE indica se o cliente é público e exige PKCE.
func (c OIDCClient) RequiresPKCE() bool { return c.Public }

// OIDCClientStore resolve clientes registrados por client_id.
type OIDCClientStore interface {
	Client(clientID string) (*OIDCClient, bool)
}

// MemoryOIDCClientStore é um registro de clientes em memória.
type MemoryOIDCClientStore struct {
	mu      sync.RWMutex
	clients map[string]OIDCClient
}

// NewMemoryOIDCClientStore cria um registro com os clientes informados.
func NewMemoryOIDCClientStore(clients ...OIDCClient) *MemoryOIDCClientStore {
	store := &MemoryOIDCClientStore{clients: make(map[string]OIDCClient, len(clients))}
	for _, client := range clients {
		store.Add(client)
	}
	return store
}

// Add registra ou substitui um cliente, guardando cópias das slices.
func (s *MemoryOIDCClientStore) Add(client OIDCClient) {
	if client.ID == "" {
		return
	}
	client.RedirectURIs = append([]string(nil), client.RedirectURIs...)
	client.Scopes = append([]string(nil), client.Scopes...)
	client.GrantTypes = append([]string(nil), client.GrantTypes...)
	client.ResponseTypes = append([]string(nil), client.ResponseTypes...)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clients[client.ID] = client
}

// Client resolve um cliente e devolve uma cópia defensiva.
func (s *MemoryOIDCClientStore) Client(clientID string) (*OIDCClient, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	client, ok := s.clients[clientID]
	if !ok {
		return nil, false
	}
	copied := client
	copied.RedirectURIs = append([]string(nil), client.RedirectURIs...)
	copied.Scopes = append([]string(nil), client.Scopes...)
	copied.GrantTypes = append([]string(nil), client.GrantTypes...)
	copied.ResponseTypes = append([]string(nil), client.ResponseTypes...)
	return &copied, true
}

// RegisterClient implementa OIDCClientRegistrar para registro dinâmico.
func (s *MemoryOIDCClientStore) RegisterClient(client OIDCClient) error {
	if client.ID == "" {
		return errors.New("oidc: client id is required")
	}
	s.Add(client)
	return nil
}

// DeleteClient remove um cliente registrado.
func (s *MemoryOIDCClientStore) DeleteClient(clientID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.clients, clientID)
	return nil
}

// OIDCAuthorizationCode é um código de autorização de uso único.
type OIDCAuthorizationCode struct {
	Code                string
	ClientID            string
	RedirectURI         string
	Scopes              []string
	Subject             string
	Name                string
	Attributes          map[string]any
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	AuthTime            time.Time
	ExpiresAt           time.Time
}

// OIDCAuthorizationCodeStore persiste códigos de autorização. Consume deve ser
// atômico e remover o código (uso único).
type OIDCAuthorizationCodeStore interface {
	Save(code OIDCAuthorizationCode)
	Consume(code string) (OIDCAuthorizationCode, bool)
	Delete(code string)
}

// MemoryOIDCAuthorizationCodeStore é um store em memória para códigos.
type MemoryOIDCAuthorizationCodeStore struct {
	mu    sync.Mutex
	codes map[string]OIDCAuthorizationCode
}

// NewMemoryOIDCAuthorizationCodeStore cria um store em memória.
func NewMemoryOIDCAuthorizationCodeStore() *MemoryOIDCAuthorizationCodeStore {
	return &MemoryOIDCAuthorizationCodeStore{codes: make(map[string]OIDCAuthorizationCode)}
}

// Save armazena um código, removendo entradas expiradas.
func (s *MemoryOIDCAuthorizationCodeStore) Save(code OIDCAuthorizationCode) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for key, value := range s.codes {
		if now.After(value.ExpiresAt) {
			delete(s.codes, key)
		}
	}
	s.codes[code.Code] = code
}

// Consume recupera e remove um código. Códigos expirados são descartados.
func (s *MemoryOIDCAuthorizationCodeStore) Consume(code string) (OIDCAuthorizationCode, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok := s.codes[code]
	if !ok {
		return OIDCAuthorizationCode{}, false
	}
	delete(s.codes, code)
	if time.Now().After(value.ExpiresAt) {
		return OIDCAuthorizationCode{}, false
	}
	return value, true
}

// Delete remove um código.
func (s *MemoryOIDCAuthorizationCodeStore) Delete(code string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.codes, code)
}

// OIDCAuthorizationRequest descreve uma requisição ao authorization endpoint.
type OIDCAuthorizationRequest struct {
	ResponseType        string
	ClientID            string
	RedirectURI         string
	Scopes              []string
	State               string
	Nonce               string
	CodeChallenge       string
	CodeChallengeMethod string
	Prompt              string
	LoginHint           string
	Principal           *Principal
}

// OIDCIDTokenConfig configura a emissão de ID tokens OpenID Connect.
type OIDCIDTokenConfig struct {
	JWT JWTConfig
	// TTL padrão é a validade do access token.
	TTL time.Duration
	// Claims adiciona claims ao ID token. Claims padrão são protegidas.
	Claims func(ctx *Context, principal *Principal, scopes []string, grant *OAuth2GrantContext) map[string]any
}

// OIDCProviderConfig configura um provedor OIDC com authorization code + PKCE.
type OIDCProviderConfig struct {
	Issuer string
	// JWT assina os access tokens.
	JWT JWTConfig
	// IDTokenJWT assina os ID tokens. Quando vazio, usa JWT.
	IDTokenJWT JWTConfig

	AccessTokenTTL       time.Duration
	RefreshTokenTTL      time.Duration
	IDTokenTTL           time.Duration
	AuthorizationCodeTTL time.Duration

	// Scopes padrão é openid, profile e email.
	Scopes  []string
	Clients []OIDCClient
	// ClientStore tem precedência sobre Clients.
	ClientStore        OIDCClientStore
	AuthorizationCodes OIDCAuthorizationCodeStore
	RefreshTokens      OAuth2RefreshTokenStore

	// Metadados publicados em /.well-known/openid-configuration.
	AuthorizationEndpoint string
	TokenEndpoint         string
	UserinfoEndpoint      string
	JWKSURI               string
	RevocationEndpoint    string
	IntrospectionEndpoint string
	JWKS                  JSONWebKeySet
	SigningAlgorithms     []string
	ClaimsSupported       []string

	// Authenticate retorna o principal autenticado na sessão do navegador.
	Authenticate func(ctx *Context) (*Principal, bool)
	// Login trata requisições sem autenticação e normalmente redireciona para
	// uma página de login, preservando returnTo.
	Login func(ctx *Context, returnTo string) (any, error)
	// Consent aprova ou nega a requisição. Quando nil, o consentimento é
	// considerado concedido, a menos que RequireConsent esteja habilitado.
	// A aplicação pode exibir sua própria página.
	Consent func(ctx *Context, req OIDCAuthorizationRequest) (bool, error)
	// RequireConsent ativa a página de consentimento embutida quando Consent é
	// nil. A página é servida pelo próprio AuthorizationHandler e o cliente deve
	// registrar GET e POST no mesmo caminho.
	RequireConsent bool
	// ConsentStore lembra consentimentos aprovados para não reexibir a página.
	ConsentStore OIDCConsentStore
	// ConsentTTL padrão é 30 dias.
	ConsentTTL time.Duration
	// ConsentTitle personaliza o título da página embutida.
	ConsentTitle string
	// Registration habilita POST /register (RFC 7591) quando não nil.
	Registration *OIDCRegistrationConfig
	// RegistrationEndpoint é publicado na descoberta. Padrão:
	// issuer + "/register" quando Registration está habilitado.
	RegistrationEndpoint string
	// UserInfo personaliza a resposta de /userinfo.
	UserInfo func(ctx *Context, principal *Principal, scopes []string) (map[string]any, error)
	// IDTokenClaims adiciona claims customizadas ao ID token.
	IDTokenClaims func(ctx *Context, principal *Principal, scopes []string, grant *OAuth2GrantContext) map[string]any
	// EndpointAuth protege revocation e introspection. Quando nil, os endpoints
	// ficam abertos e devem ser protegidos por middleware.
	EndpointAuth func(ctx *Context) bool
}

// OIDCProvider implementa o fluxo OpenID Connect Authorization Code.
type OIDCProvider struct {
	cfg           OIDCProviderConfig
	issuer        string
	scopes        []string
	clients       OIDCClientStore
	codes         OIDCAuthorizationCodeStore
	refreshTokens OAuth2RefreshTokenStore
	accessTTL     time.Duration
	codeTTL       time.Duration
	consentTTL    time.Duration
	consentTitle  string
	idJWT         JWTConfig
	token         OAuth2TokenConfig

	revokedMu sync.Mutex
	revoked   map[string]time.Time
}

// NewOIDCProvider cria um provedor OIDC. Os endpoints são expostos pelos
// handlers AuthorizationHandler, TokenHandler, UserInfoHandler,
// RevocationHandler, IntrospectionHandler e DiscoveryHandler.
func NewOIDCProvider(cfg OIDCProviderConfig) *OIDCProvider {
	issuer := cfg.Issuer
	if issuer == "" {
		issuer = cfg.JWT.Issuer
	}
	if cfg.JWT.Issuer == "" {
		cfg.JWT.Issuer = issuer
	}
	scopes := append([]string(nil), cfg.Scopes...)
	if len(scopes) == 0 {
		scopes = []string{"openid", "profile", "email"}
	}
	clients := cfg.ClientStore
	if clients == nil {
		clients = NewMemoryOIDCClientStore(cfg.Clients...)
	}
	codes := cfg.AuthorizationCodes
	if codes == nil {
		codes = NewMemoryOIDCAuthorizationCodeStore()
	}
	refreshTokens := cfg.RefreshTokens
	if refreshTokens == nil {
		refreshTokens = NewMemoryRefreshTokenStore()
	}
	accessTTL := cfg.AccessTokenTTL
	if accessTTL <= 0 {
		accessTTL = time.Hour
	}
	codeTTL := cfg.AuthorizationCodeTTL
	if codeTTL <= 0 {
		codeTTL = 5 * time.Minute
	}
	consentTTL := cfg.ConsentTTL
	if consentTTL <= 0 {
		consentTTL = 30 * 24 * time.Hour
	}
	consentTitle := cfg.ConsentTitle
	if consentTitle == "" {
		consentTitle = "Authorization request"
	}
	idTTL := cfg.IDTokenTTL
	if idTTL <= 0 {
		idTTL = accessTTL
	}
	idJWT := cfg.IDTokenJWT
	if idJWT.Algorithm == "" && len(idJWT.Secret) == 0 && idJWT.PrivateKey == nil && idJWT.PublicKey == nil && idJWT.KeyFunc == nil {
		idJWT = cfg.JWT
	}
	if idJWT.Issuer == "" {
		idJWT.Issuer = issuer
	}

	provider := &OIDCProvider{
		cfg:           cfg,
		issuer:        issuer,
		scopes:        scopes,
		clients:       clients,
		codes:         codes,
		refreshTokens: refreshTokens,
		accessTTL:     accessTTL,
		codeTTL:       codeTTL,
		consentTTL:    consentTTL,
		consentTitle:  consentTitle,
		idJWT:         idJWT,
		revoked:       make(map[string]time.Time),
	}
	provider.token = OAuth2TokenConfig{
		JWT:                    cfg.JWT,
		AccessTokenTTL:         accessTTL,
		RefreshTokenTTL:        cfg.RefreshTokenTTL,
		Scopes:                 scopes,
		RefreshTokens:          refreshTokens,
		ClientAuth:             provider.authenticateClient,
		AuthorizationCodeGrant: provider.exchangeAuthorizationCode,
		IDToken: &OIDCIDTokenConfig{
			JWT:    idJWT,
			TTL:    idTTL,
			Claims: cfg.IDTokenClaims,
		},
	}
	return provider
}

// AuthorizationHandler retorna o handler GET /authorize.
func (p *OIDCProvider) AuthorizationHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		ctx.SetHeader("Pragma", "no-cache")
		req, _, errResponse := p.parseAuthorizationRequest(ctx)
		if errResponse != nil {
			return errResponse, nil
		}
		principal, ok := p.currentPrincipal(ctx)
		if !ok {
			if promptContains(req.Prompt, "none") {
				return p.redirectError(req, "login_required", "authentication is required"), nil
			}
			if p.cfg.Login != nil {
				return p.cfg.Login(ctx, ctx.URL())
			}
			return NewJSONResponse(map[string]string{"error": "login_required"}, StatusUnauthorized), nil
		}
		req.Principal = principal
		if p.cfg.Consent != nil {
			approved, err := p.cfg.Consent(ctx, req)
			if err != nil {
				return p.redirectError(req, "server_error", "consent could not be completed"), nil
			}
			if !approved {
				return p.redirectError(req, "access_denied", "the resource owner denied the request"), nil
			}
			if p.cfg.ConsentStore != nil {
				_ = p.cfg.ConsentStore.Grant(ctx.Context(), principal.Subject, req.ClientID, req.Scopes, p.consentTTL)
			}
			return p.issueAuthorizationCode(ctx, req, principal)
		}
		if !p.cfg.RequireConsent {
			return p.issueAuthorizationCode(ctx, req, principal)
		}
		return p.consentOrIssue(ctx, req, principal)
	}
}

// TokenHandler retorna o handler POST /token.
func (p *OIDCProvider) TokenHandler() func(*Context) (any, error) {
	return OAuth2TokenEndpoint(p.token)
}

// UserInfoHandler retorna o handler GET /userinfo protegido por Bearer token.
func (p *OIDCProvider) UserInfoHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		kind, token, ok := parseAuthorization(ctx.Header("Authorization"))
		if !ok || !strings.EqualFold(kind, "Bearer") {
			writeAuthError(ctx.ResponseWriter(), StatusUnauthorized, "bearer token required", `Bearer realm="userinfo"`)
			return nil, nil
		}
		claims, err := p.verifyAccessToken(token)
		if err != nil {
			writeAuthError(ctx.ResponseWriter(), StatusUnauthorized, "invalid access token", `Bearer realm="userinfo", error="invalid_token"`)
			return nil, nil
		}
		principal := &Principal{
			Subject:    claims.Subject,
			Name:       claims.Name,
			Scopes:     append([]string(nil), claims.Scopes...),
			Attributes: cloneAnyMap(claims.Extra),
		}
		info := map[string]any{"sub": claims.Subject}
		if p.cfg.UserInfo != nil {
			custom, err := p.cfg.UserInfo(ctx, principal, claims.Scopes)
			if err != nil {
				return nil, err
			}
			for key, value := range custom {
				info[key] = value
			}
			info["sub"] = claims.Subject
			return OK(info), nil
		}
		if containsString(claims.Scopes, "profile") {
			if claims.Name != "" {
				info["name"] = claims.Name
			}
			for _, key := range []string{"preferred_username", "given_name", "family_name", "middle_name", "nickname", "picture", "website", "gender", "birthdate", "zoneinfo", "locale", "updated_at"} {
				if value, ok := claims.Extra[key]; ok {
					info[key] = value
				}
			}
		}
		if containsString(claims.Scopes, "email") {
			for _, key := range []string{"email", "email_verified"} {
				if value, ok := claims.Extra[key]; ok {
					info[key] = value
				}
			}
		}
		return OK(info), nil
	}
}

// RevocationHandler retorna o handler POST /revoke (RFC 7009).
func (p *OIDCProvider) RevocationHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		if p.cfg.EndpointAuth != nil && !p.cfg.EndpointAuth(ctx) {
			return oauth2Error(StatusUnauthorized, "invalid_client", "client authentication required"), nil
		}
		token := strings.TrimSpace(ctx.FormValue("token"))
		if token == "" {
			return oauth2Error(StatusBadRequest, "invalid_request", "token is required"), nil
		}
		if _, ok, err := refreshTokenGet(ctx.Context(), p.refreshTokens, token); err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "token store unavailable"), nil
		} else if ok {
			if err := refreshTokenDelete(ctx.Context(), p.refreshTokens, token); err != nil {
				return oauth2Error(StatusInternalServerError, "server_error", "token store unavailable"), nil
			}
			return OK(map[string]any{}), nil
		}
		if claims, err := p.verifyAccessToken(token); err == nil {
			p.revoke(claims)
		}
		return OK(map[string]any{}), nil
	}
}

// OAuth2IntrospectionResponse é a resposta de introspecção (RFC 7662).
type OAuth2IntrospectionResponse struct {
	Active    bool     `json:"active"`
	Scope     string   `json:"scope,omitempty"`
	ClientID  string   `json:"client_id,omitempty"`
	Username  string   `json:"username,omitempty"`
	TokenType string   `json:"token_type,omitempty"`
	Exp       int64    `json:"exp,omitempty"`
	Iat       int64    `json:"iat,omitempty"`
	Sub       string   `json:"sub,omitempty"`
	Aud       []string `json:"aud,omitempty"`
	Iss       string   `json:"iss,omitempty"`
	Jti       string   `json:"jti,omitempty"`
}

// IntrospectionHandler retorna o handler POST /introspect (RFC 7662).
func (p *OIDCProvider) IntrospectionHandler() func(*Context) (any, error) {
	return func(ctx *Context) (any, error) {
		ctx.SetHeader("Cache-Control", "no-store")
		if p.cfg.EndpointAuth != nil && !p.cfg.EndpointAuth(ctx) {
			return oauth2Error(StatusUnauthorized, "invalid_client", "client authentication required"), nil
		}
		token := strings.TrimSpace(ctx.FormValue("token"))
		if token == "" {
			return oauth2Error(StatusBadRequest, "invalid_request", "token is required"), nil
		}
		record, ok, err := refreshTokenGet(ctx.Context(), p.refreshTokens, token)
		if err != nil {
			return oauth2Error(StatusInternalServerError, "server_error", "token store unavailable"), nil
		}
		if ok {
			return OK(OAuth2IntrospectionResponse{
				Active:    true,
				Scope:     strings.Join(record.Scopes, " "),
				ClientID:  record.ClientID,
				Username:  record.Name,
				TokenType: "refresh_token",
				Exp:       record.ExpiresAt.Unix(),
				Sub:       record.Subject,
				Iss:       p.issuer,
			}), nil
		}
		claims, err := p.verifyAccessToken(token)
		if err != nil {
			return OK(OAuth2IntrospectionResponse{Active: false}), nil
		}
		return OK(OAuth2IntrospectionResponse{
			Active:    true,
			Scope:     strings.Join(claims.Scopes, " "),
			ClientID:  extraString(claims.Extra, "client_id"),
			Username:  claims.Name,
			TokenType: "Bearer",
			Exp:       claims.ExpiresAt,
			Iat:       claims.IssuedAt,
			Sub:       claims.Subject,
			Aud:       append([]string(nil), claims.Audience...),
			Iss:       claims.Issuer,
			Jti:       claims.JWTID,
		}), nil
	}
}

// DiscoveryConfig monta os metadados do provedor.
func (p *OIDCProvider) DiscoveryConfig() OIDCDiscoveryConfig {
	alg, _ := normalizeJWTAlgorithm(p.cfg.JWT.Algorithm)
	signing := append([]string(nil), p.cfg.SigningAlgorithms...)
	if len(signing) == 0 {
		signing = []string{string(alg)}
	}
	claims := append([]string(nil), p.cfg.ClaimsSupported...)
	if len(claims) == 0 {
		claims = []string{"sub", "iss", "aud", "exp", "iat", "auth_time", "nonce", "name", "email", "email_verified"}
	}
	registrationEndpoint := p.cfg.RegistrationEndpoint
	if registrationEndpoint == "" && p.cfg.Registration != nil {
		registrationEndpoint = strings.TrimSuffix(p.issuer, "/") + "/register"
	}
	return OIDCDiscoveryConfig{
		Issuer:                        p.issuer,
		AuthorizationEndpoint:         p.cfg.AuthorizationEndpoint,
		TokenEndpoint:                 p.cfg.TokenEndpoint,
		UserinfoEndpoint:              p.cfg.UserinfoEndpoint,
		JWKSURI:                       p.cfg.JWKSURI,
		RegistrationEndpoint:          registrationEndpoint,
		RevocationEndpoint:            p.cfg.RevocationEndpoint,
		IntrospectionEndpoint:         p.cfg.IntrospectionEndpoint,
		ScopesSupported:               append([]string(nil), p.scopes...),
		SigningAlgorithms:             signing,
		ClaimsSupported:               claims,
		CodeChallengeMethodsSupported: []string{PKCES256, PKCEPlain},
		GrantTypesSupported:           []string{"authorization_code", "refresh_token"},
		TokenEndpointAuthMethods:      []string{"client_secret_basic", "client_secret_post", "none"},
	}
}

// DiscoveryHandler retorna o handler GET /.well-known/openid-configuration.
func (p *OIDCProvider) DiscoveryHandler() func(*Context) (any, error) {
	return OIDCDiscoveryEndpoint(p.DiscoveryConfig())
}

// JWKSHandler expõe as chaves públicas configuradas no provedor.
func (p *OIDCProvider) JWKSHandler() func(*Context) (any, error) {
	return JWKSHandler(p.cfg.JWKS)
}

// VerifyIDToken valida um ID token e confere audience, nonce e token_use.
func VerifyIDToken(token string, cfg JWTConfig, audience, nonce string) (*JWTClaims, error) {
	if audience != "" {
		cfg.Audience = []string{audience}
	}
	claims, err := ParseJWT(token, cfg)
	if err != nil {
		return nil, err
	}
	if use, _ := claims.Extra["token_use"].(string); use != "" && use != "id" {
		return nil, fmt.Errorf("%w: token is not an ID token", ErrJWTInvalid)
	}
	if nonce != "" {
		got, _ := claims.Extra["nonce"].(string)
		if got != nonce {
			return nil, fmt.Errorf("%w: nonce mismatch", ErrJWTInvalid)
		}
	}
	return claims, nil
}

// VerifyIDToken valida um ID token emitido por este provedor.
func (p *OIDCProvider) VerifyIDToken(token, audience, nonce string) (*JWTClaims, error) {
	return VerifyIDToken(token, p.idJWT, audience, nonce)
}

func (p *OIDCProvider) authenticateClient(_ *Context, clientID, clientSecret string) bool {
	if clientID == "" {
		return false
	}
	client, ok := p.clients.Client(clientID)
	if !ok {
		return false
	}
	if client.Public {
		return clientSecret == ""
	}
	if client.Secret == "" {
		return false
	}
	if client.ClientSecretExpiresAt > 0 && time.Now().Unix() >= client.ClientSecretExpiresAt {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(clientSecret), []byte(client.Secret)) == 1
}

func (p *OIDCProvider) exchangeAuthorizationCode(ctx *Context, req OAuth2AuthorizationCodeRequest) (*Principal, *OAuth2GrantContext, error) {
	if req.Code == "" {
		return nil, nil, errors.New("oidc: authorization code is required")
	}
	record, ok, err := authorizationCodeConsume(ctx.Context(), p.codes, req.Code)
	if err != nil {
		return nil, nil, wrapSharedStateError(err)
	}
	if !ok {
		return nil, nil, errors.New("oidc: invalid or expired authorization code")
	}
	if record.ClientID != req.ClientID {
		return nil, nil, errors.New("oidc: authorization code was not issued to this client")
	}
	if req.RedirectURI == "" || record.RedirectURI != req.RedirectURI {
		return nil, nil, errors.New("oidc: redirect_uri mismatch")
	}
	client, ok := p.clients.Client(record.ClientID)
	if !ok {
		return nil, nil, errors.New("oidc: client is no longer registered")
	}
	if client.RequiresPKCE() || record.CodeChallenge != "" {
		if record.CodeChallenge == "" {
			return nil, nil, errors.New("oidc: code_challenge is required")
		}
		if !VerifyPKCE(req.CodeVerifier, record.CodeChallenge, record.CodeChallengeMethod) {
			return nil, nil, errors.New("oidc: invalid code_verifier")
		}
	}
	principal := &Principal{
		Subject:    record.Subject,
		Name:       record.Name,
		Scopes:     append([]string(nil), record.Scopes...),
		Attributes: cloneAnyMap(record.Attributes),
	}
	grant := &OAuth2GrantContext{
		ClientID:     record.ClientID,
		Nonce:        record.Nonce,
		AuthTime:     record.AuthTime,
		IssueIDToken: containsString(record.Scopes, "openid"),
	}
	return principal, grant, nil
}

func (p *OIDCProvider) currentPrincipal(ctx *Context) (*Principal, bool) {
	if p.cfg.Authenticate != nil {
		principal, ok := p.cfg.Authenticate(ctx)
		return principal, ok && principal != nil
	}
	return PrincipalFromRequest(ctx.Request())
}

func (p *OIDCProvider) parseAuthorizationRequest(ctx *Context) (OIDCAuthorizationRequest, *OIDCClient, any) {
	req := OIDCAuthorizationRequest{
		ResponseType:        strings.TrimSpace(ctx.FormValue("response_type")),
		ClientID:            strings.TrimSpace(ctx.FormValue("client_id")),
		RedirectURI:         strings.TrimSpace(ctx.FormValue("redirect_uri")),
		State:               ctx.FormValue("state"),
		Nonce:               strings.TrimSpace(ctx.FormValue("nonce")),
		CodeChallenge:       strings.TrimSpace(ctx.FormValue("code_challenge")),
		CodeChallengeMethod: strings.TrimSpace(ctx.FormValue("code_challenge_method")),
		Prompt:              strings.TrimSpace(ctx.FormValue("prompt")),
		LoginHint:           strings.TrimSpace(ctx.FormValue("login_hint")),
	}
	req.Scopes = splitOAuth2Scopes(ctx.FormValue("scope"))
	if req.ClientID == "" {
		return req, nil, oauth2Error(StatusBadRequest, "invalid_request", "client_id is required")
	}
	client, ok := p.clients.Client(req.ClientID)
	if !ok {
		return req, nil, oauth2Error(StatusBadRequest, "invalid_client", "unknown client")
	}
	if req.RedirectURI == "" {
		if len(client.RedirectURIs) == 1 {
			req.RedirectURI = client.RedirectURIs[0]
		} else {
			return req, nil, oauth2Error(StatusBadRequest, "invalid_request", "redirect_uri is required")
		}
	}
	if !client.AllowsRedirect(req.RedirectURI) {
		return req, nil, oauth2Error(StatusBadRequest, "invalid_request", "redirect_uri is not registered")
	}
	if req.ResponseType == "" {
		req.ResponseType = "code"
	}
	if req.ResponseType != "code" {
		return req, client, p.redirectError(req, "unsupported_response_type", "only response_type=code is supported")
	}
	if len(req.Scopes) == 0 {
		if len(client.Scopes) > 0 {
			req.Scopes = append([]string(nil), client.Scopes...)
		} else {
			req.Scopes = append([]string(nil), p.scopes...)
		}
	}
	if !p.scopesAllowed(client, req.Scopes) {
		return req, client, p.redirectError(req, "invalid_scope", "requested scope is not allowed")
	}
	if req.CodeChallenge == "" && client.RequiresPKCE() {
		return req, client, p.redirectError(req, "invalid_request", "code_challenge is required for public clients")
	}
	if req.CodeChallenge != "" {
		if req.CodeChallengeMethod == "" {
			req.CodeChallengeMethod = PKCEPlain
		}
		if req.CodeChallengeMethod != PKCES256 && req.CodeChallengeMethod != PKCEPlain {
			return req, client, p.redirectError(req, "invalid_request", "unsupported code_challenge_method")
		}
	}
	return req, client, nil
}

func (p *OIDCProvider) scopesAllowed(client *OIDCClient, scopes []string) bool {
	for _, scope := range scopes {
		if !containsString(p.scopes, scope) {
			return false
		}
		if len(client.Scopes) > 0 && !containsString(client.Scopes, scope) {
			return false
		}
	}
	return true
}

func (p *OIDCProvider) issueAuthorizationCode(ctx *Context, req OIDCAuthorizationRequest, principal *Principal) (any, error) {
	code, err := newOpaqueToken()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	record := OIDCAuthorizationCode{
		Code:                code,
		ClientID:            req.ClientID,
		RedirectURI:         req.RedirectURI,
		Scopes:              append([]string(nil), req.Scopes...),
		Subject:             principal.Subject,
		Name:                principal.Name,
		Attributes:          cloneAnyMap(principal.Attributes),
		Nonce:               req.Nonce,
		CodeChallenge:       req.CodeChallenge,
		CodeChallengeMethod: req.CodeChallengeMethod,
		AuthTime:            now,
		ExpiresAt:           now.Add(p.codeTTL),
	}
	if err := authorizationCodeSave(ctx.Context(), p.codes, record); err != nil {
		return nil, fmt.Errorf("oidc: persist authorization code: %w", err)
	}
	return NewRedirectResponse(oidcRedirectURL(req.RedirectURI, map[string]string{
		"code":  code,
		"state": req.State,
	}), http.StatusFound), nil
}

func (p *OIDCProvider) redirectError(req OIDCAuthorizationRequest, code, description string) *RedirectResponse {
	return NewRedirectResponse(oidcRedirectURL(req.RedirectURI, map[string]string{
		"error":             code,
		"error_description": description,
		"state":             req.State,
	}), http.StatusFound)
}

func (p *OIDCProvider) verifyAccessToken(token string) (*JWTClaims, error) {
	cfg := p.cfg.JWT
	cfg.Audience = nil
	claims, err := ParseJWT(token, cfg)
	if err != nil {
		return nil, err
	}
	if use, _ := claims.Extra["token_use"].(string); use != "" && use != "access" {
		return nil, fmt.Errorf("%w: token is not an access token", ErrJWTInvalid)
	}
	if p.isRevoked(claims) {
		return nil, fmt.Errorf("%w: token revoked", ErrJWTInvalid)
	}
	return claims, nil
}

func (p *OIDCProvider) revoke(claims *JWTClaims) {
	if claims == nil || claims.JWTID == "" {
		return
	}
	expires := time.Unix(claims.ExpiresAt, 0)
	if claims.ExpiresAt == 0 {
		expires = time.Now().Add(time.Hour)
	}
	p.revokedMu.Lock()
	defer p.revokedMu.Unlock()
	now := time.Now()
	for jti, expiry := range p.revoked {
		if now.After(expiry) {
			delete(p.revoked, jti)
		}
	}
	p.revoked[claims.JWTID] = expires
}

func (p *OIDCProvider) isRevoked(claims *JWTClaims) bool {
	if claims == nil || claims.JWTID == "" {
		return false
	}
	p.revokedMu.Lock()
	defer p.revokedMu.Unlock()
	expires, ok := p.revoked[claims.JWTID]
	if !ok {
		return false
	}
	if time.Now().After(expires) {
		delete(p.revoked, claims.JWTID)
		return false
	}
	return true
}

func promptContains(prompt, value string) bool {
	for _, item := range strings.Fields(prompt) {
		if item == value {
			return true
		}
	}
	return false
}

func oidcRedirectURL(base string, params map[string]string) string {
	u, err := url.Parse(base)
	if err != nil {
		return base
	}
	query := u.Query()
	for key, value := range params {
		if value != "" {
			query.Set(key, value)
		}
	}
	u.RawQuery = query.Encode()
	return u.String()
}

func extraString(extra map[string]any, key string) string {
	if extra == nil {
		return ""
	}
	value, _ := extra[key].(string)
	return value
}
