# Aprovação durável de tools em agentes

Status: implementado (2026-12-09). Abordagem B escolhida, sem prazo por padrão e com `approval_timeout` opcional.

## Intenção

Hoje uma tool com `requires_approval` chama o callback de aprovação durante a execução, e o processo fica bloqueado até ter um sim ou um não. Isso não serve para trâmites de aprovação humana: quem aprova pode demorar horas ou dias, o processo pode cair ou ser reiniciado, e a decisão costuma vir de outro lugar (painel web, Slack, CLI).

O objetivo é que, **quando a aplicação quiser**, uma chamada de tool fique pendente de aprovação humana sem bloquear nada. A execução pausa e grava seu estado. Depois, outro processo registra a decisão, e a execução é retomada do ponto exato onde parou.

## Objetivos

- O callback de aprovação existente ganha uma terceira resposta, **pending**. Retornar pending pausa a execução, em vez de aprovar ou negar na hora.
- Ao pausar, a execução **termina normalmente**. Nenhum processo, conexão ou goroutine fica esperando.
- A pendência sobrevive a reinícios e deploys, usando o checkpoint store já existente (arquivo local ou PostgreSQL).
- Outro processo registra **aprovar** ou **negar** (com motivo opcional) para uma chamada pendente, e depois retoma a execução.
- O prazo é opcional (`approval_timeout`). Sem prazo, a pendência espera indefinidamente.
- Funciona igual em Go, Python e TypeScript.

## Não-objetivos

- **Listar todas as pendências** de todos os runs: a aplicação recebe o `run_id` e o `call_id` no resultado e no evento, e guarda onde quiser.
- **UI de aprovação, notificações** (e-mail, Slack) ou **controle de quem pode aprovar**: isso é responsabilidade da aplicação.
- **Aprovação por tool declarativa** (`require_approval(tool, durable=True)`): fica para depois; o callback já cobre esse caso.
- **Mudar a aprovação por etapa dos workflows** (`approval_steps`): continua como está.

## Anti-objetivos (seria falha mesmo funcionando)

- **Quebrar quem usa aprovação hoje:** um callback que só retorna `True`/`False` deve se comportar exatamente como antes.
- **Executar uma tool pendente sem decisão registrada.**
- **Executar duas vezes a mesma tool aprovada** porque duas retomadas rodaram ao mesmo tempo.
- **Retomar com outra configuração de agente:** o checkpoint já rejeita quando a fingerprint muda; isso deve continuar valendo.

## Abordagens consideradas

- **A. Por tool, declarativo** (`require_approval(tool, durable=True)`): simples de ler, mas é tudo ou nada por tool e não permite regras como "aprovação automática abaixo de R$100".
- **B. Por chamada, decidido pelo callback** (escolhida): o callback existente pode retornar pending. Cobre o caso A e também regras de negócio, e é compatível com o código atual.
- **Usar workflows com `approval_steps`:** já existe, mas a aprovação acontece por etapa definida pelo desenvolvedor, não por tool call decidida pelo modelo.

## Comportamento

### Pausa

1. Uma tool com `requires_approval` é chamada, e o callback retorna pending.
2. As outras tool calls do mesmo passo continuam normalmente. Os resultados delas já são gravados um a um no checkpoint (`CompletedToolMessages`).
3. Terminado o passo, a execução não chama o modelo de novo. Ela grava o checkpoint com a(s) chamada(s) pendente(s) e retorna:
   - `stop_reason = "awaiting_approval"`, `partial = true`, **sem erro**;
   - `pending_approvals`: uma lista de `{call_id, tool, arguments, requested_at}`.
4. Para cada chamada pendente, emite o evento `tool.approval_requested` com `call_id`, `tool` e `arguments`.
5. O run não entra na memória da thread enquanto estiver pausado. Ele entra quando completar, como já acontece hoje.

### Decisão

- `approve(run_id, call_id)` e `deny(run_id, call_id, reason)`:
  - carregam o checkpoint;
  - validam que a chamada está pendente e ainda sem decisão;
  - gravam `{approved, reason, decided_at}`.
- Decidir uma chamada que não está pendente, ou que já foi decidida, é erro.
- A decisão usa o mesmo claim do `Resume` (`CheckpointClaimer`) quando o store oferece. Isso evita corrida entre decidir e retomar ao mesmo tempo.

### Retomada

`resume(run_id)` reaproveita o `Resume` existente, com estas regras:

- **Chamada aprovada:** executa a tool sem chamar o callback de novo. O resultado é gravado e a chamada sai das pendências.
- **Chamada negada:** a tool não é executada. O modelo recebe `{"error": "approval denied: <motivo>"}`, como na negação síncrona de hoje.
- **Prazo vencido** (`approval_timeout` definido e `requested_at + timeout` no passado): é tratada como negada, com `"approval expired"`.
- **Ainda sem decisão e sem prazo vencido:** retorna `awaiting_approval` de novo, sem chamar o modelo e sem custo.
- Quando todas as pendências do passo estiverem resolvidas, a execução segue o loop normal.

### Requisitos

