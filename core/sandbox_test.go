package tel

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func TestWASMToolRunsInCapabilityFreeRuntime(t *testing.T) {
	tool, err := WASMTool("echo", "Return the input.", json.RawMessage(`{"type":"object"}`), echoJSONWASM(), WASMSandboxConfig{})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := NewAgent(AgentConfig{
		Model: "fixture", Provider: sandboxTestProvider{}, Instructions: "test",
		Tools: []Tool{tool}, MaxSteps: 1, MaxOutputTokens: 8, Timeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	input := json.RawMessage(`{"value":"isolated"}`)
	output, err := agent.tools["echo"].Execute(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if string(output) != string(input) {
		t.Fatalf("WASM output = %s; want %s", output, input)
	}
}

func TestWASMToolCancelsInfiniteLoop(t *testing.T) {
	_, err := WASMTool("loop", "Loop forever.", json.RawMessage(`{"type":"object"}`), loopJSONWASM(), WASMSandboxConfig{Timeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = executeWASMTool(context.Background(), loopJSONWASM(), []byte(`{}`), WASMSandboxConfig{
		Timeout: 100 * time.Millisecond, MemoryPages: 1, MaxInputBytes: 32, MaxOutputBytes: 32,
	})
	if err == nil || !strings.Contains(err.Error(), "run WASM tool") {
		t.Fatalf("loop error = %v; want timeout/trap from invocation", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("sandbox timeout took %s", elapsed)
	}
}

func TestWASMToolValidatesBoundsAndModuleABI(t *testing.T) {
	if _, err := WASMTool("bad", "bad", json.RawMessage(`{"type":"object"}`), []byte{0}, WASMSandboxConfig{MemoryPages: 1025}); err == nil {
		t.Fatal("expected invalid sandbox limits to fail")
	}
	_, err := executeWASMTool(context.Background(), []byte{0, 1, 2}, []byte(`{}`), WASMSandboxConfig{
		Timeout: time.Second, MemoryPages: 1, MaxInputBytes: 32, MaxOutputBytes: 32,
	})
	if err == nil || !strings.Contains(err.Error(), "compile WASM tool") {
		t.Fatalf("invalid module error = %v", err)
	}
}

func TestDocumentedEchoModuleUsesWASMToolABI(t *testing.T) {
	module, err := os.ReadFile(filepath.Join("..", "examples", "wasm", "echo_json.wasm"))
	if err != nil {
		t.Fatal(err)
	}
	output, err := executeWASMTool(context.Background(), module, []byte(`{"query":"hello"}`), WASMSandboxConfig{
		Timeout: time.Second, MemoryPages: 2, MaxInputBytes: 64, MaxOutputBytes: 64,
	})
	if err != nil || string(output) != `{"query":"hello"}` {
		t.Fatalf("documented module output=%s err=%v", output, err)
	}
}

type sandboxTestProvider struct{}

func (sandboxTestProvider) Name() string { return "sandbox-test" }
func (sandboxTestProvider) Capabilities(string) providers.Capabilities {
	return providers.Capabilities{ToolCalling: true}
}
func (sandboxTestProvider) Generate(context.Context, providers.Request) (providers.Response, error) {
	return providers.Response{}, nil
}

func echoJSONWASM() []byte {
	return wasmModule([]byte{0x00, 0x41, 0x00, 0x0b}, []byte{
		0x00, 0x20, 0x00, 0xad, 0x42, 0x20, 0x86, 0x20, 0x01, 0xad, 0x84, 0x0b,
	})
}

func loopJSONWASM() []byte {
	return wasmModule([]byte{0x00, 0x41, 0x00, 0x0b}, []byte{
		0x00, 0x03, 0x40, 0x0c, 0x00, 0x0b, 0x42, 0x00, 0x0b,
	})
}

func wasmModule(allocBody, runBody []byte) []byte {
	module := []byte{0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00}
	module = appendWASMSection(module, 1, []byte{
		0x02,
		0x60, 0x01, 0x7f, 0x01, 0x7f,
		0x60, 0x02, 0x7f, 0x7f, 0x01, 0x7e,
	})
	module = appendWASMSection(module, 3, []byte{0x02, 0x00, 0x01})
	module = appendWASMSection(module, 5, []byte{0x01, 0x01, 0x01, 0x01})
	exports := []byte{0x03}
	exports = appendWASMExport(exports, "memory", 0x02, 0x00)
	exports = appendWASMExport(exports, "alloc", 0x00, 0x00)
	exports = appendWASMExport(exports, "run", 0x00, 0x01)
	module = appendWASMSection(module, 7, exports)
	code := []byte{0x02}
	code = appendWASMBody(code, allocBody)
	code = appendWASMBody(code, runBody)
	module = appendWASMSection(module, 10, code)
	return module
}

func appendWASMExport(section []byte, name string, kind, index byte) []byte {
	section = append(section, byte(len(name)))
	section = append(section, []byte(name)...)
	return append(section, kind, index)
}

func appendWASMBody(section, body []byte) []byte {
	section = append(section, byte(len(body)))
	return append(section, body...)
}

func appendWASMSection(module []byte, id byte, payload []byte) []byte {
	module = append(module, id, byte(len(payload)))
	return append(module, payload...)
}
