# SDK Python `tel-ai`

O SDK Python oferece `Agent`, fallback de providers, aprovação explícita de tools, salas em memória ou PostgreSQL para agentes, tools tipadas via type hints/Pydantic, sandbox WASM, vector stores JSON ou pgvector, threads, checkpoints, Agent Skills, MCP adapters e `WorkflowWorker`. Tools Python normais e handlers continuam no processo Python; módulos WASM são executados pelo Engine. Consulte os guias de [sandbox](../../docs/sandbox.md), [vector store](../../docs/vector-store.md) e [colaboração](../../docs/agent-collaboration.md).

Para os adapters PostgreSQL, instale o extra `python -m pip install -e './sdks/python[postgres]'`. Eles usam psycopg 3; habilite a extensão `vector` no banco para usar `PostgresVectorStore`. `ensure_schema()` cria a tabela e um índice HNSW selecionado pela dimensão; dimensões acima de 2.000 precisam de pgvector 0.7.0 ou posterior. Consulte o [guia de vector stores](../../docs/vector-store.md) para estratégias e limites de recall.

## Executar a partir do repositório

Na raiz do projeto, compile o Engine e instale o SDK em modo editável:

```sh
mkdir -p .tel/bin
go build -o .tel/bin/tel ./core/cmd/tel
export TEL_BIN="$PWD/.tel/bin/tel"
python -m pip install -e ./sdks/python
```

`TEL_BIN` pode apontar para outro Engine compatível. Sem essa variável, o SDK procura o binário incluído no pacote ou `tel` no `PATH`. Os wheels criados pelo CI incluem o Engine; a publicação automática em PyPI ainda não está configurada.

## Agente com tool local

Este exemplo usa Ollama em `http://localhost:11434/v1` e requer um modelo instalado com tool calling, como `qwen2.5:3b`:

```python
import asyncio
from tel import Agent, Provider, tool

@tool
def consultar_clima(cidade: str) -> dict:
    """Consulta um registro local de demonstração."""
    return {"cidade": cidade, "temperatura_c": 22}

async def main():
    agent = Agent(
        model="qwen2.5:3b",
        instructions="Use consultar_clima para obter a temperatura.",
        tools=[consultar_clima],
        provider=Provider.openai_compatible(
            "http://localhost:11434/v1", name="ollama"
        ),
    )
    result = await agent.run("Consulte o clima de São Paulo.")
    print(result.output, result.trace_id)

asyncio.run(main())
```

Para saída estruturada, streaming, retry e exemplos adicionais, consulte [`examples/`](../../examples/README.md). A lista de providers e suas credenciais está em [`integrações`](../../docs/integrations.md).

## Threads, skills, MCP e subagentes

```python
from tel import Agent, load_skills, subagent_tool, tools_from_mcp

mcp_tools = await tools_from_mcp(mcp_session)  # sessão já criada pelo app
researcher = Agent(model="qwen2.5:3b", instructions="Pesquise os fatos.", tools=mcp_tools)
agent = Agent(
    model="qwen2.5:3b",
    instructions="Responda usando pesquisa quando necessário.",
    tools=[subagent_tool("research", "Delegue a pesquisa.", researcher)],
    max_delegation_depth=1,
    skills=load_skills("examples/skills"),
)
thread = agent.thread("customer-123")
result = await thread.run("Resuma a pesquisa e siga as skills relevantes.")
```

`Agent.thread()` grava histórico em `.tel/memory` por padrão. MCP adapters não criam a sessão nem gerenciam transporte ou credenciais; a aplicação fornece uma sessão conectada.

## Retomar uma execução

O SDK usa checkpoints locais em `.tel/runs/checkpoints` por padrão. Preserve o input original e retome usando o ID da execução que falhou:

```python
from tel import AgentRunError

try:
    result = await thread.run(question)
except AgentRunError as error:
    if not error.run_id:
        raise
    result = await thread.resume(error.run_id, question)
```

Uma tool que estava executando durante a falha pode ser chamada novamente; proteja efeitos externos com idempotência. O guia completo está em [`docs/funcionalidades.md`](../../docs/funcionalidades.md).
