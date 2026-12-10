package main

import (
	"context"
	"fmt"
	"os"

	"github.com/tel-ai/tel/core/providers"
)

func configuredProvider(config stdioProviderConfig) (providers.Provider, error) {
	build := func(item stdioProviderConfig) (providers.Provider, error) {
		apiKey := ""
		if item.APIKeyEnv != "" {
			apiKey = os.Getenv(item.APIKeyEnv)
			if apiKey == "" {
				return nil, fmt.Errorf("provider credential environment variable %q is empty", item.APIKeyEnv)
			}
		}
		return newProvider(item, apiKey)
	}
	primary, err := build(config)
	if err != nil {
		return nil, err
	}
	backups := make([]providers.FallbackConfig, len(config.Fallbacks))
	for index, fallback := range config.Fallbacks {
		if len(fallback.Fallbacks) > 0 {
			return nil, fmt.Errorf("nested provider fallbacks are not supported")
		}
		backups[index].Provider, err = build(fallback)
		if err != nil {
			return nil, fmt.Errorf("configure fallback provider %q: %w", fallback.Name, err)
		}
		backups[index].Model = fallback.Model
	}
	return providers.WithFallbackModels(primary, backups...)
}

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
	case "cohere":
		return providers.NewCohere(providers.CohereConfig{BaseURL: config.BaseURL, APIKey: apiKey})
	case "mistral", "xai", "deepseek":
		compatible := providers.CompatibleConfig{Name: config.Name, BaseURL: config.BaseURL, APIKey: apiKey, Capabilities: config.Capabilities}
		switch config.Type {
		case "mistral":
			return providers.NewMistral(compatible)
		case "xai":
			return providers.NewXAI(compatible)
		default:
			return providers.NewDeepSeek(compatible)
		}
	case "gemini":
		return providers.NewGeminiInteractions(providers.GeminiConfig{
			BaseURL: config.BaseURL, APIKey: apiKey,
		})
	case "bedrock":
		return providers.NewBedrock(context.Background(), providers.BedrockConfig{Region: config.Region, PromptCaching: config.PromptCaching})
	case "vertex":
		return providers.NewVertex(context.Background(), providers.VertexConfig{Project: config.Project, Location: config.Location, BaseURL: config.BaseURL})
	case "azure-openai":
		return providers.NewAzureOpenAI(providers.AzureOpenAIConfig{BaseURL: config.BaseURL, APIKey: apiKey, APIVersion: config.APIVersion, Capabilities: config.Capabilities})
	default:
		return nil, fmt.Errorf("unsupported provider protocol %q", config.Type)
	}
}
