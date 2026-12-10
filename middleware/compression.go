package middleware

import (
	"bufio"
	"compress/gzip"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
)

// Compression implementa compressão gzip de respostas,
// equivalente ao GZipMiddleware do FastAPI.
//
// A compressão é aplicada apenas quando o cliente aceita gzip (q > 0), o
// método não é HEAD, a resposta tem corpo e o Content-Type é comprimível.
// Respostas 204/304, SSE (text/event-stream), WebSocket e conteúdos já
// codificados não são comprimidos. Vary: Accept-Encoding é sempre emitido.
func Compression() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			addVary(w.Header(), "Accept-Encoding")

			if r.Method == http.MethodHead ||
				!acceptsGzip(r) ||
				strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
				next.ServeHTTP(w, r)
				return
			}

			gw := &gzipResponseWriter{ResponseWriter: w}
			defer gw.close()
			next.ServeHTTP(gw, r)
		})
	}
}

// gzipResponseWriter decide a compressão apenas quando o status e o
// Content-Type são conhecidos, evitando anunciar gzip em 204/304/SSE.
type gzipResponseWriter struct {
	http.ResponseWriter
	gz          *gzip.Writer
	wroteHeader bool
	compress    bool
}

func (w *gzipResponseWriter) WriteHeader(code int) {
	if w.wroteHeader {
		return
	}
	w.wroteHeader = true

	header := w.ResponseWriter.Header()
	if code >= 200 && code != http.StatusNoContent && code != http.StatusNotModified &&
		header.Get("Content-Encoding") == "" &&
		compressibleContentType(header.Get("Content-Type")) {
		w.compress = true
		header.Set("Content-Encoding", "gzip")
		header.Del("Content-Length")
		w.gz = gzip.NewWriter(w.ResponseWriter)
	}

	w.ResponseWriter.WriteHeader(code)
}

func (w *gzipResponseWriter) Write(b []byte) (int, error) {
	if !w.wroteHeader {
		if len(b) > 0 && w.ResponseWriter.Header().Get("Content-Type") == "" {
			w.ResponseWriter.Header().Set("Content-Type", http.DetectContentType(b))
		}
		w.WriteHeader(http.StatusOK)
	}
	if w.compress && w.gz != nil {
		return w.gz.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

// Flush implementa http.Flusher para streaming não comprimido (SSE).
func (w *gzipResponseWriter) Flush() {
	if !w.wroteHeader {
		w.WriteHeader(http.StatusOK)
	}
	if w.gz != nil {
		_ = w.gz.Flush()
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

// Unwrap permite que http.ResponseController acesse o writer original.
func (w *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// Hijack implementa http.Hijacker para que upgrades (WebSocket) atravessem o
// wrapper quando ele estiver ativo. Requisições de upgrade normalmente já são
// encaminhadas sem compressão; esta implementação mantém a compatibilidade com
// http.ResponseController em qualquer caminho.
func (w *gzipResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	return http.NewResponseController(w.ResponseWriter).Hijack()
}

// Garante em tempo de compilação que o wrapper preserva as interfaces
// opcionais esperadas pela cadeia HTTP.
var (
	_ http.Flusher  = (*gzipResponseWriter)(nil)
	_ http.Hijacker = (*gzipResponseWriter)(nil)
)

func (w *gzipResponseWriter) close() {
	if w.gz != nil {
		_ = w.gz.Close()
	}
}

// acceptsGzip verifica Accept-Encoding respeitando gzip;q=0.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		fields := strings.Split(part, ";")
		if !strings.EqualFold(strings.TrimSpace(fields[0]), "gzip") {
			continue
		}
		for _, param := range fields[1:] {
			param = strings.TrimSpace(param)
			lower := strings.ToLower(param)
			if !strings.HasPrefix(lower, "q=") {
				continue
			}
			q, err := strconv.ParseFloat(strings.TrimSpace(param[2:]), 64)
			return err == nil && q > 0
		}
		return true
	}
	return false
}

// compressibleContentType indica se o Content-Type se beneficia de gzip.
func compressibleContentType(contentType string) bool {
	if contentType == "" {
		return true
	}
	mediaType, _, err := mime.ParseMediaType(contentType)
	if err != nil {
		mediaType = strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	}
	mediaType = strings.ToLower(mediaType)

	if mediaType == "text/event-stream" {
		return false
	}
	if strings.HasPrefix(mediaType, "text/") {
		return true
	}
	switch mediaType {
	case "application/json", "application/javascript", "application/x-javascript",
		"application/xml", "application/xhtml+xml", "application/problem+json",
		"application/problem+xml", "image/svg+xml", "application/wasm":
		return true
	}
	return strings.HasSuffix(mediaType, "+json") || strings.HasSuffix(mediaType, "+xml")
}
