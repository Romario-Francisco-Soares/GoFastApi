package gofast

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type sessionContextKey struct{}

const (
	defaultSessionTTL = 24 * time.Hour
	minSessionSecret  = 32
)

// SessionConfig controla a sessão stateless armazenada em cookie AES-GCM.
//
// Secret é obrigatório e deve ter ao menos 32 bytes. MaxAge negativo usa o
// padrão de 24 horas; MaxAge == 0 cria um cookie de sessão do navegador (sem
// Max-Age nem Expires), mas o servidor ainda aplica validade absoluta de 24
// horas ao cookie recebido.
type SessionConfig struct {
	Secret     string
	CookieName string
	Path       string
	Domain     string
	MaxAge     time.Duration
	Secure     bool
	HTTPOnly   bool
	SameSite   http.SameSite
}

// sessionPayload é o conteúdo criptografado do cookie. O iat (issued-at) é
// validado no servidor para que a expiração não dependa apenas do navegador.
type sessionPayload struct {
	Data     map[string]any `json:"data"`
	IssuedAt int64          `json:"iat"`
}

// normalizeSessionConfig valida a configuração no startup e normaliza os
// valores derivados. Retorna erro para que o middleware possa falhar cedo.
func normalizeSessionConfig(cfg SessionConfig) (SessionConfig, error) {
	if len(cfg.Secret) < minSessionSecret {
		return cfg, fmt.Errorf("session secret must contain at least %d bytes (got %d)", minSessionSecret, len(cfg.Secret))
	}
	if cfg.CookieName == "" {
		cfg.CookieName = "gofast_session"
	}
	if cfg.Path == "" {
		cfg.Path = "/"
	}
	if cfg.MaxAge < 0 {
		cfg.MaxAge = defaultSessionTTL
	}
	return cfg, nil
}

// SessionMiddleware carrega e disponibiliza uma sessão criptografada por cookie.
// O segredo deve ser estável, aleatório, mantido fora do código-fonte e ter ao
// menos 32 bytes. Configuração inválida causa panic no startup.
func SessionMiddleware(cfg SessionConfig) Middleware {
	normalized, err := normalizeSessionConfig(cfg)
	if err != nil {
		panic("gofast: " + err.Error())
	}
	cfg = normalized
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			session, err := newCookieSession(r, w, cfg)
			if err != nil {
				// A configuração já foi validada no startup; este caminho cobre
				// apenas falhas inesperadas ao ler o cookie.
				http.Error(w, `{"error":"session unavailable"}`, http.StatusInternalServerError)
				return
			}
			ctx := context.WithValue(r.Context(), sessionContextKey{}, session)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// newCookieSession validates the secret and decrypts an existing session cookie.
func newCookieSession(r *http.Request, w http.ResponseWriter, cfg SessionConfig) (*Session, error) {
	cfg, err := normalizeSessionConfig(cfg)
	if err != nil {
		return nil, err
	}
	ttl := cfg.MaxAge
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	key := sha256.Sum256([]byte(cfg.Secret))
	s := &Session{req: r, w: w, data: make(map[string]any), cfg: cfg, key: key[:], ttl: ttl}
	if cookie, err := r.Cookie(cfg.CookieName); err == nil && cookie.Value != "" {
		if err := s.decode(cookie.Value); err != nil {
			// Invalid or tampered cookie is ignored and replaced on the next write.
			s.data = make(map[string]any)
		}
	}
	return s, nil
}

func (s *Session) decode(value string) error {
	encoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return err
	}
	block, err := aes.NewCipher(s.key)
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}
	if len(encoded) < gcm.NonceSize() {
		return errors.New("session cookie too short")
	}
	nonce, ciphertext := encoded[:gcm.NonceSize()], encoded[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, []byte(s.cfg.CookieName))
	if err != nil {
		return err
	}
	var payload sessionPayload
	if err := json.Unmarshal(plaintext, &payload); err != nil {
		return err
	}
	if payload.IssuedAt <= 0 {
		return errors.New("session missing issue time")
	}
	issued := time.UnixMilli(payload.IssuedAt)
	now := time.Now()
	if issued.After(now.Add(5 * time.Minute)) {
		return errors.New("session issued in the future")
	}
	if now.Sub(issued) > s.ttl {
		return errors.New("session expired")
	}
	if payload.Data == nil {
		payload.Data = make(map[string]any)
	}
	s.data = payload.Data
	s.issuedAt = payload.IssuedAt
	return nil
}

func (s *Session) saveCookie() error {
	if s == nil || s.w == nil || len(s.key) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.dirty {
		return nil
	}
	issuedAt := s.issuedAt
	if issuedAt == 0 {
		issuedAt = time.Now().UnixMilli()
	}
	payload, err := json.Marshal(sessionPayload{Data: s.data, IssuedAt: issuedAt})
	if err != nil {
		return fmt.Errorf("encode session: %w", err)
	}

	block, err := aes.NewCipher(s.key)
	if err != nil {
		return fmt.Errorf("session cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return fmt.Errorf("session cipher: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return fmt.Errorf("session nonce: %w", err)
	}
	sealed := gcm.Seal(nonce, nonce, payload, []byte(s.cfg.CookieName))
	value := base64.RawURLEncoding.EncodeToString(sealed)
	if len(value) > 3800 {
		// dirty permanece true para que uma chamada posterior a Save possa
		// persistir um valor menor em vez de perder a alteração em silêncio.
		return errors.New("session payload exceeds safe cookie size")
	}
	cookie := &http.Cookie{
		Name: s.cfg.CookieName, Value: value, Path: s.cfg.Path, Domain: s.cfg.Domain,
		Secure: s.cfg.Secure, HttpOnly: s.cfg.HTTPOnly, SameSite: s.cfg.SameSite,
	}
	if s.cfg.MaxAge > 0 {
		cookie.MaxAge = int(s.cfg.MaxAge.Seconds())
		cookie.Expires = time.Now().Add(s.cfg.MaxAge)
	}
	setCookieReplacing(s.w.Header(), cookie)
	s.issuedAt = issuedAt
	s.dirty = false
	return nil
}

func setCookieReplacing(header http.Header, cookie *http.Cookie) {
	prefix := cookie.Name + "="
	values := header.Values("Set-Cookie")
	header.Del("Set-Cookie")
	for _, value := range values {
		if !strings.HasPrefix(value, prefix) {
			header.Add("Set-Cookie", value)
		}
	}
	header.Add("Set-Cookie", cookie.String())
}

// Clear remove a sessão e expira o cookie no cliente.
func (s *Session) Clear() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.data = make(map[string]any)
	s.dirty = false
	cfg, w := s.cfg, s.w
	s.mu.Unlock()
	if w != nil && cfg.CookieName != "" {
		setCookieReplacing(w.Header(), &http.Cookie{Name: cfg.CookieName, Value: "", Path: cfg.Path, Domain: cfg.Domain, MaxAge: -1, Expires: time.Unix(1, 0), Secure: cfg.Secure, HttpOnly: cfg.HTTPOnly, SameSite: cfg.SameSite})
	}
}
