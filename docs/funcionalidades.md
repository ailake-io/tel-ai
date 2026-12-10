# Guia de funcionalidades

Este guia explica o que cada parte do tel-ai faz, como começar a usá-la e onde encontrar exemplos. Os exemplos executáveis estão em [`examples/`](../examples/README.md). O Engine é Go; os SDKs Python e TypeScript executam o Engine localmente via JSON-lines. Tools nativas e etapas de workflows rodam no processo da aplicação; tools WASM rodam no sandbox do Engine.

## Preparar e executar um exemplo

Compile o Engine, instale o SDK que usará e configure um endpoint de modelo. Os comandos completos e os exemplos básicos estão em [`examples/README.md`](../examples/README.md). Por padrão, os exemplos usam Ollama em `http://localhost:11434/v1` com o modelo `qwen2.5:3b`. Para mudar o endpoint, exporte `TEL_BASE_URL` e `TEL_MODEL`.

## Agentes, ferramentas e limites

Um `Agent` recebe modelo, instruções, provider e ferramentas. Python usa `@tool` com anotações de tipos; TypeScript usa `tool()` e schemas Zod; Go declara `tel.Tool` com schema JSON e uma função `Execute`. O Engine valida as chamadas e executa tools independentes em paralelo.

Use `required_tools`/`requiredTools` ou `AgentConfig.RequiredTools` para impedir que o agente conclua sem chamar tools específicas. Essa política valida a conclusão, mas a escolha ainda é feita pelo modelo; após duas respostas sem avanço, o Engine encerra com erro em vez de repetir até esgotar todo o orçamento. Para um fluxo que precisa sempre executar ações em ordem, configure `tool_sequence`/`toolSequence` ou `AgentConfig.ToolSequence`. Cada etapa declara uma tool e seus argumentos; `{"$ref":"input"}` usa a entrada inicial, e `{"$ref":"steps.0.output_text"}` injeta o resultado da primeira etapa como texto na seguinte. A sequência roda antes da chamada de resposta do modelo e também aparece nos traces como chamadas normais. As tools declaradas na sequência não são oferecidas de novo ao modelo nessa execução, para evitar chamadas duplicadas.

Exemplos: [`agent_basico.py`](../examples/python/agent_basico.py), [`agent-basico.mjs`](../examples/typescript/agent-basico.mjs) e [`local_agent`](../examples/go/local_agent/main.go). Threads, RAG em memória, subagentes e Skills aparecem juntos em [`agent_integracoes.py`](../examples/python/agent_integracoes.py) e [`agent-integracoes.mjs`](../examples/typescript/agent-integracoes.mjs).

Para executar um agente sem tools a partir de um arquivo YAML/JSON, use `tel run --config caminho/agent.yaml --input "..."`. A lista de campos, validação e exemplos estão no [guia de configuração declarativa](agent-config.md). Tools executáveis continuam definidas no código da aplicação.

`max_steps`, `max_output_tokens`, `timeout` e `max_parallel_tools` limitam uma execução.

### Custo de tokens

- **Cache de prompt:** no Anthropic, instruções, tools e histórico são marcados para cache a cada passo, então o prefixo repetido é cobrado como leitura de cache. No Bedrock, ative com `provider.prompt_caching` em modelos compatíveis. `usage` traz `cache_read_tokens` e `cache_write_tokens`.
- **Resultados de tools:** cada resultado é limitado a `max_tool_result_bytes` (padrão 32 KiB), porque é reenviado em todos os passos seguintes.
- **Orçamento de contexto:** `max_context_tokens` troca os resultados de tools mais antigos por um resumo quando o histórico passa do limite.
- **Correção pelo modelo:** uma saída estruturada inválida (JSON inválido ou campo `required` ausente) recebe uma rodada de correção antes de falhar, e uma chamada a uma tool inexistente volta ao modelo como erro com a lista de tools disponíveis.
- **Eval com provider real:** `TEL_EVAL_PROVIDER=anthropic|openai|gemini|ollama|bedrock TEL_EVAL_MODEL=<modelo> go test -run TestEvalRealProvider -v ./core` mede acerto, passos e tokens em cinco tarefas fixas. Defina esses valores conforme o custo e o tempo máximo aceitáveis para cada tarefa. As chamadas de tools devem validar entradas e tratar efeitos externos como operações reais da aplicação.

