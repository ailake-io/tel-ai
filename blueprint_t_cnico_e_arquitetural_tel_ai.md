# Blueprint Arquitetural: `tel-ai` — Framework Open Source de Agentes

## Estado local da implementação

Atualizado em 2026-12-04. O workspace contém Engine e API Go, SDKs Python/TypeScript, OpenAI-compatible, Anthropic, Cohere, Mistral, xAI, DeepSeek, Gemini, Bedrock Converse/ConverseStream, Vertex GenerateContent/streamGenerateContent e Azure OpenAI v1, traces OTLP com spans de run/step/model/tool, evals determinísticas/judge/tools-fixture e fila PostgreSQL de workflows. Os workers Python e TypeScript compartilham a fila com Go e foram exercitados entre si em PostgreSQL local. Também estão implementados memória por thread, checkpoints compartilhados, MCP, Agent Skills, retriever/RAG e retries. Testes de protocolo dos adapters usam respostas simuladas; providers hospedados e collector OTLP remoto ainda precisam de validação com credenciais e serviços reais.

O CI valida os runners limpos Linux, macOS e Windows e constrói wheels Python e o pacote npm; a publicação em registries Python/npm não está configurada. Já existem testes de carga concorrente e benchmarks de throughput para workflows PostgreSQL, além de comparação local do Engine Go com referências mínimas em Python e TypeScript. Ainda falta executar um soak test prolongado em infraestrutura representativa, além da validação com providers hospedados e collector OTLP remoto. Os testes de workflow cobrem encerramento real de um worker após claim e retomada quando a lease expira. Checkpoints e workflows não garantem exactly-once para efeitos externos se um processo cair durante uma tool/etapa; handlers devem ser idempotentes. Os adapters MCP recebem uma sessão criada pelo app; não implementam transportes ou autorização por conta própria.

## 1. Visão Geral do Projeto

O **`tel-ai`** (*Telemetry & Typed Execution Layer for AI*) é um **framework open source de orquestração de agentes de IA**, com núcleo de execução em **Go** e SDKs ergonômicos em **Python** e **TypeScript**. O projeto tem uma única edição, um único repositório e uma única licença: Apache-2.0 para o Engine, os SDKs, o CLI e os módulos mantidos neste projeto.

O objetivo central é superar as principais limitações dos frameworks atuais (como LangChain, LangGraph e CrewAI):

* Excesso de abstrações mágicas e difícil depuração.
* Sobrecarga de latência e alto consumo de recursos em produção.
* Falta de garantias nativas de qualidade, governança, observabilidade e segurança.

### Identidade de Pacotes e CLI

| Componente | Nome / Instalação | Uso / Importação |
| :--- | :--- | :--- |
| **Marca & Repositório** | `tel-ai` | `github.com/tel-ai/tel` |
| **CLI & Engine Binary** | `tel` | `tel init`, `tel dev`, `tel trace`, `tel replay`, `tel eval` |
| **SDK Python (PyPI)** | `pip install tel-ai` | `from tel import Agent, tool, Workflow` |
| **SDK TypeScript (npm)** | `npm install @tel-ai/sdk` | `import { Agent, tool, Workflow } from '@tel-ai/sdk'` |
| **Módulo Go** | `go get github.com/tel-ai/tel` | `import "github.com/tel-ai/tel/pkg/plugin"` |

---

## 2. Premissas Inegociáveis do Projeto

Para garantir que o **`tel-ai`** seja **fácil de usar (DX)**, **altamente performático** e **seguro por padrão**, todo desenvolvimento deve obedecer às seguintes premissas:

### 2.1 Premissas de Simplicidade e Experiência do Desenvolvedor (DX)

1. **Zero Boilerplate nos Primeiros 5 Minutos:** Um desenvolvedor deve conseguir instalar o SDK (`pip install tel-ai` ou `npm i @tel-ai/sdk`), definir um agente com ferramentas tipadas, obter saída estruturada e visualizar o *trace* de execução em menos de 30 linhas de código.
2. **Estado e Fluxo Explícitos (Sem Magia Oculta):** Nenhum *prompt* oculto, reescrita silenciosa de instruções ou encadeamento implícito de chamadas LLM sem autorização explícita do desenvolvedor.
3. **Complexidade Progressiva:**
   * *Nível 1 (Rápido):* Agente simples com modelo, instruções, *tools* e schema de saída.
   * *Nível 2 (Controle):* Workflows determinísticos com etapas paralelas, checkpoints, *human-in-the-loop* e políticas de fallback.
   * *Nível 3 (Produção):* *Evals* automatizados no CI, *replay* de execuções, *sandboxing* e políticas corporativas.
