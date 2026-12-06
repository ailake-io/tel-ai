# Sandbox de ferramentas WebAssembly

O Engine executa tools WebAssembly sem conceder acesso a imports do host. Módulos não recebem WASI, filesystem, rede nem funções Go. O runtime limita memória linear e interrompe a chamada quando o contexto expira. A API está disponível em Go e pelos helpers `wasm_tool`/`wasmTool` dos SDKs Python e TypeScript.

O módulo precisa exportar `memory`, `alloc(i32) -> i32` e `run(i32, i32) -> i64`. O Engine copia os argumentos da tool como JSON para a memória indicada por `alloc` e chama `run(pointer, length)`. `run` devolve `(pointer << 32) | output_length`; a saída apontada deve ser JSON válido. O módulo de exemplo [`echo_json.wasm`](../examples/wasm/echo_json.wasm) retorna os argumentos recebidos.

Python:

```python
from tel import Agent, Provider, wasm_tool

echo = wasm_tool(
    "echo", "Return the provided JSON.",
    {"type": "object", "properties": {"value": {"type": "string"}}, "required": ["value"]},
    "examples/wasm/echo_json.wasm",
)
agent = Agent(
    model="qwen2.5:3b", instructions="Use echo when asked to echo a value.", tools=[echo],
    provider=Provider.openai_compatible("http://localhost:11434/v1", name="ollama"),
)
```

TypeScript:

```typescript
import { Agent, Provider, wasmTool } from '@tel-ai/sdk';
import { z } from 'zod';

const echo = wasmTool({
  name: 'echo', description: 'Return the provided JSON.',
  input: z.object({ value: z.string() }), modulePath: 'examples/wasm/echo_json.wasm',
});
const agent = new Agent({
  model: 'qwen2.5:3b', instructions: 'Use echo when asked to echo a value.', tools: [echo],
  provider: Provider.openAICompatible({ baseURL: 'http://localhost:11434/v1', name: 'ollama' }),
});
```

Go usa `tel.WASMTool(name, description, schema, moduleBytes, tel.WASMSandboxConfig{...})` e passa o resultado em `AgentConfig.Tools`. `WASMTool` define padrões seguros: 5 segundos, 64 páginas de memória e 1 MiB para argumentos e resultados. O limite configurável é 60 segundos, 1024 páginas, 1 MiB de input/output e 16 MiB para o módulo.

Somente tools criadas com esses helpers executam no sandbox. Funções Python, TypeScript e Go normais continuam executando no processo da aplicação. O sandbox limita a memória linear WebAssembly e o tempo de execução; não é um limite de memória para todo o processo do Engine.
