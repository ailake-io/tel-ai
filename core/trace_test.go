package tel

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func TestFileTraceStoreRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileTraceStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	trace := Trace{
		RunID: "0123456789abcdef0123456789abcdef", Model: "test-model", Provider: "mock",
		Input: "hello", StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
		Events: []Event{{RunID: "0123456789abcdef0123456789abcdef", Type: "run.completed", Text: "world"}},
		Result: RunResult{RunID: "0123456789abcdef0123456789abcdef", Output: "world", Steps: 1},
	}
	if err := store.Save(trace); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadTrace(dir, trace.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != CurrentTraceVersion || loaded.Result.Output != "world" || loaded.Events[0].Text != "world" {
		t.Fatalf("trace round-trip lost data: %+v", loaded)
	}
	info, err := os.Stat(filepath.Join(dir, trace.RunID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("trace permissions = %o, want 600", info.Mode().Perm())
	}
}

func TestLoadTraceRejectsPathTraversalAndUnknownVersion(t *testing.T) {
	if _, err := LoadTrace(t.TempDir(), "../outside"); err == nil {
		t.Fatal("expected invalid run ID rejection")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json")
	content, err := json.Marshal(Trace{Version: CurrentTraceVersion + 1, RunID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrace(dir, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err == nil {
		t.Fatal("expected unsupported trace version rejection")
	}
}

func TestFileCheckpointStoreRoundTripAndPermissions(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileCheckpointStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	checkpoint := RunCheckpoint{
		RunID: "fedcba9876543210fedcba9876543210", AgentFingerprint: strings.Repeat("a", 64),
		Model: "checkpoint-test", Input: "continue", Messages: []providers.Message{{Role: "user", Content: "continue"}},
	}
	if err := store.Save(checkpoint); err != nil {
		t.Fatal(err)
	}
	loaded, err := store.Load(checkpoint.RunID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != CurrentCheckpointVersion || loaded.Input != checkpoint.Input || loaded.Model != checkpoint.Model {
		t.Fatalf("checkpoint round-trip lost data: %+v", loaded)
	}
	info, err := os.Stat(filepath.Join(dir, checkpoint.RunID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("checkpoint permissions = %o, want 600", info.Mode().Perm())
	}
	if err := store.Delete(checkpoint.RunID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Load(checkpoint.RunID); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("deleted checkpoint still exists: %v", err)
	}
}

func TestFileCheckpointStoreClaimExcludesConcurrentResumesAndExpires(t *testing.T) {
	dir := t.TempDir()
	store, err := NewFileCheckpointStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	runID := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	release, err := store.Claim(runID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(runID); !errors.Is(err, ErrRunAlreadyResuming) {
		t.Fatalf("second claim error = %v, want ErrRunAlreadyResuming", err)
	}
	release()
	release()
	releaseAgain, err := store.Claim(runID)
	if err != nil {
		t.Fatalf("claim after release: %v", err)
	}
	releaseAgain()

	lock := filepath.Join(dir, runID+".lock")
	if err := os.WriteFile(lock, []byte("abandoned\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-CheckpointClaimTTL - time.Minute)
	if err := os.Chtimes(lock, stale, stale); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := store.Claim(runID)
	if err != nil {
		t.Fatalf("claim after stale lock: %v", err)
	}
	reclaimed()
}
