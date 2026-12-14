package gofast

import (
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/Romario-Francisco-Soares/GoFastApi/sharedstate"
)

// SharedRateLimitConfig configura um rate limit de janela fixa compartilhado
// entre processos e instâncias. O contador fica no Store, então múltiplos
// workers/réplicas enxergam o mesmo limite por cliente.
type SharedRateLimitConfig struct {
	// Rate segue o formato de RateLimit: "<count>/<period>", por exemplo
	// "100/minute" ou "10000/day".
	Rate string
	// Store guarda os contadores. Obrigatório; um Store nil causa panic na
	// construção, a menos que AllowNilStore seja true (aí o middleware apenas
	// encaminha as requisições).
	Store sharedstate.Store
	// AllowNilStore permite construir o middleware sem Store. Use apenas quando
	// a ausência do store for intencional; o padrão falha no startup.
	AllowNilStore bool
	// Prefix isola as chaves no store (padrão "gofast:ratelimit:").
	Prefix string
	// Scope identifica a rota ou grupo e isola o orçamento. Middlewares
	// aplicados a rotas diferentes compartilham contadores quando o Scope é
	// vazio, então use um Scope distinto (ex.: "POST /login") para limites
	// independentes.
	Scope string
	// KeyFunc extrai a identidade do cliente (padrão: IP remoto).
	KeyFunc func(*http.Request) string
	// FailClosed rejeita requisições quando o store falha. O padrão (false)
	// deixa passar para não derrubar a aplicação junto com o store.
	FailClosed bool
	// Logger recebe falhas do store (padrão slog.Default()).
	Logger *slog.Logger
}

// RateLimitWithStore cria um rate limit de janela fixa apoiado em um
// sharedstate.Store. Diferente de RateLimit (bucket de tokens por processo),
// este contador é atômico e compartilhado entre instâncias.
func RateLimitWithStore(rate string, store sharedstate.Store) Middleware {
	return RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: rate, Store: store})
}

// RateLimitRoute cria um rate limit compartilhado isolado por rota ou grupo.
// Use como middleware da própria rota (ou via Group.Use) para que cada rota
// tenha seu próprio orçamento por cliente:
//
//	app.POST("/login", handleLogin, gofast.RateLimitRoute("10/minute", store, "POST /login"))
func RateLimitRoute(rate string, store sharedstate.Store, scope string) Middleware {
	return RateLimitWithStoreConfig(SharedRateLimitConfig{Rate: rate, Store: store, Scope: scope})
}

// RateLimitWithStoreConfig cria o middleware a partir da configuração completa.
func RateLimitWithStoreConfig(cfg SharedRateLimitConfig) Middleware {
	if cfg.Store == nil && !cfg.AllowNilStore {
		panic("gofast: RateLimitWithStoreConfig requires a Store; set AllowNilStore to opt into the old forward-only behavior")
	}
	limit, window, err := parseRateLimit(cfg.Rate)
	if err != nil {
		slog.Warn("GoFastAPI: invalid shared rate limit; using 60/minute", "rate", cfg.Rate, "error", err)
		limit, window = 60, time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	prefix := cfg.Prefix
	if prefix == "" {
		prefix = "gofast:ratelimit:"
	}
	keyFunc := cfg.KeyFunc
	if keyFunc == nil {
		keyFunc = rateLimitClientKey
	}
	retryAfter := int(window / time.Second)
	if retryAfter < 1 {
		retryAfter = 1
	}
	windowKey := strconv.Itoa(limit) + ":" + strconv.FormatInt(int64(window/time.Second), 10)
	routeScope := cfg.Scope

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if cfg.Store == nil {
				next.ServeHTTP(w, r)
				return
			}
			key := prefix + windowKey + ":" + routeScope + ":" + keyFunc(r)
			count, err := cfg.Store.Increment(r.Context(), key, 1, window)
			if err != nil {
				cfg.Logger.Warn("GoFastAPI: shared rate limit store error", "error", err)
				if cfg.FailClosed {
					writeSharedRateLimitExceeded(w, retryAfter)
					return
				}
				next.ServeHTTP(w, r)
				return
			}

			remaining := int64(limit) - count
			if remaining < 0 {
				remaining = 0
			}
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(limit))
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(remaining, 10))
			if count > int64(limit) {
				writeSharedRateLimitExceeded(w, retryAfter)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

func writeSharedRateLimitExceeded(w http.ResponseWriter, retryAfter int) {
	w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(StatusTooManyRequests)
	_, _ = w.Write([]byte(`{"error":"rate limit exceeded"}`))
}