- Pending só é aceito se houver um checkpoint store configurado. Sem store, a execução falha com um erro claro ("pending approval requires a checkpoint store").
- O CLI (`tel run --stdio`) sempre tem um store (arquivo por padrão, ou PostgreSQL via `TEL_DATABASE_URL`).

## Superfície por linguagem

**Go**
- O callback continua `ToolApprovalFunc func(ctx, Tool, json.RawMessage) (bool, error)`.
- Retornar o novo sentinel `tel.ErrApprovalPending` significa pending.
- Novo campo `AgentConfig.ApprovalTimeout time.Duration`; zero significa sem prazo.
- Novas funções `Agent.ApproveToolCall(ctx, runID, callID)` e `Agent.DenyToolCall(ctx, runID, callID, reason)`.
- `RunResult.PendingApprovals []PendingApproval`.

**Python**
- `approve_tool` pode retornar `"pending"`.
- Novos métodos `await agent.approve(run_id, call_id)` e `await agent.deny(run_id, call_id, reason="")`.
- `agent.resume(run_id)` já existe.
- `RunResult.pending_approvals`.
- Parâmetro `approval_timeout` (em segundos ou `timedelta`).

**TypeScript**
- `approveTool` pode retornar `'pending'`.
- Novos métodos `agent.approve(runId, callId)` e `agent.deny(runId, callId, reason?)`.
- `RunResult.pendingApprovals`.
- Opção `approvalTimeoutMs`.

**Protocolo stdio**
- Na resposta `tool.result`, o SDK pode enviar `"pending": true` em vez de `approved`/`output`. O Engine traduz isso para `ErrApprovalPending`.
- O pedido de run ganha `approval_timeout_millis`.
- `approve` e `deny` são feitos por um novo subcomando, `tel approval approve|deny`, que opera no mesmo checkpoint store. Os SDKs chamam o binário, como já fazem com `tel workflow`.

## Restrições

- O formato do checkpoint ganha campos novos (pendências e decisões). Checkpoints antigos sem esses campos devem continuar carregando. Como os campos são `omitempty`, não precisa mudar a versão.
- A fingerprint do agente deve incluir o `approval_timeout`, para que retomar com outro prazo seja recusado, como acontece com qualquer outra mudança de configuração.
- Os traces continuam sem credenciais. Os argumentos da tool pendente ficam no checkpoint, assim como hoje os argumentos de qualquer tool já ficam.

## Decisões minhas (revisar)

- **Subagentes (pedido do usuário: entra nesta versão, junto com o resto):** a pausa de um filho sobe para o pai.
  - O run do filho usa um ID determinístico, derivado do run do pai e do `call_id` (primeiros 32 hex de `sha256(parent_run_id + ":" + call_id)`, porque run IDs precisam ser 32 hex). O filho usa o mesmo checkpoint store do pai.
  - Se o filho termina com `awaiting_approval`, a chamada de tool que delegou fica pendente no pai. O pai termina o passo atual e também retorna `awaiting_approval`.
  - O `pending_approvals` do pai lista as pendências das folhas, cada uma com `run_id` (o run que tem a tool de fato) e `call_id`. Aprovar ou negar sempre usa esse `run_id`. Não tem decisão no nível do pai.
  - Ao retomar o pai, a chamada delegada pendente não roda o subagente de novo. Ela chama `Resume` no run do filho. Se o filho terminar, a saída dele vira o resultado da tool no pai. Se o filho ainda estiver esperando, o pai volta para `awaiting_approval` sem chamar o modelo.
  - Orçamento: passos e tokens do filho continuam contando no orçamento do pai, inclusive entre pausas.
  - SDKs: subagentes Python e TS rodam o filho pelo SDK. O SDK passa o ID determinístico ao filho e, se ele pausar, responde `tool.result` com `"pending": true` e `child_run_id`. A retomada segue a mesma regra.
  - Testes extras: filho pausa → pai pausa com a pendência da folha; aprovar a folha e retomar o pai (a tool roda uma vez, o pai recebe a saída do filho); negar a folha; dois níveis de aninhamento; filho e tool comum pendentes no mesmo passo do pai.
- **Tool sequences determinísticas:** uma tool da sequência que exige aprovação segue as mesmas regras. A pausa grava o progresso da sequência, que já é persistido hoje.

## Decisões deixadas para quem implementar

- Nomes internos dos campos do checkpoint.
- Como contar o tempo gasto e o timeout da execução depois de uma pausa longa. Sugestão: o tempo pausado não conta no `timeout` da execução, que mede só o tempo ativo.
- Mensagens de erro exatas.

## Testes esperados

- **Go:**
  - pausar com uma tool pending e outra tool comum no mesmo passo;
  - aprovar e retomar (a tool roda uma única vez);
  - negar e retomar (o modelo recebe o erro);
  - prazo vencido;
  - retomar sem decisão (não chama o modelo);
  - decidir uma chamada que não está pendente (erro);
  - pending sem store (erro);
  - store de arquivo e PostgreSQL.
- **SDKs:** um teste ponta a ponta por linguagem (pending → resultado `awaiting_approval` → approve → resume → resposta final), usando o provider de fixture que os testes já usam.
- **Docs:** seção em `docs/funcionalidades.md` e `docs/stdio-protocol.md`; remover a limitação correspondente do blueprint.
