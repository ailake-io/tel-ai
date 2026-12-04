package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func responseFor(request *http.Request, status int, contentType, body string) *http.Response {
	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": []string{contentType}},
		Body: io.NopCloser(strings.NewReader(body)), Request: request,
	}
}

func TestOpenAICompatibleGenerateSerializesToolHistoryAndUsage(t *testing.T) {
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("request path = %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-secret" {
			t.Error("authorization header missing")
		}
		var request map[string]any
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		messages := request["messages"].([]any)
		assistant := messages[1].(map[string]any)
		tool := messages[2].(map[string]any)
		if assistant["tool_calls"].([]any)[0].(map[string]any)["id"] != "call-1" {
			t.Errorf("assistant tool call not serialized: %#v", assistant)
		}
		if tool["tool_call_id"] != "call-1" || tool["content"] != `{"ok":true}` {
			t.Errorf("tool result not serialized: %#v", tool)
		}
		if request["max_tokens"] != float64(55) {
			t.Errorf("max_tokens = %#v", request["max_tokens"])
		}
		return responseFor(r, http.StatusOK, "application/json", `{"choices":[{"finish_reason":"stop","message":{"content":"answer"}}],"usage":{"prompt_tokens":13,"completion_tokens":7}}`), nil
	})}
	provider, err := NewOpenAICompatible(CompatibleConfig{
		BaseURL: "http://provider.test/v1", APIKey: "test-secret", HTTPClient: client,
	})
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Generate(context.Background(), Request{
		Model: "test-model", MaxOutputTokens: 55,
		Messages: []Message{
			{Role: "user", Content: "find it"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "call-1", Name: "lookup", Arguments: json.RawMessage(`{"q":"x"}`)}}},
			{Role: "tool", ToolCallID: "call-1", Content: `{"ok":true}`},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "answer" || response.Usage.InputTokens != 13 || response.Usage.OutputTokens != 7 {
		t.Fatalf("unexpected response: %+v", response)
	}
}

func TestOpenAICompatibleStreamAssemblesToolCallDeltas(t *testing.T) {
	encodeEvent := func(delta map[string]any, finishReason string) string {
		choice := map[string]any{"delta": delta}
		if finishReason != "" {
			choice["finish_reason"] = finishReason
		}
		encoded, err := json.Marshal(map[string]any{"choices": []any{choice}})
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("data: %s\n\n", encoded)
	}
	body := encodeEvent(map[string]any{"content": "Hi"}, "") +
		encodeEvent(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "id": "id-1", "function": map[string]any{"name": "lookup", "arguments": `{"q":`},
		}}}, "") +
		encodeEvent(map[string]any{"tool_calls": []any{map[string]any{
			"index": 0, "function": map[string]any{"arguments": `"x"}`},
		}}}, "tool_calls") + "data: [DONE]\n\n"
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		var request struct {
			Stream        bool `json:"stream"`
			StreamOptions struct {
				IncludeUsage bool `json:"include_usage"`
			} `json:"stream_options"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if !request.Stream {
			t.Error("stream flag was not set")
		}
		if !request.StreamOptions.IncludeUsage {
			t.Error("streaming usage was not requested")
		}
		return responseFor(r, http.StatusOK, "text/event-stream", body), nil
	})}
	provider, err := NewOpenAICompatible(CompatibleConfig{
		BaseURL: "http://provider.test/v1", HTTPClient: client,
		Capabilities: Capabilities{Streaming: true, ToolCalling: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	var deltas []string
	response, err := provider.Stream(context.Background(), Request{Model: "local"}, func(chunk Chunk) error {
		if chunk.TextDelta != "" {
			deltas = append(deltas, chunk.TextDelta)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if response.Text != "Hi" || len(response.ToolCalls) != 1 {
		t.Fatalf("unexpected streamed response: %+v", response)
	}
	if response.ToolCalls[0].Name != "lookup" || string(response.ToolCalls[0].Arguments) != `{"q":"x"}` {
		t.Fatalf("tool call deltas not assembled: %+v", response.ToolCalls[0])
	}
	if len(deltas) != 1 || strings.Join(deltas, "") != "Hi" {
		t.Fatalf("unexpected text deltas: %#v", deltas)
	}
}

func TestOpenAICompatibleRejectsUnsupportedFeaturesBeforeNetwork(t *testing.T) {
	provider, err := NewOpenAICompatible(CompatibleConfig{BaseURL: "http://provider.test"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = provider.Generate(context.Background(), Request{
		Model: "m", Tools: []Tool{{Name: "tool", InputSchema: json.RawMessage(`{}`)}},
	})
	if err == nil || !strings.Contains(err.Error(), "does not declare tool-calling") {
		t.Fatalf("expected capability error, got %v", err)
	}
}

func TestOpenRouterUsesDefaultEndpointAndCapabilities(t *testing.T) {
	var endpoint string
	var authorization string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		endpoint = r.URL.String()
		authorization = r.Header.Get("Authorization")
		return responseFor(r, http.StatusOK, "application/json", `{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`), nil
	})}
	provider, err := NewOpenRouter(CompatibleConfig{APIKey: "router-secret", HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	if provider.Name() != "openrouter" {
		t.Fatalf("provider name = %q", provider.Name())
	}
	capabilities := provider.Capabilities("test-model")
	if !capabilities.Streaming || !capabilities.ToolCalling || !capabilities.StructuredOutput {
		t.Fatalf("default capabilities = %+v", capabilities)
	}
	if _, err := provider.Generate(context.Background(), Request{Model: "test-model", Messages: []Message{{Role: "user", Content: "hi"}}}); err != nil {
		t.Fatal(err)
	}
	if endpoint != "https://openrouter.ai/api/v1/chat/completions" || authorization != "Bearer router-secret" {
		t.Fatalf("endpoint/auth = %q / %q", endpoint, authorization)
	}
}
