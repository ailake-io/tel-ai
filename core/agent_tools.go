package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/tel-ai/tel/core/providers"
)

// executeTools runs one step's tool calls. When any call is waiting for a
// human decision it returns those approvals and no messages; completed calls
// stay in the checkpoint so a resume does not repeat them.
func (a *Agent) executeTools(ctx context.Context, runID string, step uint32, calls []providers.ToolCall, onEvent func(Event), checkpoint *RunCheckpoint) ([]providers.Message, []PendingApproval, error) {
	completed := make(map[string]providers.Message)
	if checkpoint != nil {
		for id, message := range checkpoint.CompletedToolMessages {
			completed[id] = message
		}
	}
	var checkpointMu sync.Mutex
	for _, call := range calls {
		if call.ID == "" {
			return nil, nil, fmt.Errorf("provider returned empty tool call ID for %q", call.Name)
		}
		if !json.Valid(call.Arguments) {
			return nil, nil, fmt.Errorf("provider returned invalid JSON arguments for tool %q", call.Name)
		}
	}
	for i := range calls {
		for j := i + 1; j < len(calls); j++ {
			if calls[i].ID == calls[j].ID {
				return nil, nil, fmt.Errorf("provider returned duplicate tool call ID %q", calls[i].ID)
			}
		}
	}
	type toolResult struct {
		message providers.Message
		pending []PendingApproval
		err     error
	}
	results := make([]toolResult, len(calls))
	semaphore := make(chan struct{}, a.config.MaxParallelTools)
	var wg sync.WaitGroup
	recordPending := func(index int, invocation providers.ToolCall) {
		if checkpoint == nil {
			results[index].err = errors.New("pending approval requires a checkpoint store")
			return
		}
		now := time.Now().UTC()
		checkpointMu.Lock()
		if checkpoint.ApprovalRequests == nil {
			checkpoint.ApprovalRequests = make(map[string]ApprovalRequest)
		}
		checkpoint.ApprovalRequests[invocation.ID] = ApprovalRequest{RequestedAt: now}
		err := a.saveCheckpoint(ctx, checkpoint)
		checkpointMu.Unlock()
		if err != nil {
			results[index].err = fmt.Errorf("persist pending approval for %s: %w", invocation.Name, err)
			return
		}
		results[index].pending = []PendingApproval{{RunID: runID, CallID: invocation.ID, Tool: invocation.Name, Arguments: invocation.Arguments, RequestedAt: now}}
	}
	for i, call := range calls {
		if onEvent != nil {
			if _, alreadyCompleted := completed[call.ID]; !alreadyCompleted {
				onEvent(Event{RunID: runID, Type: "tool.started", Step: step, Tool: call.Name, CallID: call.ID, Arguments: call.Arguments})
			}
		}
		wg.Add(1)
		go func(index int, invocation providers.ToolCall) {
			defer wg.Done()
			if previous, ok := completed[invocation.ID]; ok {
				results[index] = toolResult{message: previous}
				return
			}
			select {
			case semaphore <- struct{}{}:
			case <-ctx.Done():
				results[index].err = ctx.Err()
				return
			}
			defer func() { <-semaphore }()
			tool, known := a.tools[invocation.Name]
			var output json.RawMessage
			if !known {
				// Let the model recover from a misspelled or invented tool name
				// instead of failing the run; MaxSteps still bounds retries.
				output, _ = json.Marshal(map[string]string{"error": fmt.Sprintf("unknown tool %q; available tools: %s", invocation.Name, a.toolNames())})
			}
			preApproved := false
			if tool.RequiresApproval {
				var request ApprovalRequest
				stored := false
				if checkpoint != nil {
					checkpointMu.Lock()
					request, stored = checkpoint.ApprovalRequests[invocation.ID]
					checkpointMu.Unlock()
				}
				switch {
				case stored:
					pending, decided := a.approvalOutcome(request)
					if pending {
						results[index].pending = []PendingApproval{{RunID: runID, CallID: invocation.ID, Tool: invocation.Name, Arguments: invocation.Arguments, RequestedAt: request.RequestedAt}}
						return
					}
					output, preApproved = decided, decided == nil
				case a.config.ApproveTool == nil:
					output = toolError("approval handler is not configured")
				default:
					approved, approvalErr := a.config.ApproveTool(ctx, tool, append(json.RawMessage(nil), invocation.Arguments...))
					switch {
					case ctx.Err() != nil:
						results[index].err = ctx.Err()
						return
					case errors.Is(approvalErr, ErrApprovalPending):
						recordPending(index, invocation)
						return
					case approvalErr != nil:
						output = toolError("approval failed: " + approvalErr.Error())
					case !approved:
						output = toolError("approval denied")
					}
				}
			}
			toolCtx := ctx
			var control *runControl
			if tool.Delegates {
				var ok bool
				control, ok = ctx.Value(runControlKey{}).(*runControl)
				if !ok {
					results[index].err = errors.New("delegated tool has no shared run budget")
					return
				}
				depth := delegationDepth(ctx)
				if depth >= control.maxDepth {
					results[index].err = fmt.Errorf("maximum agent delegation depth %d reached", control.maxDepth)
					return
				}
				toolCtx = context.WithValue(ctx, delegationDepthKey{}, depth+1)
				toolCtx = WithRunID(toolCtx, ChildRunID(runID, invocation.ID))
			}
			if preApproved {
				toolCtx = context.WithValue(toolCtx, preApprovedKey{}, true)
			}
			if tool.SerializedDelegation && control != nil {
				control.delegateMu.Lock()
				defer control.delegateMu.Unlock()
			}
			if output == nil {
				var err error
				output, err = tool.Execute(toolCtx, invocation.Arguments)
				if err != nil {
					var delegated *ApprovalPendingError
					switch {
					case errors.As(err, &delegated):
						results[index].pending = delegated.Approvals
						return
					case errors.Is(err, ErrApprovalPending) && tool.RequiresApproval:
						recordPending(index, invocation)
						return
					}
					if ctx.Err() != nil {
						results[index].err = ctx.Err()
						return
					}
					output, _ = json.Marshal(map[string]string{"error": err.Error()})
				} else if !json.Valid(output) {
					output, _ = json.Marshal(string(output))
				}
			}
			message := providers.Message{Role: "tool", ToolCallID: invocation.ID, Content: truncateToolResult(output, a.config.MaxToolResultBytes)}
			if checkpoint != nil {
				checkpointMu.Lock()
				if checkpoint.CompletedToolMessages == nil {
					checkpoint.CompletedToolMessages = make(map[string]providers.Message)
				}
				checkpoint.CompletedToolMessages[invocation.ID] = message
				persistErr := a.saveCheckpoint(ctx, checkpoint)
				checkpointMu.Unlock()
				if persistErr != nil {
					results[index].err = fmt.Errorf("persist completed tool %s: %w", invocation.Name, persistErr)
					return
				}
			}
			results[index] = toolResult{message: message}
		}(i, call)
	}
	wg.Wait()
	var pending []PendingApproval
	for _, result := range results {
		if result.err != nil {
			return nil, nil, result.err
		}
		pending = append(pending, result.pending...)
	}
	messages := make([]providers.Message, 0, len(calls))
	for i, result := range results {
		if result.pending != nil {
			continue
		}
		messages = append(messages, result.message)
		if onEvent != nil {
			onEvent(Event{RunID: runID, Type: "tool.completed", Step: step, Tool: calls[i].Name, CallID: calls[i].ID, Text: result.message.Content})
		}
	}
	if len(pending) > 0 {
		return nil, pending, nil
	}
	return messages, nil, nil
}

