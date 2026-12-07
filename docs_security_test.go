package gofast

import (
	"strings"
	"testing"
)

func TestDocsHTMLHasSecurityHeaders(t *testing.T) {
	pages := map[string]string{
		"swagger": swaggerUIHTML("GoFastAPI", "/openapi.json"),
		"redoc":   redocHTML("GoFastAPI", "/openapi.json"),
	}
	for name, html := range pages {
		if !strings.Contains(html, `http-equiv="Content-Security-Policy"`) {
			t.Errorf("%s: missing CSP meta", name)
		}
		if !strings.Contains(html, "frame-ancestors 'none'") {
			t.Errorf("%s: CSP must block framing", name)
		}
		if !strings.Contains(html, `name="referrer" content="no-referrer"`) {
			t.Errorf("%s: missing referrer policy", name)
		}
	}
}
