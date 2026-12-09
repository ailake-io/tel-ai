# tel-ai

Framework de agentes com Engine em Go e SDKs idiomáticos para Python e TypeScript.

## Princípios de desenvolvimento

- **Poucas linhas para começar:** a API de alto nível deve permitir definir agente, ferramentas e schema de saída sem configuração incidental.
- **Performance no caminho crítico:** execução, concorrência e limites ficam no Engine Go; evitar reflexão e conversões repetidas em cada turno.
- **Controle explícito:** prompts, ferramentas, limites e passos são declarados pelo desenvolvedor. Toda execução tem orçamento finito.
- **Evolução progressiva:** começo simples via SDK e aumento gradual de controle para workflows, traces, replay e evals.
- **Liberdade de provider:** APIs hospedadas e runtimes locais usam a mesma API de agente. Adaptadores preservam extensões específicas quando o provider oferece recursos além do contrato comum.

## Estado atual

O runtime Go já executa loops com ferramentas locais concorrentes, limites de passos/tokens/tempo, eventos e streaming. Falhas após o início de uma execução preservam um resultado parcial e um trace auditável. Há adaptadores para OpenAI Chat Completions, Anthropic Messages, Cohere Chat v2, Google Gemini Interactions, AWS Bedrock, Vertex AI e Azure OpenAI, além de OpenRouter e endpoints OpenAI-compatible. Credenciais são lidas de variáveis de ambiente. Os SDKs Python (Pydantic) e TypeScript (Zod) oferecem a mesma interface e invocam o Engine pelo protocolo local JSON-lines. O CLI inclui `run`, `trace`, `replay`, `approval` e avaliações locais (`eval`) com judge opcional.

Os traces são gravados por padrão em `.tel/runs` (ou no diretório definido por `TEL_TRACE_DIR`) com permissão de arquivo `0600`. Eles guardam prompts, argumentos e resultados das ferramentas para depuração; não guardam credenciais. Não grave dados sensíveis sem considerar essa retenção local.

O runner local `tel eval` executa datasets JSON e compara respostas por igualdade exata, trecho contido, JSON estrutural ou judge. Tools declaradas no dataset usam respostas fixture; nenhuma ação externa é executada por elas. Consulte [a especificação do dataset](docs/evals.md).

Threads com memória local, subagentes com limites, fallback de providers, aprovação de tools (imediata ou humana durável, em que o run pausa e é retomado depois da decisão), conversa entre agentes em memória ou PostgreSQL, sandbox WASM, vector stores local e pgvector, MCP, Agent Skills e RAG estão descritos no [guia de funcionalidades](docs/funcionalidades.md), [integrações](docs/integrations.md), [guia de colaboração](docs/agent-collaboration.md) e [guia de vector store](docs/vector-store.md). Exemplos executáveis para Python, TypeScript, Go, workflows e evals ficam em [`examples/`](examples/README.md). Esses recursos não adicionam dependências obrigatórias ao caminho básico.

O guia de funcionalidades apresenta as APIs, pré-requisitos e caminhos de uso de agentes, tools, sandbox WASM, vector stores local e pgvector, providers com fallback, aprovação de tools imediata e durável, conversa entre agentes, streaming, saída estruturada, traces/replay, evals, memória, checkpoints, subagentes, workflows PostgreSQL, MCP, Skills, RAG, retries e OTLP.

## Estrutura

```text
core/cmd/tel/          CLI `tel`
core/                  API Go in-process (`github.com/tel-ai/tel/core`)
core/providers/         Contratos e adaptadores públicos de providers em Go
core/internal/budget/  Limites de execução
sdks/python/            SDK `tel-ai` / import `tel`
sdks/typescript/        SDK `@tel-ai/sdk`
```

## Exemplo rápido

Python:

