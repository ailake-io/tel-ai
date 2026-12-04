package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNamedCompatibleProvidersUseTheirConfiguredChatEndpoint(t *testing.T) {
	tests := []struct {
		name string
		new  func(CompatibleConfig) (*OpenAICompatible, error)
	}{
		{"mistral", NewMistral}, {"xai", NewXAI}, {"deepseek", NewDeepSeek},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
					t.Errorf("request %s %s", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer local-test" {
					t.Errorf("authorization header=%q", r.Header.Get("Authorization"))
				}
				_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`))
			}))
			defer server.Close()
			provider, err := test.new(CompatibleConfig{BaseURL: server.URL + "/v1", APIKey: "local-test"})
			if err != nil {
				t.Fatal(err)
			}
			if provider.Name() != test.name {
				t.Fatalf("provider name=%q", provider.Name())
			}
			response, err := provider.Generate(context.Background(), Request{Model: "fixture", Messages: []Message{{Role: "user", Content: "hello"}}})
			if err != nil {
				t.Fatal(err)
			}
			if response.Text != "ok" || response.Usage.InputTokens != 2 {
				t.Fatalf("response=%+v", response)
			}
		})
	}
}

func TestNamedCompatibleProvidersAcceptStandardSSEAndUsageEvents(t *testing.T) {
	tests := []struct {
		name string
		new  func(CompatibleConfig) (*OpenAICompatible, error)
	}{
		{"mistral", NewMistral}, {"xai", NewXAI}, {"deepseek", NewDeepSeek},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer stream-test" {
					t.Errorf("unexpected stream request: %s %s authorization=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
				_, _ = fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2}}\n\n")
				_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
			}))
			defer server.Close()
			provider, err := test.new(CompatibleConfig{BaseURL: server.URL + "/v1", APIKey: "stream-test", HTTPClient: server.Client()})
			if err != nil {
				t.Fatal(err)
			}
			var deltas strings.Builder
			response, err := provider.Stream(context.Background(), Request{Model: "fixture", Messages: []Message{{Role: "user", Content: "hi"}}}, func(chunk Chunk) error {
				deltas.WriteString(chunk.TextDelta)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if response.Text != "hello" || deltas.String() != "hello" || response.Usage.InputTokens != 5 || response.Usage.OutputTokens != 2 {
				t.Fatalf("unexpected %s stream: response=%+v deltas=%q", test.name, response, deltas.String())
			}
		})
	}
}

func TestDeepSeekDoesNotAdvertiseSchemaConstrainedOutput(t *testing.T) {
	provider, err := NewDeepSeek(CompatibleConfig{})
	if err != nil {
		t.Fatal(err)
	}
	capabilities := provider.Capabilities("deepseek-v4-pro")
	if !capabilities.Streaming || !capabilities.ToolCalling || capabilities.StructuredOutput {
		t.Fatalf("capabilities=%+v", capabilities)
	}
}