4. **Produto único:** Recursos atuais e futuros pertencem ao mesmo projeto open source e permanecem utilizáveis sem edição proprietária ou repositório separado.
5. **Idiomatismo nos SDKs:** Os SDKs em Python (`from tel import ...`) e TypeScript (`@tel-ai/sdk`) devem parecer nativos de seus ecossistemas (Pydantic / *type hints* no Python; Zod / tipos estritos no TypeScript), sem vazar detalhes internos da arquitetura em Go.

### 2.2 Premissas de Performance e Escalabilidade

1. **Hot Path Enxuto:** O núcleo em Go (`tel` engine) gerencia o loop de execução, pools de conexões HTTP/2, *rate limiting* e concorrência via *goroutines*, evitando *overhead* de CPU e memória por requisição.
2. **Serialização Binária de Baixa Latência:** Comunicação entre o *Engine* em Go e os processos SDK via **gRPC / Protobuf** com *streaming* bidirecional, eliminando gargalos de JSON repetitivo em *chunks* de tokens.
3. **Execução Paralela Nativa:** Chamadas de ferramentas independentes solicitadas pelo modelo são executadas de forma concorrente por padrão, respeitando limites configurados.
4. **Structured Outputs Nativos:** Priorizar validação nativa de schemas diretamente nos provedores de LLM, evitando ciclos extras de *re-parsing* e reflexão.
5. **Distribuição Self-Contained:** Os pacotes `tel-ai` (Python) e `@tel-ai/sdk` (TypeScript) distribuem binários pré-compilados do *engine* `tel` por plataforma, permitindo execução local imediata sem exigir Go ou Docker instalados.

### 2.3 Premissas de Qualidade, Controle e Segurança

1. **Observabilidade como Cidadã de Primeira Classe:** Todo passo emite eventos estruturados compatíveis com **OpenTelemetry (OTel)** a partir de um único *Event Bus* central.
2. **Determinismo e Reprodutibilidade (Replay):** Cada turno grava um *snapshot* imutável (`input`, *prompt* resolvido, chamadas de *tools*, respostas e metadados), permitindo reproduzir qualquer execução via `tel replay <run_id>` trocando apenas o *prompt* ou o modelo.
3. **Orçamentos e Limites Rígidos (Budgets):** Nenhuma execução roda sem teto explícito de passos/iterações, *timeout* global, limite de tokens/custo e *circuit breakers*.
4. **Defesa em Profundidade:** Conteúdo externo retornado por ferramentas ou usuários é tratado como dado não confiável, sujeito a *guardrails* de entrada/saída, princípio do menor privilégio por ferramenta e isolamento de execução (*sandboxing*).

---

## 3. Arquitetura do Sistema (`tel-ai`)

```text
+-----------------------------------------------------------------------+
|                        CAMADA DE DESENVOLVIMENTO                      |
|                                                                       |
|   +-------------------------------+   +---------------------------+   |
|   |       SDK Python (tel)        |   |  SDK TypeScript (@tel-ai) |   |
|   | (Pydantic, Async, Decorators) |   |  (Zod, Types, Promises)   |   |
|   +---------------+---------------+   +-------------+-------------+   |
|                   |                                 |                 |
+-------------------|---------------------------------|-----------------+
                    +----------------+----------------+
                                     |
                        gRPC / Protobuf (Bidirecional)
                       Streaming de Eventos & Tool Calls
                                     |
+------------------------------------v----------------------------------+
|                     TEL ENGINE CORE (GO - APACHE-2.0)                 |
|                                                                       |
|  +--------------------+  +--------------------+  +-----------------+  |
|  |  Execution Engine  |  |   State & Budget   |  |   Event Bus     |  |
|  | (Loop, Parallel,   |  |  (Checkpoints, TTL,|  |  (OTel, Traces, |  |
|  |  Retries, Routing) |  |   Token/Cost Caps) |  |   Replay Logs)  |  |
|  +---------+----------+  +---------+----------+  +--------+--------+  |
|            |                       |                      |           |
|  +---------v-----------------------v----------------------v--------+  |
|  |                 INTERFACES PLUGÁVEIS (CONTRATOS)                |  |
|  |    PolicyEngine | StateStore | SandboxRunner | SecretProvider   |  |
|  +---------+-----------------------+----------------------+--------+  |
+------------|-----------------------|----------------------|-----------+
             |                       |                      |
     +-------v-------+       +-------v-------+      +-------v-------+
     | Adaptadores   |       | Ferramentas   |      | Segurança e   |
     | e storage     |       | de evals e    |      | isolamento    |
     | locais/remotos|       | observabilidade|     | open source   |
     +---------------+       +---------------+      +---------------+
```

