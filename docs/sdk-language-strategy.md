# Linguagens e SDKs

## Estado atual

O projeto mantém um Engine em Go e três APIs públicas no mesmo repositório:

| Linguagem | Pacote/API | Execução |
|---|---|---|
| Python | Pacote `tel-ai`, import `tel` | O SDK chama o Engine local pelo CLI `tel run --stdio`; tools Python rodam no processo do app e tools WASM vão ao Engine. |
| TypeScript/JavaScript | Pacote `@tel-ai/sdk` | O SDK chama o Engine local pelo CLI; tools JavaScript rodam no app e tools WASM vão ao Engine. |
| Go | Módulo `github.com/tel-ai/tel`, pacote `github.com/tel-ai/tel/core` | API in-process; implementações de `providers.Provider` podem ser usadas diretamente. |

Python usa type hints e Pydantic; TypeScript usa Zod; Go expõe structs, interfaces e `context.Context`. Os SDKs compartilham agentes, tools, providers, eventos, memória local, checkpoints e workflows PostgreSQL, respeitando as diferenças de cada linguagem.

## Instalar e executar no repositório

No desenvolvimento local, compile o Engine e defina `TEL_BIN` antes de chamar Python ou TypeScript:

```sh
mkdir -p .tel/bin
go build -o .tel/bin/tel ./core/cmd/tel
export TEL_BIN="$PWD/.tel/bin/tel"
python -m pip install -e ./sdks/python
npm --prefix sdks/typescript ci
npm --prefix sdks/typescript run build
```

Os exemplos executáveis, incluindo setup de Ollama e workflows, estão em [`examples/`](../examples/README.md). Wheels Python e tarballs npm construídos pelo CI incluem os binários para suas plataformas. Esses artefatos são anexados a GitHub Releases; publicação automática em PyPI/npm ainda não está configurada.

O contrato compartilhado de enqueue, incluindo `idempotency_key`, usa o vetor [`testdata/contracts/workflow_enqueue.json`](../testdata/contracts/workflow_enqueue.json), lido pelos testes de Go, Python e TypeScript. A matriz valida o envelope e a opção de API; handlers, tools nativas e comportamento específico de providers continuam dependentes de cada SDK.

## Contrato de uso

As APIs compartilham estes conceitos:

- `Agent`: modelo, instruções, tools, provider, limites, schema de saída, retry e streaming.
- `run`: executa um turno; Python e TypeScript são assíncronos e Go recebe `context.Context`.
- Tools tipadas: o SDK valida argumentos e executa funções locais; chamadas independentes podem ser concorrentes.
- `Thread`: mantém histórico de conversa local em Python/TypeScript; Go expõe `RunInThread` com `ConversationStore`.
- Fallbacks, callbacks de aprovação e salas de mensagens entre agentes estão disponíveis nos três SDKs; os stores de conversa podem ser adaptados para persistência compartilhada.
- Checkpoints e workflows PostgreSQL: persistem estado de execução e etapas para recuperação entre processos.

Os guias [`funcionalidades`](funcionalidades.md), [`integrações`](integrations.md) e [`protocolo local`](stdio-protocol.md) descrevem os recursos e limites compartilhados.

## Transporte real entre SDKs e Engine

O protocolo usado hoje por Python e TypeScript é JSON-lines em pipes locais (`tel run --stdio` e `tel workflow`). Tools nativas e handlers de workflow permanecem no processo da aplicação; tools WASM são encaminhadas ao Engine para execução isolada. O diretório `proto/tel/runtime/v1` contém schemas Protobuf, mas os SDKs atuais não usam clientes ou servidores gRPC.

Go chama a API do Engine dentro do mesmo processo. Não há daemon remoto. Tools normais executam no processo da aplicação; os SDKs também podem enviar módulos WASM ao Engine para execução sem imports de host. MCP continua usando sessões que a aplicação já controla. Os três SDKs incluem um vector store local com formato de arquivo compartilhado e adapters PostgreSQL/pgvector; embeddings são fornecidos pela aplicação.

## Fora do escopo atual

Rust, Java, C#, Kotlin e C++ não têm SDKs mantidos neste repositório. O protocolo poderá orientar bindings futuros, mas hoje a matriz suportada é Python, TypeScript/JavaScript e Go. Compatibilidade de provider é específica por adapter e recurso; consulte os docs de integração antes de assumir paridade entre modelos.
