package gofast

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/middleware"
)

// Recovery recupera panics ocorridos durante o tratamento de uma requisição
// e retorna uma resposta HTTP 500 Interno, sem expor stack traces ao cliente.
// O stack trace é enviado ao logger para diagnóstico interno.
// É um wrapper sobre middleware.Recovery para exposição no pacote raiz.
func Recovery(logger *slog.Logger) Middleware {
	return middleware.Recovery(logger)
}

// RequestID injeta um cabeçalho X-Request-ID único em cada requisição,
// permitindo rastreamento de ponta a ponta em logs distribuídos.
// Se a requisição já vier com X-Request-ID, esse valor é preservado.
// É um wrapper sobre middleware.RequestID para exposição no pacote raiz.
func RequestID(headerName string) Middleware {
	return middleware.RequestID(headerName)
}

// RequestIDFromContext extrai o request ID de um contexto de requisição.
func RequestIDFromContext(r *http.Request) string {
	return middleware.RequestIDFromContext(r)
}

// CORSConfig configura o middleware de CORS (Cross-Origin Resource Sharing).
// É um alias sobre middleware.CORSConfig para exposição no pacote raiz.
type CORSConfig = middleware.CORSConfig

// CORS aplica CORS com validação de origem e preflight.
// É um wrapper sobre middleware.CORS para exposição no pacote raiz.
func CORS(config CORSConfig) Middleware {
	return middleware.CORS(config)
}

// Compression implementa compressão gzip de respostas,
// equivalente ao GZipMiddleware do FastAPI.
// É um wrapper sobre middleware.Compression para exposição no pacote raiz.
func Compression() Middleware {
	return middleware.Compression()
}

// SecurityHeadersConfig configura cabeçalhos de segurança de resposta.
// É um alias sobre middleware.SecurityHeadersConfig para exposição no pacote raiz.
type SecurityHeadersConfig = middleware.SecurityHeadersConfig

// SecurityHeaders aplica cabeçalhos de segurança (nosniff, frame-options,
// referrer-policy, HSTS opcional, CSP opcional).
// É um wrapper sobre middleware.SecurityHeaders para exposição no pacote raiz.
func SecurityHeaders(config SecurityHeadersConfig) Middleware {
	return middleware.SecurityHeaders(config)
}

// Timeout limita o tempo de execução de um handler.
// Se o handler não finalizar dentro do tempo limite, retorna 503 Service Unavailable.
// Requisições SSE e de upgrade WebSocket são encaminhadas sem buffering.
// É um wrapper sobre middleware.Timeout para exposição no pacote raiz.
func Timeout(d time.Duration) Middleware {
	return middleware.Timeout(d)
}

// ConcurrencyLimit limita o número de requisições concorrentes. Aplicado a uma
// rota ou grupo, o limite é independente por destino:
//
//	group.Use(gofast.ConcurrencyLimit(4))
//
// É um wrapper sobre middleware.ConcurrencyLimit para exposição no pacote raiz.
func ConcurrencyLimit(limit int) Middleware {
	return middleware.ConcurrencyLimit(limit)
}

// MaxConnections limita o número total de conexões ativas.
//
// O limite conta requisições em andamento no middleware, incluindo handlers
// WebSocket enquanto executam. Para limitar conexões reais do servidor, use
// ServerConfig.MaxConnections.
// É um wrapper sobre middleware.MaxConnections para exposição no pacote raiz.
func MaxConnections(max int) Middleware {
	return middleware.MaxConnections(max)
}
