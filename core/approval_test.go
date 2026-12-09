package tel

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func toolCallResponse(calls ...providers.ToolCall) providers.Response {
	return providers.Response{ToolCalls: calls, Usage: providers.Usage{OutputTokens: 1}}
}

func textResponse(text string) providers.Response {
	return providers.Response{Text: text, Usage: providers.Usage{OutputTokens: 1}}
}

type approvalFixture struct {
	store    *FileCheckpointStore
	provider *scriptedProvider
	deletes  atomic.Int32
	reads    atomic.Int32
	agent    *Agent
}

func newApprovalFixture(t *testing.T, timeout time.Duration, responses ...providers.Response) *approvalFixture {
	t.Helper()
	store, err := NewFileCheckpointStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &approvalFixture{store: store, provider: &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: responses}}
	f.agent = f.newAgent(t, timeout, store)
	return f
}

func (f *approvalFixture) newAgent(t *testing.T, timeout time.Duration, store CheckpointStore) *Agent {
	t.Helper()
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: f.provider, MaxSteps: 5, MaxOutputTokens: 20, Timeout: time.Second,
		CheckpointStore: store, ApprovalTimeout: timeout,
		ApproveTool: func(context.Context, Tool, json.RawMessage) (bool, error) { return false, ErrApprovalPending },
		Tools: []Tool{
			{Name: "delete", RequiresApproval: true, InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				f.deletes.Add(1)
				return json.RawMessage(`{"deleted":true}`), nil
			}},
			{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				f.reads.Add(1)
				return json.RawMessage(`"content"`), nil
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return agent
}

func pauseStep() providers.Response {
	return toolCallResponse(
		providers.ToolCall{ID: "d1", Name: "delete", Arguments: json.RawMessage(`{"path":"a"}`)},
		providers.ToolCall{ID: "r1", Name: "read", Arguments: json.RawMessage(`{}`)},
	)
}

func TestApprovalPendingPausesAndResumeWaits(t *testing.T) {
	f := newApprovalFixture(t, 0, pauseStep(), textResponse("done"))
	var requested []Event
	result, err := f.agent.Run(context.Background(), "go", func(event Event) {
		if event.Type == "tool.approval_requested" {
			requested = append(requested, event)
		}
	})
	if err != nil || result.StopReason != StopAwaitingApproval || !result.Partial || len(result.PendingApprovals) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	pending := result.PendingApprovals[0]
	if pending.RunID != result.RunID || pending.CallID != "d1" || pending.Tool != "delete" || string(pending.Arguments) != `{"path":"a"}` {
		t.Fatalf("pending=%+v", pending)
	}
	if len(requested) != 1 || requested[0].CallID != "d1" || f.reads.Load() != 1 || f.deletes.Load() != 0 {
		t.Fatalf("events=%v reads=%d deletes=%d", requested, f.reads.Load(), f.deletes.Load())
	}
	again, err := f.agent.Resume(context.Background(), result.RunID, nil)
	if err != nil || again.StopReason != StopAwaitingApproval || len(f.provider.requestSnapshot()) != 1 || f.reads.Load() != 1 {
		t.Fatalf("again=%+v err=%v requests=%d reads=%d", again, err, len(f.provider.requestSnapshot()), f.reads.Load())
	}
}

func TestApprovalApproveRunsToolOnce(t *testing.T) {
	f := newApprovalFixture(t, 0, pauseStep(), textResponse("done"))
	result, _ := f.agent.Run(context.Background(), "go", nil)
	if err := f.agent.ApproveToolCall(context.Background(), result.RunID, "d1"); err != nil {
		t.Fatal(err)
	}
	if err := f.agent.ApproveToolCall(context.Background(), result.RunID, "d1"); err == nil {
		t.Fatal("second decision must fail")
	}
	if err := f.agent.DenyToolCall(context.Background(), result.RunID, "unknown", ""); err == nil {
		t.Fatal("deciding an unknown call must fail")
	}
	final, err := f.agent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "done" || f.deletes.Load() != 1 || f.reads.Load() != 1 {
		t.Fatalf("final=%+v err=%v deletes=%d reads=%d", final, err, f.deletes.Load(), f.reads.Load())
	}
	if _, err := f.store.Load(result.RunID); err == nil {
		t.Fatal("completed run must delete its checkpoint")
	}
}

func lastToolMessages(t *testing.T, provider *scriptedProvider) string {
	t.Helper()
	requests := provider.requestSnapshot()
	var out []string
	for _, message := range requests[len(requests)-1].Messages {
		if message.Role == "tool" {
			out = append(out, message.Content)
		}
	}
	return strings.Join(out, "\n")
}

func TestApprovalDenyAndExpire(t *testing.T) {
	f := newApprovalFixture(t, 0, pauseStep(), textResponse("done"))
	result, _ := f.agent.Run(context.Background(), "go", nil)
	if err := f.agent.DenyToolCall(context.Background(), result.RunID, "d1", "too expensive"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agent.Resume(context.Background(), result.RunID, nil); err != nil {
		t.Fatal(err)
	}
	if got := lastToolMessages(t, f.provider); !strings.Contains(got, `{"error":"approval denied: too expensive"}`) || f.deletes.Load() != 0 {
		t.Fatalf("tool messages=%s", got)
	}

	f = newApprovalFixture(t, time.Nanosecond, pauseStep(), textResponse("done"))
	result, _ = f.agent.Run(context.Background(), "go", nil)
	time.Sleep(time.Millisecond)
	if _, err := f.agent.Resume(context.Background(), result.RunID, nil); err != nil {
		t.Fatal(err)
	}
	if got := lastToolMessages(t, f.provider); !strings.Contains(got, `{"error":"approval expired"}`) {
		t.Fatalf("tool messages=%s", got)
	}
}

func TestApprovalPendingRequiresCheckpointStore(t *testing.T) {
	f := newApprovalFixture(t, 0, pauseStep())
	agent := f.newAgent(t, 0, nil)
	_, err := agent.Run(context.Background(), "go", nil)
	if err == nil || !strings.Contains(err.Error(), "pending approval requires a checkpoint store") {
		t.Fatalf("err=%v", err)
	}
}

func TestApprovalPendingInToolSequence(t *testing.T) {
	store, _ := NewFileCheckpointStore(t.TempDir())
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: []providers.Response{textResponse("done")}}
	runs := 0
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 2, MaxOutputTokens: 20, Timeout: time.Second, CheckpointStore: store,
		ApproveTool:  func(context.Context, Tool, json.RawMessage) (bool, error) { return false, ErrApprovalPending },
		ToolSequence: []ToolSequenceStep{{Tool: "delete", Arguments: json.RawMessage(`{}`)}},
		Tools: []Tool{{Name: "delete", RequiresApproval: true, InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			runs++
			return json.RawMessage(`true`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "go", nil)
	if err != nil || result.StopReason != StopAwaitingApproval {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if err := agent.ApproveToolCall(context.Background(), result.RunID, "tel-sequence-0"); err != nil {
		t.Fatal(err)
	}
	final, err := agent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "done" || runs != 1 || final.Steps != 2 {
		t.Fatalf("final=%+v err=%v runs=%d", final, err, runs)
	}
}

func TestApprovalSyncCallbacksUnchanged(t *testing.T) {
	f := newApprovalFixture(t, 0, pauseStep(), textResponse("done"))
	f.agent.config.ApproveTool = func(context.Context, Tool, json.RawMessage) (bool, error) { return false, nil }
	result, err := f.agent.Run(context.Background(), "go", nil)
	if err != nil || result.Output != "done" || f.deletes.Load() != 0 || !strings.Contains(lastToolMessages(t, f.provider), `"approval denied"`) {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

// subagentFixture builds parent -> middle (optional) -> leaf, where the leaf
// owns a protected tool and normal "read" tool runs in the parent.
type subagentFixture struct {
	store          *FileCheckpointStore
	parentProvider *scriptedProvider
	leafRuns       atomic.Int32
	parentReads    atomic.Int32
	parent         *Agent
}

func newSubagentFixture(t *testing.T, levels int, parentResponses ...providers.Response) *subagentFixture {
	t.Helper()
	store, _ := NewFileCheckpointStore(t.TempDir())
	f := &subagentFixture{store: store}
	pending := func(context.Context, Tool, json.RawMessage) (bool, error) { return false, ErrApprovalPending }
	leaf, err := NewAgent(AgentConfig{
		Model: "leaf", MaxSteps: 4, MaxOutputTokens: 20, Timeout: time.Second, CheckpointStore: store, ApproveTool: pending,
		Provider: &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: []providers.Response{
			toolCallResponse(providers.ToolCall{ID: "leaf-call", Name: "pay", Arguments: json.RawMessage(`{"amount":10}`)}),
			textResponse("paid"),
		}},
		Tools: []Tool{{Name: "pay", RequiresApproval: true, InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			f.leafRuns.Add(1)
			return json.RawMessage(`{"ok":true}`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	child := leaf
	if levels == 2 {
		child, err = NewAgent(AgentConfig{
			Model: "middle", MaxSteps: 4, MaxOutputTokens: 20, Timeout: time.Second, CheckpointStore: store, MaxDelegationDepth: 2,
			Provider: &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: []providers.Response{
				toolCallResponse(providers.ToolCall{ID: "mid-call", Name: "leaf", Arguments: json.RawMessage(`{"input":"pay"}`)}),
				textResponse("middle done"),
			}},
			Tools: []Tool{SubagentTool("leaf", "Leaf.", leaf)},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	f.parentProvider = &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: parentResponses}
	f.parent, err = NewAgent(AgentConfig{
		Model: "parent", Provider: f.parentProvider, MaxSteps: 10, MaxOutputTokens: 50, Timeout: time.Second,
		CheckpointStore: store, MaxDelegationDepth: 2, ApproveTool: pending,
		Tools: []Tool{
			SubagentTool("child", "Child.", child),
			{Name: "read", InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
				f.parentReads.Add(1)
				return json.RawMessage(`"content"`), nil
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func delegateStep() providers.Response {
	return toolCallResponse(
		providers.ToolCall{ID: "p1", Name: "child", Arguments: json.RawMessage(`{"input":"pay"}`)},
		providers.ToolCall{ID: "r1", Name: "read", Arguments: json.RawMessage(`{}`)},
	)
}

func TestSubagentApprovalPropagatesAndResumes(t *testing.T) {
	f := newSubagentFixture(t, 1, delegateStep(), textResponse("all done"))
	result, err := f.parent.Run(context.Background(), "go", nil)
	if err != nil || result.StopReason != StopAwaitingApproval || len(result.PendingApprovals) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	leaf := result.PendingApprovals[0]
	if leaf.RunID != ChildRunID(result.RunID, "p1") || leaf.CallID != "leaf-call" || leaf.Tool != "pay" {
		t.Fatalf("leaf=%+v", leaf)
	}
	if again, _ := f.parent.Resume(context.Background(), result.RunID, nil); again.StopReason != StopAwaitingApproval {
		t.Fatalf("undecided resume=%+v", again)
	}
	if err := DecideToolApproval(f.store, leaf.RunID, leaf.CallID, true, ""); err != nil {
		t.Fatal(err)
	}
	final, err := f.parent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "all done" || f.leafRuns.Load() != 1 || f.parentReads.Load() != 1 {
		t.Fatalf("final=%+v err=%v leafRuns=%d reads=%d", final, err, f.leafRuns.Load(), f.parentReads.Load())
	}
	if got := lastToolMessages(t, f.parentProvider); !strings.Contains(got, "paid") {
		t.Fatalf("parent did not get child output: %s", got)
	}
}

func TestSubagentApprovalDeny(t *testing.T) {
	f := newSubagentFixture(t, 1, delegateStep(), textResponse("all done"))
	result, _ := f.parent.Run(context.Background(), "go", nil)
	leaf := result.PendingApprovals[0]
	if err := DecideToolApproval(f.store, leaf.RunID, leaf.CallID, false, "no"); err != nil {
		t.Fatal(err)
	}
	final, err := f.parent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "all done" || f.leafRuns.Load() != 0 {
		t.Fatalf("final=%+v err=%v", final, err)
	}
}

func TestSubagentApprovalTwoLevelsAndMixedPending(t *testing.T) {
	f := newSubagentFixture(t, 2, toolCallResponse(
		providers.ToolCall{ID: "p1", Name: "child", Arguments: json.RawMessage(`{"input":"pay"}`)},
		providers.ToolCall{ID: "own", Name: "read", Arguments: json.RawMessage(`{}`)},
	), textResponse("all done"))
	result, err := f.parent.Run(context.Background(), "go", nil)
	if err != nil || len(result.PendingApprovals) != 1 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	middle := ChildRunID(result.RunID, "p1")
	leaf := result.PendingApprovals[0]
	if leaf.RunID != ChildRunID(middle, "mid-call") {
		t.Fatalf("leaf run=%s want child of %s", leaf.RunID, middle)
	}
	if err := DecideToolApproval(f.store, leaf.RunID, leaf.CallID, true, ""); err != nil {
		t.Fatal(err)
	}
	final, err := f.parent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "all done" || f.leafRuns.Load() != 1 {
		t.Fatalf("final=%+v err=%v", final, err)
	}
}

func TestSubagentAndLocalPendingInSameStep(t *testing.T) {
	f := newSubagentFixture(t, 1)
	// Parent also owns a protected tool in the same step.
	f.parentProvider.responses = []providers.Response{toolCallResponse(
		providers.ToolCall{ID: "p1", Name: "child", Arguments: json.RawMessage(`{"input":"pay"}`)},
		providers.ToolCall{ID: "own", Name: "guarded", Arguments: json.RawMessage(`{}`)},
	), textResponse("all done")}
	guardedRuns := 0
	f.parent.config.Tools = append(f.parent.config.Tools, Tool{Name: "guarded", RequiresApproval: true, InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
		guardedRuns++
		return json.RawMessage(`1`), nil
	}})
	f.parent.tools["guarded"] = f.parent.config.Tools[len(f.parent.config.Tools)-1]
	result, err := f.parent.Run(context.Background(), "go", nil)
	if err != nil || len(result.PendingApprovals) != 2 {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	for _, pending := range result.PendingApprovals {
		if err := DecideToolApproval(f.store, pending.RunID, pending.CallID, true, ""); err != nil {
			t.Fatal(err)
		}
	}
	final, err := f.parent.Resume(context.Background(), result.RunID, nil)
	if err != nil || final.Output != "all done" || guardedRuns != 1 || f.leafRuns.Load() != 1 {
		t.Fatalf("final=%+v err=%v guarded=%d leaf=%d", final, err, guardedRuns, f.leafRuns.Load())
	}
}

func TestApprovalPendingErrorIs(t *testing.T) {
	if !errors.Is(&ApprovalPendingError{}, ErrApprovalPending) {
		t.Fatal("ApprovalPendingError must match ErrApprovalPending")
	}
}
