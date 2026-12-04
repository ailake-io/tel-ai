# tel-ai

Framework de agentes com Engine em Go e SDKs idiomáticos para Python e TypeScript.

## Princípios de desenvolvimento

- **Poucas linhas para começar:** a API de alto nível deve permitir definir agente, ferramentas e schema de saída sem configuração incidental.
- **Performance no caminho crítico:** execução, concorrência e limites ficam no Engine Go; evitar reflexão e conversões repetidas em cada turno.
- **Controle explícito:** prompts, ferramentas, limites e passos são declarados pelo desenvolvedor. Toda execução tem orçamento finito.
- **Evolução progressiva:** começo simples via SDK e aumento gradual de controle para workflows, traces, replay e evals.
- **Liberdade de provider:** APIs hospedadas e runtimes locais usam a mesma API de agente. Adaptadores preservam extensões específicas quando o provider oferece recursos além do contrato comum.

## Estado atual

O runtime Go já executa loops com ferramentas locais concorrentes, limites de passos/tokens/tempo, eventos e streaming. Falhas após o início de uma execução preservam um resultado parcial e um trace auditável. Há adaptadores diretos para OpenAI Chat Completions, Anthropic Messages e Google Gemini Interactions, além de helpers OpenRouter e OpenAI-compatible para gateways e servidores locais. Credenciais são lidas de variáveis de ambiente. Os SDKs Python (Pydantic) e TypeScript (Zod) oferecem a mesma interface e invocam o Engine pelo protocolo local JSON-lines. O CLI inclui `run`, `trace`, `replay` e avaliações locais básicas (`eval`).

Os traces são gravados por padrão em `.tel/runs` (ou no diretório definido por `TEL_TRACE_DIR`) com permissão de arquivo `0600`. Eles guardam prompts, argumentos e resultados das ferramentas para depuração; não guardam credenciais. Não grave dados sensíveis sem considerar essa retenção local.

O runner local `tel eval` executa datasets JSON de casos sem ferramentas e compara respostas por igualdade exata, trecho contido ou JSON estrutural; consulte [a especificação do dataset](docs/evals.md).

Os recursos opcionais de threads com memória local, subagentes com limites, MCP, Agent Skills e retrievers/RAG estão descritos em [integrações](docs/integrations.md). Eles não são necessários para um agente simples e não adicionam dependências obrigatórias ao caminho básico.

## Estrutura

```text
proto/tel/runtime/v1/  Contrato do runtime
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
from tel import Agent, Provider, tool

@tool
def lookup(city: str) -> dict:
    """Look up the weather for a city."""
    return {"city": city, "temperature_c": 22}

agent = Agent(
    model="llama3.1",
    instructions="Answer briefly and use tools when useful.",
    tools=[lookup],
    provider=Provider.openai_compatible("http://localhost:11434/v1"),
)
result = await agent.run("Weather in São Paulo?")
print(result.output)
```

TypeScript usa `new Agent({...})`, `tool({...})` e um schema Zod; Go pode usar o pacote `github.com/tel-ai/tel/core` diretamente, implementando `providers.Provider`.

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

Os builds de release usam Go com `CGO_ENABLED=0` para manter os Engines independentes de bibliotecas nativas do sistema. As wheels Linux usam a tag `manylinux_2_17`; a matriz automatizada valida a compilação antes de anexar os artefatos. A pasta `.tel/runs` contém os traces locais.

O benchmark `BenchmarkAgentRunNoTools` mede o custo local do loop sem rede nem chamada de modelo:

```sh
GOCACHE=/tmp/tel-ai-go-cache go test -run '^$' -bench '^BenchmarkAgentRunNoTools$' -benchmem ./core
```

Na máquina de desenvolvimento usada para esta implementação, o resultado mais recente foi **3,34 µs/op, 1.864 B/op e 13 alocações**. É uma referência do Engine sem store de checkpoints configurado e com provider simulado; o tempo de rede e inferência não está incluído e o tempo pode variar conforme carga e execução.

## Próximos passos

O núcleo do escopo Community está implementado: SDKs Python/TypeScript e API Go, memória de conversa em arquivo, delegação de subagentes com limites, checkpoints locais retomáveis, adapters MCP, carregamento progressivo de Agent Skills, helper de retriever, traces e retry de provider opcional. Ainda faltam workflows duráveis distribuídos, automação de releases, testes contra endpoints reais, suporte nativo a todos os transportes MCP e adaptadores para APIs que não ofereçam uma interface OpenAI-compatible. A lista de provedores abaixo é o alvo de compatibilidade, não uma alegação de suporte já validado a cada API.

## Compatibilidade de modelos

O desenho contempla providers hospedados, gateways agregadores e runtimes locais. O modo OpenAI-compatible aceitará `base_url`, credencial opcional e identificador do modelo, cobrindo endpoints compatíveis sem exigir um pacote por marca. APIs com protocolo ou autenticação próprios terão adaptadores nativos. Recursos variam por modelo e endpoint; o Engine anuncia capacidades e retorna erro claro quando uma opção pedida não está disponível.

| Categoria | Alvos de compatibilidade |
|---|---|
| APIs de provedores | OpenAI, Anthropic, Google Gemini/Vertex AI, Azure OpenAI/AI Foundry, AWS Bedrock, Cohere, Mistral, xAI e DeepSeek |
| Gateways e inference clouds | OpenRouter, Groq, Together AI, Fireworks AI, Cerebras e endpoints OpenAI-compatible |
| Runtimes locais | Ollama, vLLM, llama.cpp e SGLang; além de servidores locais que implementem APIs compatíveis |

Alvos implementados: OpenAI Chat Completions, OpenRouter, Anthropic Messages, Google Gemini Interactions e qualquer endpoint que implemente OpenAI Chat Completions (incluindo gateways e servidores locais compatíveis). AWS Bedrock, Vertex AI e APIs próprias dos outros provedores ainda precisam de configuração compatível ou de adaptadores nativos. A cobertura varia por recurso; visão e outros formatos multimodais ainda não fazem parte do contrato comum.

Consulte [o blueprint](blueprint_t_cnico_e_arquitetural_tel_ai.md) para a arquitetura e os critérios completos do MVP.

O MVP terá SDKs para [Python, TypeScript/JavaScript e Go](docs/sdk-language-strategy.md). Outras linguagens ficam para depois da estabilização dessas três.
