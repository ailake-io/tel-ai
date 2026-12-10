// Package tel exposes the in-process Go API for building and running agents.
package tel

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/tel-ai/tel/core/internal/budget"
	"github.com/tel-ai/tel/core/providers"
)

var ErrInvalidAgent = errors.New("invalid agent configuration")

type Tool struct {
	Name                 string
	Description          string
	InputSchema          json.RawMessage
	Execute              func(context.Context, json.RawMessage) (json.RawMessage, error)
	SandboxModule        []byte
	SandboxConfig        WASMSandboxConfig
	Delegates            bool
	SerializedDelegation bool
	RequiresApproval     bool
}

// ToolSequenceStep describes one tool call executed by the Engine before it
// asks the model to answer. Argument objects may use {"$ref":"input"},
// {"$ref":"steps.N.output"}, or {"$ref":"steps.N.output_text"} values.
type ToolSequenceStep struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
}

type ToolApprovalFunc func(context.Context, Tool, json.RawMessage) (bool, error)

type AgentConfig struct {
	Name              string
	Model             string
	Provider          providers.Provider
	FallbackProviders []providers.Provider
	Fallbacks         []providers.FallbackConfig
	RetryPolicy       providers.RetryPolicy
	Instructions      string
	Tools             []Tool
	RequiredTools     []string
	ToolSequence      []ToolSequenceStep
	Skills            []Skill
	OutputSchema      json.RawMessage
	MaxSteps          uint32
	MaxOutputTokens   uint32
	Timeout           time.Duration
	MaxParallelTools  uint32
	// MaxToolResultBytes caps each tool result kept in the transcript, which
	// is resent on every later step. Zero means DefaultMaxToolResultBytes.
	MaxToolResultBytes uint32
	// MaxContextTokens, when set, bounds the estimated transcript size sent
	// per step (about 4 bytes per token). Over the bound, the oldest tool
	// results are replaced by a short stub; the latest results stay intact.
	MaxContextTokens   uint32
	MaxDelegationDepth uint32
	Temperature        *float64
	Stream             bool
	TraceStore         TraceStore
	CheckpointStore    CheckpointStore
	Memory             ConversationStore
	MemoryMaxMessages  uint32
	ApproveTool        ToolApprovalFunc
	// ApprovalTimeout expires undecided pending approvals; zero waits forever.
	ApprovalTimeout time.Duration
}

type Agent struct {
	config AgentConfig
	tools  map[string]Tool
}

type RunResult struct {
	RunID      string          `json:"run_id"`
	Output     string          `json:"output"`
	Steps      uint32          `json:"steps"`
	Usage      providers.Usage `json:"usage"`
	Partial    bool            `json:"partial,omitempty"`
	StopReason string          `json:"stop_reason,omitempty"`
	// PendingApprovals is set when StopReason is StopAwaitingApproval.
	PendingApprovals []PendingApproval `json:"pending_approvals,omitempty"`
}

