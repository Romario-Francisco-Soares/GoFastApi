package middleware

import (
	"net"
	"net/http"
	"strings"
)

// ProxyConfig configura o middleware de proxy reverso.
type ProxyConfig struct {
	ProxyHeaders      bool
	TrustedProxies    []string // CIDRs ou IPs confiáveis
	ForwardedHeaders  []string // Headers a confiar (Forwarded, X-Forwarded-*)
	ForwardedAllowIPs []string // IPs permitidos para Forwarded header
	RootPath          string   // Caminho base para publicação sob prefixo
	BasePath          string   // Alias para RootPath
}

// trustedNetworks armazena as redes confiáveis parseadas.
type trustedNetworks struct {
	nets []*net.IPNet
	ips  []net.IP
}

// parseTrustedProxies parseia a lista de proxies confiáveis em redes e IPs.
func parseTrustedProxies(proxies []string) *trustedNetworks {
	tn := &trustedNetworks{}
	for _, p := range proxies {
		if strings.Contains(p, "/") {
			_, net, err := net.ParseCIDR(p)
			if err == nil {
				tn.nets = append(tn.nets, net)
			}
		} else {
			ip := net.ParseIP(p)
			if ip != nil {
				tn.ips = append(tn.ips, ip)
			}
		}
	}
	return tn
}

// isTrusted verifica se um IP é confiável.
func (tn *trustedNetworks) isTrusted(ip net.IP) bool {
	if ip == nil {
		return false
	}
	for _, ip2 := range tn.ips {
		if ip2.Equal(ip) {
			return true
		}
	}
	for _, net := range tn.nets {
		if net.Contains(ip) {
			return true
		}
	}
	return false
}

// Proxy middleware processa headers de proxy reverso (equivalente a TrustedProxies + ForwardedHeaders do Uvicorn).
func Proxy(config ProxyConfig) func(http.Handler) http.Handler {
	tn := parseTrustedProxies(config.TrustedProxies)

	// Determinar quais headers de forwarded confiar
	trustForwarded := false
	trustXForwarded := false
	for _, h := range config.ForwardedHeaders {
		switch strings.ToLower(h) {
		case "forwarded":
			trustForwarded = true
		case "x-forwarded-for", "x-forwarded-proto", "x-forwarded-host", "x-forwarded-port":
			trustXForwarded = true
		}
	}

	rootPath := config.RootPath
	if rootPath == "" {
		rootPath = config.BasePath
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Obter IP remoto do cliente
			clientIP, _, err := net.SplitHostPort(r.RemoteAddr)
			if err != nil {
				clientIP = r.RemoteAddr
			}
			ip := net.ParseIP(clientIP)

			// Se proxy headers estão habilitados e o IP é confiável, processar headers.
			// Caso contrário, remover headers de forwarding para que código
			// posterior não confie em valores enviados diretamente pelo cliente.
			trustedProxy := config.ProxyHeaders && ip != nil && tn.isTrusted(ip)
			if config.ProxyHeaders && !trustedProxy {
				stripForwardingHeaders(r.Header)
			}
			if trustedProxy {
				// Processar Forwarded header (RFC 7239)
				if trustForwarded {
					forwarded := r.Header.Get("Forwarded")
					if forwarded != "" {
						// Parse simplificado do Forwarded header
						if proto := extractForwardedParam(forwarded, "proto"); proto != "" {
							r.URL.Scheme = proto
						}
						if host := extractForwardedParam(forwarded, "host"); host != "" {
							r.Host = host
						}
						if forParam := extractForwardedParam(forwarded, "for"); forParam != "" {
							if client := cleanForwardedIP(forParam); client != "" {
								r.RemoteAddr = net.JoinHostPort(client, "0")
							}
						}
					}
				}

				// Processar X-Forwarded-*
				if trustXForwarded {
					if proto := r.Header.Get("X-Forwarded-Proto"); proto != "" {
						r.URL.Scheme = proto
					}
					if host := r.Header.Get("X-Forwarded-Host"); host != "" {
						r.Host = host
					}
					if forHeader := r.Header.Get("X-Forwarded-For"); forHeader != "" {
						// X-Forwarded-For pode conter múltiplos IPs separados por vírgula.
						// O primeiro IP válido é o cliente original.
						if client := firstForwardedIP(forHeader); client != "" {
							r.RemoteAddr = net.JoinHostPort(client, "0")
						}
					}
				}
			}

			// Aplicar root path se configurado
			if rootPath != "" && strings.HasPrefix(r.URL.Path, rootPath) {
				r.URL.Path = strings.TrimPrefix(r.URL.Path, rootPath)
				if r.URL.Path == "" {
					r.URL.Path = "/"
				}
			}

			next.ServeHTTP(w, r)
		})
	}
}

