package providers

import "strings"

// NewMistral creates a provider for Mistral's Chat Completions API.
func NewMistral(config CompatibleConfig) (*OpenAICompatible, error) {
	return newNamedCompatible(config, "mistral", "https://api.mistral.ai/v1")
}

// NewXAI creates a provider for xAI's Chat Completions API.
func NewXAI(config CompatibleConfig) (*OpenAICompatible, error) {
	return newNamedCompatible(config, "xai", "https://api.x.ai/v1")
}

// NewDeepSeek creates a provider for DeepSeek's Chat Completions API.
func NewDeepSeek(config CompatibleConfig) (*OpenAICompatible, error) {
	if config.Capabilities == (Capabilities{}) {
		config.Capabilities = Capabilities{Streaming: true, ToolCalling: true}
	}
	return newNamedCompatible(config, "deepseek", "https://api.deepseek.com")
}

func newNamedCompatible(config CompatibleConfig, name, baseURL string) (*OpenAICompatible, error) {
	if strings.TrimSpace(config.BaseURL) == "" {
		config.BaseURL = baseURL
	}
	if strings.TrimSpace(config.Name) == "" || config.Name == "openai-compatible" {
		config.Name = name
	}
	if config.Capabilities == (Capabilities{}) {
		config.Capabilities = Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
	}
	return NewOpenAICompatible(config)
}
