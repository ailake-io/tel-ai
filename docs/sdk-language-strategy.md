# Estratégia de linguagens e SDKs

O `tel-ai` deve manter o Engine em Go e oferecer APIs idiomáticas para as linguagens usadas para construir agentes. A meta de ergonomia vale igualmente para todos os SDKs: criar agente, declarar ferramentas tipadas e chamar `run` em menos de 30 linhas. A implementação interna compartilhada não deve aparecer na API pública.

## Escopo do MVP: três SDKs

| Linguagem | Motivo | Forma de integração |
|---|---|---|
| Python | Ecossistema central de IA, dados e ML; tipos e schemas idiomáticos via type hints/Pydantic | SDK `tel-ai`, import `tel`; engine self-contained ou daemon local |
| TypeScript e JavaScript | Aplicações web e Node.js; API tipada com Zod e compatível com consumidores JavaScript | pacote `@tel-ai/sdk`; engine self-contained ou daemon local |
| Go | Integração nativa com o Engine, serviços de backend e extensões sem bridge entre processos | módulo `github.com/tel-ai/tel`, pacote público `github.com/tel-ai/tel/core` |

## Fora do foco do MVP

Rust, Java, C#, Kotlin e C++ ficam para depois de estabilizar os três SDKs iniciais. O protocolo pode gerar bindings para essas linguagens no futuro, mas não vamos prometer nem manter esses SDKs como parte do MVP.

JavaScript é coberto pelo pacote TypeScript distribuído como JavaScript.

## Contrato público comum

Os SDKs compartilham os conceitos e comportamentos, não necessariamente a mesma sintaxe:

- `Agent`: nome, modelo, instruções, ferramentas, schema e limites explícitos.
- `run(input)`: execução assíncrona como padrão em Python/TypeScript; Go usa `context` e idiomatismo próprio.
- `RunResult`: saída tipada, estado, trace ID e uso de tokens.
- `tool`: schema de entrada tipado e função local, com execução concorrente limitada quando independente.
- Providers: configuração explícita de endpoint/provider; endpoints compatíveis usam `base_url` e credenciais por variável de ambiente.
- Orçamento: cada agente informa máximo de passos; timeout e limites adicionais são configuráveis sem mudar a forma básica de executar.

### Python

```python
from pydantic import BaseModel
from tel import Agent, tool

class Answer(BaseModel):
    summary: str

@tool
def lookup(query: str) -> str:
    """Busca informação local."""
    return search_index(query)

agent = Agent(model="provider/model", instructions="Responda com precisão.",
              tools=[lookup], output_schema=Answer, max_steps=4)
result = await agent.run("Resuma os documentos sobre o projeto.")
print(result.output.summary)
```

### TypeScript

```typescript
import { z } from 'zod';
import { Agent, tool } from '@tel-ai/sdk';

const Answer = z.object({ summary: z.string() });
const lookup = tool({ name: 'lookup', input: z.object({ query: z.string() }),
  execute: async ({ query }) => searchIndex(query) });
const agent = new Agent({ model: 'provider/model', instructions: 'Responda com precisão.',
  tools: [lookup], outputSchema: Answer, maxSteps: 4 });
const result = await agent.run('Resuma os documentos sobre o projeto.');
console.log(result.output.summary);
```

### Usar um modelo local

Nos SDKs Python e TypeScript, o agente continua igual; configura-se o provider para apontar a execução ao Ollama local. O mesmo formato endpoint/modelo servirá para vLLM, llama.cpp e gateways OpenAI-compatible:

```python
from tel import Agent, Provider

local = Provider.openai_compatible(base_url="http://localhost:11434/v1")
agent = Agent(model="llama3.1", provider=local,
              instructions="Responda com precisão.", max_steps=4)
```

```typescript
import { Agent, Provider } from '@tel-ai/sdk';

const local = Provider.openAICompatible({ baseURL: 'http://localhost:11434/v1' });
const agent = new Agent({ model: 'llama3.1', provider: local,
  instructions: 'Responda com precisão.', maxSteps: 4 });
```

### Go

A API Go será nativa e importável; não deve exigir iniciar subprocesso para falar com o Engine no mesmo processo. O padrão previsto é tipado e explícito:

```go
provider, err := providers.NewOpenAICompatible(providers.CompatibleConfig{
    Name: "ollama", BaseURL: "http://localhost:11434/v1",
    Capabilities: providers.Capabilities{ToolCalling: true},
})
if err != nil { return err }
agent, err := tel.NewAgent(tel.AgentConfig{
    Model: "llama3.1", Provider: provider, Instructions: "Responda com precisão.",
    MaxSteps: 4, MaxOutputTokens: 512, Timeout: 30 * time.Second,
    Tools: []tel.Tool{lookupTool}, OutputSchema: answerSchema,
})
if err != nil { return err }
result, err := agent.Run(ctx, "Resuma os documentos sobre o projeto.")
```

Os exemplos mostram a API local implementada. A GitHub Action compila o Engine para Linux, macOS e Windows (amd64 e arm64), gera wheels Python por plataforma e um pacote npm com os binários suportados. Pull requests e pushes em `main`/`develop` executam testes e builds; tags `v*.*.*` anexam os pacotes a um GitHub Release. Os scripts `scripts/build-engine-binary.sh <goos> <goarch>` e `scripts/build-python-wheel.sh <wheel-platform-tag>` também permitem gerar esses pacotes localmente.

## Decisões de implementação

1. Protobuf/gRPC define o contrato bidirecional para uso remoto do runtime. No MVP local, os SDKs usam o CLI `tel run --stdio` com JSON-lines sobre pipes.
2. Python e TypeScript executam funções de ferramenta no processo da aplicação, sem mover lógica de negócio ou segredos para o Engine.
3. Go pode usar o Engine embutido no processo, sem subprocesso; o mesmo contrato permite conectar a um Engine remoto quando necessário.
4. SDKs expõem tipos, erros, callbacks e async idiomáticos, sem vazar gRPC, JSON-lines ou tipos internos.
5. Python e TypeScript devem instalar o Engine sem exigir Go ou Docker. Os SDKs detectam binários incluídos; a matriz de distribuição é construída pela GitHub Action para Linux, macOS e Windows, em amd64 e arm64.
6. A paridade é medida por comportamento e recursos anunciados. Recursos não disponíveis em determinado provider/runtime falham cedo com mensagem clara.
7. Publicar matriz de cobertura por linguagem, versão, provider e recurso antes de declarar compatibilidade estável.
