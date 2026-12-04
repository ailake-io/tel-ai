# @tel-ai/sdk

O pacote usa Zod para schemas de ferramentas e saída. No repositório, instale as dependências e compile com `npm install` e `npm run build`.

```ts
import { z } from 'zod';
import { Agent, Provider, tool } from '@tel-ai/sdk';

const lookup = tool({
  name: 'lookup',
  description: 'Busca dados locais da cidade.',
  input: z.object({ city: z.string() }),
  execute: async ({ city }) => ({ city, temperatureC: 22 }),
});

const agent = new Agent({
  model: 'llama3.1',
  instructions: 'Responda brevemente.',
  tools: [lookup],
  provider: Provider.openAICompatible({ baseURL: 'http://localhost:11434/v1' }),
});
const result = await agent.run('Como está o tempo em São Paulo?');
console.log(result.output, result.traceId);
```

Use `Provider.anthropic()` para Anthropic Messages, `Provider.gemini()` para Gemini Interactions, `Provider.openRouter()` para OpenRouter ou `Provider.openAICompatible({ baseURL })` para OpenAI, gateways e servidores locais. OpenRouter usa `OPENROUTER_API_KEY`; os outros padrões são `ANTHROPIC_API_KEY`, `GEMINI_API_KEY` e `OPENAI_API_KEY`. Defina `TEL_BIN` para usar um Engine próprio. `stream: true` emite deltas em `onEvent`; o provider OpenAI-compatible aceita capacidades específicas do endpoint.

## Threads, subagentes, MCP e skills

```ts
import { Agent, loadSkills, subagentTool, toolsFromMCP } from '@tel-ai/sdk';

const researcher = new Agent({ model: 'llama3.1', instructions: 'Pesquise fatos.', tools: await toolsFromMCP(mcpClient) });
const agent = new Agent({
  model: 'llama3.1', instructions: 'Responda usando pesquisa quando necessário.',
  tools: [subagentTool('research', 'Delegue pesquisa factual.', researcher)],
  maxDelegationDepth: 1, skills: loadSkills('.agents/skills'),
});
const thread = agent.thread('customer-123');
const result = await thread.run('Resuma a pesquisa e siga as skills relevantes.');
console.log(result.output);
```

`Agent.thread()` salva histórico em `.tel/memory` por padrão. `toolsFromMCP(client)` adapta tools de um cliente MCP que o aplicativo já conectou; `readMCPResource` e `getMCPprompt` acessam resources/prompts explicitamente.

## Retomar uma execução interrompida

O SDK grava checkpoints locais em `.tel/runs/checkpoints`. Preserve o mesmo input e tools ao retomar; a thread só salva a resposta no histórico depois do sucesso:

```ts
import { AgentRunError } from '@tel-ai/sdk';

try {
  result = await thread.run(question);
} catch (error) {
  if (!(error instanceof AgentRunError) || !error.runId) throw error;
  result = await thread.resume(error.runId, question);
}
```

`agent.resume(runId)` também está disponível quando não se usa `Thread`. Chamar `thread.resume` requer passar o input original da execução.
