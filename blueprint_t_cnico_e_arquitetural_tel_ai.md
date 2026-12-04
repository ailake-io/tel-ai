# Blueprint Arquitetural: `tel-ai` — Framework de Agentes de Alta Performance (Open Core)

## Estado local da implementação

Atualizado em 2026-12-03. O workspace contém Engine e API in-process em Go, SDKs Python/Pydantic e TypeScript/Zod, protocolo local JSON-lines, ferramentas executadas no processo do SDK, limites de execução, adaptadores OpenAI-compatible, Anthropic Messages e Gemini Interactions com streaming SSE, traces, `tel trace`, `tel replay` e um runner `tel eval` básico. Também estão implementados memória local por thread, subagentes com limites compartilhados, checkpoints locais retomáveis que preservam resultados de tools concluídas, adapters MCP para tools/resources/prompts, carregamento progressivo de Agent Skills, adapters de retriever/RAG e retry opcional. Há binários Linux amd64 nos SDKs locais e testes unitários dos três ambientes.

Este documento também registra a arquitetura-alvo. Não estão entregues workflows duráveis distribuídos, exportação OpenTelemetry, runner de evals com judge, releases automatizadas ou validação de providers reais. Os checkpoints locais não garantem execução exactly-once de efeitos externos se o processo cair no meio de uma tool; para esse caso, ferramentas devem ser idempotentes. Os adapters MCP recebem uma sessão criada pelo app; não implementam transportes ou autorização por conta própria. A distribuição está preparada por scripts, mas os pacotes ainda não foram publicados nem validados em matriz limpa de sistemas/arquiteturas.

## 1. Visão Geral do Projeto

O **`tel-ai`** (*Telemetry & Typed Execution Layer for AI*) é um **framework de orquestração de agentes de IA** com núcleo de execução em **Go** e SDKs ergonômicos em **Python** e **TypeScript**, distribuído no modelo **Open Core** (**`tel-ai` Community** + **`tel-ai` Enterprise**).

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
4. **Paridade de API entre Community e Enterprise:** Migrar do **`tel-ai` Community** para o **`tel-ai` Enterprise** **nunca** exige reescrever o código dos agentes — apenas alterar configurações de ambiente/infraestrutura e conectar ao *Control Plane*.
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
|                   TEL ENGINE CORE (GO - OPEN SOURCE)                  |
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
     | Adaptadores   |       |  tel-ai Cloud |      |  Enterprise   |
     | Community     |       | Control Plane |      |  Security &   |
     | (SQLite/PG,   |       | (Traces UI,   |      |  Sandboxes    |
     |  Local, CLI)  |       |  Evals, Diff) |      | (RBAC, DLP)   |
     +---------------+       +---------------+      +---------------+
```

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

## 5. Estratégia Open Core: Community vs. Enterprise

A divisão entre as edições segue o princípio: **`tel-ai` Community resolve 100% da construção e execução eficiente para desenvolvedores; `tel-ai` Enterprise resolve governança, escala, conformidade e operação corporativa.**

| Dimensão | `tel-ai` Community (Apache 2.0) | `tel-ai` Enterprise (Comercial) |
| :--- | :--- | :--- |
| **Runtime & SDKs** | Engine completo em Go (`tel`) + SDKs Python e TypeScript | Mesmo Engine e SDKs (100% compatível) |
| **Orquestração** | Agentes, workflows híbridos, execução paralela e *human-in-the-loop* via callbacks/webhooks | Filas distribuídas duráveis, recuperação automática multi-nó e *multi-tenancy* |
| **Observabilidade & Replay** | Exportação OpenTelemetry (OTel), logs JSON estruturados e *replay* via CLI (`tel replay`) | Interface web centralizada (*Control Plane*), retenção em larga escala, *diff* visual e alertas |
| **Qualidade (Evals)** | *Runner* de *evals* via CLI (`tel eval`) para CI/CD com datasets locais (YAML/JSON) | Datasets colaborativos, *evals* contínuos em produção (amostragem) e *quality gates* |
| **Segurança & Governança** | Validação de schemas, *guardrails* básicos (regex/schema) e limites locais | RBAC/SSO (OIDC/SAML), *audit logs* imutáveis, *sandboxing* via microVMs/contêineres, DLP e mascaramento de PII |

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
│   └── pkg/plugin/             # Interfaces públicas para extensões Enterprise
├── sdks/
│   ├── python/                 # Pacote PyPI `tel-ai` (import `tel`)
│   └── typescript/             # Pacote npm `@tel-ai/sdk`
└── examples/                   # Exemplos práticos (simples, multiagente, evals)
```