Todos esses componentes pertencem ao mesmo repositório e seguem a mesma licença. Serviços hospedados de terceiros podem ser usados como providers, mas não existe um produto tel-ai fechado ou uma funcionalidade reservada a uma edição paga.

### 3.1 Componentes Principais

* **Tel Engine Core (Go):** Responsável pelo ciclo de vida da execução (`Run`), orquestração de workflows híbridos, balanceamento e *fallback* entre provedores de LLM, controle de orçamento, aplicação de políticas e emissão de eventos.
* **Protocolo de Contratos (`.proto`):** Fonte única de verdade (`tel.runtime.v1`) que gera os clientes e servidores gRPC para Go, Python e TypeScript (`AgentSpec`, `ToolSpec`, `RunRequest`, `EventStream`, `ToolInvocation`, `ToolResult`).
* **Execução de Ferramentas (Modelo Híbrido):**
  * *Tools Locais:* Executadas diretamente no processo Python ou TypeScript do usuário (ideal para lógica de negócio, acesso a bibliotecas locais e prototipação rápida).
  * *Tools Isoladas / Remotas:* Executadas pelo *Engine* em ambientes isolados (*sandboxes*), com injeção segura de credenciais e auditoria completa.

---

## 4. Experiência de Uso (Exemplos Alvo de DX)

### 4.1 Python (`pip install tel-ai`)

```python
from pydantic import BaseModel
from tel import Agent, tool

class TicketResult(BaseModel):
    priority: str
    summary: str

@tool
def get_order_status(order_id: str) -> str:
    """Consulta o status de um pedido pelo ID."""
    return f"Pedido {order_id}: em transporte"

agent = Agent(
    name="support-triage",
    model="gpt-4o-mini",
    instructions="Classifique o ticket e consulte pedidos quando necessário.",
    tools=[get_order_status],
    output_schema=TicketResult,
    max_steps=5,
)

result = agent.run("Onde está meu pedido #4821?")
print(result.output)    # Instância tipada de TicketResult
print(result.trace_id)  # ID pronto para inspecionar via `tel trace <id>`
```

### 4.2 TypeScript (`npm install @tel-ai/sdk`)

```typescript
import { z } from 'zod';
import { Agent, tool } from '@tel-ai/sdk';

const TicketResult = z.object({
  priority: z.string(),
  summary: z.string(),
});

const getOrderStatus = tool({
  name: 'get_order_status',
  description: 'Consulta o status de um pedido pelo ID.',
  input: z.object({ orderId: z.string() }),
  execute: async ({ orderId }) => `Pedido ${orderId}: em transporte`,
});

const agent = new Agent({
  name: 'support-triage',
  model: 'gpt-4o-mini',
  instructions: 'Classifique o ticket e consulte pedidos quando necessário.',
  tools: [getOrderStatus],
  outputSchema: TicketResult,
  maxSteps: 5,
});

const result = await agent.run('Onde está meu pedido #4821?');
console.log(result.output);
console.log(result.traceId);
```

---

## 5. Licença e distribuição open source

O projeto é distribuído como um único produto sob Apache-2.0. Engine, CLI, APIs Go, SDKs Python/TypeScript, integrações, documentação, exemplos e futuras ferramentas ficam neste repositório. Não existem pacotes, plugins, serviços ou recursos tel-ai reservados a uma edição proprietária.

O projeto pode integrar-se a serviços externos, inclusive providers hospedados, mantendo esses serviços como dependências opcionais configuradas pelo usuário. Componentes futuros de observabilidade, governança, segurança ou operação também serão desenvolvidos e distribuídos no mesmo repositório sob Apache-2.0.

---

## 6. Estrutura Inicial de Diretórios (Monorepo `tel-ai`)

