package main

import (
	"fmt"

	"github.com/tel-ai/tel/core/providers"
)

func newProvider(config stdioProviderConfig, apiKey string) (providers.Provider, error) {
	switch config.Type {
	case "", "openai-compatible":
		return providers.NewOpenAICompatible(providers.CompatibleConfig{
			Name: config.Name, BaseURL: config.BaseURL, APIKey: apiKey,
			Capabilities: config.Capabilities,
		})
	case "openrouter":
		return providers.NewOpenRouter(providers.CompatibleConfig{
			Name: config.Name, BaseURL: config.BaseURL, APIKey: apiKey,
			Capabilities: config.Capabilities,
		})
	case "anthropic":
		return providers.NewAnthropic(providers.AnthropicConfig{
			BaseURL: config.BaseURL, APIKey: apiKey,
		})
	case "gemini":
		return providers.NewGeminiInteractions(providers.GeminiConfig{
			BaseURL: config.BaseURL, APIKey: apiKey,
		})
	default:
		return nil, fmt.Errorf("unsupported provider protocol %q", config.Type)
	}
}