---

## 7. Roadmap de Desenvolvimento (Fases)

### Requisitos obrigatórios para competir

Os dois blocos abaixo fazem parte do escopo da edição Community e precisam estar utilizáveis em Python, TypeScript e Go antes de declarar paridade competitiva. A implementação local cobre as capacidades básicas; checkpoints retomáveis, transportes MCP gerenciados e publicação multiplataforma continuam como trabalho de estabilização.

#### 3. Multiagentes e memória

* Expor delegação como API explícita: agente principal, subagentes, tarefas e resultados tipados, sem exigir que o usuário implemente o protocolo de coordenação.
* Aplicar limites globais e por subagente para profundidade de delegação, passos, tokens, tempo e concorrência; preservar cancelamento e traces correlacionados entre pai e filhos.
* Implementado: persistir turnos concluídos e checkpoints locais de execução; retomar reutilizando resultados de tools já salvos. Workflows distribuídos e garantias exactly-once para efeitos externos não fazem parte desta implementação.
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

* Implementar gravação de *snapshots* por execução no SQLite/Postgres local.
* Criar os comandos de CLI para inspecionar traces (`tel trace`) e reexecutar passos isolados (`tel replay`).
* Implementar o *runner* de *evals* (`tel eval`) determinísticos e *LLM-as-a-judge* integrável a pipelines de CI.

### Fase 4: Segundo SDK e Estabilização Community (Semanas 7–8)

* Desenvolver o segundo SDK garantindo paridade funcional e ergonômica entre `tel` (Python) e `@tel-ai/sdk` (TypeScript).
* Publicar benchmarks de latência e consumo de memória comparando o *overhead* do `tel-ai` frente a soluções puras em Python/JS.
* Preparar documentação, guias de início rápido e lançamento público da edição **`tel-ai` Community**.

### Fase 4.1: Multiagentes, memória e distribuição Community

* Implementado parcialmente: delegação limitada, memória local e retomada persistida em disco. Próximo passo: checkpoint stores compartilhados e workflows distribuídos.
* Completar integrações de providers prioritários, MCP, matriz de capacidades e validação com endpoints reais.
* Implementado: adapters para descobrir/chamar tools e acessar resources/prompts de uma sessão MCP fornecida pela aplicação. Próximo passo: validar sessões e transportes versionados STDIO e Streamable HTTP com SDKs oficiais; credenciais e autorização continuam sob controle da aplicação.
* Implementar descoberta e ativação progressiva de Agent Skills com compatibilidade de `SKILL.md` e proteção contra traversal ao ler referências/recursos.
* Entregar interfaces RAG/vector store e hooks comuns como conectores opcionais, sem dependências obrigatórias no núcleo.
* Implementado parcialmente: scripts compilam o Engine e preparam wheel Python com tag de plataforma e pacote npm. Próximo passo: automatizar e validar builds/releases em matriz Linux, macOS e Windows, além de publicação dos pacotes e módulo Go.

### Fase 5: Camada Enterprise (Pós-MVP)

* Desenvolver o *Control Plane* web para visualização de *traces*, gestão de *datasets* de *evals* e governança de prompts.
* Implementar módulos corporativos plugáveis: RBAC/SSO, *audit logs* assinados, *DLP*/mascaramento de PII e *sandboxing* isolado para execução de ferramentas críticas.

---

## 8. Critérios de Aceite do MVP

O MVP da versão **`tel-ai` Community** será considerado pronto quando atender aos seguintes critérios objetivos:

1. **Simplicidade:** Criar e executar um agente com 2 ferramentas tipadas e saída estruturada em **menos de 30 linhas** tanto em Python (`from tel import ...`) quanto em TypeScript (`@tel-ai/sdk`).
2. **Performance:** *Overhead* próprio do *Engine* `tel` (excluindo tempo de rede/LLM) inferior a **5 ms por turno** em execução local.
3. **Confiabilidade:** Interrupção determinística ao atingir limite de tokens, passos ou *timeout*, retornando estado parcial auditável.
4. **Depuração:** Capacidade de reproduzir localmente uma execução anterior via `tel replay` sem reexecutar chamadas de ferramentas já concluídas.
5. **Multiagentes e memória:** Delegar tarefas com limites globais, salvar o estado e retomar uma execução interrompida sem repetir ferramentas concluídas.
6. **Integrações e distribuição:** instalar os três SDKs a partir dos artefatos publicados nos alvos suportados e executar exemplos com providers hospedados e locais da matriz de compatibilidade.
