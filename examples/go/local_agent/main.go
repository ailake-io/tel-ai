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
	provider, err := providers.NewOpenAICompatible(providers.CompatibleConfig{
		Name:    "ollama",
		BaseURL: "http://localhost:11434/v1",
		Capabilities: providers.Capabilities{
			Streaming: true, ToolCalling: true, StructuredOutput: true,
		},
	})
	if err != nil {
		fatal(err)
	}

	lookupSchema := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`)
	agent, err := tel.NewAgent(tel.AgentConfig{
		Model:           "llama3.1",
		Provider:        provider,
		Instructions:    "Responda com precisão e use lookup quando precisar de dados locais.",
		MaxSteps:        4,
		MaxOutputTokens: 512,
		Timeout:         45 * time.Second,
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
				return json.Marshal(map[string]string{"query": input.Query, "result": "Consulte seu índice local aqui."})
			},
		}},
	})
	if err != nil {
		fatal(err)
	}

	result, err := agent.Run(context.Background(), "Resuma os documentos sobre tel-ai.", nil)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("%s\ntrace: %s\n", result.Output, result.RunID)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, err)
	os.Exit(1)
}
