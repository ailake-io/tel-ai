# Changelog

Mudanças relevantes do tel-ai. O formato segue [Keep a Changelog](https://keepachangelog.com/pt-BR/1.1.0/) e o projeto usa [versionamento semântico](https://semver.org/lang/pt-BR/).

## [Não lançado]

Primeira versão pública (`0.1.0`).

### Adicionado
- Cache de prompt no Anthropic (sempre ativo) e no Bedrock (`provider.prompt_caching`); `usage` informa `cache_read_tokens` e `cache_write_tokens`.
- `max_tool_result_bytes` (padrão 32 KiB) limita cada resultado de tool mantido no histórico.
- `max_context_tokens` troca resultados de tools antigos por um resumo quando o histórico passa do limite.
- Uma rodada de correção para saída estruturada inválida; tool desconhecida volta ao modelo como erro em vez de encerrar o run.
- Eval opcional com provider real (`TestEvalRealProvider`), com `gemini` e espaçamento `TEL_EVAL_MIN_INTERVAL` para camadas free.

### Corrigido
- Gemini 3.x com tools: a `thought_signature` das function calls agora volta no turno seguinte; antes a segunda chamada falhava com HTTP 400. `total_cached_tokens` vira `cache_read_tokens`.
- Uma gravação de checkpoint a menos por passo.
- Aprovação humana durável de tools: o callback de aprovação pode retornar pending; o run pausa com `awaiting_approval`, a decisão é registrada com `approve`/`deny` ou `tel approval`, e `resume` continua do ponto exato, inclusive quando a pendência está dentro de um subagente.

- Engine Go com loop de agente, tools locais concorrentes, limites de passos, tokens e tempo, eventos e streaming.
- SDKs Python (Pydantic) e TypeScript (Zod) com a mesma interface, falando com o Engine pelo protocolo JSON-lines.
- Adaptadores de providers: OpenAI Chat Completions, Anthropic Messages, Cohere Chat v2, Google Gemini, AWS Bedrock, Vertex AI, Azure OpenAI, OpenRouter e endpoints compatíveis com OpenAI, com fallback e retries.
- CLI `tel` com `run`, `trace`, `replay`, `eval` (com judge opcional), `workflow` e `bundle`.
- Configuração de agentes por YAML/JSON e bundles portáteis com verificação SHA-256.
- Traces auditáveis com resultado parcial em falhas e exportação OTLP.
- Threads com memória local, checkpoints e retomada de execuções.
- Subagentes com limite de profundidade e aprovação de tools por callback.
- Tool sequences determinísticas.
- Workflows duráveis em PostgreSQL com leases, idempotência e aprovação de etapas.
- Sandbox WebAssembly para tools, sem acesso ao host.
- Vector store local e adapter pgvector com índice HNSW automático conforme a dimensão.
- Conversa entre agentes em memória ou PostgreSQL.
- Adaptadores MCP (tools, resources, prompts), Agent Skills e tools de RAG.
- Distribuição: wheels Python e pacote npm com binários do Engine para Linux, macOS e Windows (amd64/arm64).

### Corrigido

- Workflows PostgreSQL: o commit de etapa é atômico e não descarta mais o histórico de saídas quando o JSON armazenado não decodifica.
- Binários de release informam a versão da tag em vez de `0.1.0-dev`.
- Vector store Python no Windows.

### Limitações conhecidas

- O Engine e a instalação dos pacotes (wheel `macosx_11_0_arm64` e npm) em Macs com chip Apple ainda não foram validados no CI; os smoke tests macOS rodam em Intel.

### Segurança

- Traces gravados com permissão `0600` e sem credenciais.
- Política de reporte de vulnerabilidades em [`SECURITY.md`](SECURITY.md).

[Não lançado]: https://github.com/ailake-io/tel-ai/commits/develop
