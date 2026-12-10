package tel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func TestTruncateToolResultKeepsValidJSONAndUTF8(t *testing.T) {
	if got := truncateToolResult([]byte(`"short"`), 100); got != `"short"` {
		t.Fatalf("small result changed: %s", got)
	}
	big := []byte(`"` + strings.Repeat("é", 100) + `"`)
	got := truncateToolResult(big, 20)
	var decoded struct {
		Truncated    bool   `json:"truncated"`
		OmittedBytes int    `json:"omitted_bytes"`
		Content      string `json:"content"`
	}
	if err := json.Unmarshal([]byte(got), &decoded); err != nil {
		t.Fatalf("truncated result is not JSON: %v", err)
	}
	if !decoded.Truncated || len(decoded.Content) > 20 || len(decoded.Content)+decoded.OmittedBytes != len(big) || strings.ContainsRune(decoded.Content, '�') {
		t.Fatalf("bad truncation: %+v", decoded)
	}
}

func TestAgentTruncatesLargeToolResultInTranscript(t *testing.T) {
	provider := &scriptedProvider{
		caps: providers.Capabilities{ToolCalling: true},
		responses: []providers.Response{
			{ToolCalls: []providers.ToolCall{{ID: "c1", Name: "dump", Arguments: json.RawMessage(`{}`)}}, Usage: providers.Usage{OutputTokens: 1}},
			{Text: "done", Usage: providers.Usage{OutputTokens: 1}},
		},
	}
	agent, err := NewAgent(AgentConfig{
		Model: "test", Provider: provider, MaxSteps: 3, MaxOutputTokens: 20, Timeout: time.Second,
		MaxToolResultBytes: 64,
		Tools: []Tool{{Name: "dump", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.Marshal(strings.Repeat("x", 10_000))
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Run(context.Background(), "go", nil); err != nil {
		t.Fatal(err)
	}
	requests := provider.requestSnapshot()
	last := requests[len(requests)-1].Messages
	tool := last[len(last)-1]
	if tool.Role != "tool" || len(tool.Content) > 300 || !strings.Contains(tool.Content, `"truncated":true`) {
		t.Fatalf("tool result not truncated: %d bytes", len(tool.Content))
	}
}
