package tel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
)

type runControlKey struct{}
type delegationDepthKey struct{}

type runControl struct {
	mu              sync.Mutex
	delegateMu      sync.Mutex
	maxDepth        uint32
	maxSteps        uint32
	maxOutputTokens uint32
	steps           uint32
	inputTokens     uint32
	outputTokens    uint32
}

func (c *runControl) restore(steps, inputTokens, outputTokens uint32) {
	c.mu.Lock()
	c.steps = steps
	c.inputTokens = inputTokens
	c.outputTokens = outputTokens
	c.mu.Unlock()
}

func delegationDepth(ctx context.Context) uint32 {
	depth, _ := ctx.Value(delegationDepthKey{}).(uint32)
	return depth
}

func (c *runControl) consumeStep() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.steps >= c.maxSteps {
		return fmt.Errorf("shared agent step budget exhausted: used %d, maximum is %d", c.steps, c.maxSteps)
	}
	c.steps++
	return nil
}

func (c *runControl) consumeUsage(inputTokens, outputTokens uint32) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inputTokens += inputTokens
	c.outputTokens += outputTokens
	if c.outputTokens > c.maxOutputTokens {
		return fmt.Errorf("shared agent output-token budget exhausted: used %d, maximum is %d", c.outputTokens, c.maxOutputTokens)
	}
	return nil
}

func (c *runControl) remaining() (uint32, uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	steps, tokens := uint32(0), uint32(0)
	if c.steps < c.maxSteps {
		steps = c.maxSteps - c.steps
	}
	if c.outputTokens < c.maxOutputTokens {
		tokens = c.maxOutputTokens - c.outputTokens
	}
	return steps, tokens
}

func (c *runControl) totals() (uint32, uint32, uint32) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.steps, c.inputTokens, c.outputTokens
}

// DelegationDepth reports the current depth for an SDK tool invocation.
func DelegationDepth(ctx context.Context) uint32 { return delegationDepth(ctx) }

// DelegationLimit reports the maximum nested-agent depth for this run.
func DelegationLimit(ctx context.Context) (uint32, bool) {
	control, ok := ctx.Value(runControlKey{}).(*runControl)
	if !ok {
		return 0, false
	}
	return control.maxDepth, true
}

// RemainingAgentBudget returns global steps and output tokens still available.
func RemainingAgentBudget(ctx context.Context) (steps, outputTokens uint32, ok bool) {
	control, ok := ctx.Value(runControlKey{}).(*runControl)
	if !ok {
		return 0, 0, false
	}
	steps, outputTokens = control.remaining()
	return steps, outputTokens, true
}

// AccountDelegatedUsage adds a child process's usage to its parent run budget.
func AccountDelegatedUsage(ctx context.Context, steps, inputTokens, outputTokens uint32) error {
	control, ok := ctx.Value(runControlKey{}).(*runControl)
	if !ok {
		return errors.New("delegated run has no shared budget")
	}
	control.mu.Lock()
	defer control.mu.Unlock()
	if control.steps > control.maxSteps || steps > control.maxSteps-control.steps {
		return fmt.Errorf("shared agent step budget exhausted: used %d, maximum is %d", control.steps+steps, control.maxSteps)
	}
	control.steps += steps
	control.inputTokens += inputTokens
	control.outputTokens += outputTokens
	if control.outputTokens > control.maxOutputTokens {
		return fmt.Errorf("shared agent output-token budget exhausted: used %d, maximum is %d", control.outputTokens, control.maxOutputTokens)
	}
	return nil
}

// WithDelegationDepth marks a run started by an SDK subagent callback.
func WithDelegationDepth(ctx context.Context, depth uint32) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, delegationDepthKey{}, depth)
}

type subagentInput struct {
	Input string `json:"input"`
}

// SubagentTool exposes another Agent as one typed parent tool. The parent run
// shares its step, output-token, timeout, and delegation-depth limits.
func SubagentTool(name, description string, agent *Agent) Tool {
	schema := json.RawMessage(`{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}`)
	return Tool{
		Name: name, Description: description, InputSchema: schema, Delegates: true,
		Execute: func(ctx context.Context, arguments json.RawMessage) (json.RawMessage, error) {
			if agent == nil {
				return nil, errors.New("subagent is nil")
			}
			var request subagentInput
			if err := json.Unmarshal(arguments, &request); err != nil {
				return nil, fmt.Errorf("decode subagent input: %w", err)
			}
			_, ok := ctx.Value(runControlKey{}).(*runControl)
			if !ok {
				return nil, errors.New("subagent has no shared run budget")
			}
			result, err := runOrResumeChild(ctx, agent, request.Input)
			if err != nil {
				return nil, err
			}
			if result.StopReason == StopAwaitingApproval {
				return nil, &ApprovalPendingError{Approvals: result.PendingApprovals}
			}
			return json.Marshal(result)
		},
	}
}

// runOrResumeChild resumes a child run paused for approval, or starts it with
// the deterministic child run ID supplied by the parent.
func runOrResumeChild(ctx context.Context, agent *Agent, input string) (RunResult, error) {
	childID := contextRunID(ctx)
	if childID != "" && agent.config.CheckpointStore != nil {
		_, err := agent.config.CheckpointStore.Load(childID)
		switch {
		case err == nil:
			return agent.Resume(ctx, childID, nil)
		case !errors.Is(err, os.ErrNotExist) && !errors.Is(err, sql.ErrNoRows):
			return RunResult{}, fmt.Errorf("load subagent checkpoint: %w", err)
		}
	}
	return agent.Run(ctx, input, nil)
}
