# Protocolo local dos SDKs

`tel run --stdio` conecta SDKs Python/TypeScript ao Engine Go usando JSON-lines em stdin/stdout. Cada linha é um documento JSON completo. Logs e erros do CLI vão para stderr; stdout fica reservado ao protocolo.

## Início da execução

O SDK escreve uma linha com estes campos:

```json
{
  "model": "modelo-id",
  "instructions": "Instruções explícitas do agente",
  "input": "Pergunta do usuário",
  "thread_id": "cliente-123",
  "resume_run_id": "0123456789abcdef0123456789abcdef",
  "max_steps": 5,
  "max_output_tokens": 1024,
  "timeout_millis": 60000,
  "max_parallel_tools": 8,
  "max_tool_result_bytes": 32768,
  "max_context_tokens": 100000,
  "max_delegation_depth": 2,
  "max_retries": 2,
  "retry_initial_millis": 100,
  "retry_max_millis": 2000,
  "stream": false,
  "history": [
    {"role": "user", "content": "Oi"},
    {"role": "assistant", "content": "Olá!"}
  ],
  "provider": {
    "type": "openai-compatible",
    "name": "ollama",
    "base_url": "http://localhost:11434/v1",
    "capabilities": {
      "streaming": true,
      "tool_calling": true,
      "structured_output": true
    }
  },
  "tools": [
    {"name": "research", "description": "Pesquisa especializada", "input_schema": {}, "delegates": true},
    {"name": "echo", "description": "Sandbox WASM", "input_schema": {}, "sandbox_module": "AGFzbQEAAAABDAJgAX8Bf2ACf38BfgMDAgABBQQBAQEBBxgDBm1lbW9yeQIABWFsbG9jAAADcnVuAAEKEwIEAEEACwwAIACtQiCGIAGthAs=", "sandbox": {"timeout_millis": 5000, "memory_pages": 64}}
  ]
}
```

O schema de saída e cada ferramenta são serializados como JSON Schema. A chave da API é indicada pelo nome da variável de ambiente (`api_key_env`), nunca pelo seu valor. Providers `bedrock` e `vertex` usam a cadeia de credenciais padrão da AWS e Google Application Default Credentials. Por exemplo: `{"type":"bedrock","region":"us-east-1"}` ou `{"type":"vertex","project":"gcp-project-id","location":"us-central1"}`.

`history` é opcional e contém somente mensagens concluídas. A memória de threads dos SDKs acrescenta a nova troca depois de uma execução bem-sucedida. `max_delegation_depth` limita a profundidade total de subagentes. `max_retries` conta tentativas adicionais e só deve ser usado com limites explícitos; o Engine aceita no máximo nove. Retry de streaming ocorre somente antes do primeiro fragmento de texto. `resume_run_id` retoma um checkpoint existente; o Engine usa o input e histórico persistidos e rejeita mudanças de modelo, provider, instruções ou schemas/ferramentas. O `thread_id` associa checkpoints criados por `thread.run()` à thread correspondente.

## Chamadas de ferramenta

O Engine envia uma linha para cada chamada:

```json
{"type":"tool.call","call_id":"tool-1","tool":"lookup","arguments":{"query":"status"},"delegation_depth":0,"max_delegation_depth":2,"remaining_steps":5,"remaining_output_tokens":1024}
```

Para uma tool normal, o SDK valida os argumentos e executa a função registrada no processo da aplicação. O campo opcional `sandbox_module` contém os bytes WASM codificados em Base64; quando presente, o Engine executa o módulo e não envia evento `tool.call` ao SDK. `sandbox` aceita `timeout_millis`, `memory_pages`, `max_input_bytes` e `max_output_bytes`; consulte o [guia do sandbox](sandbox.md). Tools normais respondem com:

```json
{"type":"tool.result","call_id":"tool-1","output":{"status":"ok"}}
```

ou, em caso de erro da ferramenta:

```json
{"type":"tool.result","call_id":"tool-1","error":"mensagem do erro"}
```

Chamadas independentes podem chegar antes das respostas anteriores; SDKs devem atendê-las concorrentemente e correlacionar pela propriedade `call_id`. Ferramentas marcadas com `delegates` são serializadas pelo Engine para manter o orçamento compartilhado correto. O SDK executa o subagente com profundidade, passos e tokens restantes e retorna esses valores em `tool.result` (`delegated`, `steps`, `usage`) para contabilização pelo agente pai. Quando `stream` é verdadeiro, o provider envia eventos `text.delta` durante a geração.

