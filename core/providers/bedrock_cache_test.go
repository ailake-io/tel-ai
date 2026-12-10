package providers

import (
	"encoding/json"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

func TestBedrockPromptCachingAddsCachePoints(t *testing.T) {
	request := Request{
		Model: "anthropic.claude-test", MaxOutputTokens: 10,
		Messages: []Message{
			{Role: "system", Content: "Be concise."},
			{Role: "user", Content: "Hi"},
		},
		Tools: []Tool{{Name: "lookup", InputSchema: json.RawMessage(`{"type":"object"}`)}},
	}
	plain, err := (&Bedrock{}).input(request)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.System) != 1 || len(plain.ToolConfig.Tools) != 1 || len(plain.Messages[0].Content) != 1 {
		t.Fatal("cache points added without PromptCaching")
	}
	cached, err := (&Bedrock{promptCaching: true}).input(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cached.System[len(cached.System)-1].(*types.SystemContentBlockMemberCachePoint); !ok {
		t.Error("system cache point missing")
	}
	if _, ok := cached.ToolConfig.Tools[len(cached.ToolConfig.Tools)-1].(*types.ToolMemberCachePoint); !ok {
		t.Error("tool cache point missing")
	}
	last := cached.Messages[len(cached.Messages)-1].Content
	if _, ok := last[len(last)-1].(*types.ContentBlockMemberCachePoint); !ok {
		t.Error("message cache point missing")
	}
	usage := bedrockUsage(&types.TokenUsage{CacheReadInputTokens: ptr(int32(7)), CacheWriteInputTokens: ptr(int32(3))})
	if usage.CacheReadTokens != 7 || usage.CacheWriteTokens != 3 {
		t.Errorf("cache usage = %+v", usage)
	}
}

func ptr[T any](v T) *T { return &v }
