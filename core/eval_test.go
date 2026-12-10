package tel

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

// TestEvalRealProvider runs a small fixed task set against a real model and
// logs steps and tokens per task, so changes to prompts, caching or the loop
// can be compared by accuracy and cost. It is skipped unless TEL_EVAL_PROVIDER
// is set: anthropic (ANTHROPIC_API_KEY), openai (OPENAI_API_KEY), gemini
// (GEMINI_API_KEY), ollama (local, no key) or bedrock
// (AWS credentials; TEL_EVAL_REGION). TEL_EVAL_MODEL picks the model.
//
//	TEL_EVAL_PROVIDER=bedrock TEL_EVAL_MODEL=<model-id> go test -run TestEvalRealProvider -v ./core
func TestEvalRealProvider(t *testing.T) {
	kind, model := os.Getenv("TEL_EVAL_PROVIDER"), os.Getenv("TEL_EVAL_MODEL")
	if kind == "" {
		t.Skip("TEL_EVAL_PROVIDER is not set")
	}
	if model == "" {
		t.Fatal("TEL_EVAL_MODEL is required")
	}
	provider := evalProvider(t, kind)

	prices := map[string]float64{"apple": 1.25, "bread": 3.5, "milk": 2.1}
	priceTool := Tool{
		Name: "get_price", Description: "Return the unit price in USD of one grocery item.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"item":{"type":"string"}},"required":["item"]}`),
		Execute: func(_ context.Context, args json.RawMessage) (json.RawMessage, error) {
			var input struct{ Item string }
			if err := json.Unmarshal(args, &input); err != nil {
				return nil, err
			}
			price, ok := prices[strings.ToLower(input.Item)]
			if !ok {
				return nil, fmt.Errorf("unknown item %q", input.Item)
			}
			return json.Marshal(map[string]float64{"price": price})
		},
	}
	tasks := []struct {
		name   string
		input  string
		schema json.RawMessage
		tools  []Tool
		check  func(string) bool
	}{
		{"no_tool", "Reply with only the word: pong", nil, nil, func(out string) bool { return strings.Contains(strings.ToLower(out), "pong") }},
		{"single_tool", "What is the price of bread? Reply with only the number.", nil, []Tool{priceTool}, func(out string) bool { return strings.Contains(out, "3.5") }},
		{"parallel_tools", "What is the total price of one apple, one bread and one milk? Reply with only the number.", nil, []Tool{priceTool}, func(out string) bool { return strings.Contains(out, "6.85") }},
		{"tool_error", "What is the price of caviar? If it is unavailable reply with only: unavailable", nil, []Tool{priceTool}, func(out string) bool { return strings.Contains(strings.ToLower(out), "unavailable") }},
		{"structured", "Extract the person: 'Ana is 31 years old.'", json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"age":{"type":"integer"}},"required":["name","age"],"additionalProperties":false}`), nil, func(out string) bool {
			var v struct {
				Name string
				Age  int
			}
			return json.Unmarshal([]byte(out), &v) == nil && v.Name == "Ana" && v.Age == 31
		}},
	}
	passed := 0
	var total providers.Usage
	for _, task := range tasks {
		agent, err := NewAgent(AgentConfig{
			Provider: provider, Model: model, Instructions: "You are a precise assistant. Use tools when they help. Be brief.",
			Tools: task.tools, OutputSchema: task.schema, MaxSteps: 5, MaxOutputTokens: 1024,
			Timeout: 3 * time.Minute, MaxParallelTools: 4,
			RetryPolicy: providers.RetryPolicy{MaxAttempts: 3, InitialBackoff: 5 * time.Second, MaxBackoff: 20 * time.Second},
		})
		if err != nil {
			t.Fatalf("%s: %v", task.name, err)
		}
		result, err := agent.Run(context.Background(), task.input, nil)
		ok := err == nil && task.check(result.Output)
		if ok {
			passed++
		}
		total.InputTokens += result.Usage.InputTokens
		total.OutputTokens += result.Usage.OutputTokens
		total.CacheReadTokens += result.Usage.CacheReadTokens
		t.Logf("%-15s ok=%-5v steps=%d in=%d out=%d cache_read=%d err=%v output=%.80q",
			task.name, ok, result.Steps, result.Usage.InputTokens, result.Usage.OutputTokens, result.Usage.CacheReadTokens, err, result.Output)
	}
	t.Logf("passed %d/%d, tokens in=%d out=%d cache_read=%d", passed, len(tasks), total.InputTokens, total.OutputTokens, total.CacheReadTokens)
	if passed < len(tasks) {
		t.Errorf("eval passed %d of %d tasks", passed, len(tasks))
	}
}

func evalProvider(t *testing.T, kind string) providers.Provider {
	t.Helper()
	var (
		provider providers.Provider
		err      error
	)
	switch kind {
	case "anthropic":
		provider, err = providers.NewAnthropic(providers.AnthropicConfig{APIKey: os.Getenv("ANTHROPIC_API_KEY")})
	case "openai":
		provider, err = providers.NewOpenAICompatible(providers.CompatibleConfig{
			Name: "openai", BaseURL: "https://api.openai.com/v1", APIKey: os.Getenv("OPENAI_API_KEY"),
			Capabilities: providers.Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true},
		})
	case "ollama":
		provider, err = providers.NewOpenAICompatible(providers.CompatibleConfig{
			Name: "ollama", BaseURL: "http://localhost:11434/v1",
			Capabilities: providers.Capabilities{ToolCalling: true, StructuredOutput: true},
		})
	case "gemini":
		provider, err = providers.NewGeminiInteractions(providers.GeminiConfig{APIKey: os.Getenv("GEMINI_API_KEY")})
	case "bedrock":
		provider, err = providers.NewBedrock(context.Background(), providers.BedrockConfig{Region: os.Getenv("TEL_EVAL_REGION"), PromptCaching: os.Getenv("TEL_EVAL_PROMPT_CACHING") == "1"})
	default:
		t.Fatalf("unknown TEL_EVAL_PROVIDER %q", kind)
	}
	if err != nil {
		t.Fatal(err)
	}
	if interval, err := time.ParseDuration(os.Getenv("TEL_EVAL_MIN_INTERVAL")); err == nil && interval > 0 {
		return &pacedProvider{Provider: provider, interval: interval}
	}
	return provider
}

// pacedProvider spaces requests so free tiers with low per-minute quotas
// are not exceeded (TEL_EVAL_MIN_INTERVAL, e.g. 6s).
type pacedProvider struct {
	providers.Provider
	interval time.Duration
	last     time.Time
}

func (p *pacedProvider) Generate(ctx context.Context, request providers.Request) (providers.Response, error) {
	if wait := time.Until(p.last.Add(p.interval)); wait > 0 {
		time.Sleep(wait)
	}
	p.last = time.Now()
	return p.Provider.Generate(ctx, request)
}
