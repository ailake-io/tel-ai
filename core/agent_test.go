package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

type scriptedProvider struct {
	mu        sync.Mutex
	caps      providers.Capabilities
	responses []providers.Response
	requests  []providers.Request
}

func (p *scriptedProvider) Name() string { return "scripted" }

func (p *scriptedProvider) Capabilities(string) providers.Capabilities { return p.caps }

func (p *scriptedProvider) Generate(_ context.Context, request providers.Request) (providers.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, request)
	if len(p.responses) == 0 {
		return providers.Response{}, errors.New("no scripted response")
	}
	response := p.responses[0]
	p.responses = p.responses[1:]
	return response, nil
}

func (p *scriptedProvider) requestSnapshot() []providers.Request {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]providers.Request(nil), p.requests...)
}

func TestRequiredToolsEnforcesCallsBeforeAnswer(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{Text: "premature answer", Usage: providers.Usage{OutputTokens: 2}},
			{ToolCalls: []providers.ToolCall{{ID: "lookup-1", Name: "lookup", Arguments: json.RawMessage(`{}`)}}, Usage: providers.Usage{OutputTokens: 2}},
			{Text: "verified answer", Usage: providers.Usage{OutputTokens: 2}},
		},
	}
	called := 0
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 3, MaxOutputTokens: 20,
		Timeout: time.Second, RequiredTools: []string{"lookup"},
		Tools: []Tool{{Name: "lookup", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			called++
			return json.RawMessage(`{"ok":true}`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var sawRequiredEvent bool
	result, err := agent.Run(context.Background(), "check this", func(event Event) {
		if event.Type == "tool.required" && event.Tool == "lookup" {
			sawRequiredEvent = true
		}
	})
	if err != nil || result.Output != "verified answer" || called != 1 || !sawRequiredEvent || result.Steps != 3 {
		t.Fatalf("result=%+v calls=%d requiredEvent=%t err=%v", result, called, sawRequiredEvent, err)
	}
}

func TestRequiredToolsValidateConfiguredUniqueNames(t *testing.T) {
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}}
	base := AgentConfig{Model: "test", Provider: provider, MaxSteps: 2, MaxOutputTokens: 10, Timeout: time.Second,
		Tools: []Tool{{Name: "lookup", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) { return nil, nil }}}}
	base.RequiredTools = []string{"missing"}
	if _, err := NewAgent(base); err == nil {
		t.Fatal("expected missing required tool to be rejected")
	}
	base.RequiredTools = []string{"lookup", "lookup"}
	if _, err := NewAgent(base); err == nil {
		t.Fatal("expected duplicate required tool to be rejected")
	}
}

func TestRequiredToolsStopAfterRepeatedNoProgress(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{Text: "try one", Usage: providers.Usage{OutputTokens: 1}},
			{Text: "try two", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 8, MaxOutputTokens: 20,
		Timeout: time.Second, RequiredTools: []string{"lookup"},
		Tools: []Tool{{Name: "lookup", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`null`), nil }}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "check", nil)
	if err == nil || !strings.Contains(err.Error(), "after 2 response(s) without progress") || result.Steps != 2 || len(provider.requestSnapshot()) != 2 {
		t.Fatalf("result=%+v requests=%d err=%v", result, len(provider.requestSnapshot()), err)
	}
}

