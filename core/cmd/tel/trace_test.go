package main

import (
	"encoding/json"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	tel "github.com/tel-ai/tel/core"
	"github.com/tel-ai/tel/core/providers"
)

func captureStdout(t *testing.T, run func() error) (string, error) {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = writer
	runErr := run()
	_ = writer.Close()
	os.Stdout = previous
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	return string(output), runErr
}

func TestTraceAndReplayCommands(t *testing.T) {
	directory := t.TempDir()
	t.Setenv("TEL_TRACE_DIR", directory)
	store, err := tel.NewFileTraceStore(directory)
	if err != nil {
		t.Fatal(err)
	}
	runID := "0123456789abcdef0123456789abcdef"
	if err := store.Save(tel.Trace{
		RunID: runID, Model: "test-model", Provider: "mock", Input: "hello",
		StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC(),
		Events: []tel.Event{{RunID: runID, Type: "run.completed", Text: "hello back"}},
		Result: tel.RunResult{RunID: runID, Output: "hello back", Steps: 1, Usage: providers.Usage{InputTokens: 2, OutputTokens: 3}},
	}); err != nil {
		t.Fatal(err)
	}

	traceOutput, err := captureStdout(t, func() error { return inspectTrace([]string{runID}) })
	if err != nil {
		t.Fatal(err)
	}
	var trace tel.Trace
	if err := json.Unmarshal([]byte(traceOutput), &trace); err != nil || trace.Result.Output != "hello back" {
		t.Fatalf("trace command returned invalid snapshot: trace=%+v err=%v", trace, err)
	}

	replayOutput, err := captureStdout(t, func() error { return replayTrace([]string{runID}) })
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(replayOutput, `"type":"run.completed"`) || !strings.Contains(replayOutput, `"type":"result"`) {
		t.Fatalf("replay omitted saved events or result: %s", replayOutput)
	}
}
