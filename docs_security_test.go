package gofast

import (
	"strings"
	"testing"
)

// TestSwaggerUIStandaloneLayoutPreset garante que o HTML de /docs carrega o
// preset que registra o StandaloneLayout e o inclui na inicialização do Swagger UI.
func TestSwaggerUIStandaloneLayoutPreset(t *testing.T) {
	const (
		bundle  = `https://unpkg.com/swagger-ui-dist@5/swagger-ui-bundle.js`
		preset  = `https://unpkg.com/swagger-ui-dist@5/swagger-ui-standalone-preset.js`
		presets = `presets: [SwaggerUIBundle.presets.apis, SwaggerUIStandalonePreset]`
		layout  = `layout: "StandaloneLayout"`
	)

	html := swaggerUIHTML("GoFastAPI", "/openapi.json")

	if !strings.Contains(html, layout) {
		t.Fatalf("HTML de /docs deve manter %s", layout)
	}
	if !strings.Contains(html, preset) {
		t.Errorf("HTML de /docs deve carregar %s", preset)
	}
	if !strings.Contains(html, presets) {
		t.Errorf("HTML de /docs deve incluir SwaggerUIStandalonePreset em presets")
	}

	bundleIdx := strings.Index(html, bundle)
	presetIdx := strings.Index(html, preset)
	initIdx := strings.Index(html, "SwaggerUIBundle({")
	if bundleIdx == -1 || presetIdx == -1 || initIdx == -1 {
		t.Fatalf("HTML de /docs incompleto: bundle=%d preset=%d init=%d", bundleIdx, presetIdx, initIdx)
	}
	if !(bundleIdx < presetIdx && presetIdx < initIdx) {
		t.Errorf("ordem inválida: bundle=%d preset=%d init=%d (preset deve vir entre bundle e script inline)", bundleIdx, presetIdx, initIdx)
	}
}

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
