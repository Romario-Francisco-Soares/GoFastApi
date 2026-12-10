package gofast

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// CLI é a interface de linha de comando do GoFastAPI.
type CLI struct {
	app    *App
	args   []string
	logger *slog.Logger
}

// NewCLI cria uma nova instância da CLI.
func NewCLI(app *App, args []string) *CLI {
	return &CLI{
		app:    app,
		args:   args,
		logger: slog.Default(),
	}
}

// Run executa o comando CLI.
func (c *CLI) Run() int {
	if len(c.args) < 1 {
		c.printUsage()
		return 1
	}

	command := c.args[0]

	switch command {
	case "run":
		return c.runCmd(c.args[1:])
	case "dev":
		return c.devCmd(c.args[1:])
	case "openapi":
		return c.openapiCmd(c.args[1:])
	case "routes":
		return c.routesCmd(c.args[1:])
	case "version":
		return c.versionCmd()
	case "health":
		return c.healthCmd(c.args[1:])
	case "help", "--help", "-h":
		c.printUsage()
		return 0
	default:
		fmt.Printf("Comando desconhecido: %s\n\n", command)
		c.printUsage()
		return 1
	}
}

func (c *CLI) runCmd(args []string) int {
	addr := "127.0.0.1:8000"
	reload := false
	logLevel := "info"
	workers := 1

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--host":
			if i+1 < len(args) {
				addr = args[i+1] + ":8000"
				i++
			}
		case "--port":
			if i+1 < len(args) {
				if addr == "127.0.0.1:8000" {
					addr = "127.0.0.1:" + args[i+1]
				} else {
					parts := strings.Split(addr, ":")
					addr = parts[0] + ":" + args[i+1]
				}
				i++
			}
		case "--addr":
			if i+1 < len(args) {
				addr = args[i+1]
				i++
			}
		case "--reload":
			reload = true
		case "--log-level":
			if i+1 < len(args) {
				logLevel = args[i+1]
				i++
			}
		case "--workers":
			if i+1 < len(args) {
				fmt.Sscanf(args[i+1], "%d", &workers)
				i++
			}
		}
	}

	c.logger.Info("Iniciando servidor GoFastAPI em modo produção",
		"addr", addr, "reload", reload, "log_level", logLevel, "workers", workers)

	cfg := DefaultServerConfig()
	cfg.Addr = addr
	cfg.Reload = reload
	cfg.LogLevel = logLevel
	cfg.Workers = workers
	cfg.AccessLog = true
	cfg.HandleSignals = true

	if err := c.app.Run(cfg); err != nil {
		c.logger.Error("Erro ao iniciar servidor", "error", err)
		return 1
	}

	return 0
}

func (c *CLI) devCmd(args []string) int {
	addr := "127.0.0.1:8000"
	// O modo dev habilita hot reload por padrão: arquivos .go são monitorados,
	// o binário é recompilado e um novo processo assume o servidor.
	reload := true
	logLevel := "debug"

	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--host":
			if i+1 < len(args) {
				addr = args[i+1] + ":8000"
				i++
			}
		case "--port":
			if i+1 < len(args) {
				if addr == "127.0.0.1:8000" {
					addr = "127.0.0.1:" + args[i+1]
				} else {
					parts := strings.Split(addr, ":")
					addr = parts[0] + ":" + args[i+1]
				}
				i++
			}
		case "--addr":
			if i+1 < len(args) {
				addr = args[i+1]
				i++
			}
		case "--reload":
			reload = true
		case "--no-reload":
			reload = false // mantido por compatibilidade com scripts existentes
		case "--log-level":
			if i+1 < len(args) {
				logLevel = args[i+1]
				i++
			}
		}
	}

	c.logger.Info("Iniciando servidor GoFastAPI em modo desenvolvimento",
		"addr", addr, "reload", reload, "log_level", logLevel)

	cfg := DefaultServerConfig()
	cfg.Addr = addr
	cfg.Reload = reload
	cfg.LogLevel = logLevel
	cfg.Workers = 1
	cfg.AccessLog = true
	cfg.AccessLogColors = true
	cfg.HandleSignals = true

	if err := c.app.Run(cfg); err != nil {
		c.logger.Error("Erro ao iniciar servidor", "error", err)
		return 1
	}

	return 0
}

func (c *CLI) openapiCmd(args []string) int {
	outFile := ""
	indent := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch arg {
		case "--out", "-o":
			if i+1 < len(args) {
				outFile = args[i+1]
				i++
			}
		case "--indent", "--pretty":
			indent = true
		}
	}

	doc := c.app.OpenAPI()
	data, err := marshalJSON(doc, indent)
	if err != nil {
		c.logger.Error("Erro ao serializar OpenAPI", "error", err)
		return 1
	}

	if outFile != "" {
		if err := os.WriteFile(outFile, data, 0644); err != nil {
			c.logger.Error("Erro ao salvar OpenAPI", "error", err)
			return 1
		}
		c.logger.Info("OpenAPI exportado", "file", outFile)
	} else {
		fmt.Println(string(data))
	}

	return 0
}

