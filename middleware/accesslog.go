package middleware

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"time"
)

// AccessLogConfig configura o middleware de access log.
type AccessLogConfig struct {
	Logger     *slog.Logger
	Writer     io.Writer
	Levels     slog.Level
	SkipPaths  []string // caminhos a não logar (ex: /health)
	SkipStatus []int    // status codes a não logar
	Colors     bool     // usar cores no terminal (dev mode)
}

// AccessLog middleware registra logs estruturados de cada requisição (equivalente ao access log do Uvicorn).
func AccessLog(config AccessLogConfig) func(http.Handler) http.Handler {
	logger := config.Logger
	if logger == nil {
		if config.Writer == nil {
			config.Writer = os.Stderr
		}
		level := config.Levels
		if level == 0 {
			level = slog.LevelInfo
		}
		opts := &slog.HandlerOptions{
			Level: level,
		}
		handler := slog.NewTextHandler(config.Writer, opts)
		logger = slog.New(handler)
	}

	skipPaths := make(map[string]bool)
	for _, p := range config.SkipPaths {
		skipPaths[p] = true
	}

	skipStatus := make(map[int]bool)
	for _, s := range config.SkipStatus {
		skipStatus[s] = true
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()

			// Capturar status code via response writer wrapper
			rw := &responseWriterWrapper{
				ResponseWriter: w,
				statusCode:     http.StatusOK,
			}

			next.ServeHTTP(rw, r)

			duration := time.Since(start)

			// Verificar se deve pular o log
			if skipPaths[r.URL.Path] {
				return
			}
			if skipStatus[rw.statusCode] {
				return
			}

			// Obter IP do cliente
			clientIP := ""
			if ip, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
				clientIP = ip
			}

			// Não logar Authorization, Cookie ou bodies por padrão. Valores de
			// query potencialmente sensíveis (tokens, senhas, chaves) são
			// substituídos por REDACTED.
			attrs := []any{
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.String("query", redactQuery(r.URL.RawQuery)),
				slog.Int("status", rw.statusCode),
				slog.String("duration", duration.String()),
				slog.String("client_ip", clientIP),
				slog.String("user_agent", r.UserAgent()),
				slog.String("referer", r.Referer()),
				slog.Int("size", rw.size),
			}

			// Adicionar request_id se presente
			if reqID := r.Header.Get("X-Request-ID"); reqID != "" {
				attrs = append(attrs, slog.String("request_id", reqID))
			}

			// Determinar nível de log baseado no status
			level := slog.LevelInfo
			if rw.statusCode >= 500 {
				level = slog.LevelError
			} else if rw.statusCode >= 400 {
				level = slog.LevelWarn
			}

			// Formato de mensagem similar ao Uvicorn
			msg := fmt.Sprintf("%s %s - %d", r.Method, r.URL.Path, rw.statusCode)

			logger.Log(r.Context(), level, msg, attrs...)
		})
	}
}

// sensitiveQueryKeys lista parâmetros que nunca devem aparecer no access log.
var sensitiveQueryKeys = map[string]bool{
	"token":         true,
	"access_token":  true,
	"refresh_token": true,
	"id_token":      true,
	"api_key":       true,
	"apikey":        true,
	"key":           true,
	"password":      true,
	"passwd":        true,
	"secret":        true,
	"client_secret": true,
	"signature":     true,
	"sig":           true,
	"code":          true,
	"auth":          true,
}

// redactQuery preserva os parâmetros não sensíveis e mascara os demais. A
// ordenação é estável (url.Values.Encode) para logs previsíveis.
func redactQuery(raw string) string {
	if raw == "" {
		return ""
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return "<invalid>"
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if sensitiveQueryKeys[strings.ToLower(key)] {
			values[key] = []string{"REDACTED"}
		}
	}
	return values.Encode()
}

// responseWriterWrapper captura o status code e tamanho da resposta.
type responseWriterWrapper struct {
	http.ResponseWriter
	statusCode int
	size       int
	written    bool
}

func (w *responseWriterWrapper) WriteHeader(code int) {
	w.statusCode = code
	w.written = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *responseWriterWrapper) Write(data []byte) (int, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(data)
	w.size += n
	return n, err
}

// Flush implementa http.Flusher para SSE e respostas incrementais.
func (w *responseWriterWrapper) Flush() {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Hijack implementa http.Hijacker para o upgrade de WebSocket.
func (w *responseWriterWrapper) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Unwrap permite que http.ResponseController acesse o writer original.
func (w *responseWriterWrapper) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// ReadFrom preserva o caminho otimizado de cópia (sendfile) quando disponível.
func (w *responseWriterWrapper) ReadFrom(src io.Reader) (int64, error) {
	if !w.written {
		w.WriteHeader(http.StatusOK)
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		n, err := rf.ReadFrom(src)
		w.size += int(n)
		return n, err
	}
	n, err := io.Copy(w.ResponseWriter, src)
	w.size += int(n)
	return n, err
}

// Garante em tempo de compilação que o wrapper preserva as interfaces opcionais
// usadas por streaming, WebSocket e cópia otimizada.
var (
	_ http.ResponseWriter = (*responseWriterWrapper)(nil)
	_ http.Flusher        = (*responseWriterWrapper)(nil)
	_ http.Hijacker       = (*responseWriterWrapper)(nil)
	_ io.ReaderFrom       = (*responseWriterWrapper)(nil)
)
