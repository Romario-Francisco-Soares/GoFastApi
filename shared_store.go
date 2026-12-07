package gofast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

// ErrSharedState indica falha em um backend de estado compartilhado (por
// exemplo Redis indisponível). Handlers OAuth2/OIDC traduzem esse erro em 500
// em vez de tratar como grant inválido.
var ErrSharedState = errors.New("gofast: shared state backend failure")

const (
	sharedRefreshTokenPrefix      = "gofast:oauth2:refresh:"
	sharedAuthorizationCodePrefix = "gofast:oidc:code:"
)

// OAuth2RefreshTokenContextStore é a extensão context-aware de
// OAuth2RefreshTokenStore. Quando o store configurado implementa esta
// interface, o endpoint de token usa estes métodos e propaga erros do backend.
type OAuth2RefreshTokenContextStore interface {
	SaveContext(ctx context.Context, token OAuth2RefreshToken) error
	GetContext(ctx context.Context, token string) (OAuth2RefreshToken, bool, error)
	DeleteContext(ctx context.Context, token string) error
}

// OIDCAuthorizationCodeContextStore é a extensão context-aware de
// OIDCAuthorizationCodeStore. ConsumeContext deve ser atômico.
type OIDCAuthorizationCodeContextStore interface {
	SaveContext(ctx context.Context, code OIDCAuthorizationCode) error
	ConsumeContext(ctx context.Context, code string) (OIDCAuthorizationCode, bool, error)
	DeleteContext(ctx context.Context, code string) error
}

// SharedRefreshTokenStore adapta um sharedstate.Store para persistir refresh
// tokens entre processos/instâncias. Pode ser usado no campo
// OAuth2TokenConfig.RefreshTokens (os handlers detectam a interface
// context-aware automaticamente).
type SharedRefreshTokenStore struct {
	Store  sharedstate.Store
	Prefix string
}

// NewSharedRefreshTokenStore cria o adaptador com o prefixo padrão
// "gofast:oauth2:refresh:".
func NewSharedRefreshTokenStore(store sharedstate.Store) *SharedRefreshTokenStore {
	return &SharedRefreshTokenStore{Store: store, Prefix: sharedRefreshTokenPrefix}
}

// SaveContext serializa e grava o refresh token com TTL até ExpiresAt.
func (s *SharedRefreshTokenStore) SaveContext(ctx context.Context, token OAuth2RefreshToken) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared refresh token store")
	}
	encoded, err := json.Marshal(token)
	if err != nil {
		return fmt.Errorf("gofast: encode refresh token: %w", err)
	}
	ttl, expired := sharedEntryTTL(token.ExpiresAt)
	if expired {
		return nil
	}
	return s.Store.Set(ctx, s.key(token.Token), encoded, ttl)
}

// GetContext recupera e valida a expiração do refresh token.
func (s *SharedRefreshTokenStore) GetContext(ctx context.Context, token string) (OAuth2RefreshToken, bool, error) {
	var zero OAuth2RefreshToken
	if s == nil || s.Store == nil {
		return zero, false, errors.New("gofast: nil shared refresh token store")
	}
	encoded, err := s.Store.Get(ctx, s.key(token))
	if err != nil {
		if errors.Is(err, sharedstate.ErrNotFound) {
			return zero, false, nil
		}
		return zero, false, err
	}
	var record OAuth2RefreshToken
	if err := json.Unmarshal(encoded, &record); err != nil {
		return zero, false, fmt.Errorf("gofast: decode refresh token: %w", err)
	}
	if !record.ExpiresAt.IsZero() && !time.Now().Before(record.ExpiresAt) {
		_ = s.Store.Delete(ctx, s.key(token))
		return zero, false, nil
	}
	return record, true, nil
}

// DeleteContext remove o refresh token.
func (s *SharedRefreshTokenStore) DeleteContext(ctx context.Context, token string) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared refresh token store")
	}
	return s.Store.Delete(ctx, s.key(token))
}

// Save implementa OAuth2RefreshTokenStore para compatibilidade síncrona.
func (s *SharedRefreshTokenStore) Save(token OAuth2RefreshToken) {
	if err := s.SaveContext(context.Background(), token); err != nil {
		slog.Default().Warn("gofast: shared refresh token save failed", "error", err)
	}
}

// Get implementa OAuth2RefreshTokenStore para compatibilidade síncrona.
func (s *SharedRefreshTokenStore) Get(token string) (OAuth2RefreshToken, bool) {
	record, ok, err := s.GetContext(context.Background(), token)
	if err != nil {
		slog.Default().Warn("gofast: shared refresh token get failed", "error", err)
		return OAuth2RefreshToken{}, false
	}
	return record, ok
}

// Delete implementa OAuth2RefreshTokenStore para compatibilidade síncrona.
func (s *SharedRefreshTokenStore) Delete(token string) {
	if err := s.DeleteContext(context.Background(), token); err != nil {
		slog.Default().Warn("gofast: shared refresh token delete failed", "error", err)
	}
}

func (s *SharedRefreshTokenStore) key(token string) string {
	prefix := s.Prefix
	if prefix == "" {
		prefix = sharedRefreshTokenPrefix
	}
	return prefix + token
}

// SharedOIDCAuthorizationCodeStore adapta um sharedstate.Store para persistir
// authorization codes de uso único entre instâncias.
type SharedOIDCAuthorizationCodeStore struct {
	Store  sharedstate.Store
	Prefix string
}

// NewSharedOIDCAuthorizationCodeStore cria o adaptador com o prefixo padrão
// "gofast:oidc:code:".
func NewSharedOIDCAuthorizationCodeStore(store sharedstate.Store) *SharedOIDCAuthorizationCodeStore {
	return &SharedOIDCAuthorizationCodeStore{Store: store, Prefix: sharedAuthorizationCodePrefix}
}

