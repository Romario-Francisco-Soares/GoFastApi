package middleware

import (
	"net/http"
	"strconv"
	"time"
)

// SecurityHeadersConfig configura cabeçalhos de segurança de resposta.
// Os valores padrão são seguros: X-Content-Type-Options=nosniff,
// X-Frame-Options=DENY e Referrer-Policy=no-referrer.
type SecurityHeadersConfig struct {
	// HSTS habilita Strict-Transport-Security quando maior que zero.
	HSTS                  time.Duration
	HSTSIncludeSubdomains bool
	HSTSPreload           bool
	// FrameOptions sobrescreve X-Frame-Options (padrão "DENY").
	FrameOptions string
	// ReferrerPolicy sobrescreve Referrer-Policy (padrão "no-referrer").
	ReferrerPolicy string
	// PermissionsPolicy e ContentSecurityPolicy são opcionais.
	PermissionsPolicy       string
	ContentSecurityPolicy   string
	CrossOriginOpenerPolicy string
}

// SecurityHeaders aplica cabeçalhos de segurança antes do handler.
func SecurityHeaders(config SecurityHeadersConfig) func(http.Handler) http.Handler {
	frameOptions := config.FrameOptions
	if frameOptions == "" {
		frameOptions = "DENY"
	}
	referrerPolicy := config.ReferrerPolicy
	if referrerPolicy == "" {
		referrerPolicy = "no-referrer"
	}

	hsts := ""
	if config.HSTS > 0 {
		seconds := int64(config.HSTS / time.Second)
		if seconds < 1 {
			seconds = 1
		}
		hsts = "max-age=" + strconv.FormatInt(seconds, 10)
		if config.HSTSIncludeSubdomains {
			hsts += "; includeSubDomains"
		}
		if config.HSTSPreload {
			hsts += "; preload"
		}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			header := w.Header()
			header.Set("X-Content-Type-Options", "nosniff")
			if frameOptions != "" {
				header.Set("X-Frame-Options", frameOptions)
			}
			if referrerPolicy != "" {
				header.Set("Referrer-Policy", referrerPolicy)
			}
			if hsts != "" {
				header.Set("Strict-Transport-Security", hsts)
			}
			if config.PermissionsPolicy != "" {
				header.Set("Permissions-Policy", config.PermissionsPolicy)
			}
			if config.ContentSecurityPolicy != "" {
				header.Set("Content-Security-Policy", config.ContentSecurityPolicy)
			}
			if config.CrossOriginOpenerPolicy != "" {
				header.Set("Cross-Origin-Opener-Policy", config.CrossOriginOpenerPolicy)
			}
			next.ServeHTTP(w, r)
		})
	}
}
