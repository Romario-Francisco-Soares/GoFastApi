package gofast

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"strings"
	"time"
)

// JWTAlgorithm identifica o algoritmo de assinatura de um JWT.
type JWTAlgorithm string

const (
	HS256 JWTAlgorithm = "HS256"
	HS384 JWTAlgorithm = "HS384"
	HS512 JWTAlgorithm = "HS512"
	RS256 JWTAlgorithm = "RS256"
	RS384 JWTAlgorithm = "RS384"
	RS512 JWTAlgorithm = "RS512"
)

// Erros sentinela de validação de JWT.
var (
	ErrJWTInvalid     = errors.New("jwt: invalid token")
	ErrJWTExpired     = errors.New("jwt: token expired")
	ErrJWTNotYetValid = errors.New("jwt: token not yet valid")
	ErrJWTAlgorithm   = errors.New("jwt: unexpected algorithm")
)

// JWTClaims representa as claims padrão do JWT e claims adicionais. Scopes é
// serializado como a claim "scope" (string separada por espaços), compatível
// com OAuth2, e também aceita "scopes" como array na leitura.
type JWTClaims struct {
	Subject   string         `json:"sub,omitempty"`
	Issuer    string         `json:"iss,omitempty"`
	Audience  []string       `json:"aud,omitempty"`
	ExpiresAt int64          `json:"exp,omitempty"`
	NotBefore int64          `json:"nbf,omitempty"`
	IssuedAt  int64          `json:"iat,omitempty"`
	JWTID     string         `json:"jti,omitempty"`
	Name      string         `json:"name,omitempty"`
	Scopes    []string       `json:"-"`
	Extra     map[string]any `json:"-"`
}

// MarshalJSON mescla as claims adicionais com as claims padrão.
func (c JWTClaims) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(c.Extra)+10)
	for key, value := range c.Extra {
		out[key] = value
	}
	if c.Subject != "" {
		out["sub"] = c.Subject
	}
	if c.Issuer != "" {
		out["iss"] = c.Issuer
	}
	if len(c.Audience) == 1 {
		out["aud"] = c.Audience[0]
	} else if len(c.Audience) > 1 {
		out["aud"] = c.Audience
	}
	if c.ExpiresAt != 0 {
		out["exp"] = c.ExpiresAt
	}
	if c.NotBefore != 0 {
		out["nbf"] = c.NotBefore
	}
	if c.IssuedAt != 0 {
		out["iat"] = c.IssuedAt
	}
	if c.JWTID != "" {
		out["jti"] = c.JWTID
	}
	if c.Name != "" {
		out["name"] = c.Name
	}
	if len(c.Scopes) > 0 {
		out["scope"] = strings.Join(c.Scopes, " ")
	}
	return json.Marshal(out)
}

// UnmarshalJSON lê claims padrão e mantém as demais em Extra.
func (c *JWTClaims) UnmarshalJSON(data []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*c = JWTClaims{}
	for key, value := range raw {
		switch key {
		case "sub":
			if err := json.Unmarshal(value, &c.Subject); err != nil {
				return err
			}
		case "iss":
			if err := json.Unmarshal(value, &c.Issuer); err != nil {
				return err
			}
		case "aud":
			var single string
			if err := json.Unmarshal(value, &single); err == nil {
				c.Audience = []string{single}
				continue
			}
			if err := json.Unmarshal(value, &c.Audience); err != nil {
				return err
			}
		case "exp":
			if err := json.Unmarshal(value, &c.ExpiresAt); err != nil {
				return err
			}
		case "nbf":
			if err := json.Unmarshal(value, &c.NotBefore); err != nil {
				return err
			}
		case "iat":
			if err := json.Unmarshal(value, &c.IssuedAt); err != nil {
				return err
			}
		case "jti":
			if err := json.Unmarshal(value, &c.JWTID); err != nil {
				return err
			}
		case "name":
			if err := json.Unmarshal(value, &c.Name); err != nil {
				return err
			}
		case "scope":
			var scope string
			if err := json.Unmarshal(value, &scope); err == nil {
				c.Scopes = strings.Fields(scope)
				continue
			}
			if err := json.Unmarshal(value, &c.Scopes); err != nil {
				return err
			}
		case "scopes":
			if err := json.Unmarshal(value, &c.Scopes); err != nil {
				return err
			}
		default:
			var v any
			if err := json.Unmarshal(value, &v); err != nil {
				return err
			}
			if c.Extra == nil {
				c.Extra = make(map[string]any)
			}
			c.Extra[key] = v
		}
	}
	return nil
}