// SaveContext serializa e grava o código com TTL até ExpiresAt.
func (s *SharedOIDCAuthorizationCodeStore) SaveContext(ctx context.Context, code OIDCAuthorizationCode) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared authorization code store")
	}
	encoded, err := json.Marshal(code)
	if err != nil {
		return fmt.Errorf("gofast: encode authorization code: %w", err)
	}
	ttl, expired := sharedEntryTTL(code.ExpiresAt)
	if expired {
		return nil
	}
	return s.Store.Set(ctx, s.key(code.Code), encoded, ttl)
}

// ConsumeContext recupera e remove o código atomicamente (uso único).
func (s *SharedOIDCAuthorizationCodeStore) ConsumeContext(ctx context.Context, code string) (OIDCAuthorizationCode, bool, error) {
	var zero OIDCAuthorizationCode
	if s == nil || s.Store == nil {
		return zero, false, errors.New("gofast: nil shared authorization code store")
	}
	encoded, err := s.Store.Take(ctx, s.key(code))
	if err != nil {
		if errors.Is(err, sharedstate.ErrNotFound) {
			return zero, false, nil
		}
		return zero, false, err
	}
	var record OIDCAuthorizationCode
	if err := json.Unmarshal(encoded, &record); err != nil {
		return zero, false, fmt.Errorf("gofast: decode authorization code: %w", err)
	}
	if !record.ExpiresAt.IsZero() && !time.Now().Before(record.ExpiresAt) {
		return zero, false, nil
	}
	return record, true, nil
}

// DeleteContext remove o código.
func (s *SharedOIDCAuthorizationCodeStore) DeleteContext(ctx context.Context, code string) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared authorization code store")
	}
	return s.Store.Delete(ctx, s.key(code))
}

// Save implementa OIDCAuthorizationCodeStore para compatibilidade síncrona.
func (s *SharedOIDCAuthorizationCodeStore) Save(code OIDCAuthorizationCode) {
	if err := s.SaveContext(context.Background(), code); err != nil {
		slog.Default().Warn("gofast: shared authorization code save failed", "error", err)
	}
}

// Consume implementa OIDCAuthorizationCodeStore para compatibilidade síncrona.
func (s *SharedOIDCAuthorizationCodeStore) Consume(code string) (OIDCAuthorizationCode, bool) {
	record, ok, err := s.ConsumeContext(context.Background(), code)
	if err != nil {
		slog.Default().Warn("gofast: shared authorization code consume failed", "error", err)
		return OIDCAuthorizationCode{}, false
	}
	return record, ok
}

// Delete implementa OIDCAuthorizationCodeStore para compatibilidade síncrona.
func (s *SharedOIDCAuthorizationCodeStore) Delete(code string) {
	if err := s.DeleteContext(context.Background(), code); err != nil {
		slog.Default().Warn("gofast: shared authorization code delete failed", "error", err)
	}
}

func (s *SharedOIDCAuthorizationCodeStore) key(code string) string {
	prefix := s.Prefix
	if prefix == "" {
		prefix = sharedAuthorizationCodePrefix
	}
	return prefix + code
}

func sharedEntryTTL(expiresAt time.Time) (time.Duration, bool) {
	if expiresAt.IsZero() {
		return 0, false
	}
	ttl := time.Until(expiresAt)
	if ttl <= 0 {
		return 0, true
	}
	return ttl, false
}

func refreshTokenGet(ctx context.Context, store OAuth2RefreshTokenStore, token string) (OAuth2RefreshToken, bool, error) {
	if store == nil {
		return OAuth2RefreshToken{}, false, nil
	}
	if contextStore, ok := store.(OAuth2RefreshTokenContextStore); ok {
		return contextStore.GetContext(ctx, token)
	}
	record, ok := store.Get(token)
	return record, ok, nil
}

func refreshTokenDelete(ctx context.Context, store OAuth2RefreshTokenStore, token string) error {
	if store == nil {
		return nil
	}
	if contextStore, ok := store.(OAuth2RefreshTokenContextStore); ok {
		return contextStore.DeleteContext(ctx, token)
	}
	store.Delete(token)
	return nil
}

func refreshTokenSave(ctx context.Context, store OAuth2RefreshTokenStore, token OAuth2RefreshToken) error {
	if store == nil {
		return nil
	}
	if contextStore, ok := store.(OAuth2RefreshTokenContextStore); ok {
		return contextStore.SaveContext(ctx, token)
	}
	store.Save(token)
	return nil
}

func authorizationCodeSave(ctx context.Context, store OIDCAuthorizationCodeStore, code OIDCAuthorizationCode) error {
	if store == nil {
		return nil
	}
	if contextStore, ok := store.(OIDCAuthorizationCodeContextStore); ok {
		return contextStore.SaveContext(ctx, code)
	}
	store.Save(code)
	return nil
}

func authorizationCodeConsume(ctx context.Context, store OIDCAuthorizationCodeStore, code string) (OIDCAuthorizationCode, bool, error) {
	if store == nil {
		return OIDCAuthorizationCode{}, false, nil
	}
	if contextStore, ok := store.(OIDCAuthorizationCodeContextStore); ok {
		return contextStore.ConsumeContext(ctx, code)
	}
	record, ok := store.Consume(code)
	return record, ok, nil
}

func authorizationCodeDelete(ctx context.Context, store OIDCAuthorizationCodeStore, code string) error {
	if store == nil {
		return nil
	}
	if contextStore, ok := store.(OIDCAuthorizationCodeContextStore); ok {
		return contextStore.DeleteContext(ctx, code)
	}
	store.Delete(code)
	return nil
}

func wrapSharedStateError(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %v", ErrSharedState, err)
}
