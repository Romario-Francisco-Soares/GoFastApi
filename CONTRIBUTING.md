# Contribuindo com o GoFastAPI

Obrigado pelo interesse. Este guia cobre o fluxo local, os comandos de
validação e o que esperamos de um pull request.

Ao participar, você concorda com o [Código de Conduta](CODE_OF_CONDUCT.md).
Para vulnerabilidades, siga o [SECURITY.md](SECURITY.md) — não abra issue pública.

## Pré-requisitos

- Go **1.26.11+** (`GOTOOLCHAIN=auto` resolve versões mais novas sozinho).
- Git.
- Opcional: `benchstat` (`go install golang.org/x/perf/cmd/benchstat@latest`).
- No Windows, o race detector exige `gcc`/cgo. Sem ele, rode `go test -race`
  apenas no CI (Linux).

## Fluxo local

```bash
git clone https://github.com/Romario-Francisco-Soares/GoFastApi.git
cd GoFastApi
go build ./...
go test ./...
```

## Comandos de validação

```bash
gofmt -l .                 # deve sair vazio
go vet ./...
go test ./...              # suíte completa
go test -race ./...        # CI (Linux) ou máquina com gcc
go test ./... -cover
govulncheck ./...

go test -run=^$ -bench=. -benchmem
GOFAST_BENCH_LATENCY=1 go test -run TestHTTPLatencyPercentiles -v .

go test -run=^$ -fuzz=FuzzTrieLookup -fuzztime=10s
```

No PowerShell, use `$env:GOFAST_BENCH_LATENCY='1'` antes do `go test`.

## Estilo de código

- `gofmt` é obrigatório; o CI falha se houver arquivo fora do padrão.
- Comentários e mensagens de erro seguem o idioma do arquivo ao redor
  (predominantemente português). Identificadores exportados têm doc comment.
- Evite dependências novas sem discussão prévia; o núcleo usa apenas a
  biblioteca padrão e `golang.org/x/net`.
- Não adicione reflexão ao hot path sem benchmark que justifique.
- Prefira mudanças pequenas e focadas; um PR por assunto.

## Commits

Use [Conventional Commits](https://www.conventionalcommits.org/pt-BR/):

```
feat: adiciona binding de formulário declarativo
fix: corrige corrida no supervisor de workers
perf: reduz alocações no roteamento dinâmico
docs: atualiza seção de performance do index.html
test: cobre paridade do fast path de query
chore: atualiza workflow de release
```

Descreva o **porquê** no corpo quando a mudança não for óbvia.

## Pull requests

Checklist:

- [ ] `gofmt -l .` vazio, `go build ./...` e `go vet ./...` limpos.
- [ ] `go test ./...` verde (e `-race` quando possível).
- [ ] Teste novo/ajustado para o comportamento alterado.
- [ ] Sem regressão de alocações nos benchmarks; `ns/op` pode oscilar.
- [ ] `README.md`, `docs/index.html` e `CHANGELOG.md` atualizados quando a
      mudança for visível ao usuário.
- [ ] Nenhum segredo, caminho local ou artefato de build no diff.

Descreva o problema, a solução e como validou. Screenshots ajudam em mudanças de
documentação.

## Benchmarks

Alocações por requisição são determinísticas e são a evidência principal;
`ns/op` varia com frequência e estado de energia da CPU. Regressões de alocação
ou de mais de 10% em `B/op` exigem justificativa no PR. Sempre compare com o
mesmo harness e, de preferência, na mesma sessão da máquina.

O CI executa o gate de alocação (`internal/benchcheck`) contra
`testdata/benchmarks/baseline.json`. Para validar localmente:

```bash
go test -run '^$' -bench 'BenchmarkServe|BenchmarkDI' -benchmem -count=3 . \
  | go run ./internal/benchcheck
```

Se a mudança alterar alocações de forma intencional, regrave o baseline com
`-update` e justifique no PR. Para carga TCP real, use `loadtest/` (veja
`loadtest/README.md`).

## Processo de release (mantenedores)

1. Atualize `gofast.FrameworkVersion` em `version.go` e mova as entradas de
   `[Unreleased]` para a nova versão no `CHANGELOG.md`.
2. Rode a suíte completa e os benchmarks.
3. Crie a tag `vX.Y.Z` e faça push dela.
4. O workflow **Release** valida a tag contra `version.go`, roda os testes,
   empacota o servidor de exemplo e publica a release com checksums.
5. O GitHub Pages publica `docs/` a cada push em `main` (deploy nativo a partir
   da branch `main`, pasta `/docs`).