// extractForwardedParam extrai um parâmetro específico do header Forwarded.
func extractForwardedParam(forwarded, param string) string {
	// Formato: proto=https;host=example.com;for=192.168.1.1
	pairs := strings.Split(forwarded, ";")
	for _, pair := range pairs {
		pair = strings.TrimSpace(pair)
		kv := strings.SplitN(pair, "=", 2)
		if len(kv) == 2 && strings.EqualFold(kv[0], param) {
			value := strings.Trim(kv[1], `"`)
			return value
		}
	}
	return ""
}

// stripForwardingHeaders remove cabeçalhos de proxy enviados por clientes não
// confiáveis, evitando que camadas posteriores os interpretem como legítimos.
func stripForwardingHeaders(header http.Header) {
	for _, name := range []string{
		"Forwarded",
		"X-Forwarded-For",
		"X-Forwarded-Proto",
		"X-Forwarded-Host",
		"X-Forwarded-Port",
	} {
		header.Del(name)
	}
}

// firstForwardedIP retorna o primeiro IP válido de uma lista X-Forwarded-For.
func firstForwardedIP(value string) string {
	for _, part := range strings.Split(value, ",") {
		if ip := cleanForwardedIP(part); ip != "" {
			return ip
		}
	}
	return ""
}

// cleanForwardedIP normaliza um IP de Forwarded/X-Forwarded-For, removendo
// aspas, porta e colchetes de IPv6. Valores inválidos retornam "".
func cleanForwardedIP(value string) string {
	value = strings.TrimSpace(strings.Trim(value, `"`))
	if value == "" || strings.EqualFold(value, "unknown") || value == "_hidden" {
		return ""
	}
	if host, _, err := net.SplitHostPort(value); err == nil {
		value = host
	}
	value = strings.Trim(value, "[]")
	if net.ParseIP(value) == nil {
		return ""
	}
	return value
}

// TrustedHost middleware valida o Host header contra uma lista de hosts permitidos.
func TrustedHost(allowedHosts []string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := r.Host
			// Remover porta se presente
			if idx := strings.LastIndex(host, ":"); idx > 0 {
				host = host[:idx]
			}

			allowed := false
			for _, h := range allowedHosts {
				if h == "*" || h == host {
					allowed = true
					break
				}
			}

			if !allowed {
				w.WriteHeader(http.StatusForbidden)
				w.Write([]byte(`{"error":"Forbidden: invalid host"}`))
				return
			}

			next.ServeHTTP(w, r)
		})
	}
}

// HTTPSRedirect redireciona requisições HTTP para HTTPS.
func HTTPSRedirect() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Scheme != "https" && r.TLS == nil {
				// Verificar X-Forwarded-Proto
				if r.Header.Get("X-Forwarded-Proto") == "https" {
					next.ServeHTTP(w, r)
					return
				}
				// Redirecionar para HTTPS
				target := "https://" + r.Host + r.URL.Path
				if r.URL.RawQuery != "" {
					target += "?" + r.URL.RawQuery
				}
				http.Redirect(w, r, target, http.StatusPermanentRedirect)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
