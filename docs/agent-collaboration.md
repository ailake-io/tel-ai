# Fallback, aprovação e conversa entre agentes

Este guia descreve três recursos locais: fallback de provider, aprovação explícita de tools e uma sala compartilhada para agentes trabalhando na mesma aplicação.

## Fallback entre providers

Configure uma ordem de providers. O Engine tenta o principal e avança para o próximo quando a chamada falha. Em streaming, só troca de provider antes de emitir o primeiro fragmento. Cada fallback pode mapear o identificador de modelo para o esperado por seu endpoint.

Python:

```python
from tel import Agent, Provider, ProviderFallback

provider = Provider.with_fallbacks(
    Provider.openrouter(),
    ProviderFallback(Provider.anthropic(), model="claude-model-id"),
)
agent = Agent(model="openai/model-id", instructions="Responda com clareza.", provider=provider)
```

TypeScript:

```typescript
import { Agent, Provider } from '@tel-ai/sdk';

const provider = Provider.withFallbacks(
  Provider.openRouter(),
  { provider: Provider.anthropic(), model: 'claude-model-id' },
);
const agent = new Agent({ model: 'openai/model-id', instructions: 'Responda com clareza.', provider });
```

Go pode passar `Fallbacks` (`providers.FallbackConfig{Provider, Model}`) em `AgentConfig`. No CLI YAML/JSON, declare uma lista `fallbacks` dentro de `provider`; cada entrada pode ter seu próprio `model`. Os fallbacks precisam oferecer os recursos exigidos pelo agente; o Engine valida o conjunto de capacidades compartilhado.

## Aprovação de tools

Marque tools que podem alterar estado ou executar ações externas. A tool só é executada quando o callback retorna `True`/`true`. Se o callback faltar ou negar a chamada, o modelo recebe o erro da tool.

Python:

```python
from tel import Agent, require_approval, tool

@tool
def delete_file(path: str) -> str:
    return remove_file(path)

agent = Agent(
    model="qwen2.5:3b", instructions="Peça aprovação antes de excluir.",
    tools=[require_approval(delete_file)],
    approve_tool=lambda request: confirm_in_terminal(request["tool"], request["arguments"]),
)
```

TypeScript usa `requireApproval(tool)` e `approveTool` em `Agent` config. Go usa `Tool.RequiresApproval` e `AgentConfig.ApproveTool`. A aplicação define a experiência de aprovação, como terminal, painel ou fila interna.

## Sala compartilhada de projeto

Crie uma sala e passe as tools geradas por `project_conversation_tools`/`projectConversationTools` aos agentes. Cada agente recebe um ID. Pode publicar para outro agente por `recipient` ou fazer broadcast omitindo-o; a leitura retorna mensagens próprias, broadcast e mensagens endereçadas ao leitor. Use `after_id` para buscar mensagens seguintes; o limite padrão é 50 e o máximo é 100. A sala embutida mantém as 10.000 mensagens mais recentes por padrão.

Python:

```python
from tel import Agent, InMemoryProjectConversation, project_conversation_tools

room = InMemoryProjectConversation()
planner = Agent(
    model="qwen2.5:3b", instructions="Divida o trabalho e envie instruções ao reviewer.",
    tools=project_conversation_tools(room, "planner"),
)
reviewer = Agent(
    model="qwen2.5:3b", instructions="Leia as mensagens do planner, revise e responda.",
    tools=project_conversation_tools(room, "reviewer"),
)
```

TypeScript usa `new InMemoryProjectConversation()` e passa `projectConversationTools(room, 'planner')` ou o ID de cada agente. Go oferece `NewInMemoryProjectConversation()` e `ProjectConversationTools(room, agentID)`.

Para persistir entre reinicializações e compartilhar agentes em processos diferentes, use `PostgresProjectConversationStore`. Passe o mesmo ID de sala/projeto a todos os agentes para compartilhar mensagens e IDs diferentes para isolar projetos no mesmo banco. Em Go, use `NewPostgresProjectConversationStore(db, "project-alpha")`; em Python, instale `tel-ai[postgres]` e use `PostgresProjectConversationStore(dsn, room_id="project-alpha")`; em TypeScript, passe um `Pool` ou `Client` de `pg` para `new PostgresProjectConversationStore(pool, 'tel_project_messages', 'project-alpha')`. Chame `ensure_schema`/`EnsureSchema` na implantação antes de iniciar os agentes. O adapter Go usa a tabela `tel_project_messages`; Python e TypeScript aceitam um nome de tabela simples opcional. Para conversas e vetores em schemas PostgreSQL específicos, configure o `search_path` da conexão.

Para dar aos agentes memória semântica compartilhada, conecte um `PostgresVectorStore` ao mesmo PostgreSQL. O `ensure_schema`/`EnsureSchema` do vector store cria o índice HNSW apropriado para a dimensão configurada; a busca em dimensões maiores usa `halfvec` ou quantização binária com as limitações de recall descritas no [guia de pgvector](vector-store.md).

Os adapters PostgreSQL usam IDs crescentes como cursor. A leitura traz mensagens novas após `after_id`/`afterId`, broadcasts e mensagens enviadas ou endereçadas ao agente. Eles não iniciam agentes automaticamente: a aplicação controla quando executar cada agente e pode chamar vários em paralelo.

## Filtros do vector store

`FileVectorStore.search` aceita `metadata_filter` (Python), `metadataFilter` (TypeScript) ou `SearchVectorFiltered` (Go). Os filtros exigem igualdade exata em todos os campos informados e são aplicados antes do ranking. A busca continua sendo exata e linear.
