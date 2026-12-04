package tel

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tel-ai/tel/core/providers"
)

type benchmarkProvider struct{}

func (benchmarkProvider) Name() string { return "benchmark" }

func (benchmarkProvider) Capabilities(string) providers.Capabilities { return providers.Capabilities{} }

func (benchmarkProvider) Generate(context.Context, providers.Request) (providers.Response, error) {
	return providers.Response{
		Text: "ok", Usage: providers.Usage{InputTokens: 8, OutputTokens: 2}, StopReason: "stop",
	}, nil
}

func BenchmarkAgentRunNoTools(b *testing.B) {
	agent, err := NewAgent(AgentConfig{
		Model: "benchmark", Provider: benchmarkProvider{}, MaxSteps: 1,
		MaxOutputTokens: 16, Timeout: time.Minute,
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := agent.Run(context.Background(), "hello", nil); err != nil {
			b.Fatal(err)
		}
	}
}

type parallelToolBenchmarkProvider struct{ calls atomic.Uint64 }

func (*parallelToolBenchmarkProvider) Name() string { return "parallel-tool-benchmark" }

func (*parallelToolBenchmarkProvider) Capabilities(string) providers.Capabilities {
	return providers.Capabilities{ToolCalling: true}
}

func (p *parallelToolBenchmarkProvider) Generate(context.Context, providers.Request) (providers.Response, error) {
	if p.calls.Add(1)%2 == 1 {
		calls := make([]providers.ToolCall, 4)
		for i := range calls {
			calls[i] = providers.ToolCall{ID: string(rune('a' + i)), Name: "lookup", Arguments: json.RawMessage(`{"id":1}`)}
		}
		return providers.Response{ToolCalls: calls, Usage: providers.Usage{OutputTokens: 1}}, nil
	}
	return providers.Response{Text: "ok", StopReason: "stop", Usage: providers.Usage{OutputTokens: 1}}, nil
}

func BenchmarkAgentRunWithParallelTools(b *testing.B) {
	provider := &parallelToolBenchmarkProvider{}
	agent, err := NewAgent(AgentConfig{
		Model: "benchmark", Provider: provider, MaxSteps: 2, MaxOutputTokens: 16,
		Timeout: time.Minute, MaxParallelTools: 4,
		Tools: []Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"],"additionalProperties":false}`), Execute: func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage(`{"value":"fixture"}`), nil
		}}},
	})
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if _, err := agent.Run(context.Background(), "lookup four records", nil); err != nil {
			b.Fatal(err)
		}
	}
}