// JWTConfig configura assinatura e validação de JWT. Para HS* use Secret; para
// RS* use PrivateKey na assinatura e PublicKey (ou PrivateKey) na validação.
// KeyFunc permite resolver a chave pública a partir do kid do header (por
// exemplo, via JWKS) quando PublicKey/PrivateKey não são informados.
type JWTConfig struct {
	Algorithm  JWTAlgorithm
	Secret     []byte
	PrivateKey *rsa.PrivateKey
	PublicKey  *rsa.PublicKey
	KeyID      string
	KeyFunc    func(alg JWTAlgorithm, kid string) (*rsa.PublicKey, error)
	Issuer     string
	Audience   []string
	Leeway     time.Duration
}

// SignJWT assina as claims e retorna um token JWT compacto. Quando IssuedAt é
// zero, o instante atual é preenchido automaticamente. Issuer e Audience das
// claims vazias são preenchidos a partir de cfg, garantindo que o token emitido
// passe na validação de ParseJWT com a mesma configuração. Claims explícitas
// prevalecem.
func SignJWT(claims JWTClaims, cfg JWTConfig) (string, error) {
	alg, err := normalizeJWTAlgorithm(cfg.Algorithm)
	if err != nil {
		return "", err
	}
	if claims.IssuedAt == 0 {
		claims.IssuedAt = time.Now().Unix()
	}
	if claims.Issuer == "" {
		claims.Issuer = cfg.Issuer
	}
	if len(claims.Audience) == 0 && len(cfg.Audience) > 0 {
		claims.Audience = append([]string(nil), cfg.Audience...)
	}
	header := map[string]string{"alg": string(alg), "typ": "JWT"}
	if cfg.KeyID != "" {
		header["kid"] = cfg.KeyID
	}
	headerJSON, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	payloadJSON, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(headerJSON) + "." + base64.RawURLEncoding.EncodeToString(payloadJSON)
	signature, err := signJWTBytes(alg, cfg, []byte(signingInput))
	if err != nil {
		return "", err
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(signature), nil
}

// ParseJWT valida assinatura, algoritmo, expiração, not-before, issuer e
// audience (quando configurados) e retorna as claims.
func ParseJWT(token string, cfg JWTConfig) (*JWTClaims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return nil, fmt.Errorf("%w: malformed token", ErrJWTInvalid)
	}
	headerJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid header encoding", ErrJWTInvalid)
	}
	var header struct {
		Algorithm string `json:"alg"`
		KeyID     string `json:"kid"`
	}
	if err := json.Unmarshal(headerJSON, &header); err != nil {
		return nil, fmt.Errorf("%w: invalid header", ErrJWTInvalid)
	}
	alg := JWTAlgorithm(header.Algorithm)
	expected, err := normalizeJWTAlgorithm(cfg.Algorithm)
	if err != nil {
		return nil, err
	}
	if alg != expected {
		return nil, fmt.Errorf("%w: got %q, want %q", ErrJWTAlgorithm, alg, expected)
	}
	if isRSAAlgorithm(alg) && cfg.PublicKey == nil && cfg.PrivateKey == nil && cfg.KeyFunc != nil {
		key, keyErr := cfg.KeyFunc(alg, header.KeyID)
		if keyErr != nil {
			return nil, fmt.Errorf("%w: key lookup failed: %v", ErrJWTInvalid, keyErr)
		}
		if key == nil {
			return nil, fmt.Errorf("%w: no key for kid %q", ErrJWTInvalid, header.KeyID)
		}
		cfg.PublicKey = key
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid signature encoding", ErrJWTInvalid)
	}
	if err := verifyJWTBytes(alg, cfg, []byte(parts[0]+"."+parts[1]), signature); err != nil {
		return nil, err
	}
	payloadJSON, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("%w: invalid payload encoding", ErrJWTInvalid)
	}
	var claims JWTClaims
	if err := json.Unmarshal(payloadJSON, &claims); err != nil {
		return nil, fmt.Errorf("%w: invalid payload", ErrJWTInvalid)
	}

	now := time.Now()
	if claims.ExpiresAt != 0 && now.After(time.Unix(claims.ExpiresAt, 0).Add(cfg.Leeway)) {
		return nil, ErrJWTExpired
	}
	if claims.NotBefore != 0 && now.Add(cfg.Leeway).Before(time.Unix(claims.NotBefore, 0)) {
		return nil, ErrJWTNotYetValid
	}
	if cfg.Issuer != "" && claims.Issuer != cfg.Issuer {
		return nil, fmt.Errorf("%w: issuer mismatch", ErrJWTInvalid)
	}
	if len(cfg.Audience) > 0 && !jwtAudienceAllowed(claims.Audience, cfg.Audience) {
		return nil, fmt.Errorf("%w: audience mismatch", ErrJWTInvalid)
	}
	return &claims, nil
}

