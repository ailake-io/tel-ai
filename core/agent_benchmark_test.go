package tel

import (
	"context"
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