```python
import asyncio
from tel import Agent, Provider, tool

@tool
def lookup(city: str) -> dict:
    """Look up the weather for a city."""
    return {"city": city, "temperature_c": 22}

async def main():
    agent = Agent(
        model="qwen2.5:3b",
        instructions="Answer briefly and use tools when useful.",
        tools=[lookup],
        provider=Provider.openai_compatible("http://localhost:11434/v1", name="ollama"),
    )
    result = await agent.run("Weather in São Paulo?")
    print(result.output)

asyncio.run(main())
```

Esse snippet pressupõe Ollama ativo com `qwen2.5:3b`, o SDK Python instalado e o Engine compilado e disponível em `TEL_BIN` ou no `PATH`. Os comandos prontos para rodá-lo e exemplos equivalentes em TypeScript e Go estão em [`examples/`](examples/README.md). TypeScript usa `new Agent({...})`, `tool({...})` e schemas Zod; Go usa o pacote `github.com/tel-ai/tel/core` diretamente.

Também é possível executar agentes sem tools a partir de [arquivos YAML ou JSON](docs/agent-config.md): `tel run --config examples/agents/assistant.yaml --input "Olá"`. Gere bundles verificáveis com `tel pack --config agent.yaml --output agent.telpack` e confira sua integridade com `tel bundle verify agent.telpack`. As implementações de tools continuam no código da aplicação. Workflows PostgreSQL aceitam chaves idempotentes de enqueue nos três SDKs.

## Desenvolvimento local

```sh
go_bin=${TEL_GO:-go}
if ! "$go_bin" version >/dev/null 2>&1 && [ -x /snap/go/current/bin/go ]; then
  go_bin=/snap/go/current/bin/go
fi
GOCACHE=/tmp/tel-ai-go-cache "$go_bin" test -buildvcs=false ./...
cd sdks/python && PYTHONPATH=src python3 -m unittest discover -s tests -v
cd ../typescript && npm test
```

`TEL_GO` pode apontar para outro executável Go quando necessário. O fallback para Snap cobre ambientes em que o launcher `/snap/bin/go` falha, mas o toolchain instalado continua executável.

Para compilar e incluir um binário do Engine nos SDKs:

```sh
scripts/build-engine-binary.sh linux amd64
```

Os SDKs procuram primeiro o binário incluído e aceitam `TEL_BIN` para apontar a um Engine próprio. O script também aceita outros pares sistema/arquitetura, desde que exista toolchain Go. Wheels Python contêm um binário nativo e devem ser gerados por plataforma, usando uma tag compatível com o ambiente de build:

```sh
scripts/build-python-wheel.sh linux_x86_64
```

GitHub Actions testa Go, Python e TypeScript em pushes e pull requests para `main`/`develop` e compila os pacotes para Linux, macOS e Windows em amd64/arm64. Uma tag `v*.*.*` gera wheels Python por plataforma e um pacote npm com os binários; os arquivos e checksums são anexados a um GitHub Release.

Os builds de release usam Go com `CGO_ENABLED=0` para manter os Engines independentes de bibliotecas nativas do sistema. As wheels Linux usam a tag `manylinux_2_17`; CI instala os artefatos gerados e executa o Engine empacotado em Linux, macOS e Windows. A pasta `.tel/runs` contém os traces locais.

Os benchmarks medem o loop sem tools, uma execução com quatro tools paralelas e, com `TEL_TEST_DATABASE_URL`, o ciclo claim/commit de workflows PostgreSQL com workers concorrentes. O CI mede o Engine com provider fixture, roda uma carga concorrente de 2.000 workflows e compara o Go com referências mínimas em Python e TypeScript. Os comandos para comparação entre linguagens e para ampliar a carga PostgreSQL, inclusive em um servidor dedicado, estão em [benchmarks e carga PostgreSQL](docs/benchmarking.md). Para gerar a tabela comparativa local:

```sh
python3 scripts/compare-agent-benchmarks.py --iterations 10000 --warmup 1000
```

As referências Python/TypeScript usam as mesmas respostas e payloads JSON determinísticos, sem rede ou inferência. Elas modelam somente o loop mínimo de mensagens/tools; não implementam validação, traces ou checkpoints do Engine. Para uma execução de throughput PostgreSQL maior que a carga curta do CI:

