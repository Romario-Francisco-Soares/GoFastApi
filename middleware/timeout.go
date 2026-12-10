package middleware

import (
	"net/http"
	"strings"
	"time"
)

// Timeout limita o tempo de execução de um handler.
//
// A implementação delega para http.TimeoutHandler: a resposta produzida pelo
// handler é bufferizada e só é copiada para o cliente quando o handler termina
// dentro do prazo. Se o prazo expirar, o cliente recebe 503 com corpo JSON e o
// resultado tardio do handler é descartado, sem escrita concorrente no
// ResponseWriter.
//
// Requisições de streaming (SSE, identificadas por Accept: text/event-stream)
// e de upgrade (WebSocket, via Connection/Upgrade) não são bufferizadas: elas
// são encaminhadas diretamente, preservando http.Flusher e http.Hijacker. Como
// o http.TimeoutHandler não implementa essas interfaces, bufferizá-las
// quebraria SSE e o handshake WebSocket. Nesses casos o prazo não é aplicado.
// Um prazo menor ou igual a zero desabilita o middleware.
func Timeout(d time.Duration) func(http.Handler) http.Handler {
	if d <= 0 {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		handler := http.TimeoutHandler(next, d, `{"error":"request timeout"}`)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isStreamingRequest(r) {
				next.ServeHTTP(w, r)
				return
			}
			handler.ServeHTTP(&timeoutContentTypeWriter{ResponseWriter: w}, r)
		})
	}
}

// isStreamingRequest detecta requisições que exigem Flush ou Hijack e, portanto,
// não podem passar pelo buffering do http.TimeoutHandler.
func isStreamingRequest(r *http.Request) bool {
	if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") ||
		strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade") {
		return true
	}
	return strings.Contains(strings.ToLower(r.Header.Get("Accept")), "text/event-stream")
}

// timeoutContentTypeWriter garante que a resposta 503 gerada pelo
// http.TimeoutHandler saia como JSON. O TimeoutHandler não define
// Content-Type e, sem isso, o net/http inferiria text/plain pelo corpo.
type timeoutContentTypeWriter struct {
	http.ResponseWriter
}

func (w *timeoutContentTypeWriter) WriteHeader(code int) {
	if code == http.StatusServiceUnavailable && w.Header().Get("Content-Type") == "" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
	}
	w.ResponseWriter.WriteHeader(code)
}
