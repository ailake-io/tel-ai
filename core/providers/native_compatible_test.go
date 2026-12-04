package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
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