func normalizeJWTAlgorithm(alg JWTAlgorithm) (JWTAlgorithm, error) {
	if alg == "" {
		return HS256, nil
	}
	switch alg {
	case HS256, HS384, HS512, RS256, RS384, RS512:
		return alg, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrJWTAlgorithm, alg)
	}
}

func isRSAAlgorithm(alg JWTAlgorithm) bool {
	return alg == RS256 || alg == RS384 || alg == RS512
}

func jwtHash(alg JWTAlgorithm) (func() hash.Hash, crypto.Hash, error) {
	switch alg {
	case HS256, RS256:
		return sha256.New, crypto.SHA256, nil
	case HS384, RS384:
		return sha512.New384, crypto.SHA384, nil
	case HS512, RS512:
		return sha512.New, crypto.SHA512, nil
	default:
		return nil, 0, fmt.Errorf("%w: %q", ErrJWTAlgorithm, alg)
	}
}

func signJWTBytes(alg JWTAlgorithm, cfg JWTConfig, input []byte) ([]byte, error) {
	hashFunc, cryptoHash, err := jwtHash(alg)
	if err != nil {
		return nil, err
	}
	switch alg {
	case HS256, HS384, HS512:
		if len(cfg.Secret) == 0 {
			return nil, errors.New("jwt: secret required for HMAC signing")
		}
		mac := hmac.New(hashFunc, cfg.Secret)
		_, _ = mac.Write(input)
		return mac.Sum(nil), nil
	default:
		if cfg.PrivateKey == nil {
			return nil, errors.New("jwt: private key required for RSA signing")
		}
		h := hashFunc()
		_, _ = h.Write(input)
		return rsa.SignPKCS1v15(rand.Reader, cfg.PrivateKey, cryptoHash, h.Sum(nil))
	}
}

func verifyJWTBytes(alg JWTAlgorithm, cfg JWTConfig, input, signature []byte) error {
	hashFunc, cryptoHash, err := jwtHash(alg)
	if err != nil {
		return err
	}
	switch alg {
	case HS256, HS384, HS512:
		if len(cfg.Secret) == 0 {
			return errors.New("jwt: secret required for HMAC verification")
		}
		mac := hmac.New(hashFunc, cfg.Secret)
		_, _ = mac.Write(input)
		if !hmac.Equal(mac.Sum(nil), signature) {
			return fmt.Errorf("%w: signature mismatch", ErrJWTInvalid)
		}
		return nil
	default:
		publicKey := cfg.PublicKey
		if publicKey == nil && cfg.PrivateKey != nil {
			publicKey = &cfg.PrivateKey.PublicKey
		}
		if publicKey == nil {
			return errors.New("jwt: public key required for RSA verification")
		}
		h := hashFunc()
		_, _ = h.Write(input)
		if err := rsa.VerifyPKCS1v15(publicKey, cryptoHash, h.Sum(nil), signature); err != nil {
			return fmt.Errorf("%w: signature mismatch", ErrJWTInvalid)
		}
		return nil
	}
}

func jwtAudienceAllowed(actual, expected []string) bool {
	for _, want := range expected {
		for _, got := range actual {
			if got == want {
				return true
			}
		}
	}
	return false
}

type jwtClaimsContextKey struct{}

// JWTClaimsFromRequest recupera as claims validadas pelo middleware JWTAuth.
func JWTClaimsFromRequest(r *http.Request) (*JWTClaims, bool) {
	claims, ok := r.Context().Value(jwtClaimsContextKey{}).(*JWTClaims)
	return claims, ok && claims != nil
}

// Context.JWTClaims permite acessar as claims validadas no handler.
func (c *Context) JWTClaims() (*JWTClaims, bool) { return JWTClaimsFromRequest(c.req) }

// JWTAuthConfig configura o middleware de autenticação JWT.
type JWTAuthConfig struct {
	Config    JWTConfig
	Realm     string
	Principal func(*JWTClaims) *Principal
}