```text
tel-ai/
├── proto/                      # Contratos Protobuf (fonte única de verdade)
│   └── tel/runtime/v1/
│       ├── runtime.proto
│       ├── events.proto
│       └── tools.proto
├── core/                       # Engine principal em Go
│   ├── cmd/tel/                # Binário principal (daemon + CLI `tel`)
│   ├── internal/
│   │   ├── engine/             # Loop de execução, paralelismo e workflows
│   │   ├── providers/          # Conectores nativos (OpenAI, Anthropic, Gemini, etc.)
│   │   ├── budget/             # Controle de tokens, passos, custo e timeouts
│   │   ├── events/             # Event Bus, OpenTelemetry e gravação de snapshots
│   │   ├── guardrails/         # Validação de entrada/saída e políticas
│   │   └── storage/            # Interfaces e adaptadores (Memory, SQLite, Postgres)
│   └── pkg/plugin/             # Interfaces públicas para integrações open source
├── sdks/
│   ├── python/                 # Pacote PyPI `tel-ai` (import `tel`)
│   └── typescript/             # Pacote npm `@tel-ai/sdk`
└── examples/                   # Exemplos práticos (simples, multiagente, evals)
```

---

## 7. Roadmap de Desenvolvimento (Fases)

### Requisitos obrigatórios para competir

Os dois blocos abaixo fazem parte do escopo do projeto open source e precisam estar utilizáveis em Python, TypeScript e Go antes de declarar paridade competitiva. A implementação local cobre as capacidades básicas; validação de providers hospedados e publicação em registries continuam como trabalho de estabilização. Os adapters MCP aceitam sessões criadas pelo app e foram validados com clientes oficiais em STDIO e Streamable HTTP; o tel-ai não gerencia conexões nem credenciais MCP.

#### 3. Multiagentes e memória

* Expor delegação como API explícita: agente principal, subagentes, tarefas e resultados tipados, sem exigir que o usuário implemente o protocolo de coordenação.
* Aplicar limites globais e por subagente para profundidade de delegação, passos, tokens, tempo e concorrência; preservar cancelamento e traces correlacionados entre pai e filhos.
* Implementado: persistir turnos concluídos e checkpoints locais/compartilhados; retomar reutilizando resultados de tools já salvos. Workflows distribuídos usam fila PostgreSQL, leases e etapas versionadas com entrega at-least-once; efeitos externos exigem idempotência.
* Oferecer memória de conversa local com interface de armazenamento substituível; incluir ao menos um backend local persistente e documentar como integrar armazenamento externo.
* Validar com testes de delegação, falha/cancelamento, retomada após processo reiniciado e ausência de repetição de efeitos concluídos.

#### 4. Integrações e distribuição

* Manter compatibilidade com providers hospedados e modelos locais, por adapters nativos ou protocolo OpenAI-compatible; documentar por provider e recurso o que foi realmente testado.
* Dar suporte a MCP para ferramentas externas e preservar a API única nos SDKs Python, TypeScript/JavaScript e Go.
* Implementar o formato aberto Agent Skills (`SKILL.md`): descobrir nome/descrição sem carregar o conteúdo inteiro, ativar instruções sob demanda e restringir leitura de arquivos de apoio à pasta da skill.
* Cobrir o uso comum ao redor dos agentes com interfaces pequenas para RAG/retrievers e vector stores, middleware/hooks, retries, fallback e roteamento de modelo; manter integrações opcionais fora do hot path.
* Publicar pacotes instaláveis para Python e TypeScript/JavaScript e módulo Go, com Engine incluído onde necessário e sem exigir instalação de Go para usuários Python/TypeScript.
* Automatizar build, instalação e smoke tests em Linux, macOS e Windows nas arquiteturas suportadas; validar os pacotes em ambientes limpos antes de cada release.
* Validar cada publicação com instalação a partir do artefato final e execução de um exemplo curto, não apenas com testes no workspace.

### Fase 1: Fundações e Contrato (Semanas 1–2)

* Definir os schemas `.proto` (`tel.runtime.v1`) para execução (`Run`), eventos (`Event`), definição de agentes e invocação de ferramentas.
* Implementar o núcleo mínimo em Go (`core/cmd/tel`) com suporte a 1–2 provedores de LLM (com *streaming* e *structured outputs*), limites de passos/tempo e emissão de eventos no terminal.
* Definir as interfaces internas (`StateStore`, `PolicyEngine`, `Tracer`).

### Fase 2: Primeiro SDK e Experiência "5 Minutos" (Semanas 3–4)

* Construir o primeiro SDK (**Python `tel-ai`** ou **TypeScript `@tel-ai/sdk`**) com gerenciamento automático do binário `tel` local, tipagem forte para *tools* e consumo de *streaming* de eventos.
* Validar a ergonomia da API construindo 3 casos de uso reais (agente com ferramentas paralelas, fluxo com aprovação humana e extração estruturada).

### Fase 3: Observabilidade, Replay e Evals (Semanas 5–6)