func TestDeterministicToolSequenceResolvesInputAndPriorOutput(t *testing.T) {
	provider := &scriptedProvider{
		caps:      providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{Text: "summary", Usage: providers.Usage{OutputTokens: 1}}},
	}
	var searchQuery, verifierInput string
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 4, MaxOutputTokens: 20, Timeout: time.Second,
		Tools: []Tool{
			{Name: "search", Execute: func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
				var input struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(args, &input); err != nil {
					return nil, err
				}
				searchQuery = input.Query
				return json.RawMessage(`{"documents":["doc A","doc B"]}`), nil
			}},
			{Name: "verify", Execute: func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
				var input struct {
					Evidence string `json:"evidence"`
				}
				if err := json.Unmarshal(args, &input); err != nil {
					return nil, err
				}
				verifierInput = input.Evidence
				return json.RawMessage(`{"verified":true}`), nil
			}},
		},
		ToolSequence: []ToolSequenceStep{
			{Tool: "search", Arguments: json.RawMessage(`{"query":{"$ref":"input"}}`)},
			{Tool: "verify", Arguments: json.RawMessage(`{"evidence":{"$ref":"steps.0.output_text"}}`)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var completed []string
	result, err := agent.Run(context.Background(), "find retention policy", func(event Event) {
		if event.Type == "tool.completed" {
			completed = append(completed, event.Tool)
		}
	})
	requests := provider.requestSnapshot()
	if err != nil || result.Output != "summary" || result.Steps != 3 || searchQuery != "find retention policy" || !strings.Contains(verifierInput, `"documents":["doc A","doc B"]`) || !sameStrings(completed, []string{"search", "verify"}) || len(requests) != 1 || len(requests[0].Tools) != 0 {
		t.Fatalf("result=%+v query=%q verifierInput=%q completed=%v err=%v", result, searchQuery, verifierInput, completed, err)
	}
}

func TestDeterministicToolSequenceCheckpointDoesNotRepeatCompletedCalls(t *testing.T) {
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}}
	checkpointStore, err := NewFileCheckpointStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 4, MaxOutputTokens: 20, Timeout: time.Second,
		CheckpointStore: checkpointStore,
		Tools: []Tool{{Name: "lookup", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			calls++
			return json.RawMessage(`{"found":true}`), nil
		}}},
		ToolSequence: []ToolSequenceStep{{Tool: "lookup", Arguments: json.RawMessage(`{}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}
	partial, err := agent.Run(context.Background(), "lookup", nil)
	if err == nil || calls != 1 || partial.Steps != 2 {
		t.Fatalf("expected planned tool then provider failure; result=%+v calls=%d err=%v", partial, calls, err)
	}
	provider.mu.Lock()
	provider.responses = append(provider.responses, providers.Response{Text: "done", Usage: providers.Usage{OutputTokens: 1}})
	provider.mu.Unlock()
	result, err := agent.Resume(context.Background(), partial.RunID, nil)
	if err != nil || result.Output != "done" || calls != 1 || result.Steps != 2 {
		t.Fatalf("resume repeated or lost sequence work: result=%+v calls=%d err=%v", result, calls, err)
	}
}

func sameStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func TestSharedStepBudgetErrorReportsUsage(t *testing.T) {
	control := &runControl{maxSteps: 1}
	if err := control.consumeStep(); err != nil {
		t.Fatal(err)
	}
	if err := control.consumeStep(); err == nil || err.Error() != "shared agent step budget exhausted: used 1, maximum is 1" {
		t.Fatalf("unexpected shared budget error: %v", err)
	}
}

func TestAgentToolLoopAndPersistedTrace(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{ToolCalls: []providers.ToolCall{{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"query":"status"}`)}}, Usage: providers.Usage{InputTokens: 12, OutputTokens: 8}},
			{Text: "Found it", Usage: providers.Usage{InputTokens: 20, OutputTokens: 5}, StopReason: "stop"},
		},
	}
	traceDir := t.TempDir()
	traceStore, err := NewFileTraceStore(traceDir)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgent(AgentConfig{
		Name: "support", Model: "test-model", Provider: provider, Instructions: "Use tools when useful.",
		MaxSteps: 3, MaxOutputTokens: 100, Timeout: time.Second, TraceStore: traceStore,
		Tools: []Tool{{
			Name: "lookup", Description: "Lookup a record.",
			InputSchema: json.RawMessage(`{"type":"object"}`),
			Execute: func(_ context.Context, input json.RawMessage) (json.RawMessage, error) {
				var args map[string]string
				if err := json.Unmarshal(input, &args); err != nil {
					return nil, err
				}
				return json.Marshal(map[string]string{"found": args["query"]})
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var events []Event
	result, err := agent.Run(context.Background(), "Find status", func(event Event) { events = append(events, event) })
	if err != nil {
		t.Fatal(err)
	}
	if result.Output != "Found it" || result.Steps != 2 || result.Usage.OutputTokens != 13 {
		t.Fatalf("unexpected run result: %+v", result)
	}
	if len(events) == 0 || events[len(events)-1].Type != "run.completed" {
		t.Fatalf("expected completion event, got %+v", events)
	}
	requests := provider.requestSnapshot()
	if len(requests) != 2 || len(requests[1].Messages) < 4 {
		t.Fatalf("tool exchange was not added to follow-up context: %+v", requests)
	}
	trace, err := LoadTrace(traceDir, result.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if trace.AgentName != "support" || trace.Input != "Find status" || trace.Result.Output != "Found it" {
		t.Fatalf("trace snapshot omitted run data: %+v", trace)
	}
	foundToolArgs := false
	for _, event := range trace.Events {
		if event.Type == "tool.started" {
			var args map[string]string
			if err := json.Unmarshal(event.Arguments, &args); err != nil {
				t.Fatal(err)
			}
			foundToolArgs = args["query"] == "status"
		}
	}
	if !foundToolArgs {
		t.Fatalf("trace did not preserve tool arguments: %+v", trace.Events)
	}
}

func TestAgentApprovalHandlerRunsBeforeProtectedTool(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{ToolCalls: []providers.ToolCall{{ID: "approval-call", Name: "delete", Arguments: json.RawMessage(`{"path":"draft.md"}`)}}, Usage: providers.Usage{OutputTokens: 1}},
			{Text: "done", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	executed := false
	approvedInput := ""
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, Instructions: "Use the tool.", MaxSteps: 3, MaxOutputTokens: 20, Timeout: time.Second,
		ApproveTool: func(_ context.Context, tool Tool, input json.RawMessage) (bool, error) {
			if tool.Name != "delete" {
				t.Fatalf("approval handler got tool %q", tool.Name)
			}
			approvedInput = string(input)
			return true, nil
		},
		Tools: []Tool{{Name: "delete", RequiresApproval: true, InputSchema: json.RawMessage(`{"type":"object"}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			executed = true
			return json.RawMessage(`{"deleted":true}`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "delete the draft", nil)
	if err != nil || result.Output != "done" || !executed || approvedInput != `{"path":"draft.md"}` {
		t.Fatalf("result=%+v executed=%v approvalInput=%s err=%v", result, executed, approvedInput, err)
	}
}

func TestAgentStopsAtStepBudgetAndPersistsFailure(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{
			ToolCalls: []providers.ToolCall{{ID: "call-1", Name: "once", Arguments: json.RawMessage(`{}`)}},
			Usage:     providers.Usage{OutputTokens: 1},
		}},
	}
	traceStore, _ := NewFileTraceStore(t.TempDir())
	called := 0
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 1, MaxOutputTokens: 10,
		Timeout: time.Second, TraceStore: traceStore,
		Tools: []Tool{{Name: "once", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			called++
			return json.RawMessage(`null`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "go", nil)
	if err == nil || result.Steps != 1 || !result.Partial || called != 1 {
		t.Fatalf("expected one tool call then step exhaustion; result=%+v err=%v calls=%d", result, err, called)
	}
	trace, loadErr := LoadTrace(traceStore.Dir, result.RunID)
	if loadErr != nil || trace.Error == "" {
		t.Fatalf("expected persisted failed trace, trace=%+v err=%v", trace, loadErr)
	}
}

type waitingProvider struct{}

func (waitingProvider) Name() string { return "waiting" }

func (waitingProvider) Capabilities(string) providers.Capabilities { return providers.Capabilities{} }

func (waitingProvider) Generate(ctx context.Context, _ providers.Request) (providers.Response, error) {
	<-ctx.Done()
	return providers.Response{}, ctx.Err()
}

func TestAgentTimeoutPersistsPartialRun(t *testing.T) {
	traceStore, err := NewFileTraceStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: waitingProvider{}, MaxSteps: 2, MaxOutputTokens: 10,
		Timeout: 10 * time.Millisecond, TraceStore: traceStore,
	})
	if err != nil {
		t.Fatal(err)
	}
	result, runErr := agent.Run(context.Background(), "wait", nil)
	if runErr == nil || !result.Partial || result.Steps != 1 {
		t.Fatalf("expected timed out partial run, result=%+v err=%v", result, runErr)
	}
	trace, err := LoadTrace(traceStore.Dir, result.RunID)
	if err != nil || trace.Error == "" || !trace.Result.Partial {
		t.Fatalf("expected persisted partial trace, trace=%+v err=%v", trace, err)
	}
}

func TestAgentOutputTokenBudgetExhaustionPersistsPartialRun(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{
			ToolCalls: []providers.ToolCall{{ID: "call-1", Name: "once", Arguments: json.RawMessage(`{}`)}},
			Usage:     providers.Usage{OutputTokens: 1},
		}},
	}
	traceStore, err := NewFileTraceStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 3, MaxOutputTokens: 1,
		Timeout: time.Second, TraceStore: traceStore,
		Tools: []Tool{{Name: "once", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`null`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, runErr := agent.Run(context.Background(), "go", nil)
	if runErr == nil || !result.Partial || result.Usage.OutputTokens != 1 {
		t.Fatalf("expected output-token exhaustion with partial usage, result=%+v err=%v", result, runErr)
	}
	trace, err := LoadTrace(traceStore.Dir, result.RunID)
	if err != nil || trace.Error == "" || !trace.Result.Partial {
		t.Fatalf("expected persisted partial trace, trace=%+v err=%v", trace, err)
	}
}

func TestAgentMemoryReusesBoundedConversationHistory(t *testing.T) {
	provider := &scriptedProvider{
		responses: []providers.Response{
			{Text: "first answer", Usage: providers.Usage{OutputTokens: 1}},
			{Text: "second answer", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	memory, err := NewFileConversationStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 2, MaxOutputTokens: 8,
		Timeout: time.Second, Memory: memory, MemoryMaxMessages: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RunInThread(context.Background(), "customer-1", "first question", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := agent.RunInThread(context.Background(), "customer-1", "follow up", nil); err != nil {
		t.Fatal(err)
	}
	requests := provider.requestSnapshot()
	if len(requests) != 2 || len(requests[1].Messages) != 3 {
		t.Fatalf("expected the prior user/assistant turn in context, requests=%+v", requests)
	}
	got := requests[1].Messages
	if got[0].Role != "user" || got[0].Content != "first question" || got[1].Role != "assistant" || got[1].Content != "first answer" || got[2].Content != "follow up" {
		t.Fatalf("unexpected conversation history: %+v", got)
	}
	saved, err := memory.Load("customer-1")
	if err != nil || len(saved) != 4 {
		t.Fatalf("expected two saved turns, history=%+v err=%v", saved, err)
	}
}

func TestAgentResumeSkipsCheckpointedToolsAndRetriesInterruptedTools(t *testing.T) {
	checkpointDir := t.TempDir()
	checkpoints, err := NewFileCheckpointStore(checkpointDir)
	if err != nil {
		t.Fatal(err)
	}
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{
			ToolCalls: []providers.ToolCall{
				{ID: "fast-call", Name: "fast", Arguments: json.RawMessage(`{}`)},
				{ID: "slow-call", Name: "slow", Arguments: json.RawMessage(`{}`)},
			},
			Usage: providers.Usage{InputTokens: 4, OutputTokens: 2},
		}},
	}
	var fastCalls, slowCalls atomic.Int32
	slowStarted := make(chan struct{})
	makeAgent := func(provider providers.Provider) *Agent {
		agent, err := NewAgent(AgentConfig{
			Model: "resume-test", Provider: provider, MaxSteps: 5, MaxOutputTokens: 100,
			Timeout: 5 * time.Second, MaxParallelTools: 2, CheckpointStore: checkpoints,
			Tools: []Tool{
				{Name: "fast", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
					fastCalls.Add(1)
					return json.RawMessage(`{"ok":true}`), nil
				}},
				{Name: "slow", Execute: func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
					if slowCalls.Add(1) == 1 {
						close(slowStarted)
						<-ctx.Done()
						return nil, ctx.Err()
					}
					return json.RawMessage(`{"resumed":true}`), nil
				}},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return agent
	}
	agent := makeAgent(provider)
	ctx, cancel := context.WithCancel(context.Background())
	type runOutcome struct {
		result RunResult
		err    error
	}
	outcomes := make(chan runOutcome, 1)
	go func() {
		result, err := agent.Run(ctx, "finish both tasks", nil)
		outcomes <- runOutcome{result: result, err: err}
	}()

	var runID string
	deadline := time.After(time.Second)
	for runID == "" {
		select {
		case outcome := <-outcomes:
			cancel()
			t.Fatalf("run finished before tools started: result=%+v err=%v", outcome.result, outcome.err)
		case <-deadline:
			cancel()
			t.Fatal("timed out waiting for tool dispatch")
		default:
			// Obtain the run ID from the checkpoint created before provider I/O.
			entries, readErr := os.ReadDir(checkpointDir)
			if readErr != nil {
				t.Fatal(readErr)
			}
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".json") {
					runID = strings.TrimSuffix(entry.Name(), ".json")
					break
				}
			}
			time.Sleep(time.Millisecond)
		}
	}
	select {
	case <-slowStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("slow tool did not start")
	}

	toolDeadline := time.After(time.Second)
	for {
		checkpoint, loadErr := checkpoints.Load(runID)
		if loadErr != nil {
			cancel()
			t.Fatal(loadErr)
		}
		if _, ok := checkpoint.CompletedToolMessages["fast-call"]; ok {
			break
		}
		select {
		case <-time.After(time.Millisecond):
		case <-toolDeadline:
			cancel()
			t.Fatal("fast tool result was not checkpointed")
		}
	}
	cancel()
	first := <-outcomes
	if first.err == nil || !first.result.Partial || first.result.RunID != runID {
		t.Fatalf("expected interrupted partial run, result=%+v err=%v", first.result, first.err)
	}
	checkpoint, err := checkpoints.Load(runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(checkpoint.CompletedToolMessages) != 1 || checkpoint.CompletedToolMessages["fast-call"].ToolCallID != "fast-call" {
		t.Fatalf("checkpoint did not preserve exactly the finished tool: %+v", checkpoint.CompletedToolMessages)
	}

	resumeProvider := &scriptedProvider{
		caps:      providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{Text: "done", Usage: providers.Usage{InputTokens: 3, OutputTokens: 1}}},
	}
	resumed, err := makeAgent(resumeProvider).Resume(context.Background(), runID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.Output != "done" || resumed.RunID != runID || fastCalls.Load() != 1 || slowCalls.Load() != 2 {
		t.Fatalf("resume repeated completed work or missed unfinished work: result=%+v fast=%d slow=%d", resumed, fastCalls.Load(), slowCalls.Load())
	}
	requests := resumeProvider.requestSnapshot()
	if len(requests) != 1 || len(requests[0].Messages) < 4 || requests[0].Messages[len(requests[0].Messages)-1].Role != "tool" {
		t.Fatalf("resume request did not include the completed tool exchange: %+v", requests)
	}
	if _, err := checkpoints.Load(runID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("completed checkpoint was not removed: %v", err)
	}
}

func TestAgentDelegatesWithSharedStepBudget(t *testing.T) {
	childProvider := &scriptedProvider{responses: []providers.Response{{Text: "research result", Usage: providers.Usage{OutputTokens: 2}}}}
	child, err := NewAgent(AgentConfig{
		Name: "researcher", Model: "child-model", Provider: childProvider,
		MaxSteps: 4, MaxOutputTokens: 20, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	parentProvider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{ToolCalls: []providers.ToolCall{{ID: "delegate-1", Name: "research", Arguments: json.RawMessage(`{"input":"find facts"}`)}}, Usage: providers.Usage{OutputTokens: 1}},
			{Text: "final answer", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	parent, err := NewAgent(AgentConfig{
		Model: "parent-model", Provider: parentProvider, MaxSteps: 3,
		MaxOutputTokens: 10, MaxDelegationDepth: 1, Timeout: time.Second,
		Tools: []Tool{SubagentTool("research", "Delegate research.", child)},
	})
	if err != nil {
		t.Fatal(err)
	}
	result, err := parent.Run(context.Background(), "answer this", nil)
	if err != nil || result.Output != "final answer" {
		t.Fatalf("delegated run failed: result=%+v err=%v", result, err)
	}
	if len(childProvider.requestSnapshot()) != 1 || len(parentProvider.requestSnapshot()) != 2 {
		t.Fatal("expected one child model call and two parent model calls")
	}
	toolOutput := parentProvider.requestSnapshot()[1].Messages[2].Content
	if !strings.Contains(toolOutput, "research result") {
		t.Fatalf("parent did not receive the subagent result: %s", toolOutput)
	}
}

func TestAgentRejectsDelegatedToolWithoutDepthLimit(t *testing.T) {
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}}
	child, err := NewAgent(AgentConfig{Model: "child", Provider: provider, MaxSteps: 1, MaxOutputTokens: 1, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = NewAgent(AgentConfig{
		Model: "parent", Provider: provider, MaxSteps: 1, MaxOutputTokens: 1, Timeout: time.Second,
		Tools: []Tool{SubagentTool("child", "Child agent", child)},
	})
	if err == nil {
		t.Fatal("expected delegated tool to require a depth limit")
	}
}

func TestAgentRequiresUsageBeforeContinuingToolLoop(t *testing.T) {
	provider := &scriptedProvider{
		caps:      providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{{ToolCalls: []providers.ToolCall{{ID: "x", Name: "tool", Arguments: json.RawMessage(`{}`)}}}},
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 2, MaxOutputTokens: 10, Timeout: time.Second,
		Tools: []Tool{{Name: "tool", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`null`), nil
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Run(context.Background(), "go", nil)
	if err == nil || !strings.Contains(err.Error(), "omitted output-token usage") {
		t.Fatalf("expected missing usage error, got %v", err)
	}
}

func TestAgentRunsIndependentToolsInParallel(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{ToolCalls: []providers.ToolCall{
				{ID: "a", Name: "wait_a", Arguments: json.RawMessage(`{}`)},
				{ID: "b", Name: "wait_b", Arguments: json.RawMessage(`{}`)},
			}, Usage: providers.Usage{OutputTokens: 1}},
			{Text: "done", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	tool := func(name string) Tool {
		return Tool{Name: name, Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			entered <- struct{}{}
			<-release
			return json.RawMessage(`null`), nil
		}}
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test-model", Provider: provider, MaxSteps: 3, MaxOutputTokens: 10,
		Timeout: 2 * time.Second, MaxParallelTools: 2, Tools: []Tool{tool("wait_a"), tool("wait_b")},
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		_, runErr := agent.Run(context.Background(), "go", nil)
		finished <- runErr
	}()
	for range 2 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			close(release)
			t.Fatal("tools did not start concurrently")
		}
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func ExampleNewAgent() {
	fmt.Println("Agent.Run accepts an input and optional event callback")
	// Output: Agent.Run accepts an input and optional event callback
}
