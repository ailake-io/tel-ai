package main

import (
	"testing"

	"github.com/tel-ai/tel/core/providers"
)

func TestProviderFactorySelectsNativeProviders(t *testing.T) {
	tests := []struct {
		protocol string
		baseURL  string
		wantName string
	}{
		{protocol: "openai-compatible", baseURL: "http://local/v1", wantName: "openai-compatible"},
		{protocol: "openrouter", wantName: "openrouter"},
		{protocol: "anthropic", wantName: "anthropic"},
		{protocol: "cohere", wantName: "cohere"},
		{protocol: "mistral", wantName: "mistral"},
		{protocol: "xai", wantName: "xai"},
		{protocol: "deepseek", wantName: "deepseek"},
		{protocol: "gemini", wantName: "gemini"},
	}
	for _, test := range tests {
		t.Run(test.protocol, func(t *testing.T) {
			provider, err := newProvider(stdioProviderConfig{
				Type: test.protocol, BaseURL: test.baseURL,
				Capabilities: providers.Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true},
			}, "test-key")
			if err != nil {
				t.Fatal(err)
			}
			if provider.Name() != test.wantName {
				t.Fatalf("provider name = %q, want %q", provider.Name(), test.wantName)
			}
			if provider.Capabilities("test-model").ToolCalling == false {
				t.Fatal("expected provider to declare tool calling")
			}
		})
	}
	if _, err := newProvider(stdioProviderConfig{Type: "unknown"}, ""); err == nil {
		t.Fatal("expected unsupported provider protocol error")
	}
}

func TestAnthropicProviderDeclaresStructuredOutput(t *testing.T) {
	provider, err := newProvider(stdioProviderConfig{Type: "anthropic"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if !provider.Capabilities("claude").StructuredOutput {
		t.Fatal("Anthropic structured output should be supported")
	}
	if _, ok := provider.(providers.StreamProvider); !ok {
		t.Fatal("Anthropic adapter should implement streaming")
	}
}

func TestConfiguredProviderBuildsFallbackChain(t *testing.T) {
	provider, err := configuredProvider(stdioProviderConfig{
		Type: "openai-compatible", Name: "primary", BaseURL: "http://primary/v1",
		Fallbacks: []stdioProviderConfig{{Type: "openai-compatible", Name: "backup", BaseURL: "http://backup/v1", Model: "backup-model"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if provider.Name() != "primary -> backup[backup-model]" {
		t.Fatalf("provider chain name = %q", provider.Name())
	}
}
