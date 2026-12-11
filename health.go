package gofast

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// HealthStatus representa o status de saúde da aplicação.
type HealthStatus string

const (
	// HealthStatusLive indica que a aplicação está viva (processo rodando).
	HealthStatusLive HealthStatus = "live"
	// HealthStatusReady indica que a aplicação está pronta para receber tráfego.
	HealthStatusReady HealthStatus = "ready"
)

// HealthChecker é uma função que verifica a saúde de um componente.
type HealthChecker func() error

// HealthManager gerencia health checks da aplicação.
type HealthManager struct {
	mu        sync.RWMutex
	checkers  map[string]HealthChecker
	live      bool
	ready     bool
	startTime time.Time
}

// NewHealthManager cria um novo gerenciador de health checks.
func NewHealthManager() *HealthManager {
	return &HealthManager{
		checkers:  make(map[string]HealthChecker),
		live:      true,
		ready:     false,
		startTime: time.Now(),
	}
}

// RegisterChecker registra um health checker para um componente.
func (h *HealthManager) RegisterChecker(name string, checker HealthChecker) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.checkers[name] = checker
}

// SetReady define se a aplicação está pronta para receber tráfego.
func (h *HealthManager) SetReady(ready bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ready = ready
}

// IsReady retorna se a aplicação está pronta.
func (h *HealthManager) IsReady() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.ready
}

// IsLive retorna se a aplicação está viva.
func (h *HealthManager) IsLive() bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.live
}

// defaultHealthCheckTimeout limita quanto /health/ready espera por checker.
const defaultHealthCheckTimeout = 2 * time.Second

// Check executa todos os health checks registrados com o timeout padrão.
func (h *HealthManager) Check() map[string]error {
	return h.CheckWithTimeout(defaultHealthCheckTimeout)
}

// CheckWithTimeout executa todos os checkers em paralelo. Cada checker tem seu
// próprio limite de tempo e panics são convertidos em erro, então um componente
// travado não bloqueia a resposta de readiness para sempre.
func (h *HealthManager) CheckWithTimeout(timeout time.Duration) map[string]error {
	h.mu.RLock()
	checkers := make(map[string]HealthChecker, len(h.checkers))
	for k, v := range h.checkers {
		checkers[k] = v
	}
	h.mu.RUnlock()

	type checkResult struct {
		name string
		err  error
	}
	done := make(chan checkResult, len(checkers))
	for name, checker := range checkers {
		name, checker := name, checker
		go func() {
			done <- checkResult{name: name, err: runHealthChecker(checker, timeout)}
		}()
	}

	results := make(map[string]error, len(checkers))
	for range checkers {
		result := <-done
		results[result.name] = result.err
	}
	return results
}

func runHealthChecker(checker HealthChecker, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if recovered := recover(); recovered != nil {
				done <- fmt.Errorf("health check panic: %v", recovered)
			}
		}()
		if checker == nil {
			done <- fmt.Errorf("health check is nil")
			return
		}
		done <- checker()
	}()
	if timeout <= 0 {
		return <-done
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		return err
	case <-timer.C:
		return fmt.Errorf("health check timed out after %s", timeout)
	}
}

// HealthResponse representa a resposta de um health check.
type HealthResponse struct {
	Status    string            `json:"status"`
	Uptime    string            `json:"uptime"`
	Checks    map[string]string `json:"checks,omitempty"`
	Timestamp string            `json:"timestamp"`
}

// HealthHandler retorna um handler HTTP para health checks.
func (h *HealthManager) HealthHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		live := h.live
		ready := h.ready
		startTime := h.startTime
		h.mu.RUnlock()

		checks := h.Check()

		checkResults := make(map[string]string)
		allHealthy := true
		for name, err := range checks {
			if err != nil {
				checkResults[name] = "unhealthy: " + err.Error()
				allHealthy = false
			} else {
				checkResults[name] = "healthy"
			}
		}

		status := "ok"
		if !live {
			status = "dead"
			allHealthy = false
		} else if !ready {
			status = "not ready"
			allHealthy = false
		} else if !allHealthy {
			status = "degraded"
		}

		response := HealthResponse{
			Status:    status,
			Uptime:    time.Since(startTime).String(),
			Checks:    checkResults,
			Timestamp: time.Now().UTC().Format(time.RFC3339),
		}

		w.Header().Set("Content-Type", "application/json")
		if status == "ok" {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		json.NewEncoder(w).Encode(response)
	}
}

// LiveHandler retorna um handler para liveness check (simples, sem dependências externas).
func (h *HealthManager) LiveHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		live := h.live
		h.mu.RUnlock()

		w.Header().Set("Content-Type", "application/json")
		if live {
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]string{"status": "live"})
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{"status": "dead"})
		}
	}
}

// ReadyHandler retorna um handler para readiness check (verifica dependências).
func (h *HealthManager) ReadyHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h.mu.RLock()
		ready := h.ready
		h.mu.RUnlock()

		checks := h.Check()

		checkResults := make(map[string]string)
		allHealthy := true
		for name, err := range checks {
			if err != nil {
				checkResults[name] = "unhealthy: " + err.Error()
				allHealthy = false
			} else {
				checkResults[name] = "healthy"
			}
		}

		w.Header().Set("Content-Type", "application/json")
		if ready && allHealthy {
			w.WriteHeader(http.StatusOK)
			json.NewEncoder(w).Encode(map[string]string{"status": "ready"})
		} else {
			w.WriteHeader(http.StatusServiceUnavailable)
			json.NewEncoder(w).Encode(map[string]string{
				"status": "not ready",
				"checks": "see details",
			})
		}
	}
}