// JWTAuth valida Authorization: Bearer <jwt> e disponibiliza Principal e
// JWTClaims no contexto da requisição.
func JWTAuth(cfg JWTAuthConfig) Middleware {
	if cfg.Realm == "" {
		cfg.Realm = "Bearer"
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			kind, token, ok := parseAuthorization(r.Header.Get("Authorization"))
			if !ok || !strings.EqualFold(kind, "Bearer") {
				writeAuthError(w, http.StatusUnauthorized, "bearer token required", `Bearer realm="`+cfg.Realm+`"`)
				return
			}
			claims, err := ParseJWT(token, cfg.Config)
			if err != nil {
				challenge := `Bearer realm="` + cfg.Realm + `", error="invalid_token"`
				if errors.Is(err, ErrJWTExpired) {
					challenge += `, error_description="token expired"`
				}
				writeAuthError(w, http.StatusUnauthorized, "invalid bearer token", challenge)
				return
			}
			principal := jwtClaimsPrincipal(claims)
			if cfg.Principal != nil {
				principal = cfg.Principal(claims)
			}
			if principal == nil {
				principal = &Principal{Subject: claims.Subject}
			}
			ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
			ctx = context.WithValue(ctx, jwtClaimsContextKey{}, claims)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func jwtClaimsPrincipal(claims *JWTClaims) *Principal {
	attributes := make(map[string]any, len(claims.Extra)+4)
	for key, value := range claims.Extra {
		attributes[key] = value
	}
	if claims.Issuer != "" {
		attributes["iss"] = claims.Issuer
	}
	if claims.ExpiresAt != 0 {
		attributes["exp"] = claims.ExpiresAt
	}
	if len(claims.Audience) > 0 {
		attributes["aud"] = claims.Audience
	}
	if claims.JWTID != "" {
		attributes["jti"] = claims.JWTID
	}
	if len(attributes) == 0 {
		attributes = nil
	}
	return &Principal{
		Subject:    claims.Subject,
		Name:       claims.Name,
		Scopes:     append([]string(nil), claims.Scopes...),
		Attributes: attributes,
	}
}

// OAuth2PasswordBearerConfig configura o fluxo OAuth2 password com JWT.
type OAuth2PasswordBearerConfig struct {
	JWT       JWTConfig
	Realm     string
	Principal func(*JWTClaims) *Principal
}

// OAuth2PasswordBearer valida tokens JWT emitidos pelo fluxo password. A rota
// de emissão do token continua a cargo da aplicação.
func OAuth2PasswordBearer(cfg OAuth2PasswordBearerConfig) Middleware {
	return JWTAuth(JWTAuthConfig{Config: cfg.JWT, Realm: cfg.Realm, Principal: cfg.Principal})
}

// JWTSecurityScheme cria metadados OpenAPI para HTTP Bearer com JWT.
func JWTSecurityScheme(description string) SecurityScheme {
	return SecurityScheme{Type: "http", Scheme: "bearer", BearerFormat: "JWT", Description: description}
}

// OAuth2PasswordBearerScheme cria metadados OpenAPI para o fluxo password.
func OAuth2PasswordBearerScheme(tokenURL string, scopes map[string]string) SecurityScheme {
	return SecurityScheme{
		Type:  "oauth2",
		Flows: &OAuthFlows{Password: &OAuthFlow{TokenUrl: tokenURL, Scopes: scopes}},
	}
}

// OAuth2ClientCredentialsScheme cria metadados OpenAPI para client credentials.
func OAuth2ClientCredentialsScheme(tokenURL string, scopes map[string]string) SecurityScheme {
	return SecurityScheme{
		Type:  "oauth2",
		Flows: &OAuthFlows{ClientCredentials: &OAuthFlow{TokenUrl: tokenURL, Scopes: scopes}},
	}
}

// OAuth2AuthorizationCodeScheme cria metadados OpenAPI para authorization code.
func OAuth2AuthorizationCodeScheme(authorizationURL, tokenURL string, scopes map[string]string) SecurityScheme {
	return SecurityScheme{
		Type: "oauth2",
		Flows: &OAuthFlows{AuthorizationCode: &OAuthFlow{
			AuthorizationUrl: authorizationURL,
			TokenUrl:         tokenURL,
			Scopes:           scopes,
		}},
	}
}

// OAuth2ImplicitScheme cria metadados OpenAPI para o fluxo implicit.
func OAuth2ImplicitScheme(authorizationURL string, scopes map[string]string) SecurityScheme {
	return SecurityScheme{
		Type:  "oauth2",
		Flows: &OAuthFlows{Implicit: &OAuthFlow{AuthorizationUrl: authorizationURL, Scopes: scopes}},
	}
}

// ParseRSAPrivateKeyPEM lê uma chave privada RSA em PEM (PKCS#1 ou PKCS#8).
func ParseRSAPrivateKeyPEM(data []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("jwt: invalid PEM block")
	}
	if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PrivateKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an RSA private key")
	}
	return key, nil
}

// ParseRSAPublicKeyPEM lê uma chave pública RSA em PEM (PKCS#1 ou PKIX).
func ParseRSAPublicKeyPEM(data []byte) (*rsa.PublicKey, error) {
	block, _ := pem.Decode(data)
	if block == nil {
		return nil, errors.New("jwt: invalid PEM block")
	}
	if key, err := x509.ParsePKCS1PublicKey(block.Bytes); err == nil {
		return key, nil
	}
	parsed, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(*rsa.PublicKey)
	if !ok {
		return nil, errors.New("jwt: PEM does not contain an RSA public key")
	}
	return key, nil
}
