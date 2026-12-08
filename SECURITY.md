# Security Policy

## Versões suportadas

| Versão | Suporte |
|--------|---------|
| `0.2.x` | Recebe correções de segurança (série atual) |
| `0.1.x` | Recebe correções de segurança (série anterior) |
| `< 0.1` | Não suportada |

As séries `0.2.x` (atual) e `0.1.x` (anterior) recebem correções de segurança.
Atualize para a última release antes de reportar um problema.

## Como reportar

**Não abra uma issue pública para vulnerabilidades.**

Use o canal privado do GitHub:

1. Acesse <https://github.com/Romario-Francisco-Soares/GoFastApi/security/advisories/new>.
2. Descreva o impacto, a versão afetada e um passo a passo de reprodução.
3. Se possível, inclua um teste ou um repositório mínimo que demonstre o problema.

Você receberá uma confirmação de recebimento em até **72 horas úteis**. O
objetivo é publicar uma correção em até **90 dias**, com coordenação de
divulgação responsável. Prazos podem variar conforme complexidade e
disponibilidade do mantenedor.

## O que incluir

- Versão do GoFastAPI (ou commit) e versão do Go.
- Sistema operacional e arquitetura.
- Configuração relevante (TLS, workers, middleware, proxy reverso).
- Impacto esperado: vazamento de dados, bypass de autenticação, DoS, execução
  de código, etc.
- Prova de conceito, logs ou traces (sem dados sensíveis).

## Escopo

Fazem parte do escopo:

- Roteamento, `Context`, binding e validação.
- Sessões assinadas, CSRF, rate limiting e middleware de segurança.
- Servidor HTTP, TLS/mTLS, HTTP/2/h2c, workers e graceful shutdown.
- Geração de OpenAPI e endpoints de documentação.
- Observabilidade (métricas e tracing) quando habilitada.
- Dependências diretas do módulo (reporte também ao projeto upstream quando
  aplicável).

Fora do escopo:

- Configurações inseguras escolhidas pela aplicação (ex.: `AllowOrigins: ["*"]`
  com credenciais, TLS desabilitado, segredos em código).
- Vulnerabilidades em dependências indiretas já corrigidas upstream.
- Ataques que exigem controle da máquina, do binário ou do ambiente de deploy.
- Ausência de recursos que não fazem parte da API documentada.

## Boas práticas recomendadas

- Use `Recovery`, `RequestID`, `Timeout` e limites de corpo em produção.
- Prefira TLS 1.2+ (`MinTLSVersion`) e nunca desabilite verificação de
  certificados de clientes em mTLS.
- Defina `SessionConfig` com segredo forte, `Secure`, `HttpOnly` e `SameSite`.
- Restrinja CORS a origens conhecidas quando usar credenciais.
- Mantenha `govulncheck` no pipeline e atualize a dependência `golang.org/x/net`.

## Reconhecimento

Relatos válidos são creditados no aviso de segurança e no `CHANGELOG.md`, salvo
pedido explícito de anonimato. Este projeto não mantém programa de recompensas
financeiras.
