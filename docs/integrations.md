# Integrações do tel-ai

O núcleo mantém as dependências opcionais. Providers, MCP, skills e RAG entram por interfaces pequenas para não adicionar latência ou pacotes ao agente que não usa esses recursos.

## Model Context Protocol (MCP)

O aplicativo cria e autentica o cliente MCP usando o SDK/transporte escolhido. O tel-ai adapta tools descobertas para tools tipadas; resources e prompts são buscados explicitamente. Assim, a aplicação mantém o controle da conexão, das credenciais e da autorização.

Python:

```python
from tel import Agent, Provider, tools_from_mcp

mcp_tools = await tools_from_mcp(mcp_session)
agent = Agent(
    model="qwen2.5:3b",
    instructions="Use as ferramentas disponíveis.",
    tools=mcp_tools,
    provider=Provider.openai_compatible("http://localhost:11434/v1", name="ollama"),
)
```

TypeScript:

```typescript
import { Agent, Provider, toolsFromMCP } from '@tel-ai/sdk';

const tools = await toolsFromMCP(mcpClient);
const agent = new Agent({
  model: 'qwen2.5:3b',
  instructions: 'Use the available tools.',
  tools,
  provider: Provider.openAICompatible({ baseURL: 'http://localhost:11434/v1', name: 'ollama' }),
});
```

Go usa `tel.ToolsFromMCP(ctx, client)`. O adaptador de Go depende da interface `MCPClient`, que a aplicação pode implementar usando o SDK MCP escolhido.

`tools_from_mcp`/`toolsFromMCP` descobrem tools. `read_mcp_resource`/`readMCPResource` e `get_mcp_prompt`/`getMCPprompt` acessam resources e prompts sob demanda. O Engine não abre conexões MCP nem lê credenciais MCP por conta própria.

## Agent Skills

