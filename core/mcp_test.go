package tel

import (
	"context"
	"encoding/json"
	"testing"
)

type fakeMCPClient struct {
	definitions []MCPTool
	calls       []string
}

func (f *fakeMCPClient) ListTools(context.Context) ([]MCPTool, error) { return f.definitions, nil }

func (f *fakeMCPClient) CallTool(_ context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	f.calls = append(f.calls, name+":"+string(args))
	return json.RawMessage(`{"ok":true}`), nil
}

func TestToolsFromMCPDiscoversAndCallsTools(t *testing.T) {
	client := &fakeMCPClient{definitions: []MCPTool{{
		Name: "lookup", Description: "Look up a record.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`),
	}}}
	tools, err := ToolsFromMCP(context.Background(), client)
	if err != nil || len(tools) != 1 {
		t.Fatalf("MCP tools discovery failed: tools=%+v err=%v", tools, err)
	}
	result, err := tools[0].Execute(context.Background(), json.RawMessage(`{"id":"42"}`))
	if err != nil || string(result) != `{"ok":true}` {
		t.Fatalf("MCP tool invocation failed: result=%s err=%v", result, err)
	}
	if len(client.calls) != 1 || client.calls[0] != `lookup:{"id":"42"}` {
		t.Fatalf("unexpected MCP invocation: %v", client.calls)
	}
}

func TestToolsFromMCPRejectsDuplicateNames(t *testing.T) {
	client := &fakeMCPClient{definitions: []MCPTool{{Name: "same"}, {Name: "same"}}}
	if _, err := ToolsFromMCP(context.Background(), client); err == nil {
		t.Fatal("expected duplicate MCP tool to fail")
	}
}
