// Package sharedstate fornece armazenamento chave-valor com TTL para estado
// compartilhado entre processos e instâncias (authorization codes, refresh
// tokens, contadores de rate limit e caches).
//
// A interface Store é intencionalmente pequena e independente de dependências.
// MemoryStore serve para testes e para execução em um único processo; RedisStore
// usa um cliente RESP mínimo da biblioteca padrão para compartilhar estado entre
// instâncias.
package sharedstate

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"
)

// ErrNotFound é retornado por Get e Take quando a chave não existe ou expirou.
var ErrNotFound = errors.New("sharedstate: key not found")

// Store é um armazenamento chave-valor com expiração opcional. Implementações
// devem ser seguras para uso concorrente. TTL <= 0 significa que a chave não
// expira.
type Store interface {
	// Get retorna o valor da chave ou ErrNotFound.
	Get(ctx context.Context, key string) ([]byte, error)
	// Set grava o valor, substituindo a chave existente.
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	// Delete remove a chave. Remover uma chave inexistente não é erro.
	Delete(ctx context.Context, key string) error
	// Take recupera e remove a chave atomicamente (uso único). Retorna
	// ErrNotFound quando a chave não existe.
	Take(ctx context.Context, key string) ([]byte, error)
	// Increment soma delta ao valor inteiro da chave e retorna o novo valor.
	// Quando a chave é criada, o TTL é aplicado; incrementos seguintes não
	// renovam o TTL (janela fixa).
	Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}

// memoryItem é uma entrada do MemoryStore.
type memoryItem struct {
	value     []byte
	expiresAt time.Time
}

// MemoryStore é uma implementação em memória de Store. O estado é privado à
// instância; use RedisStore para compartilhar entre processos.
type MemoryStore struct {
	mu    sync.Mutex
	items map[string]memoryItem
	now   func() time.Time
}

// NewMemoryStore cria um MemoryStore vazio.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		items: make(map[string]memoryItem),
		now:   time.Now,
	}
}

// Get retorna uma cópia do valor armazenado.
func (s *MemoryStore) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[key]
	if !ok {
		return nil, ErrNotFound
	}
	if s.expired(item) {
		delete(s.items, key)
		return nil, ErrNotFound
	}
	return append([]byte(nil), item.value...), nil
}

// Set grava uma cópia do valor.
func (s *MemoryStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.items[key] = memoryItem{
		value:     append([]byte(nil), value...),
		expiresAt: expiryFrom(s.now(), ttl),
	}
	return nil
}

// Delete remove a chave.
func (s *MemoryStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.items, key)
	return nil
}

// Take recupera e remove a chave atomicamente.
func (s *MemoryStore) Take(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	item, ok := s.items[key]
	if !ok {
		return nil, ErrNotFound
	}
	delete(s.items, key)
	if s.expired(item) {
		return nil, ErrNotFound
	}
	return append([]byte(nil), item.value...), nil
}

// Increment soma delta ao inteiro armazenado. Valores não numéricos são
// tratados como erro para não mascarar corrupção de dados.
func (s *MemoryStore) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	current := int64(0)
	item, ok := s.items[key]
	if ok && s.expired(item) {
		delete(s.items, key)
		ok = false
	}
	if ok {
		parsed, err := strconv.ParseInt(string(item.value), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("sharedstate: value for %q is not an integer: %w", key, err)
		}
		current = parsed
	}
	current += delta
	expiresAt := item.expiresAt
	if !ok {
		expiresAt = expiryFrom(now, ttl)
	}
	s.items[key] = memoryItem{
		value:     []byte(strconv.FormatInt(current, 10)),
		expiresAt: expiresAt,
	}
	return current, nil
}

func (s *MemoryStore) expired(item memoryItem) bool {
	return !item.expiresAt.IsZero() && !s.now().Before(item.expiresAt)
}

func expiryFrom(now time.Time, ttl time.Duration) time.Time {
	if ttl <= 0 {
		return time.Time{}
	}
	return now.Add(ttl)
}
