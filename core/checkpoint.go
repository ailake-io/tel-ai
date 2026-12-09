package tel

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

const CurrentCheckpointVersion = 1

// CheckpointClaimTTL controls when abandoned resume claims can be reclaimed.
// A claim older than this is assumed to belong to a process that no longer runs.
const CheckpointClaimTTL = 24 * time.Hour

var ErrRunAlreadyResuming = errors.New("run is already being resumed")

// RunCheckpoint is a durable snapshot at a safe point in an agent run. Tool
// results are committed individually so a restart can skip completed calls.
type RunCheckpoint struct {
	Version               int                          `json:"version"`
	RunID                 string                       `json:"run_id"`
	AgentFingerprint      string                       `json:"agent_fingerprint"`
	Model                 string                       `json:"model"`
	Provider              string                       `json:"provider"`
	ThreadID              string                       `json:"thread_id,omitempty"`
	Input                 string                       `json:"input"`
	History               []ConversationMessage        `json:"history,omitempty"`
	Messages              []providers.Message          `json:"messages"`
	Steps                 uint32                       `json:"steps"`
	Usage                 providers.Usage              `json:"usage"`
	ControlSteps          uint32                       `json:"control_steps,omitempty"`
	ControlInputTokens    uint32                       `json:"control_input_tokens,omitempty"`
	ControlOutputTokens   uint32                       `json:"control_output_tokens,omitempty"`
	ToolSequenceProgress  uint32                       `json:"tool_sequence_progress,omitempty"`
	ToolSequenceOutputs   []json.RawMessage            `json:"tool_sequence_outputs,omitempty"`
	PendingToolCalls      []providers.ToolCall         `json:"pending_tool_calls,omitempty"`
	CompletedToolMessages map[string]providers.Message `json:"completed_tool_messages,omitempty"`
	ApprovalRequests      map[string]ApprovalRequest   `json:"approval_requests,omitempty"`
	Events                []Event                      `json:"events,omitempty"`
	StartedAt             time.Time                    `json:"started_at"`
	UpdatedAt             time.Time                    `json:"updated_at"`
	mu                    *sync.Mutex
	persisted             bool
}

// CheckpointStore persists resumable runs independently from final traces.
type CheckpointStore interface {
	Load(runID string) (RunCheckpoint, error)
	Save(RunCheckpoint) error
	Delete(runID string) error
}

// CheckpointClaimer is an optional store capability that excludes concurrent
// resumes of the same run. Stores backed by a shared database should implement
// this with a distributed lease or transaction.
type CheckpointClaimer interface {
	Claim(runID string) (release func(), err error)
}

// FileCheckpointStore stores private, atomic JSON snapshots on local disk.
type FileCheckpointStore struct {
	Dir string
	mu  sync.Mutex
}

func NewFileCheckpointStore(dir string) (*FileCheckpointStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("checkpoint directory is required")
	}
	return &FileCheckpointStore{Dir: dir}, nil
}

func (s *FileCheckpointStore) Load(runID string) (RunCheckpoint, error) {
	path, err := s.path(runID)
	if err != nil {
		return RunCheckpoint{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	file, err := os.Open(path)
	if err != nil {
		return RunCheckpoint{}, err
	}
	defer file.Close()
	var checkpoint RunCheckpoint
	if err := json.NewDecoder(io.LimitReader(file, 64<<20)).Decode(&checkpoint); err != nil {
		return RunCheckpoint{}, fmt.Errorf("decode run checkpoint: %w", err)
	}
	if checkpoint.RunID != runID {
		return RunCheckpoint{}, errors.New("checkpoint run ID mismatch")
	}
	if checkpoint.Version != CurrentCheckpointVersion {
		return RunCheckpoint{}, fmt.Errorf("unsupported checkpoint version %d", checkpoint.Version)
	}
	return checkpoint, nil
}

// Claim acquires an exclusive, cross-process claim for resuming runID. Claims
// left behind by a crashed process expire after CheckpointClaimTTL.
func (s *FileCheckpointStore) Claim(runID string) (func(), error) {
	if err := validateRunID(runID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("create checkpoint directory: %w", err)
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("secure checkpoint directory: %w", err)
	}
	path := filepath.Join(s.Dir, runID+".lock")
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, fmt.Errorf("create resume claim token: %w", err)
	}
	token := hex.EncodeToString(tokenBytes)
	for attempt := 0; attempt < 2; attempt++ {
		file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_, writeErr := fmt.Fprintf(file, "%d %s\n", time.Now().UTC().Unix(), token)
			if writeErr == nil {
				writeErr = file.Sync()
			}
			closeErr := file.Close()
			if writeErr != nil || closeErr != nil {
				_ = os.Remove(path)
				if writeErr != nil {
					return nil, fmt.Errorf("write resume claim: %w", writeErr)
				}
				return nil, fmt.Errorf("close resume claim: %w", closeErr)
			}
			var once sync.Once
			return func() {
				once.Do(func() {
					s.mu.Lock()
					defer s.mu.Unlock()
					content, readErr := os.ReadFile(path)
					if readErr == nil && strings.Contains(string(content), " "+token+"\n") {
						_ = os.Remove(path)
					}
				})
			}, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("claim run checkpoint: %w", err)
		}
		info, statErr := os.Stat(path)
		if statErr == nil && time.Since(info.ModTime()) > CheckpointClaimTTL {
			if removeErr := os.Remove(path); removeErr == nil || errors.Is(removeErr, os.ErrNotExist) {
				continue
			}
		}
		return nil, ErrRunAlreadyResuming
	}
	return nil, ErrRunAlreadyResuming
}

