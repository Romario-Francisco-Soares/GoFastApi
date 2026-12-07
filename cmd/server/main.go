package main

import (
	"fmt"
	"log"
	"os"
	"strings"

	gofast "github.com/Romario-Francisco-Soares/GoFastApi"
)

type createItemPayload struct {
	Name string `json:"name"`
}

func (p *createItemPayload) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return fmt.Errorf("name is required")
	}
	return nil
}

type listItemsQuery struct {
	Limit int    `query:"limit" default:"20" min:"1" max:"100"`
	Q     string `query:"q"`
}

type itemResponse struct {
	ItemID string `json:"item_id"`
	Limit  int    `json:"limit"`
	Q      string `json:"q"`
}

func main() {
	app := gofast.New(
		gofast.Title("GoFastAPI Example"),
		gofast.Version("1.0.0"),
		gofast.Description("Aplicação de exemplo do GoFastAPI"),
		gofast.WithMetrics(),
	)

	app.GET("/", func(ctx *gofast.Context) (any, error) {
		return gofast.OK(map[string]string{
			"message":  "Hello from GoFastAPI",
			"trace_id": ctx.TraceID(),
		}), nil
	})

	app.GET("/items/{item_id}", func(ctx *gofast.Context, itemID string, query listItemsQuery) (any, error) {
		return gofast.OK(itemResponse{ItemID: itemID, Limit: query.Limit, Q: query.Q}), nil
	}, gofast.ResponseModel(itemResponse{}))

	app.POST("/items", func(ctx *gofast.Context, input createItemPayload) (any, error) {
		return gofast.Created(map[string]string{"name": input.Name}), nil
	}, gofast.ResponseModel(map[string]string{}))

	// Com argumentos, delega para a CLI embutida (version, routes, openapi,
	// health...). Sem argumentos, sobe o servidor de exemplo.
	if len(os.Args) > 1 {
		os.Exit(app.RunCLI(os.Args[1:]))
	}

	cfg := gofast.DefaultServerConfig()
	cfg.Addr = ":8000"
	if err := app.Run(cfg); err != nil {
		log.Fatal(err)
	}
}
