# tel-ai para Python

Instalação local durante o desenvolvimento:

```sh
python -m pip install ./sdks/python
```

Use type hints para declarar ferramentas. Este exemplo usa Ollama; os outros providers também têm configuração curta:

```python
from tel import Agent, Provider, tool

@tool
def lookup(city: str) -> dict:
    """Busca dados locais da cidade."""
    return {"city": city, "temperature_c": 22}

agent = Agent(
    model="llama3.1",
    instructions="Responda brevemente.",
    tools=[lookup],
    provider=Provider.openai_compatible("http://localhost:11434/v1"),
)
result = await agent.run("Como está o tempo em São Paulo?")
print(result.output)
print(result.trace_id)
```

Use `Provider.anthropic()` para Anthropic Messages, `Provider.cohere()` para Cohere Chat v2, `Provider.gemini()` para Gemini Interactions, `Provider.bedrock(region=...)` para Bedrock, `Provider.vertex(project=..., location=...)` para Vertex AI e `Provider.azure_openai(base_url=...)` para Azure OpenAI v1. Bedrock usa a cadeia padrão AWS; Vertex usa Application Default Credentials; Azure lê `AZURE_OPENAI_API_KEY`; Cohere lê `COHERE_API_KEY`. `Provider.openrouter()` e `Provider.openai_compatible(url)` cobrem OpenAI, gateways e servidores locais. Defina `TEL_BIN` para usar um Engine próprio. `stream=True` habilita eventos de texto nos providers que oferecem streaming.

## Threads, subagentes, MCP e skills

```python
from tel import Agent, load_skills, subagent_tool, tools_from_mcp

researcher = Agent(model="llama3.1", instructions="Pesquise fatos com as ferramentas disponíveis.", tools=await tools_from_mcp(mcp_session))
agent = Agent(
    model="llama3.1", instructions="Responda usando pesquisa quando necessário.",
    tools=[subagent_tool("research", "Delegue pesquisa factual.", researcher)],
    max_delegation_depth=1, skills=load_skills(".agents/skills"),
)
thread = agent.thread("customer-123")
result = await thread.run("Resuma a pesquisa e siga as skills relevantes.")
```

`Agent.thread()` grava histórico curto em `.tel/memory` por padrão. Passe `memory=FileMemoryStore("caminho")` para escolher outro diretório. `tools_from_mcp(session)` adapta tools de uma sessão MCP já criada pelo aplicativo; `read_mcp_resource` e `get_mcp_prompt` recuperam resources/prompts explicitamente.

## Retomar uma execução interrompida

O SDK grava checkpoints locais em `.tel/runs/checkpoints`. Preserve o mesmo input e tools ao retomar; a thread só salva a resposta no histórico depois do sucesso:

```python
from tel import AgentRunError

try:
    result = await thread.run(question)
except AgentRunError as error:
    if not error.run_id:
        raise
    result = await thread.resume(error.run_id, question)
```

`Agent.resume(run_id)` também está disponível quando não se usa `Thread`. Chamar `thread.resume` requer passar o input original da execução.
