package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
	tel "github.com/tel-ai/tel/core"
	"github.com/tel-ai/tel/core/providers"
)

type stdioRunRequest struct {
	Name               string                    `json:"name"`
	Model              string                    `json:"model"`
	Instructions       string                    `json:"instructions"`
	Input              string                    `json:"input"`
	ThreadID           string                    `json:"thread_id,omitempty"`
	ResumeRunID        string                    `json:"resume_run_id,omitempty"`
	RunID              string                    `json:"run_id,omitempty"`
	ApprovalTimeoutMs  uint64                    `json:"approval_timeout_millis,omitempty"`
	MaxSteps           uint32                    `json:"max_steps"`
	MaxOutputTokens    uint32                    `json:"max_output_tokens"`
	TimeoutMillis      uint32                    `json:"timeout_millis"`
	MaxParallelTools   uint32                    `json:"max_parallel_tools"`
	MaxToolResultBytes uint32                    `json:"max_tool_result_bytes,omitempty"`
	MaxContextTokens   uint32                    `json:"max_context_tokens,omitempty"`
	MaxDelegationDepth uint32                    `json:"max_delegation_depth,omitempty"`
	DelegationDepth    uint32                    `json:"delegation_depth,omitempty"`
	MaxRetries         uint32                    `json:"max_retries,omitempty"`
	RetryInitialMillis uint32                    `json:"retry_initial_millis,omitempty"`
	RetryMaxMillis     uint32                    `json:"retry_max_millis,omitempty"`
	Stream             bool                      `json:"stream"`
	OutputSchema       json.RawMessage           `json:"output_schema,omitempty"`
	RequiredTools      []string                  `json:"required_tools,omitempty"`
	ToolSequence       []tel.ToolSequenceStep    `json:"tool_sequence,omitempty"`
	History            []tel.ConversationMessage `json:"history,omitempty"`
	Provider           stdioProviderConfig       `json:"provider"`
	Tools              []stdioTool               `json:"tools,omitempty"`
}

type stdioProviderConfig struct {
	Type          string                 `json:"type"`
	Name          string                 `json:"name"`
	BaseURL       string                 `json:"base_url"`
	APIKeyEnv     string                 `json:"api_key_env,omitempty"`
	Capabilities  providers.Capabilities `json:"capabilities"`
	Region        string                 `json:"region,omitempty"`
	PromptCaching bool                   `json:"prompt_caching,omitempty"`
	Project       string                 `json:"project,omitempty"`
	Location      string                 `json:"location,omitempty"`
	APIVersion    string                 `json:"api_version,omitempty"`
	Model         string                 `json:"model,omitempty"`
	Fallbacks     []stdioProviderConfig  `json:"fallbacks,omitempty"`
}

type stdioTool struct {
	Name             string             `json:"name"`
	Description      string             `json:"description"`
	InputSchema      json.RawMessage    `json:"input_schema"`
	SandboxModule    []byte             `json:"sandbox_module,omitempty"`
	Sandbox          stdioSandboxConfig `json:"sandbox,omitempty"`
	Delegates        bool               `json:"delegates,omitempty"`
	RequiresApproval bool               `json:"requires_approval,omitempty"`
}

type stdioSandboxConfig struct {
	TimeoutMillis  uint32 `json:"timeout_millis,omitempty"`
	MemoryPages    uint32 `json:"memory_pages,omitempty"`
	MaxInputBytes  uint32 `json:"max_input_bytes,omitempty"`
	MaxOutputBytes uint32 `json:"max_output_bytes,omitempty"`
}

type stdioToolResult struct {
	Type      string          `json:"type"`
	CallID    string          `json:"call_id"`
	Output    json.RawMessage `json:"output"`
	Error     string          `json:"error"`
	Delegated bool            `json:"delegated,omitempty"`
	Steps     uint32          `json:"steps,omitempty"`
	Usage     providers.Usage `json:"usage,omitempty"`
	Approved  bool            `json:"approved,omitempty"`
	// Pending pauses the call for a durable human decision. Delegated runs
	// that paused report their leaf approvals in PendingApprovals.
	Pending          bool                  `json:"pending,omitempty"`
	PendingApprovals []tel.PendingApproval `json:"pending_approvals,omitempty"`
}

type stdioSession struct {
	scanner   *bufio.Scanner
	encoder   *json.Encoder
	mu        sync.Mutex
	pendingMu sync.Mutex
	pending   map[string]chan toolResponse
	nextID    uint64
}

type toolResponse struct {
	message stdioToolResult
	err     error
}