## Aprovação durável

Uma tool com `requires_approval: true` chega em `tool.call` com `requires_approval` verdadeiro. O SDK responde com `"approved": true` para aprovar na hora, com `error` para negar, ou com `"pending": true` para pausar até uma decisão humana:

```json
{"type":"tool.result","call_id":"tool-1","pending":true}
```

O Engine termina o passo atual, grava a pendência no checkpoint, emite `tool.approval_requested` (`run_id`, `call_id`, `tool`, `arguments`) e encerra com sucesso. A linha `result` traz `stop_reason: "awaiting_approval"`, `partial: true` e `pending_approvals` (`run_id`, `call_id`, `tool`, `arguments`, `requested_at`). Pending exige checkpoint store, que o CLI sempre tem.

A decisão é registrada fora do run com `tel approval approve <run_id> <call_id>` ou `tel approval deny <run_id> <call_id> [motivo]`. Depois, `resume_run_id` retoma o run: uma chamada aprovada é executada uma vez, e o `tool.call` chega com `requires_approval: false`; uma negada vira `{"error":"approval denied: <motivo>"}` para o modelo; sem decisão, o run pausa de novo sem chamar o modelo. `approval_timeout_millis` no pedido faz pendências sem decisão expirarem como `{"error":"approval expired"}`.

Subagentes: para tools com `delegates`, o `tool.call` traz `child_run_id`. O SDK passa esse valor como `run_id` no pedido do run filho; o Engine retoma o filho se houver checkpoint com esse ID, ou inicia um run novo com ele. Se o filho terminar com `awaiting_approval`, o SDK responde ao pai com `"pending": true`, `delegated: true` e os `pending_approvals` do filho. Passos e uso do filho são contabilizados quando ele conclui.

## Conclusão

O Engine envia eventos (`run.started`, `run.resumed`, `step.started`, `model.request.*`, `tool.started`, `tool.completed`, `tool.approval_requested` e `run.completed`), cada um com `timestamp` UTC, e uma linha final `result` com `run_id`, saída, passos e uso. Em caso de falha, envia `run.failed` e encerra com código de saída diferente de zero. O ID vem em `run.started` e é preservado em `AgentRunError` nos SDKs quando uma execução interrompida pode ser retomada.

## Retomada

Por padrão, o Engine grava checkpoints em `.tel/runs/checkpoints` (ou sob `TEL_TRACE_DIR`), com arquivos privados e substituição atômica. `TEL_DATABASE_URL` seleciona o backend PostgreSQL compartilhado. A retomada reutiliza resultados salvos de tools concluídas e executa as chamadas ainda pendentes. Se o processo cair durante uma tool, essa chamada pode ser repetida; tools com efeitos externos devem aceitar idempotência quando possível.

Defina `OTEL_EXPORTER_OTLP_TRACES_ENDPOINT` para exportar spans também via OTLP/HTTP. As variáveis `OTEL_EXPORTER_OTLP_ENDPOINT` e `OTEL_EXPORTER_OTLP_HEADERS` também são aceitas. O exporter omite inputs, prompts, outputs e conteúdo de tools.

O subcomando `tel workflow` lê uma linha JSON por stdin e escreve a resposta JSON em stdout. Os workers SDK usam `enqueue`, `claim`, `heartbeat`, `commit`, `get`, `cancel`, `retry`, `await_approval`, `approve` e `reject`; todas requerem `TEL_DATABASE_URL` apontando para PostgreSQL. `enqueue` aceita `idempotency_key`; `await_approval` requer `id` e `lease_token`, enquanto `approve`/`reject` requerem `id` (e `reason` opcional para rejeição).

## MCP, Skills e recuperação

MCP e retrievers são adaptados no processo do SDK para o formato de ferramentas do protocolo: o Engine não abre transportes MCP nem guarda credenciais de servidores. O app cliente mantém sessão/autorização e pode expor tools, resources e prompts MCP. O vector store local roda na aplicação; o adapter pgvector usa o PostgreSQL configurado por ela. Em ambos os casos, resultados são enviados como saída da tool normal. Skills seguem o formato `SKILL.md`; o catálogo inicial contém apenas nome e descrição, e as instruções/referências são carregadas quando `activate_skill` é chamada. Os arquivos são limitados ao diretório da skill e scripts não são executados automaticamente.