* Implementado: traces locais e exportação OTLP/HTTP por `OTLPTraceStore`, sem conteúdo de prompts por padrão.
* Criar os comandos de CLI para inspecionar traces (`tel trace`) e reexecutar passos isolados (`tel replay`).
* Implementado: runner `tel eval` determinístico e avaliação opcional com judge configurável.

### Fase 4: Segundo SDK e Estabilização Open Source (Semanas 7–8)

* Desenvolver o segundo SDK garantindo paridade funcional e ergonômica entre `tel` (Python) e `@tel-ai/sdk` (TypeScript).
* Implementado: benchmarks locais Go/Python/TypeScript para os mesmos cenários determinísticos sem tools e com quatro tools paralelas; as referências Python/TypeScript medem o loop mínimo e não incluem validação, traces ou checkpoints do Engine. O CI executa uma comparação curta e uma carga concorrente PostgreSQL de 2.000 workflows. Instruções para ampliar a execução e rodá-la em servidor dedicado estão em [benchmarks e carga PostgreSQL](docs/benchmarking.md); um soak test prolongado em infraestrutura representativa e comparações com frameworks completos seguem pendentes.
* Preparar documentação, guias de início rápido e lançamento público do projeto sob Apache-2.0.

### Fase 4.1: Multiagentes, memória e distribuição open source

* Implementado: delegação limitada, memória local, checkpoints compartilhados PostgreSQL e workflows distribuídos PostgreSQL com leases e retomada por etapas.
* Adapters implementados para Bedrock Converse/ConverseStream, Vertex GenerateContent/streamGenerateContent e Azure OpenAI v1. Integração com contas reais segue pendente. Ollama e MCP locais estão validados conforme descrito no estado local.
* Implementado e validado localmente: adapters para descobrir/chamar tools e acessar resources/prompts de sessões criadas pela aplicação. SDKs oficiais Python, TypeScript e Go foram testados via STDIO e Streamable HTTP contra servidores locais; credenciais, autorização e ciclo de vida da conexão continuam sob controle da aplicação.
* Implementado: descoberta e ativação progressiva de Agent Skills com campos opcionais, descrições YAML quoted/folded, proteção contra traversal e testes usando fixture conforme a especificação aberta `SKILL.md`.
* Entregar interfaces RAG/vector store e hooks comuns como conectores opcionais, sem dependências obrigatórias no núcleo.
* Implementado: GitHub Actions automatiza builds de Engine, wheels Python e pacote npm para Linux, macOS e Windows em amd64/arm64; tags `v*.*.*` anexam os artefatos a um GitHub Release. Smoke tests instalam as wheels e o tarball npm produzidos e executam o Engine empacotado contra provider simulado nos runners Linux/macOS/Windows. Um teste PostgreSQL drena 512 runs com 16 workers; benchmarks medem claim/commit serial e throughput concorrente por quantidade configurável. Próximos passos: soak test prolongado em infraestrutura representativa, validar providers e OTLP remoto com credenciais/serviços reais e configurar publicação em registries Python/npm, se desejada.

### Fase 5: Expansão open source (Pós-MVP)

* Desenvolver ferramentas self-hosted para visualização de *traces*, gestão de *datasets* de *evals* e governança explícita de prompts, no mesmo repositório.
* Avaliar módulos open source opcionais para controle de acesso, trilhas de auditoria, proteção de dados e isolamento de execução de ferramentas.

---

## 8. Critérios de Aceite do MVP

O MVP do **`tel-ai`** será considerado pronto quando atender aos seguintes critérios objetivos:

1. **Simplicidade:** Criar e executar um agente com 2 ferramentas tipadas e saída estruturada em **menos de 30 linhas** tanto em Python (`from tel import ...`) quanto em TypeScript (`@tel-ai/sdk`).
2. **Performance:** *Overhead* próprio do *Engine* `tel` (excluindo tempo de rede/LLM) inferior a **5 ms por turno** em execução local.
3. **Confiabilidade:** Interrupção determinística ao atingir limite de tokens, passos ou *timeout*, retornando estado parcial auditável.
4. **Depuração:** Capacidade de reproduzir localmente uma execução anterior via `tel replay` sem reexecutar chamadas de ferramentas já concluídas.
5. **Multiagentes e memória:** Delegar tarefas com limites globais, salvar o estado e retomar uma execução interrompida sem repetir ferramentas concluídas.
6. **Integrações e distribuição:** instalar os três SDKs a partir dos artefatos publicados nos alvos suportados e executar exemplos com providers hospedados e locais da matriz de compatibilidade.