func (s *FileCheckpointStore) Save(checkpoint RunCheckpoint) error {
	if err := validateRunID(checkpoint.RunID); err != nil {
		return err
	}
	if checkpoint.Version != 0 && checkpoint.Version != CurrentCheckpointVersion {
		return fmt.Errorf("unsupported checkpoint version %d", checkpoint.Version)
	}
	checkpoint.Version = CurrentCheckpointVersion
	checkpoint.UpdatedAt = time.Now().UTC()
	content, err := json.Marshal(checkpoint)
	if err != nil {
		return fmt.Errorf("encode run checkpoint: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("create checkpoint directory: %w", err)
	}
	if err := os.Chmod(s.Dir, 0o700); err != nil {
		return fmt.Errorf("secure checkpoint directory: %w", err)
	}
	file, err := os.CreateTemp(s.Dir, ".checkpoint-*.tmp")
	if err != nil {
		return fmt.Errorf("create checkpoint snapshot: %w", err)
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return fmt.Errorf("secure checkpoint snapshot: %w", err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return fmt.Errorf("write checkpoint snapshot: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync checkpoint snapshot: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close checkpoint snapshot: %w", err)
	}
	if err := os.Rename(temporary, filepath.Join(s.Dir, checkpoint.RunID+".json")); err != nil {
		return fmt.Errorf("commit checkpoint snapshot: %w", err)
	}
	return nil
}

func (s *FileCheckpointStore) Delete(runID string) error {
	path, err := s.path(runID)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("delete run checkpoint: %w", err)
	}
	return nil
}

func (s *FileCheckpointStore) path(runID string) (string, error) {
	if err := validateRunID(runID); err != nil {
		return "", err
	}
	return filepath.Join(s.Dir, runID+".json"), nil
}

func validCheckpointFingerprint(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func (a *Agent) saveCheckpoint(ctx context.Context, checkpoint *RunCheckpoint) error {
	if checkpoint == nil || a.config.CheckpointStore == nil {
		return nil
	}
	if checkpoint.mu == nil {
		checkpoint.mu = &sync.Mutex{}
	}
	checkpoint.mu.Lock()
	defer checkpoint.mu.Unlock()
	if control, ok := ctx.Value(runControlKey{}).(*runControl); ok {
		checkpoint.ControlSteps, checkpoint.ControlInputTokens, checkpoint.ControlOutputTokens = control.totals()
	}
	if err := a.config.CheckpointStore.Save(*checkpoint); err != nil {
		return err
	}
	checkpoint.persisted = true
	return nil
}

func (a *Agent) fingerprint() string {
	type fingerprintTool struct {
		Name        string            `json:"name"`
		Description string            `json:"description"`
		InputSchema json.RawMessage   `json:"input_schema,omitempty"`
		SandboxHash string            `json:"sandbox_hash,omitempty"`
		Sandbox     WASMSandboxConfig `json:"sandbox,omitempty"`
		Delegates   bool              `json:"delegates,omitempty"`
		Approval    bool              `json:"requires_approval,omitempty"`
	}
	tools := make([]fingerprintTool, 0, len(a.config.Tools))
	for _, tool := range a.config.Tools {
		tools = append(tools, fingerprintTool{
			Name: tool.Name, Description: tool.Description,
			InputSchema: tool.InputSchema, Sandbox: tool.SandboxConfig, Delegates: tool.Delegates,
			Approval:    tool.RequiresApproval,
			SandboxHash: wasmModuleFingerprint(tool.SandboxModule),
		})
	}
	value, _ := json.Marshal(struct {
		Model         string             `json:"model"`
		Provider      string             `json:"provider"`
		Instructions  string             `json:"instructions"`
		OutputSchema  json.RawMessage    `json:"output_schema,omitempty"`
		Tools         []fingerprintTool  `json:"tools"`
		RequiredTools []string           `json:"required_tools,omitempty"`
		ToolSequence  []ToolSequenceStep `json:"tool_sequence,omitempty"`
		Temperature   *float64           `json:"temperature,omitempty"`
		Streaming     bool               `json:"streaming"`
		Approval      time.Duration      `json:"approval_timeout,omitempty"`
	}{
		Model: a.config.Model, Provider: a.config.Provider.Name(), Instructions: a.config.Instructions,
		OutputSchema: a.config.OutputSchema, Tools: tools, RequiredTools: a.config.RequiredTools,
		ToolSequence: a.config.ToolSequence, Temperature: a.config.Temperature,
		Streaming: a.config.Stream, Approval: a.config.ApprovalTimeout,
	})
	sum := sha256.Sum256(value)
	return hex.EncodeToString(sum[:])
}
