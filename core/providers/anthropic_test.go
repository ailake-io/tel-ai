package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestAnthropicGenerateMapsToolsHistoryStructuredOutputAndUsage(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1/messages" {
			t.Errorf("request path = %s", request.URL.Path)
		}
		if request.Header.Get("x-api-key") != "anthropic-secret" || request.Header.Get("anthropic-version") != anthropicVersion {
			t.Error("Anthropic authentication/version headers are missing")
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		system := body["system"].([]any)[0].(map[string]any)
		if system["text"] != "Be concise." || body["max_tokens"] != float64(40) {
			t.Errorf("system or token cap missing: %#v", body)
		}
		ephemeral := map[string]any{"type": "ephemeral"}
		tools := body["tools"].([]any)
		lastMessage := body["messages"].([]any)[2].(map[string]any)["content"].([]any)[0].(map[string]any)
		for name, got := range map[string]any{"system": system["cache_control"], "tool": tools[len(tools)-1].(map[string]any)["cache_control"], "last message": lastMessage["cache_control"]} {
			if fmt.Sprint(got) != fmt.Sprint(ephemeral) {
				t.Errorf("%s cache breakpoint = %#v", name, got)
			}
		}
		messages := body["messages"].([]any)
		toolResult := messages[2].(map[string]any)
		block := toolResult["content"].([]any)[0].(map[string]any)
		if toolResult["role"] != "user" || block["type"] != "tool_result" || block["tool_use_id"] != "call-1" || block["content"] != `{"value":2}` {
			t.Errorf("Anthropic tool_result mapping is wrong: %#v", toolResult)
		}
		if _, hasText := block["text"]; hasText {
			t.Errorf("tool result was incorrectly encoded as text field: %#v", block)
		}
		format := body["output_config"].(map[string]any)["format"].(map[string]any)
		if format["type"] != "json_schema" {
			t.Errorf("structured output config missing: %#v", format)
		}
		return responseFor(request, http.StatusOK, "application/json", `{"content":[{"type":"text","text":"{\"answer\":42}"}],"stop_reason":"end_turn","usage":{"input_tokens":17,"output_tokens":6,"cache_read_input_tokens":900,"cache_creation_input_tokens":50}}`), nil
	})}
	provider, err := NewAnthropic(AnthropicConfig{BaseURL: "https://anthropic.test", APIKey: "anthropic-secret", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Generate(context.Background(), Request{
		Model: "claude-test", MaxOutputTokens: 40,
		Messages: []Message{
			{Role: "system", Content: "Be concise."},
			{Role: "user", Content: "Calculate"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"key":"x"}`)}}},
			{Role: "tool", ToolCallID: "call-1", Content: `{"value":2}`},
		},
		Tools:        []Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"number"}},"required":["answer"],"additionalProperties":false}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != `{"answer":42}` || result.Usage.InputTokens != 17 || result.Usage.OutputTokens != 6 || result.Usage.CacheReadTokens != 900 || result.Usage.CacheWriteTokens != 50 {
		t.Fatalf("unexpected Anthropic response: %+v", result)
	}
}

func TestAnthropicStreamAssemblesToolInputAndTokenUsage(t *testing.T) {
	sse := func(event map[string]any) string {
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("data: %s\n\n", encoded)
	}
	sseBody := sse(map[string]any{"type": "message_start", "message": map[string]any{"usage": map[string]any{"input_tokens": 9}}}) +
		sse(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}) +
		sse(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "Looking"}}) +
		sse(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "tool-1", "name": "lookup", "input": map[string]any{}}}) +
		sse(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"city":`}}) +
		sse(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `"Paris"}`}}) +
		sse(map[string]any{"type": "message_delta", "delta": map[string]any{"stop_reason": "tool_use"}, "usage": map[string]any{"output_tokens": 5}}) +
		sse(map[string]any{"type": "message_stop"})
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var wire struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(request.Body).Decode(&wire); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !wire.Stream {
			t.Error("stream was not requested")
		}
		return responseFor(request, http.StatusOK, "text/event-stream", sseBody), nil
	})}
	provider, err := NewAnthropic(AnthropicConfig{BaseURL: "https://anthropic.test", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	var textDeltas []string
	result, err := provider.Stream(context.Background(), Request{Model: "claude-test", MaxOutputTokens: 20}, func(chunk Chunk) error {
		if chunk.TextDelta != "" {
			textDeltas = append(textDeltas, chunk.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "Looking" || result.StopReason != "tool_use" || result.Usage.InputTokens != 9 || result.Usage.OutputTokens != 5 {
		t.Fatalf("unexpected streamed Anthropic result: %+v", result)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "tool-1" || result.ToolCalls[0].Name != "lookup" || string(result.ToolCalls[0].Arguments) != `{"city":"Paris"}` {
		t.Fatalf("tool input was not assembled: %+v", result.ToolCalls)
	}
	if strings.Join(textDeltas, "") != "Looking" {
		t.Fatalf("unexpected text deltas: %#v", textDeltas)
	}
}
