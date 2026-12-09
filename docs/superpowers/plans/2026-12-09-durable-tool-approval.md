# Durable Tool Approval Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Let an approval callback return "pending" so a run pauses durably, gets decided from another process, and resumes, including pauses raised inside subagents.

**Architecture:** Pending approvals live in the existing `RunCheckpoint` (`ApprovalRequests`, keyed by call ID). `executeTools` returns pending approvals next to messages; `run` stops the step with `stop_reason="awaiting_approval"` and keeps `PendingToolCalls`. Subagents get a deterministic child run ID derived from parent run ID + call ID; a paused child surfaces as an `*ApprovalPendingError` from the delegating tool, and resuming the parent re-executes that tool, which resumes the child.

**Tech Stack:** Go 1.26 Engine (`core/`), JSON-lines stdio, Python SDK (asyncio), TypeScript SDK (node).

**Spec:** `docs/superpowers/specs/2026-12-09-durable-tool-approval-design.md`

## Global Constraints

- Callbacks returning only true/false behave exactly as today.
- `stop_reason = "awaiting_approval"`, `partial = true`, no error.
- Pending entry JSON: `{run_id, call_id, tool, arguments, requested_at}`; `run_id` is the run that owns the tool call (leaf).
- Errors (exact): `pending approval requires a checkpoint store`, `approval denied: <reason>` (`approval denied` when reason empty), `approval expired`.
- Event type `tool.approval_requested` with `call_id`, `tool`, `arguments`.
- Run IDs stay 32 hex chars: child ID = first 32 hex of `sha256(parent_run_id + ":" + call_id)`.
- Checkpoint version stays 1; new fields `omitempty`.
- `ApprovalTimeout` is part of the agent fingerprint.
- Paused time does not count toward `Timeout` (a resume gets a fresh active-time budget, as today).

## Review Focus

- Decide twice / decide a non-pending call → error, checkpoint unchanged (Task 2 test).
- Resume while still undecided → no provider call, no extra step consumed (Task 1 test).
- Nested resume must not clobber the parent's shared budget (`control.restore` only at top level) (Task 3 test).
- Approved call must not ask the SDK callback again on resume (stdio `requires_approval=false` when pre-approved) (Task 4 test).
- Sequence tool pending: resume must not consume a second step (Task 1 test).

---

### Task 1: Engine pause and resume

**Files:** Modify `core/agent.go`, `core/agent_tools.go`, `core/checkpoint.go`; create `core/approval.go`; test `core/approval_test.go`.

**Interfaces (produces):**
- `var ErrApprovalPending = errors.New("tool approval pending")`
- `const StopAwaitingApproval = "awaiting_approval"`
- `type PendingApproval struct { RunID, CallID, Tool string; Arguments json.RawMessage; RequestedAt time.Time }` (snake_case JSON)
- `type ApprovalRequest struct { RequestedAt time.Time; Decision *ApprovalDecision }`, `type ApprovalDecision struct { Approved bool; Reason string; DecidedAt time.Time }`
- `RunCheckpoint.ApprovalRequests map[string]ApprovalRequest` (`approval_requests,omitempty`)
- `AgentConfig.ApprovalTimeout time.Duration`; `RunResult.PendingApprovals []PendingApproval` (`pending_approvals,omitempty`)
- `type ApprovalPendingError struct{ Approvals []PendingApproval }` with `Is(ErrApprovalPending)`
- `func ToolPreApproved(ctx) bool` — true while executing a call whose durable approval was granted.
- `executeTools(...) ([]providers.Message, []PendingApproval, error)`

- [ ] Tests (fake provider + file store): pause with one pending + one normal tool (normal result persisted, `awaiting_approval`, event emitted); resume undecided → awaiting again, provider call count unchanged; no store → `pending approval requires a checkpoint store`; true/false callback unchanged.
- [ ] Implement; run `go test ./core/ -run Approval`; commit.

### Task 2: Decide (approve/deny/expire)

**Files:** `core/approval.go`, `core/approval_test.go`.

**Interfaces:** `func DecideToolApproval(store CheckpointStore, runID, callID string, approved bool, reason string) error`; `(*Agent).ApproveToolCall(ctx, runID, callID) error`; `(*Agent).DenyToolCall(ctx, runID, callID, reason string) error`. Uses `CheckpointClaimer` when available.

- [ ] Tests: approve+resume → tool runs exactly once, run completes, checkpoint deleted; deny+resume → model sees `{"error":"approval denied: too expensive"}`; `ApprovalTimeout` 1ns elapsed → `approval expired`; decide twice → error; unknown call → error; sequence-tool pending → approve → resume completes with steps unchanged.
- [ ] Implement; test; commit.

### Task 3: Subagent propagation (Go)

**Files:** `core/delegation.go`, `core/agent.go`, `core/agent_tools.go`, test `core/approval_test.go`.

**Interfaces:** `func ChildRunID(parentRunID, callID string) string`; `func WithRunID(ctx, runID string) context.Context` (next new run uses that ID). `SubagentTool` resumes the child when its checkpoint exists, else runs it with the child ID; child `awaiting_approval` → `*ApprovalPendingError`.

- [ ] Tests: child pauses → parent `awaiting_approval` with leaf `run_id == ChildRunID(parent, call)`; approve leaf, resume parent → child tool ran once, parent completes with child output; deny leaf; two nesting levels; child + normal leaf pending in same parent step.
- [ ] Implement; `go test -race ./core/...`; commit.

### Task 4: stdio + CLI

**Files:** `core/cmd/tel/run.go`, create `core/cmd/tel/approval.go`, `core/cmd/tel/main.go`, `docs/stdio-protocol.md`.

- Request: `run_id` (optional; resume if checkpoint exists, else new run with that ID), `approval_timeout_millis`.
- `tool.call` adds `child_run_id` for delegating tools; `requires_approval=false` when `ToolPreApproved(ctx)`.
- `tool.result` accepts `pending: true` and optional `pending_approvals`.
- Final `result` adds `pending_approvals`, `partial`.
- `tel approval approve <run_id> <call_id>` / `tel approval deny <run_id> <call_id> [reason]`.

- [ ] Test via SDK tests (Task 5); commit.

### Task 5: Python and TypeScript SDKs

**Files:** `sdks/python/src/tel/_agent.py`, `sdks/typescript/src/agent.ts`, tests in each SDK, README/docs.

- `approve_tool`/`approveTool` may return `"pending"` → reply `{pending: true}`.
- Subagent tool: pass `run_id=child_run_id` to the child; child `awaiting_approval` → reply `{pending: true, pending_approvals, delegated, steps, usage}`.
- `RunResult.pending_approvals` / `pendingApprovals`; `approval_timeout` (seconds) / `approvalTimeoutMs`.
- `agent.approve(run_id, call_id)`, `agent.deny(run_id, call_id, reason="")` call `tel approval`.

- [ ] Tests with the fake engine/provider used by existing SDK tests: pending → approve → resume completes.
- [ ] Run `pytest`, `npm test`, ruff, tsc; commit.