O parser aceita campos opcionais do formato e descrições YAML quoted e block scalars; valida nome/diretório e o limite de 1024 caracteres da descrição. A fixture `testdata/agent-skills/pdf-processing` cobre o layout e campos opcionais da [especificação Agent Skills](https://agentskills.io/specification).

Os SDKs descobrem subpastas com `SKILL.md`, leem apenas `name` e `description` no frontmatter para montar um catálogo pequeno e injetam a tool `activate_skill`. O agente carrega o arquivo completo somente quando ativa uma skill; o argumento opcional `resource` lê um arquivo de texto relativo e confinado à própria pasta. Scripts nunca são executados automaticamente.

Python:

```python
from tel import Agent, Provider, load_skills

agent = Agent(
    model="qwen2.5:3b",
    instructions="Ajude com os documentos.",
    skills=load_skills(".agents/skills"),
    provider=Provider.openai_compatible("http://localhost:11434/v1", name="ollama"),
)
```

TypeScript:

```typescript
import { Agent, Provider, loadSkills } from '@tel-ai/sdk';

const agent = new Agent({
  model: 'qwen2.5:3b',
  instructions: 'Help with documents.',
  skills: loadSkills('.agents/skills'),
  provider: Provider.openAICompatible({ baseURL: 'http://localhost:11434/v1', name: 'ollama' }),
});
```

Go usa `tel.LoadSkills(".agents/skills")` e passa o resultado em `AgentConfig.Skills`.

## Memória e multiagentes

Uma conversa persistente usa `agent.thread(id)` nos SDKs e `RunInThread` em Go. O armazenamento padrão do SDK grava JSON local privado em `.tel/memory`; implemente um store próprio quando precisar de SQLite, Postgres ou armazenamento compartilhado.

`subagent_tool`/`subagentTool` e `tel.SubagentTool` expõem outro agente como tool. A profundidade é obrigatória e os SDKs encaminham ao filho o orçamento de passos e tokens restante. A memória da conversa persiste turnos concluídos; checkpoints permitem retomar execuções interrompidas mantendo a conversa e os resultados de tools já concluídas.

Use `InMemoryProjectConversation` e `project_conversation_tools`/`projectConversationTools` para compartilhar mensagens broadcast ou diretas entre agentes do mesmo processo. Para ações sensíveis, `require_approval`/`requireApproval` e os callbacks `approve_tool`/`approveTool` fazem a aplicação decidir antes de executar a tool. Quando a decisão é humana e pode demorar, o callback retorna pending: o run pausa com `awaiting_approval`, e a aplicação registra a decisão com `approve`/`deny` (ou `tel approval`) e chama `resume`. Fallback de provider pode ser configurado com `Provider.with_fallbacks`/`Provider.withFallbacks`, com um alias de modelo por endpoint de fallback. Detalhes e limites estão no [guia de colaboração](agent-collaboration.md).

## Retomada de execução

Python e TypeScript expõem `agent.resume(run_id)` e `thread.resume(run_id, input)`. Ao capturar um `AgentRunError`, use seu `run_id`; uma thread atualiza a memória somente depois de a retomada terminar:

```python
from tel import AgentRunError

try:
    result = await thread.run(question)
except AgentRunError as error:
    if not error.run_id:
        raise
    result = await thread.resume(error.run_id, question)
```

```typescript
import { AgentRunError } from '@tel-ai/sdk';

try {
  result = await thread.run(question);
} catch (error) {
  if (!(error instanceof AgentRunError) || !error.runId) throw error;
  result = await thread.resume(error.runId, question);
}
```

Em Go, configure `AgentConfig.CheckpointStore` (por exemplo, `NewFileCheckpointStore(".tel/runs/checkpoints")`) e chame `agent.Resume(ctx, runID, onEvent)`. `NewPostgresStore(db)` implementa checkpoints compartilhados e claims distribuídas. Chame `EnsureSchema(ctx)` uma vez em cada implantação; no CLI JSON-lines, `TEL_DATABASE_URL` ativa esse backend. O runtime mantém provider, modelo, instruções e tools compatíveis; limites de passos/tokens podem ser aumentados ao retomar. Uma tool que ainda estava executando quando o processo caiu pode ser chamada novamente; proteja efeitos externos com operações idempotentes.

Runs pausados por aprovação humana durável usam o mesmo checkpoint: registre a decisão com `agent.approve`/`agent.deny` (Go: `ApproveToolCall`/`DenyToolCall` ou `tel.DecideToolApproval(store, runID, callID, approved, reason)`) e chame `resume`. Com `TEL_DATABASE_URL`, decisão e retomada podem acontecer em máquinas diferentes. Essa aprovação é por chamada de tool decidida no momento; a aprovação por etapa de workflow, abaixo, é configurada na definição do workflow.

## Workflows duráveis

`PostgresStore` também implementa `WorkflowStore`. Registre uma definição versionada com uma sequência de funções e execute workers em quantos processos precisarem compartilhar a fila:

```go
store, _ := tel.NewPostgresStore(db)
_ = store.EnsureSchema(ctx)
id, _ := store.EnqueueWithKey(ctx, "invoice", "v1", json.RawMessage(`{"invoice_id":"123"}`), "invoice:123")
worker := tel.WorkflowWorker{
    Store: store,
    Lease: 30 * time.Second,
    Definitions: map[string]tel.WorkflowDefinition{
        "invoice": {Name: "invoice", Version: "v1", Steps: []tel.WorkflowStep{validateInvoice, chargeInvoice}},
    },
}
_, _ = worker.RunOne(ctx)
```

A fila usa `FOR UPDATE SKIP LOCKED`, leases renovados durante cada etapa e grava o resultado de cada etapa antes de avançar. A semântica é at-least-once: falhas podem repetir a etapa ativa. `WorkflowWorker.MaxAttempts` limita as tentativas por etapa (padrão: 5); ao esgotar o limite, o run fica `failed`. Use handlers idempotentes para efeitos externos. Todas as instâncias precisam publicar a mesma definição e versão.

Python e TypeScript têm `WorkflowWorker` com o mesmo modelo. Configure `TEL_DATABASE_URL` e use o mesmo nome/versão em todas as réplicas:

```python
from tel import WorkflowDefinition, WorkflowWorker

worker = WorkflowWorker([WorkflowDefinition("invoice", "v1", [validate_invoice, charge_invoice])])
workflow_id = await worker.enqueue("invoice", "v1", {"invoice_id": "123"})
await worker.run_forever()
```

```typescript
import { WorkflowWorker } from '@tel-ai/sdk';

const worker = new WorkflowWorker([{
  name: 'invoice', version: 'v1', steps: [validateInvoice, chargeInvoice],
}]);
const workflowId = await worker.enqueue('invoice', 'v1', { invoice_id: '123' });
await worker.runForever({ signal: abortController.signal });
```

Cada etapa recebe o input original e a saída da etapa anterior. `worker.get(id)` consulta o estado. SDKs usam o comando `tel workflow` em cada operação; `TEL_BIN` pode apontar para um Engine específico. O polling para quando o sinal passado a `run_forever`/`runForever` é cancelado.

Para que uma repetição de requisição não crie outro run, envie uma chave idempotente estável por operação. A mesma chave com mesmo nome, versão e input JSON retorna o ID já criado; reutilizá-la com outro pedido gera erro. Chaves têm até 255 bytes. `EnsureSchema` adiciona a coluna e o índice único; runs antigos permanecem sem chave.

```python
workflow_id = await worker.enqueue("invoice", "v1", {"invoice_id": "123"}, idempotency_key="invoice:123")
```

```typescript
const workflowId = await worker.enqueue('invoice', 'v1', { invoice_id: '123' }, { idempotencyKey: 'invoice:123' });
```

Isso deduplica a criação de runs. A execução de etapas continua at-least-once; proteja efeitos externos do handler com idempotência no sistema chamado.

`worker.cancel(id, reason)` invalida a lease em execução e marca o run como `cancelled`; uma etapa que ignore o cancelamento não poderá gravar sua saída. `worker.retry(id)` reabre somente runs `failed`, preservando as etapas concluídas e repondo a etapa que falhou. A retomada de processo após crash ocorre quando a lease expira e outro worker a reivindica.

Go steps recebem `context.Context`; steps TypeScript recebem um `AbortSignal` opcional como terceiro argumento; steps Python recebem um `WorkflowCancellation` opcional como terceiro argumento, com `cancelled`, `cancel()` e `await wait()`. O worker sinaliza esses tokens quando perde a lease. Handlers de dois argumentos continuam válidos. Uma função que não coopera com o token pode continuar executando efeitos, mas não consegue concluir o commit depois da perda da lease.

### Aprovação durável por etapa

Marque índices de etapa que exigem decisão humana na definição do workflow. O worker pausa antes de chamar a etapa, limpa a lease e persiste `waiting_approval`, então pode ser parado sem perder a pendência. Consulte `get(id)` e chame `approve(id)` para enfileirar a retomada ou `reject(id, reason)` para encerrar o run como `failed`. `retry(id)` reabre um run rejeitado e solicitará a aprovação novamente. Os índices são baseados em zero.

```python
definition = WorkflowDefinition("invoice", "v1", [validate_invoice, charge_invoice], approval_steps=(1,))
worker = WorkflowWorker([definition])
# Depois de conferir worker.get(workflow_id)["status"] == "waiting_approval":
await worker.approve(workflow_id)
```

```typescript
const worker = new WorkflowWorker([{
  name: 'invoice', version: 'v1', steps: [validateInvoice, chargeInvoice], approvalSteps: [1],
}]);
// Depois de conferir (await worker.get(workflowId)).status === 'waiting_approval':
await worker.approve(workflowId);
```

Go configura `WorkflowDefinition.ApprovalSteps` e pode usar `PostgresStore.Approve`/`Reject` diretamente. A etapa protegida só executa depois que a decisão foi persistida. Se a etapa já iniciada perder a lease, a semântica segue at-least-once.

## OpenTelemetry

O CLI sempre grava traces locais. Defina `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` para ativar também OTLP/HTTP; alternativamente, defina `OTEL_EXPORTER_OTLP_ENDPOINT` (o CLI acrescenta `/v1/traces`) e `OTEL_EXPORTER_OTLP_HEADERS` (`chave=valor,...`). O exportador cria spans de run, etapa, requisição ao modelo e tool, com timestamps e contagens de tokens. Inputs, prompts, outputs, argumentos de tools e resultados não são exportados.

Na API Go, use `NewOTLPTraceStore(ctx, endpoint, headers)` como `TraceStore`; chame `Shutdown` para descarregar os spans pendentes. `MultiTraceStore` permite gravar localmente e exportar ao mesmo tempo.

## Adapters Bedrock e Vertex AI

O CLI e os SDKs Python/TypeScript expõem `Provider.bedrock(region=...)` e `Provider.vertex(project=..., location=...)`. Bedrock usa AWS SDK e a cadeia padrão de credenciais; Vertex usa Google Application Default Credentials. Ambos suportam geração, tool calling e streaming, sujeito ao modelo/região. No CLI, configure `type: "bedrock"` com `region`, ou `type: "vertex"` com `project` e `location`.

Azure OpenAI usa o adapter nativo para Azure OpenAI v1 Chat Completions: `Provider.azure_openai(base_url="https://<recurso>.openai.azure.com/openai/v1")` em Python ou `Provider.azureOpenAI({ baseURL })` em TypeScript. A variável padrão é `AZURE_OPENAI_API_KEY`; passe o nome do deployment como `model`. O parâmetro opcional `api_version`/`apiVersion` acrescenta `api-version` à URL. No CLI, use `type: "azure-openai"`, `base_url`, `api_key_env` e opcionalmente `api_version`. O adapter envia a credencial no header `api-key`.

Cohere Chat v2 usa o adapter `Provider.cohere()` (Python/TypeScript) ou `providers.NewCohere` (Go), autentica com `COHERE_API_KEY` e dá suporte a geração, tool calling, JSON estruturado e SSE com deltas de texto e argumentos de tool. No CLI, use `type: "cohere"`; o endpoint padrão é `https://api.cohere.com/v2/chat` e `base_url` pode substituir a origem.

Mistral, xAI e DeepSeek usam adapters nomeados sobre Chat Completions: `Provider.mistral()`, `Provider.xai()` e `Provider.deepseek()` (Python/TypeScript), ou `providers.NewMistral`, `providers.NewXAI` e `providers.NewDeepSeek` (Go). O CLI aceita `type: "mistral"`, `"xai"` e `"deepseek"`. As credenciais padrão são `MISTRAL_API_KEY`, `XAI_API_KEY` e `DEEPSEEK_API_KEY`; `base_url` pode apontar para endpoints compatíveis. O adapter DeepSeek não anuncia saída estruturada por JSON Schema, pois a API documenta apenas modo JSON objeto. Os endpoints padrão seguem as referências [Mistral](https://docs.mistral.ai/api/endpoint/chat), [xAI](https://api.x.ai/docs/) e [DeepSeek](https://api-docs.deepseek.com/api/create-chat-completion/).

## OpenRouter

OpenRouter implementa a API OpenAI-compatible. O helper usa `https://openrouter.ai/api/v1` e lê `OPENROUTER_API_KEY` do ambiente; informe como `model` o identificador disponibilizado pelo catálogo do OpenRouter. A integração cobre Chat Completions; capacidades podem variar entre modelos.

Para usar o arquivo `.env` local criado no repositório, preencha `OPENROUTER_API_KEY` e exporte a variável no shell antes de iniciar o app. Bash:

```sh
set -a
. ./.env
set +a
```

O Engine não carrega arquivos `.env` automaticamente; a credencial é herdada do ambiente do processo.

```python
from tel import Agent, Provider

agent = Agent(model="openai/gpt-4o-mini", instructions="Responda de forma concisa.", provider=Provider.openrouter())
```

```typescript
const agent = new Agent({
  model: 'openai/gpt-4o-mini', instructions: 'Responda de forma concisa.',
  provider: Provider.openRouter(),
});
```

Em Go, use `providers.NewOpenRouter(providers.CompatibleConfig{APIKey: key})`; o helper aplica o endpoint e o nome padrão do provider. Para usar o Engine JSON-lines, selecione `type: "openrouter"` e forneça a credencial pelo mecanismo de ambiente já usado pelo runtime.

## RAG e vector stores

Python, TypeScript e Go incluem `FileVectorStore` com persistência JSON e `PostgresVectorStore` com pgvector. Ambos fazem busca por cosseno e aceitam filtros de metadata; a aplicação fornece embeddings. Os SDKs expõem `vector_retriever_tool`/`vectorRetrieverTool`; Go combina `VectorStoreRetriever` com `tel.RetrieverTool`. O formato JSON é compartilhado entre linguagens e deve ser acessado por apenas um processo escritor por vez. O [guia do vector store](vector-store.md) explica limites e mostra exemplos.

O `PostgresVectorStore` cria HNSW automaticamente em `ensure_schema`/`EnsureSchema` e escolhe entre `vector`, `halfvec` e quantização binária conforme a dimensão, com reranking por cosine para dimensões acima de 4.000. A busca acima de 4.000 dimensões é aproximada e pode reduzir recall; consulte o [guia de vector stores](vector-store.md) para limites, versão mínima do pgvector e impacto dos filtros. Também é possível conectar Qdrant, Chroma, Weaviate ou outro serviço via `retriever_tool`.

## Sandbox de tools

Tools WebAssembly podem ser executadas pelo Engine sem imports de host, sem WASI, filesystem ou rede, com limites de tempo e memória linear. Use `wasm_tool` no Python, `wasmTool` no TypeScript ou `tel.WASMTool` em Go. As funções normais de tools continuam no processo da aplicação. O [guia do sandbox](sandbox.md) documenta o ABI e o módulo de demonstração.

## Outras integrações e distribuição

Tools comuns continuam sendo funções tipadas do processo da aplicação, então clientes de banco, busca web, arquivos, filas e APIs podem ser usados sem dependência no Engine. Retry de provider é opcional, limitado e focado em falhas transitórias.

Python e TypeScript usam o mesmo binário Go local via JSON-lines. Para publicar o pacote Python com o Engine incluído, gere o binário daquela plataforma e um wheel com tag de plataforma correspondente:

```sh
scripts/build-engine-binary.sh linux amd64
scripts/build-python-wheel.sh manylinux_2_17_x86_64
```

O script monta um wheel compatível com PEP 427 usando apenas a biblioteca padrão do Python. Ele inclui um único binário nativo, portanto cada OS/arquitetura precisa do seu próprio build. A tag `manylinux` deve ser usada apenas quando o binário tiver sido validado para essa baseline; para builds locais Linux, use a tag correspondente ao ambiente. Os pacotes npm também incluem o Engine da plataforma gerada pelo build e precisam ser empacotados em cada alvo de release.
