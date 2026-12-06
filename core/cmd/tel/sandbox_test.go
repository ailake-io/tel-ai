package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/tel-ai/tel/core/providers"
)

func TestStdioRunsSandboxedToolInsideEngine(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "..", "..", "examples", "wasm", "echo_json.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	var requests atomic.Uint32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if requests.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","tool_calls":[{"id":"call-1","type":"function","function":{"name":"echo","arguments":"{\"value\":\"sandbox\"}"}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
			return
		}
		found := false
		for _, message := range request.Messages {
			if message.Role == "tool" && message.Content == `{"value":"sandbox"}` {
				found = true
			}
		}
		if !found {
			t.Errorf("second model request did not include sandbox output: %+v", request.Messages)
		}
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"sandbox complete"},"finish_reason":"stop"}],"usage":{"prompt_tokens":6,"completion_tokens":2}}`)
	}))
	defer server.Close()
	t.Setenv("TEL_TRACE_DIR", t.TempDir())
	request := map[string]any{
		"model": "fixture-model", "instructions": "Call echo.", "input": "test",
		"max_steps": 2, "max_output_tokens": 16, "timeout_millis": 5000,
		"provider": map[string]any{
			"type": "openai-compatible", "base_url": server.URL + "/v1",
			"capabilities": providers.Capabilities{ToolCalling: true},
		},
		"tools": []any{map[string]any{
			"name": "echo", "description": "Echo JSON", "input_schema": map[string]any{"type": "object"},
			"sandbox_module": module,
			"sandbox":        map[string]any{"timeout_millis": 5000, "memory_pages": 2},
		}},
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = fmt.Fprintf(stdinWrite, "%s\n", encoded)
	_ = stdinWrite.Close()
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStdin, oldStdout := os.Stdin, os.Stdout
	os.Stdin, os.Stdout = stdinRead, stdoutWrite
	commandErr := runStdio()
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdinRead.Close()
	_ = stdoutWrite.Close()
	output, readErr := io.ReadAll(stdoutRead)
	_ = stdoutRead.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if commandErr != nil {
		t.Fatalf("runStdio: %v; stdout=%s", commandErr, output)
	}
	if requests.Load() != 2 || strings.Contains(string(output), `"type":"tool.call"`) || !strings.Contains(string(output), `"output":"sandbox complete"`) {
		t.Fatalf("unexpected sandbox protocol output or model request count (%d): %s", requests.Load(), output)
	}
}
