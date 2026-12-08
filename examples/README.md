# Exemplos executáveis

Os exemplos usam Ollama local com `qwen2.5:3b` por padrão e não precisam de chave externa. Os exemplos de agente aceitam outro endpoint OpenAI-compatible por `TEL_BASE_URL`, `TEL_MODEL`, `TEL_PROVIDER` e, se houver credencial, `TEL_API_KEY_ENV` (o processo deve ter a variável indicada exportada). Por exemplo, para OpenRouter use `TEL_BASE_URL=https://openrouter.ai/api/v1`, `TEL_PROVIDER=openrouter`, `TEL_MODEL=<id-do-modelo>` e `TEL_API_KEY_ENV=OPENROUTER_API_KEY`.

Configure o tempo máximo de cada agente com `TEL_TIMEOUT_SECONDS` (45 segundos nos exemplos básicos e 180 nas integrações), o orçamento de chamadas ao modelo com `TEL_MAX_STEPS` (padrão 10 nas integrações) e o orçamento de saída com `TEL_MAX_OUTPUT_TOKENS` (padrão 1024 nas integrações). As integrações exibem as etapas usadas pelo fluxo compartilhado entre agente e subagente. Os exemplos básicos definem tools obrigatórias; as integrações usam uma sequência determinística de ativação da skill, busca e verificação antes da geração da resposta.

Para um agente sem tools definido por arquivo, use [`agents/assistant.yaml`](agents/assistant.yaml) ou [`agents/assistant.json`](agents/assistant.json); veja [o guia de configuração](../docs/agent-config.md).

## Preparar o workspace

Na raiz do repositório:

```sh
mkdir -p .tel/bin
go build -o .tel/bin/tel ./core/cmd/tel
export TEL_BIN="$PWD/.tel/bin/tel"
```

Para os exemplos Python:

```sh
python3 -m pip install -e ./sdks/python
```

Para TypeScript:

```sh
npm --prefix sdks/typescript ci
npm --prefix sdks/typescript run build
npm --prefix examples/typescript install
```

Os exemplos de agente precisam de um servidor OpenAI-compatible ativo. Para o padrão Ollama, instale e inicie Ollama, baixe `qwen2.5:3b` (ou escolha outro modelo com tools e saída JSON estruturada) e confirme que `http://localhost:11434/v1` está acessível.

## Rodar

Agente Python com tool, streaming e retry:

```sh
python3 examples/python/agent_basico.py
```

O exemplo básico demonstra tool calling, streaming e retry. Para ver validação da resposta pelo schema Pydantic/Zod, rode o exemplo de saída estruturada separado:

```sh
python3 examples/python/saida_estruturada.py
node examples/typescript/saida-estruturada.mjs
```

O mesmo agente no SDK TypeScript:

```sh
node examples/typescript/agent-basico.mjs
```

Agente Go com provider Ollama e tool local:

```sh
go run ./examples/go/local_agent
```

O exemplo de Go é in-process e grava trace; `ollama` e modelo `qwen2.5:3b` devem estar disponíveis.

Agente com memória de thread, retrieval em memória, subagente e Agent Skills:

```sh
python3 examples/python/agent_integracoes.py
node examples/typescript/agent-integracoes.mjs
```

O exemplo usa um pequeno conjunto de documentos em memória como substituto de um vector store. Troque `buscar_documentos`/`searchDocuments` pelo SDK de busca da sua aplicação. A skill `resumo` fica em `examples/skills/resumo`.

Os exemplos de integração declaram `tool_sequence` para executar tools na ordem configurada sem depender da escolha do modelo. Referências como `{"$ref":"input"}` passam a entrada do usuário e `{"$ref":"steps.0.output_text"}` passa o resultado anterior como texto. O exemplo imprime os nomes das tools chamadas; a busca também é executada diretamente no início para mostrar os resultados determinísticos do retriever.

Adaptador MCP Go com uma sessão em memória:

```sh
go run ./examples/go/mcp_adapter
```

Esse exemplo exercita o contrato de adaptação sem iniciar um servidor MCP. Em uma aplicação real, substitua `demoSession` pelo cliente conectado via SDK MCP escolhido.

Evals usando o dataset de demonstração:

```sh
go run ./core/cmd/tel eval examples/cli/eval-basico.json
```

Para validar uma sequência exata de tool calls com fixture determinística (inclui `required_tools` e `expected_tool_calls`):

```sh
go run ./core/cmd/tel eval examples/cli/eval-tools.json
```

Para a fila de workflows, inicie um PostgreSQL dedicado e configure `TEL_DATABASE_URL` (a mesma URL usada por todos os workers):

```sh
export TEL_DATABASE_URL='postgres://tel:senha@localhost:5432/tel_test?sslmode=disable'
python3 examples/python/workflow_postgres.py
node examples/typescript/workflow-postgres.mjs
```

Cada execução cria um workflow `pedido_demo@v1`, processa as etapas deste processo e imprime o estado final. As etapas e dados são persistidos no PostgreSQL; use um banco de teste, não produção.

O diretório `examples/skills/resumo` é um exemplo de skill com recurso de apoio. Veja `docs/funcionalidades.md` para carregá-lo em um agente e para configurar MCP, RAG, memória, checkpoints, OTLP, providers, traces, replay e workflows distribuídos.

O módulo [`wasm/echo_json.wasm`](wasm/echo_json.wasm) demonstra o ABI das tools sandboxed; os bindings Python/TypeScript e o limite de segurança estão em [`docs/sandbox.md`](../docs/sandbox.md). O vector store local com exemplos nos três SDKs está em [`docs/vector-store.md`](../docs/vector-store.md).

Os exemplos de agentes imprimem o ID do trace. Inspecione e reproduza o trace sem chamar o modelo novamente:

```sh
go run ./core/cmd/tel trace <run_id>
go run ./core/cmd/tel replay <run_id>
```

Consulte o [guia de funcionalidades](../docs/funcionalidades.md) para casos adicionais: evals com judge, exportação OTLP, MCP, retomada de checkpoints e outras opções dos providers.
