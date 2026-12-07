// Command benchserver sobe um alvo mínimo e reproduzível para o loadtest:
// mesmas rotas do servidor de exemplo, sem access log e sem métricas, para
// medir o custo do framework + net/http sem I/O de logging no caminho.
//
//	go run ./loadtest/benchserver -addr 127.0.0.1:18080
//	go run ./loadtest/benchserver -addr 127.0.0.1:18443 \
//	  -tls-cert cert.pem -tls-key key.pem -workers 4
package main

import (
	"flag"
	"fmt"
	"log"
	"strings"

	gofast "github.com/Romario-Francisco-Soares/GoFastApi"
)

type itemPayload struct {
	Name string `json:"name"`
}

func (p *itemPayload) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("name is required")
	}
	return nil
}

type itemResponse struct {
	ItemID string `json:"item_id"`
	Limit  int    `json:"limit"`
	Q      string `json:"q"`
}

type listQuery struct {
	Limit int    `query:"limit" default:"20" min:"1" max:"100"`
	Q     string `query:"q"`
}

func main() {
	addr := flag.String("addr", "127.0.0.1:18080", "endereço de escuta")
	workers := flag.Int("workers", 1, "número de processos workers (>1 requer Unix)")
	certFile := flag.String("tls-cert", "", "certificado TLS (PEM)")
	keyFile := flag.String("tls-key", "", "chave TLS (PEM)")
	http2 := flag.Bool("http2", false, "habilita HTTP/2 quando TLS está configurado")
	flag.Parse()

	if (*certFile == "") != (*keyFile == "") {
		log.Fatal("-tls-cert e -tls-key devem ser informados juntos")
	}
	if *workers < 1 {
		log.Fatal("-workers deve ser >= 1")
	}

	app := gofast.New(gofast.Title("GoFastAPI benchserver"))

	app.GET("/", func(ctx *gofast.Context) (any, error) {
		return gofast.OK(map[string]string{"message": "ok"}), nil
	})
	app.GET("/health", func(ctx *gofast.Context) (any, error) {
		return gofast.OK(map[string]string{"status": "ok"}), nil
	})
	app.GET("/items/{item_id}", func(ctx *gofast.Context, itemID string, query listQuery) (any, error) {
		return gofast.OK(itemResponse{ItemID: itemID, Limit: query.Limit, Q: query.Q}), nil
	})
	app.POST("/items", func(ctx *gofast.Context, input itemPayload) (any, error) {
		return gofast.Created(map[string]string{"name": input.Name}), nil
	})
	app.POST("/upload", func(ctx *gofast.Context) (any, error) {
		file, err := ctx.FormFile("file")
		if err != nil {
			return gofast.NewJSONResponse(map[string]string{"error": "file is required"}, gofast.StatusBadRequest), nil
		}
		return gofast.Created(map[string]any{
			"filename":     file.Filename,
			"size":         file.Size,
			"content_type": file.ContentType,
		}), nil
	})

	cfg := gofast.DefaultServerConfig()
	cfg.Addr = *addr
	cfg.AccessLog = false
	cfg.Workers = *workers
	cfg.CertFile = *certFile
	cfg.KeyFile = *keyFile
	cfg.HTTP2 = *http2
	if err := app.Run(cfg); err != nil {
		log.Fatal(err)
	}
}
