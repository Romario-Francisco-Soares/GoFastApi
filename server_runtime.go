package gofast

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"
)

// Defaults de segurança aplicados quando a configuração deixa o campo zerado.
// ReadTimeout e WriteTimeout permanecem opcionais (0 = sem timeout) porque
// streaming/SSE/WebSocket precisam de conexões de longa duração; habilite-os
// explicitamente quando a aplicação não fizer streaming.
const (
	defaultReadHeaderTimeout    = 5 * time.Second
	defaultIdleTimeout          = 75 * time.Second
	defaultMaxHeaderBytes       = 1 << 20 // 1 MiB
	defaultGracefulTimeout      = 30 * time.Second
	defaultShutdownHooksTimeout = 10 * time.Second
	defaultDrainTimeout         = 5 * time.Second
)

// normalizeServerConfig preenche valores seguros para campos zerados.
func normalizeServerConfig(cfg ServerConfig) ServerConfig {
	if cfg.ReadHeaderTimeout <= 0 {
		cfg.ReadHeaderTimeout = defaultReadHeaderTimeout
	}
	if cfg.IdleTimeout <= 0 {
		cfg.IdleTimeout = defaultIdleTimeout
	}
	if cfg.MaxHeaderBytes <= 0 {
		cfg.MaxHeaderBytes = defaultMaxHeaderBytes
	}
	if cfg.GracefulTimeout <= 0 {
		cfg.GracefulTimeout = defaultGracefulTimeout
	}
	if cfg.ShutdownHooksTimeout <= 0 {
		cfg.ShutdownHooksTimeout = defaultShutdownHooksTimeout
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = defaultDrainTimeout
	}
	return cfg
}

// newHTTPServer cria um http.Server com timeouts normalizados, error log
// integrado ao logger e limite de conexões (quando configurado).
func newHTTPServer(cfg ServerConfig, handler http.Handler, logger *slog.Logger) *http.Server {
	if logger == nil {
		logger = cfg.ErrorLogger
	}
	if logger == nil {
		logger = slog.Default()
	}
	cfg = normalizeServerConfig(cfg)
	srv := &http.Server{
		Handler:           handler,
		ReadTimeout:       cfg.ReadTimeout,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}
	configureHTTPServer(srv, cfg, logger)
	return srv
}

// configureHTTPServer aplica opções comuns a um http.Server já criado.
func configureHTTPServer(srv *http.Server, cfg ServerConfig, logger *slog.Logger) {
	if srv == nil {
		return
	}
	if logger != nil {
		srv.ErrorLog = slog.NewLogLogger(logger.Handler(), slog.LevelWarn)
	}
	srv.SetKeepAlivesEnabled(!cfg.DisableKeepAlives)
	if cfg.MaxConnections > 0 {
		var active atomic.Int64
		max := int64(cfg.MaxConnections)
		srv.ConnState = func(conn net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				if active.Add(1) > max {
					_ = conn.Close()
				}
			case http.StateClosed, http.StateHijacked:
				// StateHijacked é terminal para a contagem do servidor.
				active.Add(-1)
			}
		}
	}
}

// shutdownHTTPServer tenta um desligamento graceful e força o fechamento das
// conexões restantes quando o contexto expira, evitando processos pendurados.
func shutdownHTTPServer(ctx context.Context, srv *http.Server, logger *slog.Logger) error {
	if srv == nil {
		return nil
	}
	err := srv.Shutdown(ctx)
	if err == nil {
		return nil
	}
	if logger != nil {
		logger.Warn("graceful shutdown incomplete; forcing connection close", "error", err)
	}
	if closeErr := srv.Close(); closeErr != nil && logger != nil {
		logger.Warn("forced server close failed", "error", closeErr)
	}
	return err
}

// classifyServeError converte erros esperados de encerramento em nil.
func classifyServeError(err error) error {
	if err == nil || errors.Is(err, http.ErrServerClosed) || errors.Is(err, net.ErrClosed) {
		return nil
	}
	return err
}
