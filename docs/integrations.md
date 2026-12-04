# Integrações do tel-ai

O núcleo mantém as dependências opcionais. Providers, MCP, skills e RAG entram por interfaces pequenas para não adicionar latência ou pacotes ao agente que não usa esses recursos.

## Model Context Protocol (MCP)

O aplicativo cria e autentica o cliente MCP usando o SDK/transporte escolhido. O tel-ai adapta tools descobertas para tools tipadas; resources e prompts são buscados explicitamente. Assim, a aplicação mantém o controle da conexão, das credenciais e da autorização.

Python:

```python
from tel import Agent, tools_from_mcp

mcp_tools = await tools_from_mcp(mcp_session)
agent = Agent(model="claude-sonnet", instructions="Use as ferramentas disponíveis.", tools=mcp_tools)
```

TypeScript:

```typescript
import { Agent, toolsFromMCP } from '@tel-ai/sdk';

const tools = await toolsFromMCP(mcpClient);
const agent = new Agent({ model: 'claude-sonnet', instructions: 'Use the available tools.', tools });
```

Go usa `tel.ToolsFromMCP(ctx, client)`. O adaptador de Go depende da interface `MCPClient`, que a aplicação pode implementar usando o SDK MCP escolhido.

`tools_from_mcp`/`toolsFromMCP` descobrem tools. `read_mcp_resource`/`readMCPResource` e `get_mcp_prompt`/`getMCPprompt` acessam resources e prompts sob demanda. O Engine não abre conexões MCP nem lê credenciais MCP por conta própria.

## Agent Skills

Os SDKs descobrem subpastas com `SKILL.md`, leem apenas `name` e `description` no frontmatter para montar um catálogo pequeno e injetam a tool `activate_skill`. O agente carrega o arquivo completo somente quando ativa uma skill; o argumento opcional `resource` lê um arquivo de texto relativo e confinado à própria pasta. Scripts nunca são executados automaticamente.

Python:

```python
from tel import Agent, load_skills

agent = Agent(model="local-model", instructions="Ajude com os documentos.", skills=load_skills(".agents/skills"))
```

TypeScript:

```typescript
import { Agent, loadSkills } from '@tel-ai/sdk';

const agent = new Agent({ model: 'local-model', instructions: 'Help with documents.', skills: loadSkills('.agents/skills') });
```

Go usa `tel.LoadSkills(".agents/skills")` e passa o resultado em `AgentConfig.Skills`.

## Memória e multiagentes

Uma conversa persistente usa `agent.thread(id)` nos SDKs e `RunInThread` em Go. O armazenamento padrão do SDK grava JSON local privado em `.tel/memory`; implemente um store próprio quando precisar de SQLite, Postgres ou armazenamento compartilhado.

`subagent_tool`/`subagentTool` e `tel.SubagentTool` expõem outro agente como tool. A profundidade é obrigatória e os SDKs encaminham ao filho o orçamento de passos e tokens restante. A memória da conversa persiste turnos concluídos; checkpoints permitem retomar execuções interrompidas mantendo a conversa e os resultados de tools já concluídas.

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

Em Go, configure `AgentConfig.CheckpointStore` (por exemplo, `NewFileCheckpointStore(".tel/runs/checkpoints")`) e chame `agent.Resume(ctx, runID, onEvent)`. O Engine SDK configura checkpoints locais automaticamente para os SDKs Python/TypeScript. Stores que implementam `CheckpointClaimer` excluem retomadas simultâneas para o mesmo ID; o store em arquivo libera a claim ao terminar e recupera claims abandonadas após 24 horas. A configuração do agente deve manter provider, modelo, instruções e tools compatíveis; limites de passos/tokens podem ser aumentados para continuar um fluxo que atingiu seu orçamento. Resultados persistidos não são repetidos. Uma tool que ainda estava executando no instante da interrupção pode ser chamada novamente; proteja efeitos externos com operações idempotentes.

## OpenRouter

OpenRouter implementa a API OpenAI-compatible. O helper usa `https://openrouter.ai/api/v1` e lê `OPENROUTER_API_KEY` do ambiente; informe como `model` o identificador disponibilizado pelo catálogo do OpenRouter. A integração cobre Chat Completions; capacidades podem variar entre modelos.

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

Os SDKs oferecem `retriever_tool`/`retrieverTool`, e Go expõe `tel.RetrieverTool` sobre a interface pequena `Retriever`. Isso mantém Chroma, Qdrant, pgvector, Weaviate e outros conectores opcionais e permite usar o SDK existente do produto. O helper recebe uma função de busca/adapter; ele não instala nem escolhe um vector store.

## Outras integrações e distribuição

Tools comuns continuam sendo funções tipadas do processo da aplicação, então clientes de banco, busca web, arquivos, filas e APIs podem ser usados sem dependência no Engine. Retry de provider é opcional, limitado e focado em falhas transitórias. Há eventos e traces locais para observabilidade; exporters dedicados para OpenTelemetry e integrações prontas de tracing ainda não fazem parte desta versão.

Python e TypeScript usam o mesmo binário Go local via JSON-lines. Para publicar o pacote Python com o Engine incluído, gere o binário daquela plataforma e um wheel com tag de plataforma correspondente:

```sh
scripts/build-engine-binary.sh linux amd64
scripts/build-python-wheel.sh manylinux_2_17_x86_64
```

O script monta um wheel compatível com PEP 427 usando apenas a biblioteca padrão do Python. Ele inclui um único binário nativo, portanto cada OS/arquitetura precisa do seu próprio build. A tag `manylinux` deve ser usada apenas quando o binário tiver sido validado para essa baseline; para builds locais Linux, use a tag correspondente ao ambiente. Os pacotes npm também incluem o Engine da plataforma gerada pelo build e precisam ser empacotados em cada alvo de release.
