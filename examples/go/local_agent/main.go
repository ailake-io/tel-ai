package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	tel "github.com/tel-ai/tel/core"
	"github.com/tel-ai/tel/core/providers"
)

func main() {
	model := os.Getenv("TEL_MODEL")
	if model == "" {
		model = "qwen2.5:3b"
	}
	baseURL := os.Getenv("TEL_BASE_URL")
	if baseURL == "" {
		baseURL = "http://localhost:11434/v1"
	}
	providerName := os.Getenv("TEL_PROVIDER")
	if providerName == "" {
		providerName = "ollama"
	}
	apiKey := ""
	if apiKeyEnv := os.Getenv("TEL_API_KEY_ENV"); apiKeyEnv != "" {
		apiKey = os.Getenv(apiKeyEnv)
	}
	provider, err := providers.NewOpenAICompatible(providers.CompatibleConfig{
		Name:    providerName,
		BaseURL: baseURL,
		APIKey:  apiKey,
		Capabilities: providers.Capabilities{
			Streaming: true, ToolCalling: true, StructuredOutput: true,
		},
	})
	if err != nil {
		fatal(err)
	}

	lookupSchema := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)
	traceDir := os.Getenv("TEL_TRACE_DIR")
	if traceDir == "" {
		traceDir = ".tel/runs"
	}
	traceStore, err := tel.NewFileTraceStore(traceDir)
	if err != nil {
		fatal(err)
	}
	timeoutSeconds := 45.0
	if value := os.Getenv("TEL_TIMEOUT_SECONDS"); value != "" {
		if _, err := fmt.Sscanf(value, "%f", &timeoutSeconds); err != nil || timeoutSeconds <= 0 {
			fatal(fmt.Errorf("TEL_TIMEOUT_SECONDS must be a positive number"))
		}
	}
	agent, err := tel.NewAgent(tel.AgentConfig{
		Model:           model,
		Provider:        provider,
		Instructions:    "Sempre use lookup antes de responder perguntas sobre tel-ai. Não invente fatos; resuma o resultado da ferramenta.",
		RequiredTools:   []string{"lookup"},
		MaxSteps:        4,
		MaxOutputTokens: 512,
		Timeout:         time.Duration(timeoutSeconds * float64(time.Second)),
		TraceStore:      traceStore,
		Tools: []tel.Tool{{
			Name:        "lookup",
			Description: "Busca uma informação no índice local.",
			InputSchema: lookupSchema,
			Execute: func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
				var input struct {
					Query string `json:"query"`
				}
				if err := json.Unmarshal(args, &input); err != nil {
					return nil, err
				}
				return json.Marshal(map[string]string{"query": input.Query, "result": "tel-ai usa um Engine Go, SDKs Python e TypeScript, tools locais e traces."})
			},
		}},
	})
	if err != nil {
		fatal(err)
	}

	result, err := agent.Run(context.Background(), "Use lookup para buscar informações sobre tel-ai e resuma o resultado.", nil)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("%s\ntrace: %s\n", result.Output, result.RunID)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
