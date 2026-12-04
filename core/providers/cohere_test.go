package providers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCohereChatV2GenerateToolCalls(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/chat" || r.Header.Get("Authorization") != "Bearer test-key" {
			t.Errorf("request: %s auth=%q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["model"] != "command-a" || body["stream"] != nil {
			t.Errorf("body=%v", body)
		}
		format := body["response_format"].(map[string]any)
		if format["type"] != "json_object" || format["schema"] == nil {
			t.Errorf("response format=%v", format)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"message":{"content":[{"type":"text","text":"checking"}],"tool_calls":[{"id":"call-1","type":"function","function":{"name":"lookup","arguments":"{\"q\":\"hi\"}"}}]},"finish_reason":"TOOL_CALL","usage":{"tokens":{"input_tokens":8,"output_tokens":3}}}`))
	}))
	defer server.Close()
	p, _ := NewCohere(CohereConfig{BaseURL: server.URL, APIKey: "test-key"})
	result, err := p.Generate(context.Background(), Request{Model: "command-a", MaxOutputTokens: 50, Messages: []Message{{Role: "user", Content: "hi"}}, Tools: []Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}}, OutputSchema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"]}`)})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "checking" || len(result.ToolCalls) != 1 || result.ToolCalls[0].Name != "lookup" || result.Usage.InputTokens != 8 || result.Usage.OutputTokens != 3 {
		t.Fatalf("response=%+v", result)
	}
}

func TestCohereChatV2StreamsTextAndToolArguments(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept") != "text/event-stream" {
			t.Errorf("Accept=%q", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("event: content-delta\ndata: {\"type\":\"content-delta\",\"delta\":{\"message\":{\"content\":{\"text\":\"hello\"}}}}\n\n" +
			"event: tool-call-start\ndata: {\"type\":\"tool-call-start\",\"index\":0,\"delta\":{\"message\":{\"tool_calls\":{\"id\":\"tc1\",\"function\":{\"name\":\"lookup\",\"arguments\":\"\"}}}}}\n\n" +
			"event: tool-call-delta\ndata: {\"type\":\"tool-call-delta\",\"index\":0,\"delta\":{\"message\":{\"tool_calls\":{\"function\":{\"arguments\":\"{\\\"x\\\":1}\"}}}}}\n\n" +
			"event: tool-call-end\ndata: {\"type\":\"tool-call-end\",\"index\":0}\n\n" +
			"event: message-end\ndata: {\"type\":\"message-end\",\"delta\":{\"finish_reason\":\"TOOL_CALL\",\"usage\":{\"tokens\":{\"input_tokens\":4,\"output_tokens\":2}}}}\n\n"))
	}))
	defer server.Close()
	p, _ := NewCohere(CohereConfig{BaseURL: server.URL})
	var deltas []string
	result, err := p.Stream(context.Background(), Request{Model: "command-a", MaxOutputTokens: 50, Messages: []Message{{Role: "user", Content: "hi"}}}, func(c Chunk) error {
		if c.TextDelta != "" {
			deltas = append(deltas, c.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(deltas, "") != "hello" || result.Text != "hello" || len(result.ToolCalls) != 1 || string(result.ToolCalls[0].Arguments) != `{"x":1}` || result.Usage.InputTokens != 4 {
		t.Fatalf("response=%+v chunks=%v", result, deltas)
	}
}
