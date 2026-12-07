## Resumo

<!-- O que muda e por quê. Uma ou duas frases. -->

## Tipo de mudança

- [ ] Correção de bug
- [ ] Nova funcionalidade
- [ ] Performance
- [ ] Refatoração sem mudança de comportamento
- [ ] Documentação
- [ ] Infraestrutura / CI

## Como validou

<!-- Comandos, testes adicionados, benchmarks antes/depois. -->

```bash
gofmt -l .
go vet ./...
go test ./...
```

## Checklist

- [ ] `gofmt -l .` vazio.
- [ ] `go build ./...` e `go vet ./...` limpos.
- [ ] Testes verdes; `-race` quando possível.
- [ ] Teste novo/ajustado para o comportamento alterado.
- [ ] Sem regressão de alocações nos benchmarks.
- [ ] `README.md`, `docs/index.html` e `CHANGELOG.md` atualizados quando visível ao usuário.
- [ ] Sem segredos, caminhos locais ou artefatos de build no diff.

## Issue relacionada

<!-- Closes #123 -->
