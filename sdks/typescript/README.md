# SDK TypeScript `@tel-ai/sdk`

O SDK TypeScript oferece `Agent`, fallback de providers, aprovação explícita de tools, salas em memória ou PostgreSQL para agentes, tools validadas por Zod, sandbox WASM, vector stores JSON ou pgvector, streaming, threads, checkpoints, Agent Skills, MCP adapters e `WorkflowWorker`. Tools JavaScript normais e handlers rodam no processo Node.js; módulos WASM são executados pelo Engine. Consulte os guias de [sandbox](../../docs/sandbox.md), [vector store](../../docs/vector-store.md) e [colaboração](../../docs/agent-collaboration.md).

Os adapters PostgreSQL aceitam um `Pool` ou `Client` compatível com `node-postgres` (`pg`), que a aplicação instala e configura. Habilite a extensão `vector` no banco para usar `PostgresVectorStore`. `ensureSchema()` cria a tabela e um índice HNSW selecionado pela dimensão; dimensões acima de 2.000 precisam de pgvector 0.7.0 ou posterior. Consulte o [guia de vector stores](../../docs/vector-store.md) para estratégias e limites de recall.

## Executar a partir do repositório

Na raiz do projeto, compile o Engine e prepare o pacote:

```sh
mkdir -p .tel/bin
go build -o .tel/bin/tel ./core/cmd/tel
export TEL_BIN="$PWD/.tel/bin/tel"
npm --prefix sdks/typescript ci
npm --prefix sdks/typescript run build
```

`TEL_BIN` pode apontar para outro Engine compatível. Sem essa variável, o SDK procura o binário incluído no pacote ou `tel` no `PATH`. Os tarballs npm gerados pelo CI incluem o Engine; a publicação automática em npm ainda não está configurada.

## Agente com tool local

Este exemplo usa Ollama em `http://localhost:11434/v1` e requer um modelo instalado com tool calling, como `qwen2.5:3b`:

```ts
import { z } from 'zod';
import { Agent, Provider, tool } from '@tel-ai/sdk';

const consultarClima = tool({
  name: 'consultar_clima',
  description: 'Consulta um registro local de demonstração.',
  input: z.object({ cidade: z.string() }),
  execute: async ({ cidade }) => ({ cidade, temperatura_c: 22 }),
});

const agent = new Agent({
  model: 'qwen2.5:3b',
  instructions: 'Use consultar_clima para obter a temperatura.',
  tools: [consultarClima],
  provider: Provider.openAICompatible({
    baseURL: 'http://localhost:11434/v1', name: 'ollama',
  }),
});
const result = await agent.run('Consulte o clima de São Paulo.');
console.log(result.output, result.traceId);
```

Para saída estruturada, streaming, retry e exemplos adicionais, consulte [`examples/`](../../examples/README.md). A lista de providers e suas credenciais está em [`integrações`](../../docs/integrations.md).

## Threads, skills, MCP e subagentes

```ts
import { Agent, loadSkills, subagentTool, toolsFromMCP } from '@tel-ai/sdk';

const mcpTools = await toolsFromMCP(mcpClient); // cliente/sessão conectado pelo app
const researcher = new Agent({ model: 'qwen2.5:3b', instructions: 'Pesquise fatos.', tools: mcpTools });
const agent = new Agent({
  model: 'qwen2.5:3b',
  instructions: 'Responda usando pesquisa quando necessário.',
  tools: [subagentTool('research', 'Delegue a pesquisa.', researcher)],
  maxDelegationDepth: 1,
  skills: loadSkills('examples/skills'),
});
const thread = agent.thread('customer-123');
const result = await thread.run('Resuma a pesquisa e siga as skills relevantes.');
console.log(result.output);
```

`Agent.thread()` grava histórico em `.tel/memory` por padrão. MCP adapters não criam a sessão nem gerenciam transporte ou credenciais; a aplicação fornece um cliente conectado.

## Retomar uma execução

O SDK usa checkpoints locais em `.tel/runs/checkpoints` por padrão. Preserve o input original e retome usando o ID da execução que falhou:

```ts
import { AgentRunError } from '@tel-ai/sdk';

let result: Awaited<ReturnType<typeof thread.run>>;
try {
  result = await thread.run(question);
} catch (error) {
  if (!(error instanceof AgentRunError) || !error.runId) throw error;
  result = await thread.resume(error.runId, question);
}
```

Uma tool que estava executando durante a falha pode ser chamada novamente; proteja efeitos externos com idempotência. O guia completo está em [`docs/funcionalidades.md`](../../docs/funcionalidades.md).
