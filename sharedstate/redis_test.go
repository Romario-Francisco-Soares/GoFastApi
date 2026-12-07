package sharedstate

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRedisStoreOperations(t *testing.T) {
	server := startFakeRedis(t, "secret")
	store, err := NewRedisStore(RedisConfig{
		Addr:      server.addr(),
		Password:  "secret",
		KeyPrefix: "app:",
		PoolSize:  2,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if _, err := store.Get(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get missing err=%v", err)
	}
	if err := store.Set(ctx, "key", []byte("value"), time.Minute); err != nil {
		t.Fatalf("Set: %v", err)
	}
	value, err := store.Get(ctx, "key")
	if err != nil || string(value) != "value" {
		t.Fatalf("Get=%q err=%v", value, err)
	}
	if !server.hasKey("app:key") {
		t.Fatalf("prefixo não aplicado; chaves=%v", server.keys())
	}

	first, err := store.Increment(ctx, "counter", 1, time.Minute)
	if err != nil || first != 1 {
		t.Fatalf("Increment=%d err=%v", first, err)
	}
	second, err := store.Increment(ctx, "counter", 5, time.Minute)
	if err != nil || second != 6 {
		t.Fatalf("Increment=%d err=%v", second, err)
	}

	if err := store.Set(ctx, "once", []byte("code"), time.Minute); err != nil {
		t.Fatal(err)
	}
	taken, err := store.Take(ctx, "once")
	if err != nil || string(taken) != "code" {
		t.Fatalf("Take=%q err=%v", taken, err)
	}
	if _, err := store.Take(ctx, "once"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("segundo Take err=%v", err)
	}

	if err := store.Delete(ctx, "key"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "key"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get após Delete err=%v", err)
	}

	commands := server.commandNames()
	for _, want := range []string{"AUTH", "PING", "SET", "GET", "EVAL", "GETDEL", "DEL"} {
		if !contains(commands, want) {
			t.Fatalf("comando %s não foi enviado; comandos=%v", want, commands)
		}
	}
}

func TestRedisStoreExpiry(t *testing.T) {
	server := startFakeRedis(t, "")
	store, err := NewRedisStore(RedisConfig{Addr: server.addr()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx := context.Background()
	if err := store.Set(ctx, "temp", []byte("x"), 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "temp"); err != nil {
		t.Fatalf("chave deveria existir: %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if _, err := store.Get(ctx, "temp"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("chave expirada err=%v", err)
	}
}

func TestRedisStoreAuthFailure(t *testing.T) {
	server := startFakeRedis(t, "secret")
	store, err := NewRedisStore(RedisConfig{Addr: server.addr(), Password: "wrong"})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Ping(context.Background()); err == nil {
		t.Fatal("esperava erro de autenticação")
	}
}

func TestRedisStoreClosed(t *testing.T) {
	server := startFakeRedis(t, "")
	store, err := NewRedisStore(RedisConfig{Addr: server.addr()})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(context.Background(), "key"); err == nil {
		t.Fatal("esperava erro após Close")
	}
}

func TestRedisStoreInvalidConfig(t *testing.T) {
	if _, err := NewRedisStore(RedisConfig{}); err == nil {
		t.Fatal("esperava erro para Addr vazio")
	}
}

func TestRedisStoreCancelledContext(t *testing.T) {
	server := startFakeRedis(t, "")
	store, err := NewRedisStore(RedisConfig{Addr: server.addr()})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := store.Get(ctx, "key"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Get err=%v, want context.Canceled", err)
	}
}

// fakeRedis é um servidor RESP2 mínimo usado nos testes do RedisStore.
type fakeRedis struct {
	listener net.Listener
	password string

	mu       sync.Mutex
	data     map[string]fakeRedisItem
	commands []string
	conns    map[net.Conn]struct{}

	wg     sync.WaitGroup
	closed chan struct{}
}

type fakeRedisItem struct {
	value     []byte
	expiresAt time.Time
}

func startFakeRedis(t *testing.T, password string) *fakeRedis {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := &fakeRedis{
		listener: listener,
		password: password,
		data:     make(map[string]fakeRedisItem),
		conns:    make(map[net.Conn]struct{}),
		closed:   make(chan struct{}),
	}
	server.wg.Add(1)
	go server.accept()
	t.Cleanup(server.close)
	return server
}

func (s *fakeRedis) addr() string { return s.listener.Addr().String() }

func (s *fakeRedis) close() {
	select {
	case <-s.closed:
		return
	default:
		close(s.closed)
	}
	_ = s.listener.Close()
	s.mu.Lock()
	for conn := range s.conns {
		_ = conn.Close()
	}
	s.mu.Unlock()
	s.wg.Wait()
}

func (s *fakeRedis) accept() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		s.conns[conn] = struct{}{}
		s.mu.Unlock()
		s.wg.Add(1)
		go s.handle(conn)
	}
}

func (s *fakeRedis) handle(conn net.Conn) {
	defer s.wg.Done()
	defer func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		_ = conn.Close()
	}()

	reader := bufio.NewReader(conn)
	writer := bufio.NewWriter(conn)
	authenticated := s.password == ""
	for {
		request, err := readRESP(reader)
		if err != nil {
			return
		}
		if request.typ != '*' {
			return
		}
		args := make([]string, 0, len(request.array))
		for _, item := range request.array {
			args = append(args, string(item.bytes()))
		}
		if len(args) == 0 {
			continue
		}
		if _, err := writer.WriteString(s.dispatch(&authenticated, args)); err != nil {
			return
		}
		if err := writer.Flush(); err != nil {
			return
		}
	}
}

func (s *fakeRedis) dispatch(authenticated *bool, args []string) string {
	command := strings.ToUpper(args[0])
	s.mu.Lock()
	s.commands = append(s.commands, command)
	s.mu.Unlock()

	if command == "AUTH" {
		password := args[len(args)-1]
		if password == s.password {
			*authenticated = true
			return "+OK\r\n"
		}
		return "-ERR invalid password\r\n"
	}
	if !*authenticated {
		return "-NOAUTH authentication required\r\n"
	}

	switch command {
	case "PING":
		return "+PONG\r\n"
	case "SELECT":
		return "+OK\r\n"
	case "SET":
		return s.cmdSet(args)
	case "GET":
		return s.cmdGet(args[1], false)
	case "GETDEL":
		return s.cmdGet(args[1], true)
	case "DEL":
		return s.cmdDel(args)
	case "EVAL":
		return s.cmdEval(args)
	default:
		return "-ERR unknown command\r\n"
	}
}

func (s *fakeRedis) cmdSet(args []string) string {
	if len(args) < 3 {
		return "-ERR wrong number of arguments\r\n"
	}
	item := fakeRedisItem{value: append([]byte(nil), args[2]...)}
	for i := 3; i < len(args); i++ {
		if strings.EqualFold(args[i], "PX") && i+1 < len(args) {
			millis, err := strconv.ParseInt(args[i+1], 10, 64)
			if err != nil {
				return "-ERR invalid expire\r\n"
			}
			item.expiresAt = time.Now().Add(time.Duration(millis) * time.Millisecond)
		}
	}
	s.mu.Lock()
	s.data[args[1]] = item
	s.mu.Unlock()
	return "+OK\r\n"
}

func (s *fakeRedis) cmdGet(key string, deleteAfter bool) string {
	s.mu.Lock()
	item, ok := s.data[key]
	if ok && !item.expiresAt.IsZero() && !time.Now().Before(item.expiresAt) {
		delete(s.data, key)
		ok = false
	}
	if ok && deleteAfter {
		delete(s.data, key)
	}
	s.mu.Unlock()
	if !ok {
		return "$-1\r\n"
	}
	return fmt.Sprintf("$%d\r\n%s\r\n", len(item.value), item.value)
}

func (s *fakeRedis) cmdDel(args []string) string {
	count := 0
	s.mu.Lock()
	for _, key := range args[1:] {
		if _, ok := s.data[key]; ok {
			delete(s.data, key)
			count++
		}
	}
	s.mu.Unlock()
	return fmt.Sprintf(":%d\r\n", count)
}

func (s *fakeRedis) cmdEval(args []string) string {
	if len(args) < 6 || !strings.Contains(args[1], "INCRBY") {
		return "-ERR unsupported script\r\n"
	}
	key := args[3]
	delta, err := strconv.ParseInt(args[4], 10, 64)
	if err != nil {
		return "-ERR invalid delta\r\n"
	}
	ttlMillis, err := strconv.ParseInt(args[5], 10, 64)
	if err != nil {
		return "-ERR invalid ttl\r\n"
	}

	s.mu.Lock()
	item, ok := s.data[key]
	if ok && !item.expiresAt.IsZero() && !time.Now().Before(item.expiresAt) {
		ok = false
	}
	current := int64(0)
	if ok {
		if parsed, err := strconv.ParseInt(string(item.value), 10, 64); err == nil {
			current = parsed
		}
	}
	current += delta
	if !ok {
		item.expiresAt = time.Time{}
		if ttlMillis > 0 {
			item.expiresAt = time.Now().Add(time.Duration(ttlMillis) * time.Millisecond)
		}
	}
	item.value = []byte(strconv.FormatInt(current, 10))
	s.data[key] = item
	s.mu.Unlock()
	return fmt.Sprintf(":%d\r\n", current)
}

func (s *fakeRedis) hasKey(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.data[key]
	return ok
}

func (s *fakeRedis) keys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.data))
	for key := range s.data {
		keys = append(keys, key)
	}
	return keys
}

func (s *fakeRedis) commandNames() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.commands...)
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
