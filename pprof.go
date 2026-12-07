package gofast

import (
	"net/http"
	"net/http/pprof"
	"strings"
)

// WithPprof habilita endpoints de profiling (net/http/pprof) no caminho
// informado. O caminho vazio usa o padrão "/debug/pprof".
//
// O profiling é desabilitado por padrão e nunca deve ser exposto publicamente:
// os endpoints revelam nomes de funções, argumentos de linha de comando e
// permitem gerar perfis de CPU com custo relevante. Habilite apenas em redes
// internas, atrás de autenticação, ou durante um incidente.
func WithPprof(path string) Option {
	return func(a *App) {
		a.pprofEnabled = true
		if trimmed := strings.TrimSpace(path); trimmed != "" {
			a.pprofPath = trimmed
		}
	}
}

// setupPprof monta os handlers de profiling quando habilitados explicitamente.
func (a *App) setupPprof() {
	if !a.pprofEnabled {
		return
	}

	prefix := "/" + strings.Trim(a.pprofPath, "/")
	if prefix == "/" {
		prefix = "/debug/pprof"
	}

	// pprof.Index resolve perfis nomeados a partir de "/debug/pprof/". O mount
	// do router remove o prefixo antes de delegar, então restauramos o caminho
	// canônico independentemente do prefixo configurado.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "" {
			path = "/"
		}

		clone := r.Clone(r.Context())
		u := *r.URL
		u.Path = "/debug/pprof" + path
		clone.URL = &u

		switch path {
		case "/", "":
			pprof.Index(w, clone)
		case "/cmdline":
			pprof.Cmdline(w, clone)
		case "/profile":
			pprof.Profile(w, clone)
		case "/symbol":
			pprof.Symbol(w, clone)
		case "/trace":
			pprof.Trace(w, clone)
		default:
			// Perfis nomeados (heap, goroutine, allocs, block, mutex, threadcreate).
			pprof.Index(w, clone)
		}
	})

	a.Mount(prefix, handler)
}
