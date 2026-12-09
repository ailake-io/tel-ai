package providers

import (
	"errors"
	"net/http"
	"strings"
)

// AzureOpenAIConfig configures the Azure OpenAI v1 Chat Completions endpoint.
// BaseURL should include the resource path, commonly /openai/v1.
type AzureOpenAIConfig struct {
	BaseURL      string
	APIKey       string
	APIVersion   string
	HTTPClient   *http.Client
	Capabilities Capabilities
}

// AzureOpenAI uses Azure's api-key authentication with the OpenAI v1 chat schema.
type AzureOpenAI struct{ *OpenAICompatible }

func NewAzureOpenAI(config AzureOpenAIConfig) (*AzureOpenAI, error) {
	if strings.TrimSpace(config.BaseURL) == "" {
		return nil, errors.New("azure openai: base URL is required")
	}
	capabilities := config.Capabilities
	if capabilities == (Capabilities{}) {
		capabilities = Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
	}
	provider, err := NewOpenAICompatible(CompatibleConfig{Name: "azure-openai", BaseURL: config.BaseURL, APIKey: config.APIKey, HTTPClient: config.HTTPClient, Capabilities: capabilities, APIKeyHeader: "api-key", APIVersion: config.APIVersion})
	if err != nil {
		return nil, err
	}
	return &AzureOpenAI{OpenAICompatible: provider}, nil
}