```sh
TEL_TEST_DATABASE_URL='postgres://tel:tel-test@localhost:5432/tel_test?sslmode=disable' go test -run '^$' -bench '^BenchmarkPostgresWorkflowConcurrentWorkers$' -benchtime=5000x ./core
```

Como referência local, 20.000 iterações no Intel i7-6820HQ produziram 6,19 µs/op no Engine Go, 1,14 µs/op na referência Python e 0,10 µs/op na referência TypeScript sem tools; com quatro tools paralelas, 34,94, 121,72 e 6,66 µs/op, respectivamente. O benchmark PostgreSQL concluiu 3.000 workflows a cerca de 243 workflows/s com oito workers. São medições indicativas deste host, não metas universais nem comparações feature-for-feature.

## Limites atuais e próximos passos

O Engine Go, os SDKs Python/TypeScript, workflows e salas de conversa PostgreSQL, vector stores local e pgvector, checkpoints, traces locais/OTLP, evals, sandbox WASM, fallback de providers, aprovação de tools (inclusive aprovação humana durável com pausa e retomada, também dentro de subagentes) e filtros de metadata estão implementados. A validação local com Ollama cobre tool calling nos três SDKs, saída estruturada, eval com judge e embeddings com pgvector. A exportação OTLP foi verificada contra um collector local, e uma execução de 100.000 workflows PostgreSQL terminou em 369,5 segundos com oito workers ([detalhes e condições](docs/benchmarking.md)). Ainda faltam validação de providers com contas hospedadas, OTLP contra collector remoto autenticado, soak prolongado em infraestrutura representativa e publicação em registries Python/npm. Consulte [sandbox WASM](docs/sandbox.md), [vector stores](docs/vector-store.md), [colaboração entre agentes](docs/agent-collaboration.md), [integrações](docs/integrations.md) e [evals](docs/evals.md).

## Compatibilidade de modelos

O desenho contempla providers hospedados, gateways agregadores e runtimes locais. O modo OpenAI-compatible aceita `base_url`, credencial opcional e identificador do modelo, cobrindo endpoints compatíveis sem exigir um pacote por marca. APIs com protocolo ou autenticação próprios têm adaptadores dedicados. Recursos variam por modelo e endpoint; o Engine anuncia capacidades e retorna erro claro quando uma opção pedida não está disponível.

| Categoria | Alvos de compatibilidade |
|---|---|
| APIs de provedores | OpenAI, Anthropic, Google Gemini/Vertex AI, Azure OpenAI/AI Foundry, AWS Bedrock, Cohere, Mistral, xAI e DeepSeek |
| Gateways e inference clouds | OpenRouter, Groq, Together AI, Fireworks AI, Cerebras e endpoints OpenAI-compatible |
| Runtimes locais | Ollama, vLLM, llama.cpp e SGLang; além de servidores locais que implementem APIs compatíveis |

Alvos implementados: OpenAI Chat Completions, OpenRouter, Anthropic Messages, Cohere Chat v2, Mistral, xAI, DeepSeek, Google Gemini Interactions, AWS Bedrock Converse/ConverseStream, Vertex AI `generateContent`/`streamGenerateContent`, Azure OpenAI v1 Chat Completions e endpoints OpenAI-compatible. Bedrock usa a cadeia padrão AWS; Vertex usa Application Default Credentials; Azure usa `api-key`. Ainda faltam validação com credenciais hospedadas e suporte a recursos multimodais fora do contrato comum.

Consulte [a arquitetura e o estado atual](docs/blueprint-tecnico-arquitetural.md) para os componentes implementados, limitações e próximos passos.

As APIs atualmente mantidas são [Python, TypeScript/JavaScript e Go](docs/sdk-language-strategy.md). Outras linguagens ficam fora do escopo atual.

## Licença

O Engine, os SDKs, o CLI, os exemplos e os módulos futuros do projeto pertencem ao mesmo repositório e são distribuídos sob a [Apache License 2.0](LICENSE). Não há edição proprietária nem repositório separado.
