package tel

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

func TestStructuredOutputGetsOneCorrectiveTurn(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","required":["answer"]}`)
	provider := &scriptedProvider{caps: providers.Capabilities{StructuredOutput: true}, responses: []providers.Response{
		{Text: `{"wrong":1}`, Usage: providers.Usage{OutputTokens: 1}},
		{Text: `{"answer":42}`, Usage: providers.Usage{OutputTokens: 1}},
	}}
	agent, err := NewAgent(AgentConfig{Model: "test", Provider: provider, MaxSteps: 3, MaxOutputTokens: 20, Timeout: time.Second, OutputSchema: schema})
	if err != nil {
		t.Fatal(err)
	}
	result, err := agent.Run(context.Background(), "q", nil)
	if err != nil || result.Output != `{"answer":42}` {
		t.Fatalf("result = %+v, err = %v", result, err)
	}
	requests := provider.requestSnapshot()
	last := requests[1].Messages[len(requests[1].Messages)-1]
	if !strings.Contains(last.Content, "missing required field(s): answer") {
		t.Fatalf("corrective message = %q", last.Content)
	}
}

func TestStructuredOutputFailsAfterSecondInvalidReply(t *testing.T) {
	provider := &scriptedProvider{caps: providers.Capabilities{StructuredOutput: true}, responses: []providers.Response{
		{Text: `not json`, Usage: providers.Usage{OutputTokens: 1}},
		{Text: `still not`, Usage: providers.Usage{OutputTokens: 1}},
	}}
	agent, err := NewAgent(AgentConfig{Model: "test", Provider: provider, MaxSteps: 3, MaxOutputTokens: 20, Timeout: time.Second, OutputSchema: json.RawMessage(`{"type":"object"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Run(context.Background(), "q", nil); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Fatalf("err = %v", err)
	}
}

func TestUnknownToolIsReportedToModel(t *testing.T) {
	provider := &scriptedProvider{caps: providers.Capabilities{ToolCalling: true}, responses: []providers.Response{
		{ToolCalls: []providers.ToolCall{{ID: "c1", Name: "lookpu", Arguments: json.RawMessage(`{}`)}}, Usage: providers.Usage{OutputTokens: 1}},
		{Text: "ok", Usage: providers.Usage{OutputTokens: 1}},
	}}
	agent, err := NewAgent(AgentConfig{Model: "test", Provider: provider, MaxSteps: 3, MaxOutputTokens: 20, Timeout: time.Second,
		Tools: []Tool{{Name: "lookup", Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage(`1`), nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := agent.Run(context.Background(), "q", nil); err != nil {
		t.Fatal(err)
	}
	requests := provider.requestSnapshot()
	last := requests[1].Messages[len(requests[1].Messages)-1]
	if last.Role != "tool" || !strings.Contains(last.Content, `unknown tool \"lookpu\"; available tools: lookup`) {
		t.Fatalf("tool message = %+v", last)
	}
}
