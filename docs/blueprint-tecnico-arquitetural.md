# Arquitetura e estado do tel-ai

Atualizado em 2026-12-06. Este documento descreve a implementação presente no repositório e separa o que já existe do trabalho de validação e distribuição que ainda falta.

## Visão geral

O `tel-ai` é um projeto open source em um único repositório, sob Apache-2.0. O Engine e a API principal são escritos em Go. Os SDKs Python e TypeScript/JavaScript chamam o Engine local pelo CLI; aplicações Go podem usar a API in-process.

```text
Aplicação Python ─ SDK Python ─┐                   ┌─ providers e runtime
                               ├─ JSON-lines/stdio ┤  Go (tel)
Aplicação Node.js ─ SDK TS ────┘                   └─ traces/checkpoints locais
       tools nativas e handlers rodam na aplicação; WASM vai ao Engine

Aplicação Go ───────────── API Go in-process ─────── runtime/providers

Workers de workflow ─ SDK ou API Go ─ PostgreSQL compartilhado
Runtime/SDKs ─ exportação OTLP/HTTP ─ collector configurado pelo usuário
```

O contrato entre SDKs e Engine é o protocolo JSON-lines descrito em [`stdio-protocol.md`](stdio-protocol.md). Não há daemon remoto nem servidor gRPC. Tools normais rodam no processo da aplicação; módulos WebAssembly rodam isolados, sem imports de host.

## Interfaces e comandos

| Componente | Uso atual |
|---|---|
| CLI/Engine | `tel version`, `tel run` (JSON-lines ou agente YAML/JSON), `tel trace`, `tel replay`, `tel eval` e `tel workflow` |
| Python | Pacote `tel-ai`, import `tel`; Engine local via `tel run --stdio` |
| TypeScript/JavaScript | Pacote `@tel-ai/sdk`; Engine local via `tel run --stdio` |
| Go | Módulo `github.com/tel-ai/tel`, API pública em `github.com/tel-ai/tel/core` |

Python e TypeScript executam funções de tool e handlers de workflow no processo do aplicativo e devolvem os resultados pelo protocolo JSON-lines. Tools WebAssembly são enviadas ao Engine para execução isolada. Go chama o runtime no próprio processo.

## Recursos implementados

- Loops de agente com tools tipadas, execução paralela controlada, limites de passos/tokens/tempo, streaming, saída estruturada e retries transitórios.
- Adaptadores OpenAI Chat Completions, OpenAI-compatible/OpenRouter, Anthropic Messages, Gemini Interactions, Bedrock Converse, Vertex GenerateContent, Azure OpenAI v1, Cohere Chat v2, Mistral, xAI e DeepSeek. Capacidades variam por modelo, endpoint e região.
- Threads com memória local, checkpoints locais e PostgreSQL, subagentes com limites e workflows duráveis distribuídos em PostgreSQL.
- Fallback de providers com alias de modelo específico por endpoint; aprovação explícita de tools por callback da aplicação, imediata ou humana durável (o run pausa em checkpoint, a decisão é registrada por outro processo e o run é retomado, inclusive dentro de subagentes); conversa entre agentes em salas locais ou persistidas no PostgreSQL, isoladas por ID de projeto.
- Workflows com fila compartilhada, leases e execução at-least-once. Uma etapa pode ser repetida após falha; efeitos externos precisam de handlers idempotentes.
- Traces locais, replay de eventos gravados, exportação OTLP/HTTP e `tel eval` com comparadores e judge opcional. Fixtures de tool em eval não executam ações externas.
- Tools WebAssembly executadas sem imports de host, além de ferramentas normais registradas no processo da aplicação.
- Vector stores em arquivo JSON ou PostgreSQL com pgvector, com busca por cosseno, filtros de metadata e embeddings fornecidos pela aplicação.
- Adapters para sessões MCP já conectadas pelo aplicativo, Agent Skills no formato `SKILL.md` e retrievers para integração RAG.

O CLI é consultado com `tel help`; exemplos prontos e comandos de execução estão em [`examples/`](../examples/README.md). Configuração de providers, workflows e OTLP está em [`docs/integrations.md`](integrations.md), e o uso das APIs está em [`docs/funcionalidades.md`](funcionalidades.md).

## O que os recursos não fornecem

- `tel replay` reemite eventos persistidos; não chama novamente o modelo nem repete as tools.
- O sandbox está disponível para módulos WebAssembly sem WASI/imports; funções nativas Python/TypeScript/Go continuam no processo da aplicação.
- O vector store local é single-process, carrega o índice em memória e faz busca exata; não substitui um serviço distribuído para índices grandes.
- A aprovação durável guarda pendências no checkpoint de cada run, mas não oferece listagem global de pendências, UI, notificações nem controle de quem pode aprovar; a aplicação guarda os `run_id`/`call_id` recebidos e implementa esses fluxos.
- A sala em memória de conversa entre agentes serve processos únicos; o adapter PostgreSQL permite persistência e coordenação entre processos. A aplicação inicia os agentes e define seus IDs de sala/projeto.
- MCP adapta tools/resources/prompts de uma sessão criada pelo aplicativo; não gerencia transporte, autorização nem credenciais.
- A aplicação fornece embeddings e escolhe entre o vector store local, pgvector ou serviços externos. O `ensure_schema`/`EnsureSchema` do adapter pgvector cria um índice HNSW (busca aproximada) escolhido pela dimensão; veja [`vector-store.md`](vector-store.md).
- Compatibilidade por protocolo não garante que todo recurso funcione em todos os modelos, endpoints ou regiões.

## Distribuição e validação

O CI testa Go, Python e TypeScript, builds limpos e smoke tests de pacotes em Linux, macOS e Windows nas arquiteturas configuradas. No macOS, os smoke tests rodam em Intel (`macos-15-intel`) por falta de capacidade dos runners arm64 hospedados: **o Engine e a instalação do wheel `macosx_11_0_arm64` e do pacote npm em chip Apple (M1 ou posterior) ainda não foram validados no CI.** Builds de release anexados a tags geram wheels Python e tarballs npm com Engines nativos. O repositório ainda não publica automaticamente no PyPI ou npm.

Testes locais cobrem protocolos de providers com fixtures e Ollama: tool calling nos SDKs, saída estruturada, eval com judge e embeddings com pgvector. A exportação OTLP foi verificada contra um collector local. Uma execução local de 100.000 workflows PostgreSQL terminou em 369,5 s; ainda falta o soak prolongado em infraestrutura representativa. Também faltam validar adapters com contas e endpoints hospedados e a exportação contra collectors remotos autenticados. Os benchmarks e limites medidos estão em [`docs/benchmarking.md`](benchmarking.md); valores são específicos do ambiente e não indicam paridade funcional com outros frameworks.

## Estrutura atual do repositório

```text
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
