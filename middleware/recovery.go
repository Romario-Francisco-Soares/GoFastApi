package middleware

import (
	"bufio"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"runtime/debug"
)

// Recovery recupera panics ocorridos durante o tratamento de uma requisição
// e retorna uma resposta HTTP 500 Interno, sem expor stack traces ao cliente.
// O stack trace é enviado ao logger para diagnóstico interno.
//
// A recuperação é isolada por requisição: a conexão/keep-alive continua
// atendendo as próximas requisições. Se a resposta já tiver começado a ser
// escrita, a conexão é abortada para o cliente não interpretar um corpo
// truncado como resposta completa.
func Recovery(logger *slog.Logger) func(http.Handler) http.Handler {
	if logger == nil {
		logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw := &recoveryWriter{ResponseWriter: w}
			defer func() {
				rec := recover()
				if rec == nil {
					return
				}
				// ErrAbortHandler é o sinal padrão do net/http para abortar uma
				// resposta sem logar; deve continuar subindo.
				if rec == http.ErrAbortHandler {
					panic(rec)
				}

				logger.Error("panic recuperado em handler HTTP",
					"panic", fmt.Sprintf("%v", rec),
					"method", r.Method,
					"path", r.URL.Path,
					"stack", string(debug.Stack()),
				)

				if rw.wroteHeader {
					// Resposta parcial já enviada: não é possível trocar o
					// status; aborta a conexão em vez de entregar corpo truncado.
					panic(http.ErrAbortHandler)
				}

				rw.Header().Set("Content-Type", "application/json")
				rw.WriteHeader(http.StatusInternalServerError)
				// Nunca expor stack ou details internos ao cliente
				_, _ = fmt.Fprint(rw, `{"error":"erro interno do servidor"}`)
			}()

			next.ServeHTTP(rw, r)
		})
	}
}

// recoveryWriter rastreia se a resposta já começou, preservando as interfaces
// opcionais usadas por streaming e WebSocket (Flusher, Hijacker, ReaderFrom).
type recoveryWriter struct {
	http.ResponseWriter
	wroteHeader bool
}

func (w *recoveryWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *recoveryWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap permite que http.ResponseController acesse o writer original.
func (w *recoveryWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *recoveryWriter) Flush() {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *recoveryWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

func (w *recoveryWriter) ReadFrom(src io.Reader) (int64, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	if rf, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return rf.ReadFrom(src)
	}
	return io.Copy(w.ResponseWriter, src)
}