## Providers

`Provider.openai_compatible(...)` (Python), `Provider.openAICompatible(...)` (TypeScript) ou um provider que implemente `providers.Provider` (Go) conectam a Ollama, vLLM, llama.cpp e endpoints compatíveis. Há helpers específicos para OpenAI, OpenRouter, Anthropic, Cohere, Mistral, xAI, DeepSeek, Gemini, Bedrock, Vertex e Azure OpenAI.

Configure `Provider.with_fallbacks(...)`/`Provider.withFallbacks(...)` ou `AgentConfig.Fallbacks` para tentar endpoints em ordem. Em streaming, o fallback só ocorre antes do primeiro fragmento. Consulte [fallback, aprovação e conversa entre agentes](agent-collaboration.md).

Credenciais são lidas do ambiente, não de arquivos `.env` automaticamente. Os nomes padrão e diferenças de autenticação estão em [`integrations.md`](integrations.md). Os adapters com APIs próprias têm testes de protocolo; valide cada provider hospedado com sua conta, região e modelo antes de produção.

## Streaming e saída estruturada

Ative `stream=True` (Python), `stream: true` (TypeScript) ou `AgentConfig.Stream` (Go) para receber eventos `text.delta` durante a geração. Passe `on_event`/`onEvent` nos SDKs ou um callback em `Run` no Go.

Para saída estruturada, passe um modelo Pydantic em `output_schema` no Python, um schema Zod em `outputSchema` no TypeScript ou um JSON Schema em `AgentConfig.OutputSchema` no Go. O provider/modelo precisa oferecer esse recurso. Os exemplos [`saida_estruturada.py`](../examples/python/saida_estruturada.py) e [`saida-estruturada.mjs`](../examples/typescript/saida-estruturada.mjs) demonstram a validação por schema; os exemplos básicos se concentram em tools e streaming.

## Traces, replay e OpenTelemetry

O Engine grava traces locais em `.tel/runs` por padrão. Eles ajudam a inspecionar entradas, chamadas de tools, resultados e falhas. `TEL_TRACE_DIR` muda o diretório. Use:

```sh
TEL_TRACE_DIR=.tel/runs go run ./core/cmd/tel trace <run_id>
TEL_TRACE_DIR=.tel/runs go run ./core/cmd/tel replay <run_id>
```

`trace` exibe o snapshot; `replay` emite os eventos já gravados e não chama o provider novamente. Os traces locais contêm prompts, entradas e resultados de tools, portanto proteja-os como dados da aplicação.

