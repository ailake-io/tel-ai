package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/tel-ai/tel/core/providers"
)

func (a *Agent) executeTools(ctx context.Context, runID string, step uint32, calls []providers.ToolCall, onEvent func(Event), checkpoint *RunCheckpoint) ([]providers.Message, error) {
	completed := make(map[string]providers.Message)
	if checkpoint != nil {
		for id, message := range checkpoint.CompletedToolMessages {
			completed[id] = message
		}
	}
	var checkpointMu sync.Mutex
	for _, call := range calls {
		if _, ok := a.tools[call.Name]; !ok {
			return nil, fmt.Errorf("provider requested unknown tool %q", call.Name)
		}
		if call.ID == "" {
			return nil, fmt.Errorf("provider returned empty tool call ID for %q", call.Name)
		}
		if !json.Valid(call.Arguments) {
			return nil, fmt.Errorf("provider returned invalid JSON arguments for tool %q", call.Name)
		}
	}
	for i := range calls {
		for j := i + 1; j < len(calls); j++ {
			if calls[i].ID == calls[j].ID {
				return nil, fmt.Errorf("provider returned duplicate tool call ID %q", calls[i].ID)
			}
		}
	}
	type toolResult struct {
		message providers.Message
		err     error
	}
	results := make([]toolResult, len(calls))
	semaphore := make(chan struct{}, a.config.MaxParallelTools)
	var wg sync.WaitGroup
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
			tool := a.tools[invocation.Name]
			var output json.RawMessage
			if tool.RequiresApproval {
				if a.config.ApproveTool == nil {
					output, _ = json.Marshal(map[string]string{"error": "approval handler is not configured"})
				} else {
					approved, approvalErr := a.config.ApproveTool(ctx, tool, append(json.RawMessage(nil), invocation.Arguments...))
					switch {
					case ctx.Err() != nil:
						results[index].err = ctx.Err()
						return
					case approvalErr != nil:
						output, _ = json.Marshal(map[string]string{"error": "approval failed: " + approvalErr.Error()})
					case !approved:
						output, _ = json.Marshal(map[string]string{"error": "approval denied"})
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
			}
			if tool.SerializedDelegation && control != nil {
				control.delegateMu.Lock()
				defer control.delegateMu.Unlock()
			}
			if output == nil {
				var err error
				output, err = tool.Execute(toolCtx, invocation.Arguments)
				if err != nil {
					if ctx.Err() != nil {
						results[index].err = ctx.Err()
						return
					}
					output, _ = json.Marshal(map[string]string{"error": err.Error()})
				} else if !json.Valid(output) {
					output, _ = json.Marshal(string(output))
				}
			}
			message := providers.Message{Role: "tool", ToolCallID: invocation.ID, Content: string(output)}
			if checkpoint != nil {
				checkpointMu.Lock()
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
	messages := make([]providers.Message, len(calls))
	for i, result := range results {
		if result.err != nil {
			return nil, result.err
		}
		messages[i] = result.message
		if onEvent != nil {
			onEvent(Event{RunID: runID, Type: "tool.completed", Step: step, Tool: calls[i].Name, CallID: calls[i].ID, Text: result.message.Content})
		}
	}
	return messages, nil
}
