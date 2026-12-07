# Load testing

`loadtest` é um gerador de carga HTTP sem dependências externas. Ele mantém
conexões keep-alive, drena o corpo das respostas e reporta throughput,
percentis de latência, distribuição de status e erros.

O diretório também contém `benchserver`, um alvo mínimo e reproduzível com as
mesmas rotas do servidor de exemplo, mas **sem access log e sem métricas**, para
medir o custo do framework + `net/http` sem I/O de logging no caminho.

## Uso

```bash
# sobe o alvo em segundo plano
go run ./loadtest/benchserver -addr 127.0.0.1:18080

# requisições durante 10s com 64 conexões concorrentes
go run ./loadtest -url http://127.0.0.1:18080/ -c 64 -d 10s

# POST com corpo vindo de arquivo (evita escaping do shell)
go run ./loadtest \
  -url http://127.0.0.1:18080/items \
  -method POST \
  -body-file body.json \
  -header 'Content-Type: application/json' \
  -c 32 -n 50000

# saída em JSON, falhando se houver qualquer erro
go run ./loadtest -url http://127.0.0.1:18080/ -c 64 -d 10s -json -fail-on-error

# upload multipart com arquivo binário
go run ./loadtest \
  -url http://127.0.0.1:18080/upload \
  -method POST \
  -upload payload.bin \
  -upload-field file \
  -c 32 -d 10s

# alvo TLS local (certificado autoassinado)
go run ./loadtest/benchserver -addr 127.0.0.1:18443 \
  -tls-cert cert.pem -tls-key key.pem -http2
go run ./loadtest -url https://127.0.0.1:18443/ -insecure -c 64 -d 10s
```

Flags principais:

| Flag | Padrão | Descrição |
|------|--------|-----------|
| `-url` | — | URL alvo (obrigatória) |
| `-method` | `GET` | Método HTTP |
| `-body` / `-body-file` | vazio | Corpo da requisição (mutuamente exclusivos) |
| `-upload` | vazio | Arquivo enviado como `multipart/form-data` |
| `-upload-field` | `file` | Nome do campo multipart |
| `-upload-filename` | basename | Nome do arquivo no multipart |
| `-upload-type` | `application/octet-stream` | `Content-Type` da parte |
| `-header` | — | Header `Nome: valor`, repetível |
| `-c` | `50` | Concorrência (workers) |
| `-n` | `0` | Total de requisições; `0` usa `-d` |
| `-d` | `10s` | Duração quando `-n=0` |
| `-warmup` | `2s` | Aquecimento descartado antes da medição |
| `-timeout` | `10s` | Timeout por requisição |
| `-insecure` | `false` | Não valida certificado TLS (testes locais) |
| `-json` | `false` | Saída JSON |
| `-fail-on-error` | `false` | Sai com erro se houver falhas |

O `benchserver` aceita `-addr`, `-workers N` (multiprocesso; requer Unix),
`-tls-cert`/`-tls-key` e `-http2`. As rotas são `GET /`, `GET /health`,
`GET /items/{item_id}`, `POST /items` (JSON) e `POST /upload` (multipart, campo
`file`).

A saída inclui `requests_per_second`, `latency_ms` (mean, p50, p90, p95, p99,
max), `status_codes`, `error_kinds` e o ambiente (`go_version`, `os`, `arch`).

## Cenários recomendados

1. **Estática** — `GET /` com `-c 64`: mede roteamento + resposta mínima.
2. **Dinâmica** — `GET /items/42?limit=50&q=abc`: path param + query binding.
3. **Corpo JSON** — `POST /items`: decode, validação e resposta 201.
4. **Upload** — `POST /upload -upload payload.bin`: multipart, escrita em disco/memória e limites de corpo.
5. **TLS** — repita com o alvo em `https://` e `-insecure`: mede handshake/TLS por conexão e keep-alive.
6. **Múltiplos workers** — suba o `benchserver` com `-workers N` (Unix) e compare com `-workers 1`; observe throughput, RSS e a necessidade de estado compartilhado.
7. **Erro esperado** — `GET /missing`: confirma 404 limpo sob carga, sem 5xx.
8. **Saturação** — repita com `-c 256` e `-c 512`: observe o throughput
   estabilizar e a latência crescer; erros devem continuar em zero.

Para comparar com o servidor de exemplo completo (access log + métricas):

```bash
go build -o /tmp/gofast-server ./cmd/server
/tmp/gofast-server run --addr 127.0.0.1:8000
go run ./loadtest -url http://127.0.0.1:8000/ -c 64 -d 10s
```

## Resultados de referência

Ambiente: Windows 11, Intel Core i5-1334U (12 threads), Go 1.26.11,
`GOMAXPROCS` padrão, loopback TCP, `benchserver` sem access log/métricas.
Coletado em 2026-12-02 com `-warmup 2s` e `-d 10s`.

| Cenário | Concorrência | req/s | p50 | p95 | p99 | Erros |
|---------|-------------:|------:|----:|----:|----:|------:|
| `GET /` | 64 | 54.021 | 0,58 ms | 4,42 ms | 7,21 ms | 0 |
| `GET /items/42?limit=50&q=abc` | 64 | 40.395 | 0,81 ms | 5,94 ms | 9,38 ms | 0 |
| `POST /items` (JSON) | 32 | 35.597 | 0,56 ms | 3,13 ms | 5,12 ms | 0 |
| `GET /` (saturação) | 256 | 46.466 | 2,60 ms | 22,24 ms | 36,97 ms | 0 |
| `GET /` (saturação) | 512 | 47.774 | 6,47 ms | 39,34 ms | 64,16 ms | 0 |

O throughput satura em ~47–54 mil req/s nesta máquina; a partir daí a latência
cresce quase linearmente com a concorrência, sem erros. O servidor de exemplo
com access log e métricas ativas entrega ~5 mil req/s nas mesmas condições —
o logging por requisição é o custo dominante, não o roteamento.

RSS do `benchserver` após a bateria: ~55 MB (working set), ~90 MB privado.

> Números de loopback medem o custo do framework e do `net/http`, não a
> capacidade de uma rede real. Sempre colete o ambiente junto dos resultados e
> compare execuções na mesma máquina/sessão.

## Alternativas externas

O gerador embutido cobre o fluxo padrão. Para validar com ferramentas de
mercado, os mesmos cenários podem ser reproduzidos com:

```bash
# hey
hey -n 100000 -c 64 http://127.0.0.1:18080/

# k6
k6 run --vus 64 --duration 10s - <<'EOF'
import http from 'k6/http';
export default function () { http.get('http://127.0.0.1:18080/'); }
EOF
```

Interprete `ns/op`/latência com cautela: alocações por requisição são
determinísticas e são a métrica de regressão usada no CI
(`internal/benchcheck`).