func runStdio() error {
	scanner := bufio.NewScanner(os.Stdin)
	// A 16 MiB WASM module expands to roughly 22 MiB when Base64 encoded in
	// the SDK JSON-lines request.
	scanner.Buffer(make([]byte, 4096), 32<<20)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return err
		}
		return errors.New("expected one JSON run request on stdin")
	}
	var request stdioRunRequest
	if err := json.Unmarshal(scanner.Bytes(), &request); err != nil {
		return fmt.Errorf("decode run request: %w", err)
	}
	if request.MaxRetries > 9 {
		return errors.New("max_retries cannot exceed 9")
	}
	session := &stdioSession{
		scanner: scanner, encoder: json.NewEncoder(os.Stdout), pending: make(map[string]chan toolResponse),
	}
	go session.readToolResults()
	provider, err := configuredProvider(request.Provider)
	if err != nil {
		return err
	}
	traceStore, shutdownTrace, err := configuredTraceStore()
	if err != nil {
		return err
	}
	defer shutdownTrace()
	checkpointStore, checkpointDB, err := configuredCheckpointStore()
	if err != nil {
		return err
	}
	if checkpointDB != nil {
		defer checkpointDB.Close()
	}
	tools := make([]tel.Tool, len(request.Tools))
	for index, spec := range request.Tools {
		name := spec.Name
		tools[index] = tel.Tool{
			Name: name, Description: spec.Description, InputSchema: spec.InputSchema,
			SandboxModule: spec.SandboxModule, SandboxConfig: tel.WASMSandboxConfig{
				Timeout:        time.Duration(spec.Sandbox.TimeoutMillis) * time.Millisecond,
				MemoryPages:    spec.Sandbox.MemoryPages,
				MaxInputBytes:  spec.Sandbox.MaxInputBytes,
				MaxOutputBytes: spec.Sandbox.MaxOutputBytes,
			},
			Delegates: spec.Delegates, SerializedDelegation: spec.Delegates,
			RequiresApproval: spec.RequiresApproval,
		}
		if len(spec.SandboxModule) == 0 {
			tools[index].Execute = func(ctx context.Context, arguments json.RawMessage) (json.RawMessage, error) {
				return session.invokeTool(ctx, name, arguments, spec.RequiresApproval)
			}
		}
	}
	agent, err := tel.NewAgent(tel.AgentConfig{
		Name: request.Name, Model: request.Model, Provider: provider, Instructions: request.Instructions, Tools: tools,
		RequiredTools: request.RequiredTools, ToolSequence: request.ToolSequence,
		OutputSchema: request.OutputSchema, MaxSteps: request.MaxSteps,
		MaxOutputTokens: request.MaxOutputTokens, Timeout: time.Duration(request.TimeoutMillis) * time.Millisecond,
		MaxParallelTools: request.MaxParallelTools, MaxToolResultBytes: request.MaxToolResultBytes, MaxContextTokens: request.MaxContextTokens, MaxDelegationDepth: request.MaxDelegationDepth,
		RetryPolicy: providers.RetryPolicy{
			MaxAttempts:    request.MaxRetries + 1,
			InitialBackoff: time.Duration(request.RetryInitialMillis) * time.Millisecond,
			MaxBackoff:     time.Duration(request.RetryMaxMillis) * time.Millisecond,
		},
		Stream: request.Stream, TraceStore: traceStore, CheckpointStore: checkpointStore,
		ApproveTool:     func(context.Context, tel.Tool, json.RawMessage) (bool, error) { return true, nil },
		ApprovalTimeout: time.Duration(request.ApprovalTimeoutMs) * time.Millisecond,
	})
	if err != nil {
		return err
	}
	ctx := tel.WithDelegationDepth(context.Background(), request.DelegationDepth)
	if request.RunID != "" && request.ResumeRunID == "" {
		// A delegated child run: resume it when it paused before, else start it
		// under the ID its parent derived.
		if _, loadErr := checkpointStore.Load(request.RunID); loadErr == nil {
			request.ResumeRunID = request.RunID
		} else if !errors.Is(loadErr, os.ErrNotExist) && !errors.Is(loadErr, sql.ErrNoRows) {
			return fmt.Errorf("load run checkpoint: %w", loadErr)
		} else {
			ctx = tel.WithRunID(ctx, request.RunID)
		}
	}
	onEvent := func(event tel.Event) {
		_ = session.send(event)
	}
	var result tel.RunResult
	var runErr error
	switch {
	case request.ResumeRunID != "":
		checkpoint, loadErr := checkpointStore.Load(request.ResumeRunID)
		if loadErr != nil {
			return fmt.Errorf("load run checkpoint: %w", loadErr)
		}
		if request.Input != "" && request.Input != checkpoint.Input {
			return errors.New("resume input does not match the saved run")
		}
		if request.ThreadID != "" && request.ThreadID != checkpoint.ThreadID {
			return errors.New("resume thread does not match the saved run")
		}
		result, runErr = agent.Resume(ctx, request.ResumeRunID, onEvent)
	case request.ThreadID != "":
		result, runErr = agent.RunWithThreadHistory(ctx, request.ThreadID, request.Input, request.History, onEvent)
	default:
		result, runErr = agent.RunWithHistory(ctx, request.Input, request.History, onEvent)
	}
	if runErr != nil {
		return runErr
	}
	return session.send(map[string]any{
		"type": "result", "run_id": result.RunID, "output": result.Output, "steps": result.Steps,
		"usage": result.Usage, "stop_reason": result.StopReason,
		"partial": result.Partial, "pending_approvals": result.PendingApprovals,
	})
}