Para exportar também spans OTLP/HTTP, configure `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` ou `OTEL_EXPORTER_OTLP_ENDPOINT` e, quando necessário, `OTEL_EXPORTER_OTLP_HEADERS`. O exportador não inclui conteúdo de prompt, argumentos ou resultados de tools. A API Go permite compor persistência local e exportação remota via `MultiTraceStore`. Configuração completa: [`integrations.md`, seção OpenTelemetry](integrations.md#opentelemetry).

Exemplo de execução do CLI com exportação:

```sh
OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://localhost:4318/v1/traces \
  go run ./core/cmd/tel eval examples/cli/eval-basico.json
```

O collector precisa aceitar OTLP/HTTP no endpoint indicado.

## Evals e judge

`tel eval <dataset.json>` executa casos e compara saídas por igualdade exata, trecho, JSON estrutural ou judge. Ferramentas declaradas no dataset usam respostas fixture, sem executar integrações externas. O judge faz uma segunda chamada de modelo e pode variar.

Execute [`eval-basico.json`](../examples/cli/eval-basico.json) com Ollama. O formato, as opções de comparação, tools fixture e configuração do judge estão em [`evals.md`](evals.md).

## Threads e memória

`agent.thread(id)` (Python/TypeScript) ou `RunInThread` no Go guarda o histórico de turnos concluídos. O store padrão dos SDKs grava arquivos locais em `.tel/memory`; passe um `FileMemoryStore` próprio para mudar o local. No Go, implemente `ConversationStore` para usar outro backend.

Threads mantêm contexto entre chamadas. Use IDs estáveis por conversa e limite o histórico para controlar tokens e retenção. Workflows duráveis e memória de conversa são recursos diferentes: workflows persistem etapas de trabalho; threads persistem turnos de conversa.

## Checkpoints e retomada

Checkpoints guardam o estado necessário para continuar uma execução interrompida e reutilizar resultados de tools já concluídas. Os SDKs os gravam em `.tel/runs/checkpoints`; Go aceita `FileCheckpointStore` ou o `PostgresStore`. Retome com `agent.resume(run_id)` ou `thread.resume(run_id, input)` depois de um `AgentRunError`.

Uma tool que estava em execução no momento da falha pode ser repetida. Faça handlers que causam efeitos externos idempotentes. O ciclo de recuperação está detalhado em [`integrations.md`, retomada de execução](integrations.md#retomada-de-execução).

No Go, configure um `CheckpointStore` ao criar o agente e retome com o ID da falha:

```go
checkpoints, _ := tel.NewFileCheckpointStore(".tel/runs/checkpoints")
agent, _ := tel.NewAgent(tel.AgentConfig{ /* ... */ CheckpointStore: checkpoints })
result, err := agent.Run(ctx, input, nil)
if err != nil && result.RunID != "" {
    result, err = agent.Resume(ctx, result.RunID, nil)
}
```

Em Python/TypeScript, capture `AgentRunError` e passe seu `run_id`/`runId` para `thread.resume(run_id, input)`; os SDKs já configuram o armazenamento local padrão.

Checkpoints também guardam runs pausados por aprovação humana durável: `stop_reason == "awaiting_approval"` não é falha, e `resume` continua o run depois que a decisão foi registrada. Veja a seção abaixo.

## Aprovação de tools

`require_approval`/`requireApproval` (Go: `Tool.RequiresApproval`) marca tools que dependem de uma decisão antes de executar. O callback `approve_tool`/`approveTool`/`AgentConfig.ApproveTool` decide:

- **verdadeiro:** executa a tool;
- **falso:** a tool não executa e o modelo recebe `{"error": "approval denied"}`;
- **pending** (`"pending"`, `'pending'` ou `tel.ErrApprovalPending`): aprovação humana durável. O run termina o passo atual, grava o checkpoint e retorna `awaiting_approval` com `pending_approvals`/`pendingApprovals`. A decisão vem depois, de qualquer processo, por `agent.approve(run_id, call_id)`, `agent.deny(run_id, call_id, motivo)` ou `tel approval approve|deny <run_id> <call_id> [motivo]`, e `agent.resume(run_id)` continua o run.

Na retomada, uma chamada aprovada roda uma única vez; uma negada chega ao modelo como `approval denied: <motivo>`; sem decisão, o run pausa de novo sem chamar o modelo. `approval_timeout`/`approvalTimeoutMs`/`ApprovalTimeout` é opcional: sem ele, a pendência espera indefinidamente; com ele, pendências vencidas viram `approval expired`. Pausas dentro de subagentes pausam o agente pai; o `run_id` de cada pendência indica o run que deve receber a decisão. Exemplos completos no [guia de colaboração](agent-collaboration.md#aprovação-humana-durável).

## Delegação e subagentes

Use `subagent_tool`/`subagentTool` ou `tel.SubagentTool` para expor um segundo agente como tool. Configure `max_delegation_depth`/`maxDelegationDepth` maior que zero no agente pai. Os orçamentos restantes de passos e tokens são encaminhados ao filho; mantenha a profundidade pequena para limitar custo e ciclos. Agentes no mesmo processo também podem compartilhar uma sala com `InMemoryProjectConversation`. Cada subagente roda com um run ID derivado do run pai e da chamada, o que permite retomar um subagente pausado por aprovação durável sem repeti-lo.

## Workflows duráveis distribuídos

Workflows versionados usam uma fila PostgreSQL, leases e commits por etapa. Defina `TEL_DATABASE_URL`, chame `EnsureSchema` em Go (os SDKs usam o CLI para preparar o armazenamento), enfileire um par nome/versão e execute workers que registram essa mesma definição. As etapas são at-least-once: uma falha pode repetir a etapa ativa.

Há exemplos executáveis em [`workflow_postgres.py`](../examples/python/workflow_postgres.py) e [`workflow-postgres.mjs`](../examples/typescript/workflow-postgres.mjs). Comece com PostgreSQL de desenvolvimento e handlers idempotentes. Cancelamento, retry, heartbeat e versionamento estão em [`integrations.md`, workflows duráveis](integrations.md#workflows-duráveis).

## MCP

O tel-ai adapta tools de um cliente/sessão MCP já criado pelo aplicativo. O cliente mantém transporte, autenticação, autorização e ciclo de vida da sessão. Use `tools_from_mcp(session)`/`toolsFromMCP(client)`; resources e prompts são lidos explicitamente por `read_mcp_resource`/`readMCPResource` e `get_mcp_prompt`/`getMCPprompt`. Em Go, implemente a interface `MCPClient` ou use seu adapter.

O projeto não abre automaticamente um servidor MCP. A aplicação deve criar a sessão usando um SDK MCP e repassá-la ao adapter. Exemplos de conexão e contrato: [`integrations.md`, MCP](integrations.md#model-context-protocol-mcp).

O exemplo [`mcp_adapter`](../examples/go/mcp_adapter/main.go) implementa uma sessão em memória para demonstrar `ToolsFromMCP` sem dependência externa. Troque essa implementação pela sua sessão MCP conectada para encaminhar chamadas ao servidor real.

## Agent Skills

Coloque cada skill em uma subpasta com `SKILL.md`. `load_skills(...)`/`loadSkills(...)` ou `tel.LoadSkills(...)` descobre o nome e a descrição; o agente recebe `activate_skill` e só carrega instruções completas quando necessário. Recursos de apoio podem ser lidos relativamente à pasta da skill e não podem escapar dela. Scripts da skill não são executados automaticamente.

Use [`examples/skills/resumo`](../examples/skills/resumo) como modelo. Para ativar: passe `skills=load_skills("examples/skills")` ao agente Python ou `skills: loadSkills("examples/skills")` ao agente TypeScript. Veja o exemplo integrado de [`Python`](../examples/python/agent_integracoes.py) ou [`TypeScript`](../examples/typescript/agent-integracoes.mjs).

## RAG e retrievers

`retriever_tool`/`retrieverTool` ou `tel.RetrieverTool` transforma uma função de busca em tool do agente e limita o número de resultados com `top_k`/`topK`. Os SDKs incluem `FileVectorStore` e `PostgresVectorStore` com pgvector, além de adaptadores de embedding (`vector_retriever_tool`/`vectorRetrieverTool`); Go oferece `FileVectorStore`, `PostgresVectorStore` e `VectorStoreRetriever`. Veja o [guia de vector stores](vector-store.md) para persistência, filtros, busca e integração. Também é possível conectar um serviço externo implementando a interface Retriever. Os documentos recuperados são enviados ao modelo como resultado da tool, então controle relevância, tamanho e dados sensíveis.

## Sandbox para tools

Use `wasm_tool`/`wasmTool` ou `tel.WASMTool` para executar uma tool em WebAssembly sem WASI nem imports de host, com limites de tempo e memória. Tools nativas continuam no processo da aplicação. O [guia do sandbox](sandbox.md) documenta o ABI, limites e exemplo executável.

## Retry de provider

Configure `max_retries`/`maxRetries` e backoff inicial/máximo. Go também permite configurar `providers.RetryPolicy`. O Engine tenta novamente falhas transitórias; retries são limitados e não substituem idempotência para tools. Use valores baixos para limitar latência.

## CLI e protocolo

O CLI contém `run`, `trace`, `replay`, `eval`, `workflow`, `approval`, `pack`, `bundle verify` e `version`. `tel approval approve|deny <run_id> <call_id> [motivo]` registra decisões de aprovação durável no checkpoint store configurado (arquivo local ou `TEL_DATABASE_URL`). SDKs usam `tel run --stdio` em JSON-lines para executar agentes, e `tel workflow` para operações da fila. Para integrar outro cliente, consulte o [contrato JSON-lines](stdio-protocol.md). Para builds locais do binário, consulte o [`README`](../README.md#desenvolvimento-local).

## Benchmarks

Os benchmarks de referência e a carga de workflows PostgreSQL têm comandos próprios em [`benchmarking.md`](benchmarking.md). Referências Python/TypeScript medem loops mínimos; não representam implementações equivalentes completas do Engine.
