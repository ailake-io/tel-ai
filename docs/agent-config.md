# Definições de agente em YAML e JSON

O CLI pode carregar agentes sem tools executáveis de arquivos YAML ou JSON:

```sh
go run ./core/cmd/tel run --config examples/agents/assistant.yaml --input "Explique o que é um trace."
```

O exemplo usa Ollama em `http://localhost:11434/v1` e o modelo `qwen2.5:3b`. O servidor e o modelo precisam estar disponíveis. A resposta vai para stdout; o `run_id` vai para stderr e pode ser usado com `tel trace <run_id>`.

O input também pode vir de stdin:

```sh
printf '%s\n' 'Resuma este texto.' | go run ./core/cmd/tel run --config examples/agents/assistant.yaml
```

Os arquivos [`assistant.yaml`](../examples/agents/assistant.yaml) e [`assistant.json`](../examples/agents/assistant.json) mostram formatos equivalentes. Ambos são validados com o mesmo schema versionado; chaves desconhecidas, documentos YAML múltiplos, versões não suportadas e arquivos maiores que 1 MiB são rejeitados. JSON é aceito pelo parser YAML porque é um subconjunto desse formato.

## Bundles portáteis

Crie um arquivo ZIP `.telpack` com a configuração e arquivos auxiliares escolhidos explicitamente:

```sh
go run ./core/cmd/tel pack --config examples/agents/assistant.yaml --output assistant.telpack --include examples/skills/resumo
go run ./core/cmd/tel bundle verify assistant.telpack
```

O bundle contém um manifesto `tel.bundle.json` com versão, caminhos, tamanhos e SHA-256 de cada arquivo. A verificação detecta conteúdo alterado, caminhos duplicados/inseguros e arquivos acima do limite de 128 MiB. Extraia o ZIP para acessar a definição `agent.yaml` e os arquivos sob `assets/`; para executar, passe o caminho extraído a `tel run --config`. As credenciais continuam vindo do ambiente (`api_key_env`). Implementações de tools e handlers de workflow são código do aplicativo e não são serializadas no bundle; arquivos incluídos ficam disponíveis ao aplicativo, mas o CLI não os carrega como tools automaticamente.

## Campos

| Campo | Obrigatório | Descrição |
|---|---:|---|
| `version` | sim | Versão do formato; atualmente `1`. |
| `model` | sim | Identificador do modelo no provider. |
| `instructions` | sim | Instruções do agente. |
| `provider.type` | sim | `openai-compatible`, `openrouter`, `anthropic`, `cohere`, `mistral`, `xai`, `deepseek`, `gemini`, `bedrock`, `vertex` ou `azure-openai`. |
| `provider.base_url` | depende | Endpoint compatível, ou endpoint customizado suportado pelo adapter. |
| `provider.api_key_env` | depende | Nome da variável de ambiente que contém a credencial. A chave não é gravada no arquivo. |
| `provider.fallbacks` | não | Lista ordenada de providers de fallback; cada item pode definir um `model` específico. |
| `provider.capabilities` | não | Capacidades do endpoint OpenAI-compatible: `streaming`, `tool_calling`, `structured_output` e `vision`. |
| `provider.region`, `project`, `location`, `api_version` | depende | Parâmetros dos adapters Bedrock, Vertex e Azure OpenAI. |
| `provider.prompt_caching` | não | Bedrock: adiciona cache points após instruções, tools e histórico. Ative só para modelos com prompt caching. No Anthropic o cache é sempre ativo. |
| `max_steps` | não | Limite de passos; padrão `5`. |
| `max_output_tokens` | não | Limite de tokens de saída; padrão `1024`. |
| `timeout_millis` | não | Timeout; padrão `60000`. |
| `max_parallel_tools` | não | Limite de concorrência de tools; padrão `8`. |
| `max_tool_result_bytes` | não | Tamanho máximo de cada resultado de tool mantido no histórico; padrão `32768`. Acima disso o resultado vira um JSON com o início do conteúdo, `truncated: true` e `omitted_bytes`. |
| `max_context_tokens` | não | Limite estimado (bytes/4) do histórico enviado a cada passo. Acima dele, os resultados de tools mais antigos viram um resumo curto; os do último passo ficam intactos. Desligado por padrão. |
| `max_retries`, `retry_initial_millis`, `retry_max_millis` | não | Retry limitado de falhas transitórias; até `9` retries. |
| `stream` | não | Habilita streaming quando o adapter declara suporte. |
| `temperature` | não | Temperatura entre `0` e `2`. |
| `output_schema` | não | JSON Schema para saída estruturada. |

Credenciais ficam no ambiente do processo. Por exemplo, um arquivo com `provider.api_key_env: OPENROUTER_API_KEY` requer que `OPENROUTER_API_KEY` esteja exportada antes de iniciar `tel`.

Exemplo de fallback YAML:

```yaml
provider:
  type: openrouter
  api_key_env: OPENROUTER_API_KEY
  fallbacks:
    - type: anthropic
      model: claude-model-id
      api_key_env: ANTHROPIC_API_KEY
```

O campo `model` da entrada é específico do provider de fallback; quando omitido, o Engine reutiliza o modelo principal. Em streaming, o Engine muda de provider apenas antes do primeiro fragmento.

## Tools e SDKs

O comando `tel run --config` executa agentes sem tools. Um arquivo pode declarar propriedades do agente, mas não define código executável de tool. Para tools, mantenha as implementações no aplicativo e configure `Agent` diretamente pelos SDKs Python/TypeScript ou pela API Go. Assim, o arquivo não consegue executar comandos ou código arbitrário no host.

Os arquivos de configuração não substituem os datasets de `tel eval`. Consulte o [guia de funcionalidades](funcionalidades.md) para agentes com tools, memória, workflows e integrações.
