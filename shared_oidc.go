package gofast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

// SharedOIDCClientStore persiste clientes OIDC em um sharedstate.Store para
// que registro dinâmico e autenticação de clientes funcionem entre instâncias.
type SharedOIDCClientStore struct {
	Store  sharedstate.Store
	Prefix string
}

// NewSharedOIDCClientStore cria o adaptador com o prefixo padrão
// "gofast:oidc:client:".
func NewSharedOIDCClientStore(store sharedstate.Store) *SharedOIDCClientStore {
	return &SharedOIDCClientStore{Store: store, Prefix: "gofast:oidc:client:"}
}

// Client resolve um cliente registrado.
func (s *SharedOIDCClientStore) Client(clientID string) (*OIDCClient, bool) {
	if s == nil || s.Store == nil || clientID == "" {
		return nil, false
	}
	encoded, err := s.Store.Get(context.Background(), s.key(clientID))
	if err != nil {
		if !errors.Is(err, sharedstate.ErrNotFound) {
			slog.Default().Warn("gofast: shared oidc client get failed", "error", err)
		}
		return nil, false
	}
	var client OIDCClient
	if err := json.Unmarshal(encoded, &client); err != nil {
		slog.Default().Warn("gofast: shared oidc client decode failed", "error", err)
		return nil, false
	}
	return &client, true
}

// RegisterClient grava ou substitui um cliente.
func (s *SharedOIDCClientStore) RegisterClient(client OIDCClient) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared oidc client store")
	}
	if client.ID == "" {
		return errors.New("gofast: client id is required")
	}
	encoded, err := json.Marshal(client)
	if err != nil {
		return fmt.Errorf("gofast: encode oidc client: %w", err)
	}
	return s.Store.Set(context.Background(), s.key(client.ID), encoded, 0)
}

// DeleteClient remove um cliente.
func (s *SharedOIDCClientStore) DeleteClient(clientID string) error {
	if s == nil || s.Store == nil {
		return errors.New("gofast: nil shared oidc client store")
	}
	return s.Store.Delete(context.Background(), s.key(clientID))
}

func (s *SharedOIDCClientStore) key(clientID string) string {
	prefix := s.Prefix
	if prefix == "" {
		prefix = "gofast:oidc:client:"
	}
	return prefix + clientID
}
