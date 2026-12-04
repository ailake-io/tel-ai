package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

func TestGeminiInteractionsEncodesStatelessToolHistoryAndStructuredOutput(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Path != "/v1beta/interactions" || request.Header.Get("x-goog-api-key") != "gemini-secret" {
			t.Errorf("unexpected request endpoint or auth: %s", request.URL)
		}
		var body map[string]any
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if body["store"] != false || body["model"] != "gemini-test" {
			t.Errorf("request should be stateless and target the selected model: %#v", body)
		}
		input := body["input"].([]any)
		if len(input) != 3 || input[0].(map[string]any)["type"] != "user_input" || input[1].(map[string]any)["type"] != "function_call" || input[2].(map[string]any)["type"] != "function_result" {
			t.Fatalf("history steps were not mapped: %#v", input)
		}
		format := body["response_format"].(map[string]any)
		if format["mime_type"] != "application/json" || body["system_instruction"] != "Be accurate." {
			t.Errorf("structured output or system instruction missing: %#v", body)
		}
		return responseFor(request, http.StatusOK, "application/json", `{"status":"completed","output_text":"{\"answer\":42}","usage":{"total_input_tokens":19,"total_output_tokens":8},"steps":[{"type":"model_output","content":[{"type":"text","text":"{\"answer\":42}"}]}]}`), nil
	})}
	provider, err := NewGeminiInteractions(GeminiConfig{APIKey: "gemini-secret", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Generate(context.Background(), Request{
		Model: "gemini-test", MaxOutputTokens: 60,
		Messages: []Message{
			{Role: "system", Content: "Be accurate."},
			{Role: "user", Content: "Compute"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "lookup", Arguments: json.RawMessage(`{"key":"x"}`)}}},
			{Role: "tool", ToolCallID: "c1", Content: `{"value":42}`},
		},
		Tools:        []Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}},
		OutputSchema: json.RawMessage(`{"type":"object","properties":{"answer":{"type":"number"}},"required":["answer"],"additionalProperties":false}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != `{"answer":42}` || result.StopReason != "completed" || result.Usage.InputTokens != 19 || result.Usage.OutputTokens != 8 {
		t.Fatalf("unexpected Gemini interaction result: %+v", result)
	}
}

func TestGeminiInteractionsStreamParsesTextAndFunctionCalls(t *testing.T) {
	sse := func(event map[string]any) string {
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("data: %s\n\n", encoded)
	}
	streamBody := sse(map[string]any{"event_type": "step.start", "index": 1, "step": map[string]any{"type": "function_call", "id": "fc-1", "name": "lookup", "arguments": map[string]any{}}}) +
		sse(map[string]any{"event_type": "step.delta", "index": 1, "delta": map[string]any{"type": "arguments_delta", "arguments": `{"city":`}}) +
		sse(map[string]any{"event_type": "step.delta", "index": 1, "delta": map[string]any{"type": "arguments_delta", "arguments": `"Paris"}`}}) +
		sse(map[string]any{"event_type": "step.delta", "index": 2, "delta": map[string]any{"type": "text", "text": "Done"}}) +
		sse(map[string]any{"event_type": "interaction.completed", "interaction": map[string]any{"status": "requires_action", "usage": map[string]any{"total_input_tokens": 7, "total_output_tokens": 4}}}) +
		"event: done\ndata: [DONE]\n\n"
	client := &http.Client{Transport: roundTripFunc(func(request *http.Request) (*http.Response, error) {
		var body struct {
			Stream bool `json:"stream"`
		}
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !body.Stream {
			t.Error("streaming was not enabled")
		}
		return responseFor(request, http.StatusOK, "text/event-stream", streamBody), nil
	})}
	provider, err := NewGeminiInteractions(GeminiConfig{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	var textDeltas []string
	result, err := provider.Stream(context.Background(), Request{Model: "gemini-test", MaxOutputTokens: 20}, func(chunk Chunk) error {
		if chunk.TextDelta != "" {
			textDeltas = append(textDeltas, chunk.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "Done" || result.StopReason != "requires_action" || result.Usage.InputTokens != 7 || result.Usage.OutputTokens != 4 {
		t.Fatalf("unexpected streamed Gemini response: %+v", result)
	}
	if len(result.ToolCalls) != 1 || result.ToolCalls[0].ID != "fc-1" || result.ToolCalls[0].Name != "lookup" || string(result.ToolCalls[0].Arguments) != `{"city":"Paris"}` {
		t.Fatalf("function call arguments were not assembled: %+v", result.ToolCalls)
	}
	if strings.Join(textDeltas, "") != "Done" {
		t.Fatalf("unexpected text deltas: %#v", textDeltas)
	}
}
