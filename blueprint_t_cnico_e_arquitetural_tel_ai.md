# Arquitetura e estado do tel-ai

Atualizado em 2026-12-05. Este documento descreve a implementação presente no repositório e separa o que já existe do trabalho de validação e distribuição que ainda falta.

## Visão geral

O `tel-ai` é um projeto open source em um único repositório, sob Apache-2.0. O Engine e a API principal são escritos em Go. Os SDKs Python e TypeScript/JavaScript chamam o Engine local pelo CLI; aplicações Go podem usar a API in-process.

```text
Aplicação Python ─ SDK Python ─┐                   ┌─ providers e runtime
                               ├─ JSON-lines/stdio ┤  Go (tel)
Aplicação Node.js ─ SDK TS ────┘                   └─ traces/checkpoints locais
       tools e handlers rodam no processo da aplicação

Aplicação Go ───────────── API Go in-process ─────── runtime/providers

Workers de workflow ─ SDK ou API Go ─ PostgreSQL compartilhado
Runtime/SDKs ─ exportação OTLP/HTTP ─ collector configurado pelo usuário
```

O diretório `proto/tel/runtime/v1` contém schemas Protobuf, mas não é o transporte usado pelos SDKs atuais. Não há daemon remoto, servidor gRPC ou execução isolada de tools.

## Interfaces e comandos

| Componente | Uso atual |
|---|---|
| CLI/Engine | `tel version`, `tel run` (JSON-lines ou agente YAML/JSON), `tel trace`, `tel replay`, `tel eval` e `tel workflow` |
| Python | Pacote `tel-ai`, import `tel`; Engine local via `tel run --stdio` |
| TypeScript/JavaScript | Pacote `@tel-ai/sdk`; Engine local via `tel run --stdio` |
| Go | Módulo `github.com/tel-ai/tel`, API pública em `github.com/tel-ai/tel/core` |

Python e TypeScript executam as funções de tool e handlers de workflow no processo do aplicativo e devolvem os resultados pelo protocolo JSON-lines. Go chama o runtime no próprio processo.

## Recursos implementados

- Loops de agente com tools tipadas, execução paralela controlada, limites de passos/tokens/tempo, streaming, saída estruturada e retries transitórios.
- Adaptadores OpenAI Chat Completions, OpenAI-compatible/OpenRouter, Anthropic Messages, Gemini Interactions, Bedrock Converse, Vertex GenerateContent, Azure OpenAI v1, Cohere Chat v2, Mistral, xAI e DeepSeek. Capacidades variam por modelo, endpoint e região.
- Threads com memória local, checkpoints locais e PostgreSQL, subagentes com limites e workflows duráveis distribuídos em PostgreSQL.
- Workflows com fila compartilhada, leases e execução at-least-once. Uma etapa pode ser repetida após falha; efeitos externos precisam de handlers idempotentes.
- Traces locais, replay de eventos gravados, exportação OTLP/HTTP e `tel eval` com comparadores e judge opcional. Fixtures de tool em eval não executam ações externas.
- Adapters para sessões MCP já conectadas pelo aplicativo, Agent Skills no formato `SKILL.md` e interface de retriever para integração RAG.

O CLI é consultado com `tel help`; exemplos prontos e comandos de execução estão em [`examples/`](examples/README.md). Configuração de providers, workflows e OTLP está em [`docs/integrations.md`](docs/integrations.md), e o uso das APIs está em [`docs/funcionalidades.md`](docs/funcionalidades.md).

## O que os recursos não fornecem

- `tel replay` reemite eventos persistidos; não chama novamente o modelo nem repete as tools.
- O projeto não inclui sandbox para tools, vector store, roteamento/fallback automático entre modelos ou fluxo integrado de aprovação humana.
- MCP adapta tools/resources/prompts de uma sessão criada pelo aplicativo; não gerencia transporte, autorização nem credenciais.
- O retriever é uma interface/adaptador. A aplicação escolhe e opera o vector store.
- Compatibilidade por protocolo não garante que todo recurso funcione em todos os modelos, endpoints ou regiões.

## Distribuição e validação

O CI testa Go, Python e TypeScript, builds limpos e smoke tests de pacotes em Linux, macOS e Windows nas arquiteturas configuradas. Builds de release anexados a tags geram wheels Python e tarballs npm com Engines nativos. O repositório ainda não publica automaticamente no PyPI ou npm.

Testes locais cobrem protocolos de providers com fixtures e o uso de Ollama. Ainda falta validar adapters com contas e endpoints hospedados, exportação contra collectors OTLP remotos e executar soak tests prolongados de workflows PostgreSQL em infraestrutura representativa. Os benchmarks e limites medidos estão em [`docs/benchmarking.md`](docs/benchmarking.md); valores são específicos do ambiente e não indicam paridade funcional com outros frameworks.

## Estrutura atual do repositório

```text
proto/tel/runtime/v1/       schemas do protocolo do runtime
core/cmd/tel/               CLI e Engine
core/                       API Go, agente, workflows, storage e observabilidade
core/providers/             interfaces e adapters de providers
sdks/python/                SDK Python
sdks/typescript/            SDK TypeScript/JavaScript
examples/                   exemplos executáveis e datasets
docs/                       guias, decisões e benchmarks
scripts/                    builds e utilitários de benchmark
```

## Próximos passos registrados

1. Fazer validação dedicada dos adapters com provedores hospedados e publicar uma matriz de capacidades por modelo/endpoint.
2. Validar exportação OTLP/HTTP com collectors remotos e seus cabeçalhos/autenticação.
3. Configurar publicação e instalação a partir dos registries PyPI e npm.
4. Rodar soak tests longos para workers PostgreSQL em ambiente representativo e registrar falhas, recuperação e throughput.

Esses itens são trabalho de validação e distribuição. O conjunto de funcionalidades implementadas está descrito acima e nos guias vinculados.