// DefaultMaxToolResultBytes bounds a tool result when AgentConfig leaves it unset.
const DefaultMaxToolResultBytes = 32 << 10

// truncateToolResult keeps oversized results valid JSON and tells the model
// how much was cut, so it can ask for a narrower query instead of guessing.
func truncateToolResult(output []byte, limit uint32) string {
	if limit == 0 || len(output) <= int(limit) {
		return string(output)
	}
	cut := int(limit)
	for cut > 0 && !utf8.RuneStart(output[cut]) {
		cut--
	}
	encoded, _ := json.Marshal(map[string]any{
		"truncated":     true,
		"omitted_bytes": len(output) - cut,
		"content":       string(output[:cut]),
		"hint":          "result too large; request a narrower or paginated result",
	})
	return string(encoded)
}

const elidedToolResultPrefix = `{"elided":true`

// elideOldToolResults replaces the oldest tool results with a stub until the
// transcript fits maxTokens. Results after the last assistant turn are never
// touched. Elision only grows, so the cached prompt prefix changes only when
// the budget is crossed.
// ponytail: bytes/4 token estimate; use the provider tokenizer if it misleads.
func elideOldToolResults(messages []providers.Message, maxTokens uint32) {
	if maxTokens == 0 {
		return
	}
	size, lastAssistant := 0, -1
	for i, message := range messages {
		size += len(message.Content)
		for _, call := range message.ToolCalls {
			size += len(call.Arguments)
		}
		if message.Role == "assistant" {
			lastAssistant = i
		}
	}
	budget := int(maxTokens) * 4
	for i := 0; i < lastAssistant && size > budget; i++ {
		message := &messages[i]
		if message.Role != "tool" || strings.HasPrefix(message.Content, elidedToolResultPrefix) {
			continue
		}
		stub := fmt.Sprintf(`%s,"original_bytes":%d,"note":"older result removed to save context; call the tool again if needed"}`, elidedToolResultPrefix, len(message.Content))
		if len(stub) >= len(message.Content) {
			continue
		}
		size -= len(message.Content) - len(stub)
		message.Content = stub
	}
}

// structuredOutputProblem returns why text does not satisfy the output
// schema, or "" when it does. Providers enforce the schema natively; this
// catches what still slips through: invalid JSON and missing required keys.
// ponytail: top-level type/required only; add a JSON Schema validator if
// nested violations show up in practice.
func structuredOutputProblem(text string, schema json.RawMessage) string {
	if !json.Valid([]byte(text)) {
		return "the reply is not valid JSON"
	}
	var spec struct {
		Type     string   `json:"type"`
		Required []string `json:"required"`
	}
	if json.Unmarshal(schema, &spec) != nil || spec.Type != "object" {
		return ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal([]byte(text), &object) != nil {
		return "the reply must be a JSON object"
	}
	var missing []string
	for _, key := range spec.Required {
		if _, ok := object[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return "missing required field(s): " + strings.Join(missing, ", ")
	}
	return ""
}

func (a *Agent) toolNames() string {
	names := make([]string, 0, len(a.tools))
	for name := range a.tools {
		names = append(names, name)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}
