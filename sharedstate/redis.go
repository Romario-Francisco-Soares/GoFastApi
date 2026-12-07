package sharedstate

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	defaultRedisDialTimeout = 5 * time.Second
	defaultRedisIOTimeout   = 5 * time.Second
	defaultRedisPoolSize    = 16
)

// RedisConfig configura um RedisStore. Apenas Addr é obrigatório.
type RedisConfig struct {
	// Addr é o endereço host:porta do Redis (ex.: "127.0.0.1:6379").
	Addr string
	// Username e Password habilitam AUTH (ACL ou requirepass).
	Username string
	Password string
	// DB seleciona o banco lógico via SELECT.
	DB int
	// TLSConfig habilita TLS quando não nil.
	TLSConfig *tls.Config
	// DialTimeout padrão é 5s.
	DialTimeout time.Duration
	// IOTimeout limita cada leitura/escrita (padrão 5s).
	IOTimeout time.Duration
	// PoolSize limita conexões ociosas mantidas abertas (padrão 16).
	PoolSize int
	// KeyPrefix é preposto a todas as chaves para isolar aplicações. Inclua o
	// separador desejado (ex.: "gofast:").
	KeyPrefix string
}

// RedisStore implementa Store sobre Redis usando um cliente RESP mínimo da
// biblioteca padrão (sem dependências externas).
type RedisStore struct {
	cfg RedisConfig

	mu     sync.Mutex
	idle   []*redisConn
	closed bool
}

// NewRedisStore valida a configuração e cria o store. A conexão é aberta sob
// demanda; use Ping para validar a conectividade na inicialização.
func NewRedisStore(cfg RedisConfig) (*RedisStore, error) {
	if strings.TrimSpace(cfg.Addr) == "" {
		return nil, errors.New("sharedstate: redis addr is required")
	}
	if cfg.DialTimeout <= 0 {
		cfg.DialTimeout = defaultRedisDialTimeout
	}
	if cfg.IOTimeout <= 0 {
		cfg.IOTimeout = defaultRedisIOTimeout
	}
	if cfg.PoolSize <= 0 {
		cfg.PoolSize = defaultRedisPoolSize
	}
	return &RedisStore{cfg: cfg}, nil
}

// Ping verifica a conectividade com o servidor.
func (s *RedisStore) Ping(ctx context.Context) error {
	_, err := s.do(ctx, "PING")
	return err
}

// Close fecha as conexões ociosas. Chamadas posteriores falham.
func (s *RedisStore) Close() error {
	s.mu.Lock()
	idle := s.idle
	s.idle = nil
	s.closed = true
	s.mu.Unlock()
	for _, conn := range idle {
		_ = conn.Close()
	}
	return nil
}

// Get retorna o valor da chave ou ErrNotFound.
func (s *RedisStore) Get(ctx context.Context, key string) ([]byte, error) {
	value, err := s.do(ctx, "GET", s.key(key))
	if err != nil {
		return nil, err
	}
	if value.typ == '$' && value.isNil {
		return nil, ErrNotFound
	}
	return append([]byte(nil), value.bytes()...), nil
}

// Set grava o valor com TTL opcional.
func (s *RedisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	args := []string{"SET", s.key(key), string(value)}
	if ttl > 0 {
		millis := ttl.Milliseconds()
		if millis < 1 {
			millis = 1
		}
		args = append(args, "PX", strconv.FormatInt(millis, 10))
	}
	_, err := s.do(ctx, args...)
	return err
}

// Delete remove a chave.
func (s *RedisStore) Delete(ctx context.Context, key string) error {
	_, err := s.do(ctx, "DEL", s.key(key))
	return err
}

// Take recupera e remove a chave atomicamente via GETDEL.
func (s *RedisStore) Take(ctx context.Context, key string) ([]byte, error) {
	value, err := s.do(ctx, "GETDEL", s.key(key))
	if err != nil {
		return nil, err
	}
	if value.typ == '$' && value.isNil {
		return nil, ErrNotFound
	}
	return append([]byte(nil), value.bytes()...), nil
}

// incrementScript aplica delta e define o TTL apenas na criação da chave,
// mantendo a semântica de janela fixa usada pelo rate limit.
const incrementScript = `local current = redis.call('INCRBY', KEYS[1], ARGV[1])
if tonumber(ARGV[2]) > 0 and tonumber(current) == tonumber(ARGV[1]) then
  redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return current`

// Increment soma delta ao inteiro da chave e retorna o novo valor.
func (s *RedisStore) Increment(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	millis := int64(0)
	if ttl > 0 {
		millis = ttl.Milliseconds()
		if millis < 1 {
			millis = 1
		}
	}
	value, err := s.do(ctx, "EVAL", incrementScript, "1", s.key(key),
		strconv.FormatInt(delta, 10), strconv.FormatInt(millis, 10))
	if err != nil {
		return 0, err
	}
	if value.typ != ':' {
		return 0, fmt.Errorf("sharedstate: unexpected redis reply type %q", value.typ)
	}
	return value.number, nil
}

func (s *RedisStore) key(key string) string {
	return s.cfg.KeyPrefix + key
}

func (s *RedisStore) do(ctx context.Context, args ...string) (respValue, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return respValue{}, err
	}
	conn, err := s.acquire(ctx)
	if err != nil {
		return respValue{}, err
	}
	value, err := s.run(ctx, conn, args...)
	if err != nil {
		_ = conn.Close()
		return respValue{}, err
	}
	s.release(conn)
	return value, nil
}

