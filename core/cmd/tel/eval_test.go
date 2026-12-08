package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tel-ai/tel/core/providers"
)

type failingJudgeProvider struct{ err error }

func (p failingJudgeProvider) Name() string { return "judge-test" }
func (p failingJudgeProvider) Capabilities(string) providers.Capabilities {
	return providers.Capabilities{}
}
func (p failingJudgeProvider) Generate(context.Context, providers.Request) (providers.Response, error) {
	return providers.Response{}, p.err
}

func TestJudgeFailureIsReturnedForCaseReporting(t *testing.T) {
	want := errors.New("judge unavailable")
	_, _, err := judgeEvalOutput(context.Background(), failingJudgeProvider{want}, &evalJudge{Model: "judge"}, evalCase{Expected: "yes"}, "maybe")
	if !errors.Is(err, want) {
		t.Fatalf("judge error = %v; want %v", err, want)
	}
	if _, err := json.Marshal(evalCaseResult{ID: "case-1", Error: "judge: " + want.Error()}); err != nil {
		t.Fatal(err)
	}
}

func TestCompareEvalOutputModes(t *testing.T) {
	tests := []struct {
		mode     string
		output   string
		expected string
		want     bool
	}{
		{mode: "exact", output: "hello", expected: "hello", want: true},
		{mode: "contains", output: "hello world", expected: "world", want: true},
		{mode: "json", output: `{"a":1,"b":[true]}`, expected: `{"b":[true],"a":1}`, want: true},
		{mode: "json", output: `{"a":1}`, expected: `{"a":2}`, want: false},
	}
	for _, test := range tests {
		passed, err := compareEvalOutput(test.mode, test.output, test.expected)
		if err != nil || passed != test.want {
			t.Errorf("mode=%s passed=%t err=%v; want %t", test.mode, passed, err, test.want)
		}
	}
	if _, err := compareEvalOutput("json", "not JSON", `{}`); err == nil {
		t.Fatal("expected invalid actual JSON error")
	}
}

func TestEvalRejectsInvalidDatasetBeforeProviderSetup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eval.json")
	if err := os.WriteFile(path, []byte(`{"model":"test","provider":{"type":"unknown"},"cases":[{"input":"x","expected":"y","match":"regex"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runEval([]string{path}); err == nil {
		t.Fatal("expected unsupported match mode error")
	}
}

func TestEvalRunsDatasetWithMockTool(t *testing.T) {
	var mu sync.Mutex
	var toolWasCalled bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode model request: %v", err)
			http.Error(w, "bad JSON", 400)
			return
		}
		for _, message := range request.Messages {
			if message.Role == "tool" {
				mu.Lock()
				toolWasCalled = strings.Contains(message.Content, `"value":"fixture"`)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"found"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup","arguments":"{\"query\":\"x\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`))
	}))
	defer server.Close()
	t.Setenv("TEL_TRACE_DIR", t.TempDir())
	dataset := map[string]any{
		"model":    "fixture-model",
		"provider": map[string]any{"type": "openai-compatible", "base_url": server.URL + "/v1", "capabilities": map[string]bool{"tool_calling": true}},
		"tools": []any{map[string]any{
			"name": "lookup", "description": "Lookup fixture data",
			"input_schema": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]string{"type": "string"}}, "required": []string{"query"}},
			"mock_output":  map[string]string{"value": "fixture"},
		}},
		"tool_sequence": []any{map[string]any{"tool": "lookup", "arguments": map[string]string{"query": "x"}}},
		"cases":         []any{map[string]any{"id": "uses-lookup", "input": "Find x", "expected": "found", "match": "exact", "expected_tool_calls": []string{"lookup"}}},
	}
	path := filepath.Join(t.TempDir(), "eval.json")
	encoded, err := json.Marshal(dataset)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	oldStdout := os.Stdout
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = writer
	commandErr := runEval([]string{path})
	os.Stdout = oldStdout
	_ = writer.Close()
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if commandErr != nil {
		t.Fatalf("eval command: %v; report=%s", commandErr, output)
	}
	mu.Lock()
	called := toolWasCalled
	mu.Unlock()
	if !called {
		t.Fatalf("eval did not submit deterministic fixture tool result: %s", output)
	}
	var report evalReport
	if err := json.Unmarshal(output, &report); err != nil {
		t.Fatalf("decode report %q: %v", output, err)
	}
	if report.Total != 1 || report.Passed != 1 || report.Cases[0].Output != "found" || !sameToolCallSequence([]string{"lookup"}, report.Cases[0].ToolCalls) {
		t.Fatalf("report=%+v", report)
	}
}

func TestSameToolCallSequenceChecksOrderAndRepetition(t *testing.T) {
	if !sameToolCallSequence([]string{"lookup", "lookup", "verify"}, []string{"lookup", "lookup", "verify"}) {
		t.Fatal("identical tool call sequence should match")
	}
	for _, actual := range [][]string{{"lookup", "verify", "lookup"}, {"lookup", "verify"}, {"lookup", "lookup", "lookup"}} {
		if sameToolCallSequence([]string{"lookup", "lookup", "verify"}, actual) {
			t.Fatalf("sequence %v unexpectedly matched", actual)
		}
	}
}

func TestBuildEvalToolsRequiresDeterministicFixtureOutput(t *testing.T) {
	_, err := buildEvalTools([]evalTool{{Name: "lookup", Description: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}})
	if err == nil {
		t.Fatal("expected mock_output to be required")
	}
}