func configuredTraceStore() (tel.TraceStore, func(), error) {
	local, err := tel.NewFileTraceStore(traceDirectory())
	if err != nil {
		return nil, func() {}, err
	}
	endpoint := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT")
	if endpoint == "" {
		endpoint = os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")
		if endpoint != "" {
			endpoint = strings.TrimRight(endpoint, "/") + "/v1/traces"
		}
	}
	if endpoint == "" {
		return local, func() {}, nil
	}
	headers := map[string]string{}
	for _, pair := range strings.Split(os.Getenv("OTEL_EXPORTER_OTLP_HEADERS"), ",") {
		parts := strings.SplitN(strings.TrimSpace(pair), "=", 2)
		if len(parts) == 2 {
			headers[parts[0]] = parts[1]
		}
	}
	remote, err := tel.NewOTLPTraceStore(context.Background(), endpoint, headers)
	if err != nil {
		return nil, func() {}, err
	}
	return tel.MultiTraceStore{local, remote}, func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = remote.Shutdown(ctx)
	}, nil
}

func configuredCheckpointStore() (tel.CheckpointStore, *sql.DB, error) {
	dsn := os.Getenv("TEL_DATABASE_URL")
	if dsn == "" {
		store, err := tel.NewFileCheckpointStore(filepath.Join(traceDirectory(), "checkpoints"))
		return store, nil, err
	}
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, nil, fmt.Errorf("connect checkpoint database: %w", err)
	}
	store, err := tel.NewPostgresStore(db)
	if err == nil {
		err = store.EnsureSchema(ctx)
	}
	if err != nil {
		db.Close()
		return nil, nil, err
	}
	return store, db, nil
}

func (s *stdioSession) invokeTool(ctx context.Context, name string, arguments json.RawMessage, requiresApproval bool) (json.RawMessage, error) {
	callID := fmt.Sprintf("tool-%d", atomic.AddUint64(&s.nextID, 1))
	result := make(chan toolResponse, 1)
	s.pendingMu.Lock()
	s.pending[callID] = result
	s.pendingMu.Unlock()
	if err := s.send(map[string]any{
		"type": "tool.call", "call_id": callID, "tool": name, "arguments": arguments,
		"requires_approval":       requiresApproval && !tel.ToolPreApproved(ctx),
		"child_run_id":            tel.ChildRunIDFromContext(ctx),
		"delegation_depth":        tel.DelegationDepth(ctx),
		"max_delegation_depth":    func() uint32 { depth, _ := tel.DelegationLimit(ctx); return depth }(),
		"remaining_steps":         func() uint32 { steps, _, _ := tel.RemainingAgentBudget(ctx); return steps }(),
		"remaining_output_tokens": func() uint32 { _, tokens, _ := tel.RemainingAgentBudget(ctx); return tokens }(),
	}); err != nil {
		s.pendingMu.Lock()
		delete(s.pending, callID)
		s.pendingMu.Unlock()
		return nil, err
	}
	select {
	case <-ctx.Done():
		s.pendingMu.Lock()
		delete(s.pending, callID)
		s.pendingMu.Unlock()
		return nil, ctx.Err()
	case reply := <-result:
		if reply.err != nil {
			return nil, reply.err
		}
		message := reply.message
		if message.Type != "tool.result" || message.CallID != callID {
			return nil, fmt.Errorf("expected result for tool call %q", callID)
		}
		if message.Pending {
			// Delegated usage is accounted once, when the resumed child
			// completes and reports its cumulative totals.
			if len(message.PendingApprovals) > 0 {
				return nil, &tel.ApprovalPendingError{Approvals: message.PendingApprovals}
			}
			return nil, tel.ErrApprovalPending
		}
		if requiresApproval && !tel.ToolPreApproved(ctx) && !message.Approved && message.Error == "" {
			return nil, fmt.Errorf("tool %q did not receive approval", name)
		}
		if message.Delegated {
			if err := tel.AccountDelegatedUsage(ctx, message.Steps, message.Usage.InputTokens, message.Usage.OutputTokens); err != nil {
				return nil, err
			}
		}
		if message.Error != "" {
			encoded, _ := json.Marshal(map[string]string{"error": message.Error})
			return encoded, nil
		}
		if len(message.Output) == 0 {
			return json.RawMessage(`null`), nil
		}
		return message.Output, nil
	}
}

func (s *stdioSession) readToolResults() {
	for s.scanner.Scan() {
		var message stdioToolResult
		if err := json.Unmarshal(s.scanner.Bytes(), &message); err != nil {
			s.failPending(err)
			return
		}
		s.pendingMu.Lock()
		result := s.pending[message.CallID]
		delete(s.pending, message.CallID)
		s.pendingMu.Unlock()
		if result != nil {
			result <- toolResponse{message: message}
		}
	}
	if err := s.scanner.Err(); err != nil {
		s.failPending(err)
	} else {
		s.failPending(errors.New("SDK closed the input stream before returning tool results"))
	}
}

func (s *stdioSession) failPending(err error) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	for callID, result := range s.pending {
		delete(s.pending, callID)
		result <- toolResponse{err: err}
	}
}

func (s *stdioSession) send(value any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.encoder.Encode(value)
}