func (c *CLI) routesCmd(args []string) int {
	jsonOutput := false
	outFile := ""
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "--json":
			jsonOutput = true
		case "--out", "-o":
			if i+1 < len(args) {
				outFile = args[i+1]
				i++
			}
		}
	}

	c.app.router.mergeSubRouters()
	c.app.router.mu.RLock()
	routes := append([]*Route(nil), c.app.router.allRoutes...)
	c.app.router.mu.RUnlock()

	var output string
	if jsonOutput {
		items := make([]cliRouteInfo, 0, len(routes))
		for _, route := range routes {
			items = append(items, cliRouteInfo{
				Method:      route.Method,
				Path:        route.Path,
				OperationID: route.OperationID,
				Summary:     route.Summary,
				Tags:        append([]string(nil), route.Tags...),
			})
		}
		data, err := marshalJSON(items, true)
		if err != nil {
			c.logger.Error("Erro ao serializar rotas", "error", err)
			return 1
		}
		output = string(data) + "\n"
	} else if len(routes) == 0 {
		output = "Nenhuma rota registrada.\n"
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "%-12s %-48s %s\n", "METHOD", "PATH", "OPERATION ID")
		fmt.Fprintf(&b, "%-12s %-48s %s\n", "------", "----", "------------")
		for _, route := range routes {
			name := route.OperationID
			if name == "" {
				name = route.Summary
			}
			fmt.Fprintf(&b, "%-12s %-48s %s\n", route.Method, route.Path, name)
		}
		output = b.String()
	}

	if outFile != "" {
		if err := os.WriteFile(outFile, []byte(output), 0644); err != nil {
			c.logger.Error("Erro ao salvar rotas", "error", err)
			return 1
		}
		c.logger.Info("Rotas exportadas", "file", outFile)
		return 0
	}
	fmt.Print(output)
	return 0
}

// cliRouteInfo é a representação JSON de uma rota na CLI.
type cliRouteInfo struct {
	Method      string   `json:"method"`
	Path        string   `json:"path"`
	OperationID string   `json:"operation_id,omitempty"`
	Summary     string   `json:"summary,omitempty"`
	Tags        []string `json:"tags,omitempty"`
}

func (c *CLI) versionCmd() int {
	fmt.Println("GoFastAPI v" + FrameworkVersion)
	return 0
}

func (c *CLI) healthCmd(args []string) int {
	fmt.Println("Verificando saúde da aplicação...")
	health := c.app.Health()
	if !health.IsLive() {
		fmt.Println("Status: NOT LIVE")
		return 1
	}
	if !health.IsReady() {
		fmt.Println("Status: NOT READY")
		return 1
	}
	checks := health.Check()
	var failed bool
	for name, err := range checks {
		if err != nil {
			failed = true
			fmt.Printf("%s: unhealthy: %v\n", name, err)
		} else {
			fmt.Printf("%s: healthy\n", name)
		}
	}
	if failed {
		fmt.Println("Status: DEGRADED")
		return 1
	}
	fmt.Println("Status: OK")
	return 0
}

func (c *CLI) printUsage() {
	fmt.Println(`Uso: gofast <comando> [argumentos]

Comandos:
  run       Iniciar servidor em modo produção
  dev       Iniciar servidor em modo desenvolvimento (debug; com hot reload)
  openapi   Gerar contrato OpenAPI
  routes    Listar rotas registradas
  version   Mostrar versão
  health    Verificar saúde da aplicação
  help      Mostrar esta ajuda

Opções:
  openapi --out <arquivo>   Salvar o contrato em um arquivo
  openapi --indent          Gerar JSON identado
  routes  --json            Gerar a lista de rotas em JSON
  routes  --out <arquivo>   Salvar a lista de rotas em um arquivo

Exemplos:
  app.RunCLI([]string{"run", "--addr", ":8000", "--workers", "4"})
  app.RunCLI([]string{"dev", "--addr", "127.0.0.1:8000"})
  app.RunCLI([]string{"openapi", "--out", "openapi.json", "--indent"})
  app.RunCLI([]string{"routes", "--json"})
  app.RunCLI([]string{"version"})`)
}

// marshalJSON serializa dados em JSON compacto ou identado.
func marshalJSON(data any, indent bool) ([]byte, error) {
	if indent {
		return json.MarshalIndent(data, "", "  ")
	}
	return json.Marshal(data)
}

// RunCLI é uma função de conveniência para executar a CLI.
func RunCLI(app *App, args []string) int {
	cli := NewCLI(app, args)
	return cli.Run()
}