type Event struct {
	RunID     string          `json:"run_id"`
	Type      string          `json:"type"`
	Timestamp time.Time       `json:"timestamp,omitempty"`
	Step      uint32          `json:"step,omitempty"`
	Text      string          `json:"text,omitempty"`
	Tool      string          `json:"tool,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	Usage     providers.Usage `json:"usage,omitempty"`
	Error     string          `json:"error,omitempty"`
}

func NewAgent(config AgentConfig) (*Agent, error) {
	if config.Provider == nil || config.Model == "" || config.MaxSteps == 0 || config.MaxOutputTokens == 0 || config.Timeout <= 0 {
		return nil, fmt.Errorf("%w: provider, model, max steps, output-token limit, and timeout are required", ErrInvalidAgent)
	}
	if config.MaxToolResultBytes == 0 {
		config.MaxToolResultBytes = DefaultMaxToolResultBytes
	}
	if len(config.FallbackProviders) > 0 || len(config.Fallbacks) > 0 {
		fallbacks := append([]providers.FallbackConfig(nil), config.Fallbacks...)
		for _, provider := range config.FallbackProviders {
			fallbacks = append(fallbacks, providers.FallbackConfig{Provider: provider})
		}
		provider, err := providers.WithFallbackModels(config.Provider, fallbacks...)
		if err != nil {
			return nil, fmt.Errorf("configure provider fallback: %w", err)
		}
		config.Provider = provider
	}
	if config.RetryPolicy.MaxAttempts > 1 {
		provider, err := providers.WithRetry(config.Provider, config.RetryPolicy)
		if err != nil {
			return nil, fmt.Errorf("configure provider retries: %w", err)
		}
		config.Provider = provider
	}
	if len(config.Skills) > 0 {
		skillTool, err := newSkillTool(config.Skills)
		if err != nil {
			return nil, fmt.Errorf("configure skills: %w", err)
		}
		config.Tools = append(config.Tools, skillTool)
		var catalog strings.Builder
		catalog.WriteString("\n\nAvailable skills (activate only when relevant using activate_skill):")
		for _, skill := range config.Skills {
			fmt.Fprintf(&catalog, "\n- %s: %s", skill.Name, skill.Description)
		}
		config.Instructions += catalog.String()
	}
	if len(config.OutputSchema) > 0 && !config.Provider.Capabilities(config.Model).StructuredOutput {
		return nil, fmt.Errorf("%w: provider does not declare structured-output support", ErrInvalidAgent)
	}
	if len(config.Tools) > 0 && !config.Provider.Capabilities(config.Model).ToolCalling {
		return nil, fmt.Errorf("%w: provider does not declare tool-calling support", ErrInvalidAgent)
	}
	if config.Stream && !config.Provider.Capabilities(config.Model).Streaming {
		return nil, fmt.Errorf("%w: provider does not declare streaming support", ErrInvalidAgent)
	}
	if config.MaxParallelTools == 0 {
		config.MaxParallelTools = 8
	}
	tools := make(map[string]Tool, len(config.Tools))
	for index := range config.Tools {
		tool := &config.Tools[index]
		if len(tool.SandboxModule) > 0 {
			if tool.Execute != nil {
				return nil, fmt.Errorf("%w: tool %q cannot define both Execute and a sandbox module", ErrInvalidAgent, tool.Name)
			}
			if len(tool.SandboxModule) > maxWASMModuleBytes {
				return nil, fmt.Errorf("%w: WASM tool %q exceeds the %d MiB module limit", ErrInvalidAgent, tool.Name, maxWASMModuleBytes>>20)
			}
			if err := normalizeWASMSandboxConfig(&tool.SandboxConfig); err != nil {
				return nil, fmt.Errorf("%w: tool %q: %v", ErrInvalidAgent, tool.Name, err)
			}
			moduleBytes := append([]byte(nil), tool.SandboxModule...)
			sandboxConfig := tool.SandboxConfig
			tool.Execute = func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
				return executeWASMTool(ctx, moduleBytes, input, sandboxConfig)
			}
		}
		if tool.Name == "" || tool.Execute == nil {
			return nil, fmt.Errorf("%w: each tool needs a name and executor", ErrInvalidAgent)
		}
		if _, exists := tools[tool.Name]; exists {
			return nil, fmt.Errorf("%w: duplicate tool %q", ErrInvalidAgent, tool.Name)
		}
		if tool.Delegates && config.MaxDelegationDepth == 0 {
			return nil, fmt.Errorf("%w: delegated tools require max delegation depth", ErrInvalidAgent)
		}
		tools[tool.Name] = *tool
	}
	seenRequired := make(map[string]struct{}, len(config.RequiredTools))
	for _, name := range config.RequiredTools {
		if _, ok := tools[name]; !ok {
			return nil, fmt.Errorf("%w: required tool %q is not configured", ErrInvalidAgent, name)
		}
		if _, duplicate := seenRequired[name]; duplicate {
			return nil, fmt.Errorf("%w: required tool %q is listed more than once", ErrInvalidAgent, name)
		}
		seenRequired[name] = struct{}{}
	}
	if len(config.RequiredTools) > 0 {
		config.Instructions += "\n\nTool policy: you must call each required tool at least once before answering: " + strings.Join(config.RequiredTools, ", ") + ". If you have not called them yet, call the missing tools now instead of answering."
	}
	if len(config.ToolSequence) >= int(config.MaxSteps) {
		return nil, fmt.Errorf("%w: tool sequence must leave at least one model step", ErrInvalidAgent)
	}
	for index, step := range config.ToolSequence {
		if _, ok := tools[step.Tool]; !ok {
			return nil, fmt.Errorf("%w: tool sequence step %d references unknown tool %q", ErrInvalidAgent, index, step.Tool)
		}
		if !json.Valid(step.Arguments) {
			return nil, fmt.Errorf("%w: tool sequence step %d has invalid JSON arguments", ErrInvalidAgent, index)
		}
		var args map[string]any
		if err := json.Unmarshal(step.Arguments, &args); err != nil || args == nil {
			return nil, fmt.Errorf("%w: tool sequence step %d arguments must be a JSON object", ErrInvalidAgent, index)
		}
	}
	return &Agent{config: config, tools: tools}, nil
}

// Run executes one bounded agent turn sequence. Tool calls in a single model
// response run concurrently, and their results are added to history in order.
func (a *Agent) Run(ctx context.Context, input string, onEvent func(Event)) (RunResult, error) {
	return a.RunWithHistory(ctx, input, nil, onEvent)
}

// RunInThread keeps a bounded user/assistant history for the supplied thread.
// Pass an empty thread ID to run without reading or writing conversation memory.
func (a *Agent) RunInThread(ctx context.Context, threadID, input string, onEvent func(Event)) (RunResult, error) {
	var history []ConversationMessage
	if threadID != "" && a.config.Memory != nil {
		var err error
		history, err = a.config.Memory.Load(threadID)
		if err != nil {
			return RunResult{}, fmt.Errorf("load conversation memory: %w", err)
		}
	}
	return a.runWithHistory(ctx, threadID, input, history, onEvent)
}

// RunWithHistory runs with caller-managed conversation history. It is intended
// for language SDKs that persist threads in their own process.
func (a *Agent) RunWithHistory(ctx context.Context, input string, history []ConversationMessage, onEvent func(Event)) (RunResult, error) {
	return a.runWithHistory(ctx, "", input, history, onEvent)
}

// RunWithThreadHistory runs with caller-managed conversation history while
// associating any checkpoints with threadID.
func (a *Agent) RunWithThreadHistory(ctx context.Context, threadID, input string, history []ConversationMessage, onEvent func(Event)) (RunResult, error) {
	return a.runWithHistory(ctx, threadID, input, history, onEvent)
}

// Resume continues a saved run using the current agent configuration. Calls
// whose results were checkpointed are reused; unfinished calls may run again.
func (a *Agent) Resume(ctx context.Context, runID string, onEvent func(Event)) (RunResult, error) {
	if a.config.CheckpointStore == nil {
		return RunResult{}, errors.New("agent has no checkpoint store configured")
	}
	if claimer, ok := a.config.CheckpointStore.(CheckpointClaimer); ok {
		release, err := claimer.Claim(runID)
		if err != nil {
			return RunResult{}, fmt.Errorf("claim run checkpoint: %w", err)
		}
		defer release()
	}
	checkpoint, err := a.config.CheckpointStore.Load(runID)
	if err != nil {
		return RunResult{}, fmt.Errorf("load run checkpoint: %w", err)
	}
	checkpoint.mu = &sync.Mutex{}
	checkpoint.persisted = true
	if checkpoint.RunID != runID || !validCheckpointFingerprint(checkpoint.AgentFingerprint) {
		return RunResult{}, errors.New("invalid run checkpoint metadata")
	}
	fingerprint := a.fingerprint()
	if checkpoint.AgentFingerprint != fingerprint {
		return RunResult{}, errors.New("cannot resume run: agent configuration changed")
	}
	if checkpoint.Model != a.config.Model || checkpoint.Provider != a.config.Provider.Name() {
		return RunResult{}, errors.New("cannot resume run: provider or model changed")
	}
	return a.runCheckpointed(ctx, checkpoint.ThreadID, checkpoint.Input, checkpoint.History, &checkpoint, onEvent)
}

func (a *Agent) runWithHistory(ctx context.Context, threadID, input string, history []ConversationMessage, onEvent func(Event)) (RunResult, error) {
	return a.runCheckpointed(ctx, threadID, input, history, nil, onEvent)
}

func (a *Agent) runCheckpointed(ctx context.Context, threadID, input string, history []ConversationMessage, checkpoint *RunCheckpoint, onEvent func(Event)) (RunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	control, nested := ctx.Value(runControlKey{}).(*runControl)
	if !nested && a.config.MaxDelegationDepth > 0 {
		control = &runControl{maxDepth: a.config.MaxDelegationDepth, maxSteps: a.config.MaxSteps, maxOutputTokens: a.config.MaxOutputTokens}
		ctx = context.WithValue(ctx, runControlKey{}, control)
	}
	if checkpoint != nil && control != nil && !nested {
		control.restore(checkpoint.ControlSteps, checkpoint.ControlInputTokens, checkpoint.ControlOutputTokens)
	}
	depth := delegationDepth(ctx)
	if control != nil && depth > control.maxDepth {
		return RunResult{}, fmt.Errorf("agent delegation depth %d exceeds maximum %d", depth, control.maxDepth)
	}
	baseSteps, baseInputTokens, baseOutputTokens := uint32(0), uint32(0), uint32(0)
	if control != nil && (checkpoint == nil || nested) {
		baseSteps, baseInputTokens, baseOutputTokens = control.totals()
	}
	maxMessages := a.config.MemoryMaxMessages
	if maxMessages == 0 {
		maxMessages = 20
	}
	if uint32(len(history)) > maxMessages {
		history = history[len(history)-int(maxMessages):]
	}
	runID := ""
	if checkpoint == nil {
		runID = contextRunID(ctx)
		if runID == "" {
			var err error
			runID, err = newRunID()
			if err != nil {
				return RunResult{}, fmt.Errorf("create run ID: %w", err)
			}
		}
		if a.config.CheckpointStore != nil {
			checkpoint = &RunCheckpoint{
				RunID: runID, AgentFingerprint: a.fingerprint(), Model: a.config.Model,
				Provider: a.config.Provider.Name(), ThreadID: threadID, Input: input, History: append([]ConversationMessage(nil), history...),
				Messages:              initialMessages(a.config.Instructions, history, input),
				CompletedToolMessages: make(map[string]providers.Message), StartedAt: time.Now().UTC(),
				mu: &sync.Mutex{},
			}
		}
	} else {
		runID = checkpoint.RunID
	}
	ctx = WithRunID(ctx, "")
	started := time.Now().UTC()
	if checkpoint != nil && !checkpoint.StartedAt.IsZero() {
		started = checkpoint.StartedAt
	}
	trace := Trace{
		RunID: runID, AgentName: a.config.Name, Model: a.config.Model,
		Provider: a.config.Provider.Name(), Instructions: a.config.Instructions,
		Input: input, StartedAt: started, MaxSteps: a.config.MaxSteps,
		MaxOutputTokens: a.config.MaxOutputTokens, TimeoutNanos: int64(a.config.Timeout),
		OutputSchema: append(json.RawMessage(nil), a.config.OutputSchema...),
	}
	if checkpoint != nil {
		trace.Events = append(trace.Events, checkpoint.Events...)
	}
	for _, tool := range a.config.Tools {
		trace.Tools = append(trace.Tools, TraceTool{
			Name: tool.Name, Description: tool.Description,
			InputSchema: append(json.RawMessage(nil), tool.InputSchema...),
		})
	}
	var eventMu sync.Mutex
	emit := func(event Event) {
		if event.Timestamp.IsZero() {
			event.Timestamp = time.Now().UTC()
		}
		eventMu.Lock()
		trace.Events = append(trace.Events, event)
		if checkpoint != nil {
			checkpoint.mu.Lock()
			checkpoint.Events = append(checkpoint.Events, event)
			checkpoint.mu.Unlock()
		}
		eventMu.Unlock()
		if onEvent != nil {
			onEvent(event)
		}
	}
	if checkpoint == nil {
		emit(Event{RunID: runID, Type: "run.started"})
	} else if len(checkpoint.Events) == 0 {
		emit(Event{RunID: runID, Type: "run.started"})
	} else if checkpoint != nil {
		emit(Event{RunID: runID, Type: "run.resumed"})
	}
	result, runErr := a.run(ctx, input, history, runID, emit, checkpoint)
	if control != nil {
		totalSteps, totalInputTokens, totalOutputTokens := control.totals()
		result.Steps = totalSteps - baseSteps
		// ponytail: cache tokens cover this agent only, not delegated children.
		result.Usage = providers.Usage{
			InputTokens: totalInputTokens - baseInputTokens, OutputTokens: totalOutputTokens - baseOutputTokens,
			CacheReadTokens: result.Usage.CacheReadTokens, CacheWriteTokens: result.Usage.CacheWriteTokens,
		}
	}
	paused := runErr == nil && result.StopReason == StopAwaitingApproval
	if runErr == nil && !paused && threadID != "" && a.config.Memory != nil {
		history = append(history, ConversationMessage{Role: "user", Content: input}, ConversationMessage{Role: "assistant", Content: result.Output})
		maxMessages := a.config.MemoryMaxMessages
		if maxMessages == 0 {
			maxMessages = 20
		}
		if uint32(len(history)) > maxMessages {
			history = history[len(history)-int(maxMessages):]
		}
		if saveErr := a.config.Memory.Save(threadID, history); saveErr != nil {
			runErr = fmt.Errorf("save conversation memory: %w", saveErr)
		}
	}
	trace.FinishedAt = time.Now().UTC()
	trace.Result = result
	if runErr != nil {
		trace.Error = runErr.Error()
	}
	if a.config.TraceStore != nil {
		if saveErr := a.config.TraceStore.Save(trace); saveErr != nil {
			if runErr == nil {
				runErr = fmt.Errorf("save run trace: %w", saveErr)
			} else {
				runErr = errors.Join(runErr, fmt.Errorf("save run trace: %w", saveErr))
			}
		}
	}
	if runErr == nil && !paused && checkpoint != nil {
		if err := a.config.CheckpointStore.Delete(runID); err != nil {
			runErr = fmt.Errorf("delete completed run checkpoint: %w", err)
		}
	}
	return result, runErr
}

func (a *Agent) run(ctx context.Context, input string, history []ConversationMessage, runID string, onEvent func(Event), checkpoint *RunCheckpoint) (RunResult, error) {
	var err error
	result := RunResult{RunID: runID}
	initialSteps := uint32(0)
	if checkpoint != nil {
		result.Steps = checkpoint.Steps
		result.Usage = checkpoint.Usage
		initialSteps = checkpoint.Steps
	}
	requiredToolsCalled := make(map[string]bool, len(a.config.RequiredTools))
	if checkpoint != nil {
		for _, event := range checkpoint.Events {
			if event.Type == "tool.completed" {
				requiredToolsCalled[event.Tool] = true
			}
		}
	}
	if checkpoint != nil && checkpoint.ToolSequenceProgress > uint32(len(a.config.ToolSequence)) {
		return a.fail(result, onEvent, errors.New("run checkpoint tool-sequence progress exceeds the configured plan"))
	}
	markRequiredTools := func(calls []providers.ToolCall) {
		for _, call := range calls {
			requiredToolsCalled[call.Name] = true
		}
	}
	missingRequiredTools := func() []string {
		missing := make([]string, 0, len(a.config.RequiredTools))
		for _, name := range a.config.RequiredTools {
			if !requiredToolsCalled[name] {
				missing = append(missing, name)
			}
		}
		return missing
	}
	noProgressRetries := 0
	if initialSteps >= a.config.MaxSteps && (checkpoint == nil || len(checkpoint.PendingToolCalls) == 0) {
		return a.fail(result, onEvent, fmt.Errorf("run step budget exhausted: used %d, maximum is %d", initialSteps, a.config.MaxSteps))
	}
	remainingSteps := a.config.MaxSteps - initialSteps
	if remainingSteps == 0 {
		remainingSteps = 1 // allow pending tools to settle, then the loop enforces the total limit
	}
	budgeted, err := budget.New(ctx, budget.Limits{MaxSteps: remainingSteps, Timeout: a.config.Timeout})
	if err != nil {
		return result, err
	}
	defer budgeted.Close()
	messages := initialMessages(a.config.Instructions, history, input)
	outputBudgetRemaining := a.config.MaxOutputTokens
	if checkpoint != nil {
		if len(checkpoint.Messages) == 0 {
			return a.fail(result, onEvent, errors.New("run checkpoint has no messages"))
		}
		messages = append([]providers.Message(nil), checkpoint.Messages...)
		if checkpoint.Usage.OutputTokens > a.config.MaxOutputTokens {
			return a.fail(result, onEvent, errors.New("run checkpoint already exceeds the configured output-token limit"))
		}
		outputBudgetRemaining -= checkpoint.Usage.OutputTokens
		if control, ok := budgeted.Context().Value(runControlKey{}).(*runControl); ok {
			_, _, usedOutput := control.totals()
			if usedOutput > 0 {
				if usedOutput > a.config.MaxOutputTokens {
					return a.fail(result, onEvent, errors.New("run checkpoint exceeds the shared output-token limit"))
				}
				outputBudgetRemaining = a.config.MaxOutputTokens - usedOutput
			}
		}
		if !checkpoint.persisted {
			if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
				return a.fail(result, onEvent, fmt.Errorf("persist run checkpoint: %w", err))
			}
		}
	}
	providerTools := make([]providers.Tool, len(a.config.Tools))
	plannedTools := make(map[string]struct{}, len(a.config.ToolSequence))
	for _, step := range a.config.ToolSequence {
		plannedTools[step.Tool] = struct{}{}
	}
	providerTools = providerTools[:0]
	for _, tool := range a.config.Tools {
		if _, planned := plannedTools[tool.Name]; planned {
			continue
		}
		providerTools = append(providerTools, providers.Tool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	pause := func(pending []PendingApproval) (RunResult, error) {
		result.StopReason = StopAwaitingApproval
		result.Partial = true
		result.PendingApprovals = pending
		if onEvent != nil {
			for _, approval := range pending {
				onEvent(Event{RunID: approval.RunID, Type: "tool.approval_requested", Step: result.Steps, Tool: approval.Tool, CallID: approval.CallID, Arguments: approval.Arguments})
			}
		}
		if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
			return a.fail(result, onEvent, fmt.Errorf("persist paused run: %w", err))
		}
		return result, nil
	}
	if checkpoint != nil && len(checkpoint.PendingToolCalls) > 0 {
		toolMessages, pending, err := a.executeTools(budgeted.Context(), runID, result.Steps, checkpoint.PendingToolCalls, onEvent, checkpoint)
		if err != nil {
			return a.fail(result, onEvent, err)
		}
		if len(pending) > 0 {
			return pause(pending)
		}
		markRequiredTools(checkpoint.PendingToolCalls)
		messages = append(messages, toolMessages...)
		checkpoint.Messages = append([]providers.Message(nil), messages...)
		checkpoint.PendingToolCalls = nil
		checkpoint.CompletedToolMessages = nil
		checkpoint.ApprovalRequests = nil
		if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
			return a.fail(result, onEvent, fmt.Errorf("persist resumed tool results: %w", err))
		}
	}
	structuredRetries := 0
	sequenceProgress := uint32(0)
	var sequenceOutputs []json.RawMessage
	if checkpoint != nil {
		sequenceProgress = checkpoint.ToolSequenceProgress
		sequenceOutputs = append(sequenceOutputs, checkpoint.ToolSequenceOutputs...)
		if len(sequenceOutputs) != int(sequenceProgress) {
			return a.fail(result, onEvent, errors.New("run checkpoint has inconsistent tool-sequence results"))
		}
	}
	if sequenceProgress < uint32(len(a.config.ToolSequence)) && outputBudgetRemaining == 0 {
		return a.fail(result, onEvent, errors.New("run output-token budget exhausted before tool sequence completed"))
	}
	for sequenceProgress < uint32(len(a.config.ToolSequence)) {
		index := sequenceProgress
		planStep := a.config.ToolSequence[index]
		arguments, err := resolveToolSequenceArguments(planStep.Arguments, input, sequenceOutputs)
		if err != nil {
			return a.fail(result, onEvent, fmt.Errorf("resolve tool sequence step %d arguments: %w", index, err))
		}
		callID := fmt.Sprintf("tel-sequence-%d", index)
		call := providers.ToolCall{ID: callID, Name: planStep.Tool, Arguments: arguments}
		alreadyCompleted, awaiting := false, false
		if checkpoint != nil {
			_, alreadyCompleted = checkpoint.CompletedToolMessages[callID]
			// A step paused for approval was already consumed and counted.
			_, awaiting = checkpoint.ApprovalRequests[callID]
		}
		if !alreadyCompleted && !awaiting {
			if result.Steps >= a.config.MaxSteps {
				return a.fail(result, onEvent, fmt.Errorf("tool sequence exhausted the step budget: used %d, maximum %d", result.Steps, a.config.MaxSteps))
			}
			if err := budgeted.ConsumeStep(); err != nil {
				return a.fail(result, onEvent, err)
			}
			if control, ok := budgeted.Context().Value(runControlKey{}).(*runControl); ok {
				if err := control.consumeStep(); err != nil {
					return a.fail(result, onEvent, err)
				}
			}
		}
		if !awaiting {
			result.Steps++
		}
		messages = append(messages, providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{call}})
		toolMessages, pending, err := a.executeTools(budgeted.Context(), runID, result.Steps, []providers.ToolCall{call}, onEvent, checkpoint)
		if err != nil {
			return a.fail(result, onEvent, fmt.Errorf("execute tool sequence step %d: %w", index, err))
		}
		if len(pending) > 0 {
			if checkpoint != nil {
				checkpoint.Steps = result.Steps
			}
			return pause(pending)
		}
		messages = append(messages, toolMessages...)
		output := json.RawMessage(toolMessages[0].Content)
		sequenceOutputs = append(sequenceOutputs, output)
		markRequiredTools([]providers.ToolCall{call})
		sequenceProgress++
		if checkpoint != nil {
			checkpoint.Steps = result.Steps
			checkpoint.Messages = append([]providers.Message(nil), messages...)
			checkpoint.ToolSequenceProgress = sequenceProgress
			checkpoint.ToolSequenceOutputs = append([]json.RawMessage(nil), sequenceOutputs...)
			delete(checkpoint.CompletedToolMessages, callID)
			delete(checkpoint.ApprovalRequests, callID)
			if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
				return a.fail(result, onEvent, fmt.Errorf("persist tool sequence progress: %w", err))
			}
		}
	}

	for {
		if result.Steps >= a.config.MaxSteps {
			return a.fail(result, onEvent, fmt.Errorf("run step budget exhausted: used %d, maximum is %d", result.Steps, a.config.MaxSteps))
		}
		if err := budgeted.ConsumeStep(); err != nil {
			return a.fail(result, onEvent, err)
		}
		if control, ok := budgeted.Context().Value(runControlKey{}).(*runControl); ok {
			if err := control.consumeStep(); err != nil {
				return a.fail(result, onEvent, err)
			}
		}
		if steps := initialSteps + budgeted.Steps(); steps > result.Steps {
			result.Steps = steps
		}
		if onEvent != nil {
			onEvent(Event{RunID: runID, Type: "step.started", Step: result.Steps})
		}
		if outputBudgetRemaining == 0 {
			return a.fail(result, onEvent, errors.New("run output-token budget exhausted"))
		}
		elideOldToolResults(messages, a.config.MaxContextTokens)
		if checkpoint != nil {
			checkpoint.Steps = result.Steps
			checkpoint.Usage = result.Usage
			checkpoint.Messages = append([]providers.Message(nil), messages...)
			if !checkpoint.persisted {
				if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
					return a.fail(result, onEvent, fmt.Errorf("persist run checkpoint before provider request: %w", err))
				}
			}
		}
		requestTokenBudget := outputBudgetRemaining
		request := providers.Request{
			Model: a.config.Model, Messages: messages, Tools: providerTools,
			OutputSchema: a.config.OutputSchema, MaxOutputTokens: requestTokenBudget,
			Temperature: a.config.Temperature,
		}
		pendingRequired := missingRequiredTools()
		generateEvents := onEvent
		if len(pendingRequired) > 0 && onEvent != nil {
			generateEvents = func(event Event) {
				if event.Type != "text.delta" {
					onEvent(event)
				}
			}
		}
		response, err := a.generate(budgeted.Context(), request, generateEvents, runID)
		if err != nil {
			return a.fail(result, onEvent, err)
		}
		result.Usage.InputTokens += response.Usage.InputTokens
		result.Usage.CacheReadTokens += response.Usage.CacheReadTokens
		result.Usage.CacheWriteTokens += response.Usage.CacheWriteTokens
		if control, ok := budgeted.Context().Value(runControlKey{}).(*runControl); ok {
			if err := control.consumeUsage(response.Usage.InputTokens, response.Usage.OutputTokens); err != nil {
				result.Usage.OutputTokens += response.Usage.OutputTokens
				return a.fail(result, onEvent, err)
			}
		}
		if response.Usage.OutputTokens > requestTokenBudget {
			result.Usage.OutputTokens += response.Usage.OutputTokens
			return a.fail(result, onEvent, errors.New("provider exceeded run output-token budget"))
		}
		if response.Usage.OutputTokens > 0 {
			outputBudgetRemaining -= response.Usage.OutputTokens
			result.Usage.OutputTokens += response.Usage.OutputTokens
		} else if len(response.ToolCalls) > 0 {
			return a.fail(result, onEvent, errors.New("provider omitted output-token usage; cannot safely continue tool loop"))
		}
		result.StopReason = response.StopReason
		if len(response.ToolCalls) == 0 {
			missing := missingRequiredTools()
			if len(missing) > 0 {
				for _, name := range missing {
					if onEvent != nil {
						onEvent(Event{RunID: runID, Type: "tool.required", Step: result.Steps, Tool: name, Error: "required tool was not called before the agent tried to answer"})
					}
				}
				messages = append(messages,
					providers.Message{Role: "assistant", Content: response.Text},
					providers.Message{Role: "user", Content: "Do not answer yet. You must call each required tool at least once before answering. Still required: " + strings.Join(missing, ", ") + ". Call them now."},
				)
				if checkpoint != nil {
					checkpoint.Messages = append([]providers.Message(nil), messages...)
					if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
						return a.fail(result, onEvent, fmt.Errorf("persist required-tool retry: %w", err))
					}
				}
				noProgressRetries++
				if noProgressRetries > 1 || result.Steps >= a.config.MaxSteps {
					return a.fail(result, onEvent, fmt.Errorf("required tools remain missing after %d response(s) without progress: %s; used %d, maximum %d", noProgressRetries, strings.Join(missing, ", "), result.Steps, a.config.MaxSteps))
				}
				continue
			}
			if len(a.config.OutputSchema) > 0 {
				if problem := structuredOutputProblem(response.Text, a.config.OutputSchema); problem != "" {
					if structuredRetries > 0 || result.Steps >= a.config.MaxSteps {
						return a.fail(result, onEvent, fmt.Errorf("provider returned invalid structured output: %s", problem))
					}
					// One corrective turn: the model usually fixes a truncated or
					// incomplete object when told exactly what was wrong.
					structuredRetries++
					messages = append(messages,
						providers.Message{Role: "assistant", Content: response.Text},
						providers.Message{Role: "user", Content: "Your answer is invalid: " + problem + ". Reply again with only the JSON object that matches the output schema."},
					)
					continue
				}
			}
			result.Output = response.Text
			if onEvent != nil {
				onEvent(Event{RunID: runID, Type: "run.completed", Text: result.Output, Usage: result.Usage})
			}
			return result, nil
		}
		missingBeforeCalls := missingRequiredTools()
		messages = append(messages, providers.Message{Role: "assistant", Content: response.Text, ToolCalls: response.ToolCalls})
		if checkpoint != nil {
			checkpoint.Steps = result.Steps
			checkpoint.Usage = result.Usage
			checkpoint.Messages = append([]providers.Message(nil), messages...)
			checkpoint.PendingToolCalls = append([]providers.ToolCall(nil), response.ToolCalls...)
			checkpoint.CompletedToolMessages = make(map[string]providers.Message, len(response.ToolCalls))
			if err := a.saveCheckpoint(budgeted.Context(), checkpoint); err != nil {
				return a.fail(result, onEvent, fmt.Errorf("persist pending tool calls: %w", err))
			}
		}
		toolMessages, pending, err := a.executeTools(budgeted.Context(), runID, result.Steps, response.ToolCalls, onEvent, checkpoint)
		if err != nil {
			return a.fail(result, onEvent, err)
		}
		if len(pending) > 0 {
			return pause(pending)
		}
		markRequiredTools(response.ToolCalls)
		missingAfterCalls := missingRequiredTools()
		madeRequiredProgress := len(missingAfterCalls) < len(missingBeforeCalls)
		if madeRequiredProgress {
			noProgressRetries = 0
		} else if len(missingAfterCalls) > 0 {
			noProgressRetries++
		}
		messages = append(messages, toolMessages...)
		if checkpoint != nil {
			checkpoint.Messages = append([]providers.Message(nil), messages...)
			checkpoint.PendingToolCalls = nil
			checkpoint.CompletedToolMessages = nil
			checkpoint.ApprovalRequests = nil
			// No save here: each tool result is already persisted, and the next
			// step saves this state with the model response. A crash in between
			// resumes from PendingToolCalls without re-running completed tools.
		}
		if len(missingAfterCalls) > 0 && noProgressRetries > 1 {
			return a.fail(result, onEvent, fmt.Errorf("required tools remain missing after %d response(s) without progress: %s; used %d, maximum %d", noProgressRetries, strings.Join(missingAfterCalls, ", "), result.Steps, a.config.MaxSteps))
		}
	}
}

func (a *Agent) generate(ctx context.Context, request providers.Request, onEvent func(Event), runID string) (providers.Response, error) {
	if onEvent != nil {
		onEvent(Event{RunID: runID, Type: "model.request.started"})
	}
	var response providers.Response
	var err error
	if !a.config.Stream {
		response, err = a.config.Provider.Generate(ctx, request)
	} else {
		streamer, ok := a.config.Provider.(providers.StreamProvider)
		if !ok {
			return providers.Response{}, fmt.Errorf("provider %q declares streaming but does not implement it", a.config.Provider.Name())
		}
		response, err = streamer.Stream(ctx, request, func(chunk providers.Chunk) error {
			if onEvent != nil && chunk.TextDelta != "" {
				onEvent(Event{RunID: runID, Type: "text.delta", Text: chunk.TextDelta})
			}
			return nil
		})
	}
	if onEvent != nil {
		if err != nil {
			onEvent(Event{RunID: runID, Type: "model.request.failed", Error: err.Error()})
		} else {
			onEvent(Event{RunID: runID, Type: "model.request.completed", Usage: response.Usage})
		}
	}
	return response, err
}

func (a *Agent) fail(result RunResult, onEvent func(Event), err error) (RunResult, error) {
	result.Partial = result.Output != "" || result.Steps > 0 ||
		result.Usage.InputTokens > 0 || result.Usage.OutputTokens > 0
	if onEvent != nil {
		onEvent(Event{RunID: result.RunID, Type: "run.failed", Error: err.Error(), Usage: result.Usage})
	}
	return result, err
}

func newRunID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(value[:]), nil
}

func initialMessages(instructions string, history []ConversationMessage, input string) []providers.Message {
	messages := make([]providers.Message, 0, len(history)+2)
	if instructions != "" {
		messages = append(messages, providers.Message{Role: "system", Content: instructions})
	}
	for _, message := range history {
		messages = append(messages, providers.Message{Role: message.Role, Content: message.Content})
	}
	return append(messages, providers.Message{Role: "user", Content: input})
}