func (s *RedisStore) run(ctx context.Context, conn *redisConn, args ...string) (respValue, error) {
	deadline := time.Now().Add(s.cfg.IOTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	if err := conn.SetDeadline(deadline); err != nil {
		return respValue{}, err
	}

	stop := context.AfterFunc(ctx, func() {
		_ = conn.SetDeadline(time.Now())
	})
	if err := writeCommand(conn.writer, args); err != nil {
		stop()
		return respValue{}, err
	}
	value, err := readRESP(conn.reader)
	if !stop() {
		return respValue{}, ctx.Err()
	}
	if err != nil {
		return respValue{}, err
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		return respValue{}, err
	}
	return value, nil
}

func (s *RedisStore) acquire(ctx context.Context) (*redisConn, error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("sharedstate: redis store is closed")
	}
	if count := len(s.idle); count > 0 {
		conn := s.idle[count-1]
		s.idle = s.idle[:count-1]
		s.mu.Unlock()
		return conn, nil
	}
	s.mu.Unlock()
	return s.dial(ctx)
}

func (s *RedisStore) release(conn *redisConn) {
	s.mu.Lock()
	if s.closed || len(s.idle) >= s.cfg.PoolSize {
		s.mu.Unlock()
		_ = conn.Close()
		return
	}
	s.idle = append(s.idle, conn)
	s.mu.Unlock()
}

func (s *RedisStore) dial(ctx context.Context) (*redisConn, error) {
	dialer := &net.Dialer{Timeout: s.cfg.DialTimeout}
	var (
		raw net.Conn
		err error
	)
	if s.cfg.TLSConfig != nil {
		tlsDialer := &tls.Dialer{NetDialer: dialer, Config: s.cfg.TLSConfig}
		raw, err = tlsDialer.DialContext(ctx, "tcp", s.cfg.Addr)
	} else {
		raw, err = dialer.DialContext(ctx, "tcp", s.cfg.Addr)
	}
	if err != nil {
		return nil, fmt.Errorf("sharedstate: redis dial: %w", err)
	}
	conn := &redisConn{
		Conn:   raw,
		reader: bufio.NewReader(raw),
		writer: bufio.NewWriter(raw),
	}
	if s.cfg.Password != "" {
		args := []string{"AUTH", s.cfg.Password}
		if s.cfg.Username != "" {
			args = []string{"AUTH", s.cfg.Username, s.cfg.Password}
		}
		if _, err := s.run(ctx, conn, args...); err != nil {
			_ = raw.Close()
			return nil, err
		}
	}
	if s.cfg.DB != 0 {
		if _, err := s.run(ctx, conn, "SELECT", strconv.Itoa(s.cfg.DB)); err != nil {
			_ = raw.Close()
			return nil, err
		}
	}
	return conn, nil
}

type redisConn struct {
	net.Conn
	reader *bufio.Reader
	writer *bufio.Writer
}

// respValue representa uma resposta RESP2.
type respValue struct {
	typ    byte
	text   string
	number int64
	bulk   []byte
	isNil  bool
	array  []respValue
}

func (v respValue) bytes() []byte {
	if v.isNil {
		return nil
	}
	if v.typ == '$' {
		return v.bulk
	}
	return []byte(v.text)
}

func writeCommand(w *bufio.Writer, args []string) error {
	if len(args) == 0 {
		return errors.New("sharedstate: empty redis command")
	}
	if _, err := fmt.Fprintf(w, "*%d\r\n", len(args)); err != nil {
		return err
	}
	for _, arg := range args {
		if _, err := fmt.Fprintf(w, "$%d\r\n", len(arg)); err != nil {
			return err
		}
		if _, err := w.WriteString(arg); err != nil {
			return err
		}
		if _, err := w.WriteString("\r\n"); err != nil {
			return err
		}
	}
	return w.Flush()
}

func readRESP(r *bufio.Reader) (respValue, error) {
	line, err := readRESPLine(r)
	if err != nil {
		return respValue{}, err
	}
	if line == "" {
		return respValue{}, errors.New("sharedstate: empty redis reply")
	}
	switch line[0] {
	case '+':
		return respValue{typ: '+', text: line[1:]}, nil
	case '-':
		return respValue{}, fmt.Errorf("sharedstate: redis error: %s", line[1:])
	case ':':
		number, err := strconv.ParseInt(line[1:], 10, 64)
		if err != nil {
			return respValue{}, fmt.Errorf("sharedstate: invalid redis integer: %w", err)
		}
		return respValue{typ: ':', number: number}, nil
	case '$':
		size, err := strconv.Atoi(line[1:])
		if err != nil {
			return respValue{}, fmt.Errorf("sharedstate: invalid redis bulk size: %w", err)
		}
		if size < 0 {
			return respValue{typ: '$', isNil: true}, nil
		}
		buf := make([]byte, size+2)
		if _, err := io.ReadFull(r, buf); err != nil {
			return respValue{}, err
		}
		return respValue{typ: '$', bulk: buf[:size]}, nil
	case '*':
		count, err := strconv.Atoi(line[1:])
		if err != nil {
			return respValue{}, fmt.Errorf("sharedstate: invalid redis array size: %w", err)
		}
		if count < 0 {
			return respValue{typ: '*', isNil: true}, nil
		}
		items := make([]respValue, count)
		for i := range items {
			items[i], err = readRESP(r)
			if err != nil {
				return respValue{}, err
			}
		}
		return respValue{typ: '*', array: items}, nil
	default:
		return respValue{}, fmt.Errorf("sharedstate: unsupported redis reply %q", line[0])
	}
}

func readRESPLine(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if err != nil {
		return "", err
	}
	line = strings.TrimSuffix(line, "\n")
	line = strings.TrimSuffix(line, "\r")
	return line, nil
}
