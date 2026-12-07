package sharedstate

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestMemoryStoreGetSetDelete(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()

	if _, err := store.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing err=%v, want ErrNotFound", err)
	}
	if err := store.Set(ctx, "key", []byte("value"), 0); err != nil {
		t.Fatal(err)
	}
	value, err := store.Get(ctx, "key")
	if err != nil || string(value) != "value" {
		t.Fatalf("Get=%q err=%v", value, err)
	}
	// A cópia devolvida não pode alterar o estado interno.
	value[0] = 'X'
	if again, _ := store.Get(ctx, "key"); string(again) != "value" {
		t.Fatalf("estado interno foi mutado: %q", again)
	}
	if err := store.Delete(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get após Delete err=%v", err)
	}
	if err := store.Delete(ctx, "key"); err != nil {
		t.Fatalf("Delete idempotente falhou: %v", err)
	}
}

func TestMemoryStoreTakeIsSingleUse(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	_ = store.Set(ctx, "code", []byte("abc"), time.Minute)

	value, err := store.Take(ctx, "code")
	if err != nil || string(value) != "abc" {
		t.Fatalf("Take=%q err=%v", value, err)
	}
	if _, err := store.Take(ctx, "code"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("segundo Take err=%v, want ErrNotFound", err)
	}
}

func TestMemoryStoreIncrementKeepsTTL(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()

	first, err := store.Increment(ctx, "counter", 1, time.Minute)
	if err != nil || first != 1 {
		t.Fatalf("Increment=%d err=%v", first, err)
	}
	second, err := store.Increment(ctx, "counter", 5, time.Minute)
	if err != nil || second != 6 {
		t.Fatalf("Increment=%d err=%v", second, err)
	}
	value, err := store.Get(ctx, "counter")
	if err != nil || string(value) != "6" {
		t.Fatalf("Get=%q err=%v", value, err)
	}
}

func TestMemoryStoreTTLExpiry(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	if err := store.Set(ctx, "temp", []byte("x"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "temp"); err != nil {
		t.Fatalf("chave deveria existir: %v", err)
	}
	time.Sleep(40 * time.Millisecond)
	if _, err := store.Get(ctx, "temp"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("chave expirada err=%v, want ErrNotFound", err)
	}
}

func TestMemoryStoreIncrementRejectsNonInteger(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	_ = store.Set(ctx, "text", []byte("abc"), 0)
	if _, err := store.Increment(ctx, "text", 1, 0); err == nil {
		t.Fatal("esperava erro para valor não numérico")
	}
}

func TestMemoryStoreContextCancellation(t *testing.T) {
	store := NewMemoryStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Get(ctx, "key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get err=%v, want context.Canceled", err)
	}
	if err := store.Set(ctx, "key", nil, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("Set err=%v, want context.Canceled", err)
	}
}

func TestMemoryStoreConcurrentIncrement(t *testing.T) {
	ctx := context.Background()
	store := NewMemoryStore()
	const workers = 8
	const perWorker = 200

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				if _, err := store.Increment(ctx, "shared", 1, time.Minute); err != nil {
					t.Errorf("Increment: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	value, err := store.Get(ctx, "shared")
	if err != nil || string(value) != "1600" {
		t.Fatalf("Get=%q err=%v, want 1600", value, err)
	}
}
