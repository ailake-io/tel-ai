package tel

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const CurrentTraceVersion = 1

type TraceTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema,omitempty"`
}

// Trace is a persisted, credential-free snapshot of one run. Inputs, prompts,
// tool arguments, and tool results are included for local debugging.
type Trace struct {
	Version         int             `json:"version"`
	RunID           string          `json:"run_id"`
	AgentName       string          `json:"agent_name,omitempty"`
	Model           string          `json:"model"`
	Provider        string          `json:"provider"`
	Instructions    string          `json:"instructions,omitempty"`
	Input           string          `json:"input"`
	StartedAt       time.Time       `json:"started_at"`
	FinishedAt      time.Time       `json:"finished_at"`
	MaxSteps        uint32          `json:"max_steps"`
	MaxOutputTokens uint32          `json:"max_output_tokens"`
	TimeoutNanos    int64           `json:"timeout_nanos"`
	OutputSchema    json.RawMessage `json:"output_schema,omitempty"`
	Tools           []TraceTool     `json:"tools,omitempty"`
	Events          []Event         `json:"events"`
	Result          RunResult       `json:"result"`
	Error           string          `json:"error,omitempty"`
}

type TraceStore interface {
	Save(Trace) error
}

type FileTraceStore struct {
	Dir string
}

func NewFileTraceStore(dir string) (*FileTraceStore, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("trace directory is required")
	}
	return &FileTraceStore{Dir: dir}, nil
}

func (s *FileTraceStore) Save(trace Trace) error {
	if err := validateRunID(trace.RunID); err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return fmt.Errorf("create trace directory: %w", err)
	}
	trace.Version = CurrentTraceVersion
	content, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		return fmt.Errorf("encode trace: %w", err)
	}
	file, err := os.CreateTemp(s.Dir, ".trace-*.tmp")
	if err != nil {
		return fmt.Errorf("create trace snapshot: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if err := file.Chmod(0o600); err != nil {
		file.Close()
		return fmt.Errorf("set trace permissions: %w", err)
	}
	if _, err := file.Write(content); err != nil {
		file.Close()
		return fmt.Errorf("write trace snapshot: %w", err)
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return fmt.Errorf("sync trace snapshot: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close trace snapshot: %w", err)
	}
	if err := os.Rename(tempPath, s.tracePath(trace.RunID)); err != nil {
		return fmt.Errorf("commit trace snapshot: %w", err)
	}
	return nil
}

func LoadTrace(dir, runID string) (Trace, error) {
	if err := validateRunID(runID); err != nil {
		return Trace{}, err
	}
	file, err := os.Open(filepath.Join(dir, runID+".json"))
	if err != nil {
		return Trace{}, err
	}
	defer file.Close()
	var trace Trace
	if err := json.NewDecoder(io.LimitReader(file, 32<<20)).Decode(&trace); err != nil {
		return Trace{}, fmt.Errorf("decode trace %s: %w", runID, err)
	}
	if trace.RunID != runID {
		return Trace{}, fmt.Errorf("trace file ID mismatch: requested %s, found %s", runID, trace.RunID)
	}
	if trace.Version != CurrentTraceVersion {
		return Trace{}, fmt.Errorf("unsupported trace version %d", trace.Version)
	}
	return trace, nil
}

func (s *FileTraceStore) tracePath(runID string) string {
	return filepath.Join(s.Dir, runID+".json")
}

func validateRunID(runID string) error {
	if len(runID) != 32 {
		return errors.New("run ID must be a 32-character hexadecimal value")
	}
	if _, err := hex.DecodeString(runID); err != nil {
		return errors.New("run ID must be a 32-character hexadecimal value")
	}
	return nil
}
