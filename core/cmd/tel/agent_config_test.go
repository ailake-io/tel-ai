package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAgentFileConfigJSONAndYAML(t *testing.T) {
	tests := []struct {
		name string
		ext  string
		body string
	}{
		{
			name: "JSON",
			ext:  ".json",
			body: `{"version":1,"model":"fixture-model","instructions":"Be concise.","provider":{"type":"openai-compatible","base_url":"http://localhost:1234/v1","capabilities":{"streaming":true},"fallbacks":[{"type":"anthropic","model":"claude-fallback"}]},"output_schema":{"type":"object","properties":{"answer":{"type":"string"}}}}`,
		},
		{
			name: "YAML",
			ext:  ".yaml",
			body: "version: 1\nmodel: fixture-model\ninstructions: Be concise.\nprovider:\n  type: openai-compatible\n  base_url: http://localhost:1234/v1\n  capabilities:\n    streaming: true\n  fallbacks:\n    - type: anthropic\n      model: claude-fallback\noutput_schema:\n  type: object\n  properties:\n    answer:\n      type: string\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent"+test.ext)
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			config, err := readAgentFileConfig(path)
			if err != nil {
				t.Fatal(err)
			}
			if config.Model != "fixture-model" || config.Provider.BaseURL != "http://localhost:1234/v1" {
				t.Fatalf("decoded config = %+v", config)
			}
			if len(config.Provider.Fallbacks) != 1 || config.Provider.Fallbacks[0].Model != "claude-fallback" {
				t.Fatalf("provider fallbacks = %+v", config.Provider.Fallbacks)
			}
			var schema map[string]any
			if err := json.Unmarshal(config.OutputSchema, &schema); err != nil {
				t.Fatalf("decode output schema: %v", err)
			}
			if schema["type"] != "object" {
				t.Fatalf("output schema = %v", schema)
			}
		})
	}
}

func TestReadAgentFileConfigRejectsUnknownFieldsAndMultipleDocuments(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "unknown field", body: "version: 1\nmodel: x\ninstructions: y\nprovider:\n  type: openai-compatible\n  base_url: http://localhost/v1\ntools: []\n"},
		{name: "multiple documents", body: "version: 1\nmodel: x\ninstructions: y\nprovider:\n  type: openai-compatible\n  base_url: http://localhost/v1\n---\nversion: 1\n"},
		{name: "unsupported version", body: "version: 2\nmodel: x\ninstructions: y\nprovider:\n  type: openai-compatible\n  base_url: http://localhost/v1\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.yaml")
			if err := os.WriteFile(path, []byte(test.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readAgentFileConfig(path); err == nil {
				t.Fatal("expected config validation error")
			}
		})
	}
}

func TestRunConfiguredAgentFromYAML(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("request path = %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"configured reply"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":2}}`)
	}))
	defer server.Close()
	config := "version: 1\nname: demo\nmodel: fixture-model\ninstructions: Answer briefly.\nprovider:\n  type: openai-compatible\n  name: fixture\n  base_url: " + server.URL + "/v1\n"
	path := filepath.Join(t.TempDir(), "agent.yaml")
	if err := os.WriteFile(path, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEL_TRACE_DIR", t.TempDir())

	oldStdout, oldStderr := os.Stdout, os.Stderr
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stderrRead, stderrWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = stdoutWrite, stderrWrite
	commandErr := runConfiguredAgent([]string{"--config", path, "--input", "hello"})
	os.Stdout, os.Stderr = oldStdout, oldStderr
	_ = stdoutWrite.Close()
	_ = stderrWrite.Close()
	stdout, readOutErr := io.ReadAll(stdoutRead)
	stderr, readErrErr := io.ReadAll(stderrRead)
	_ = stdoutRead.Close()
	_ = stderrRead.Close()
	if readOutErr != nil || readErrErr != nil {
		t.Fatalf("read command output: stdout=%v stderr=%v", readOutErr, readErrErr)
	}
	if commandErr != nil {
		t.Fatalf("runConfiguredAgent: %v (stderr: %s)", commandErr, stderr)
	}
	if strings.TrimSpace(string(stdout)) != "configured reply" {
		t.Fatalf("stdout = %q", stdout)
	}
	if !strings.Contains(string(stderr), "run_id:") {
		t.Fatalf("stderr = %q; want run ID", stderr)
	}
}

func TestHasConfigFlag(t *testing.T) {
	if !hasConfigFlag([]string{"--input=hi", "--config=agent.json"}) ||
		hasConfigFlag([]string{"--input", "--config"}) ||
		hasConfigFlag([]string{"--input", "hi"}) {
		t.Fatal("config flag detection failed")
	}
}

func TestWorkflowEnqueueSharedContractVector(t *testing.T) {
	data, err := os.ReadFile("../../../testdata/contracts/workflow_enqueue.json")
	if err != nil {
		t.Fatal(err)
	}
	var command workflowCommand
	if err := json.Unmarshal(data, &command); err != nil {
		t.Fatal(err)
	}
	if command.Action != "enqueue" || command.Name != "invoice" || command.Version != "v1" || command.IdempotencyKey != "invoice:inv-42" {
		t.Fatalf("contract command = %+v", command)
	}
	var input map[string]any
	if err := json.Unmarshal(command.Input, &input); err != nil || input["invoice_id"] != "inv-42" {
		t.Fatalf("contract input = %s (%v)", command.Input, err)
	}
}

func TestRunCommandKeepsJSONLinesMode(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"stdio reply"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	t.Setenv("TEL_TRACE_DIR", t.TempDir())
	request := `{"model":"fixture-model","instructions":"Be concise.","input":"hello","max_steps":1,"max_output_tokens":32,"timeout_millis":5000,"provider":{"type":"openai-compatible","base_url":"` + server.URL + `/v1"}}` + "\n"
	stdinRead, stdinWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(stdinWrite, request); err != nil {
		t.Fatal(err)
	}
	_ = stdinWrite.Close()
	oldStdin, oldStdout := os.Stdin, os.Stdout
	stdoutRead, stdoutWrite, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdin, os.Stdout = stdinRead, stdoutWrite
	commandErr := runCommand([]string{"--stdio"})
	os.Stdin, os.Stdout = oldStdin, oldStdout
	_ = stdoutWrite.Close()
	_ = stdinRead.Close()
	stdout, readErr := io.ReadAll(stdoutRead)
	_ = stdoutRead.Close()
	if readErr != nil {
		t.Fatal(readErr)
	}
	if commandErr != nil {
		t.Fatalf("runCommand --stdio: %v", commandErr)
	}
	if !strings.Contains(string(stdout), `"output":"stdio reply"`) {
		t.Fatalf("JSON-lines output = %s", stdout)
	}
}
