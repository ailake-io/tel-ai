package providers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

func TestAzureOpenAIGenerateUsesAzureAuthenticationAndVersion(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/openai/v1/chat/completions" || r.URL.Query().Get("api-version") != "2025-01-01" {
			t.Errorf("unexpected Azure URL: %s", r.URL.String())
		}
		if r.Header.Get("api-key") != "test-key" || r.Header.Get("Authorization") != "" {
			t.Errorf("Azure key was not sent in api-key header")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body["model"] != "deployment-a" {
			t.Errorf("unexpected deployment model: %v", body["model"])
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"azure ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":1}}`)
	}))
	defer server.Close()
	p, err := NewAzureOpenAI(AzureOpenAIConfig{BaseURL: server.URL + "/openai/v1", APIKey: "test-key", APIVersion: "2025-01-01", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Generate(context.Background(), Request{Model: "deployment-a", MaxOutputTokens: 16, Messages: []Message{{Role: "user", Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "azure ok" {
		t.Fatalf("unexpected output: %#v", got)
	}
}

func TestVertexStreamAssemblesTextAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, ":streamGenerateContent") || r.URL.Query().Get("alt") != "sse" {
			t.Errorf("unexpected stream URL: %s", r.URL.String())
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintln(w, `data: {"candidates":[{"content":{"parts":[{"text":"hel"}]}}]}`)
		fmt.Fprintln(w)
		fmt.Fprintln(w, `data: {"candidates":[{"content":{"parts":[{"text":"lo"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":4,"candidatesTokenCount":2}}`)
		fmt.Fprintln(w)
		w.(http.Flusher).Flush()
	}))
	defer server.Close()
	p, err := NewVertex(context.Background(), VertexConfig{Project: "p", Location: "us-central1", BaseURL: server.URL + "/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	var chunks strings.Builder
	got, err := p.Stream(context.Background(), Request{Model: "m", MaxOutputTokens: 32, Messages: []Message{{Role: "user", Content: "hi"}}}, func(c Chunk) error { chunks.WriteString(c.TextDelta); return nil })
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "hello" || chunks.String() != "hello" || got.Usage.InputTokens != 4 || got.Usage.OutputTokens != 2 {
		t.Fatalf("unexpected Vertex stream: %#v, chunks=%q", got, chunks.String())
	}
}

func TestVertexGenerateUsesProjectModelPath(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/projects/project-a/locations/global/publishers/google/models/model-a:generateContent" {
			t.Errorf("unexpected Vertex path %s", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"candidates":[{"content":{"parts":[{"text":"vertex ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":3,"candidatesTokenCount":1}}`)
	}))
	defer server.Close()
	provider, err := NewVertex(context.Background(), VertexConfig{Project: "project-a", Location: "global", BaseURL: server.URL + "/v1", HTTPClient: server.Client()})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Generate(context.Background(), Request{Model: "model-a", MaxOutputTokens: 32, Messages: []Message{{Role: "user", Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "vertex ok" || result.Usage.InputTokens != 3 || result.StopReason != "STOP" {
		t.Fatalf("unexpected Vertex result %#v", result)
	}
}

func TestBedrockConverseStreamEmitsText(t *testing.T) {
	var chunks bytes.Buffer
	got := Response{}
	tools := map[uint32]*streamTool{}
	textEvent := &types.ConverseStreamOutputMemberContentBlockDelta{Value: types.ContentBlockDeltaEvent{ContentBlockIndex: aws.Int32(0), Delta: &types.ContentBlockDeltaMemberText{Value: "bedrock stream"}}}
	toolStart := &types.ConverseStreamOutputMemberContentBlockStart{Value: types.ContentBlockStartEvent{ContentBlockIndex: aws.Int32(1), Start: &types.ContentBlockStartMemberToolUse{Value: types.ToolUseBlockStart{ToolUseId: aws.String("tool-1"), Name: aws.String("lookup")}}}}
	toolDelta := &types.ConverseStreamOutputMemberContentBlockDelta{Value: types.ContentBlockDeltaEvent{ContentBlockIndex: aws.Int32(1), Delta: &types.ContentBlockDeltaMemberToolUse{Value: types.ToolUseBlockDelta{Input: aws.String(`{"q":1}`)}}}}
	for _, event := range []types.ConverseStreamOutput{textEvent, toolStart, toolDelta, &types.ConverseStreamOutputMemberMessageStop{Value: types.MessageStopEvent{StopReason: types.StopReasonEndTurn}}, &types.ConverseStreamOutputMemberMetadata{Value: types.ConverseStreamMetadataEvent{Usage: &types.TokenUsage{InputTokens: aws.Int32(3), OutputTokens: aws.Int32(2)}}}} {
		if err := consumeBedrockStreamEvent(event, &got, tools, func(c Chunk) error { chunks.WriteString(c.TextDelta); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	got, err := finishBedrockStream(got, tools)
	if err != nil {
		t.Fatal(err)
	}
	if got.Text != "bedrock stream" || chunks.String() != got.Text || got.Usage.InputTokens != 3 || got.StopReason != "end_turn" {
		t.Fatalf("unexpected Bedrock stream: %#v, chunks=%q", got, chunks.String())
	}
	if len(got.ToolCalls) != 1 || got.ToolCalls[0].Name != "lookup" || !json.Valid(got.ToolCalls[0].Arguments) {
		t.Fatalf("tool stream was not assembled: %#v", got.ToolCalls)
	}
}

func TestBedrockConverseGenerateMapsTextAndUsage(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/model/model.test/converse") {
			t.Errorf("unexpected Bedrock request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		messages, ok := body["messages"].([]any)
		if !ok || len(messages) != 1 {
			t.Errorf("unexpected Bedrock messages: %#v", body["messages"])
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"output":{"message":{"role":"assistant","content":[{"text":"bedrock ok"}]}},"stopReason":"end_turn","usage":{"inputTokens":4,"outputTokens":2}}`)
	}))
	defer server.Close()
	client := bedrockruntime.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("test", "test-secret", ""), HTTPClient: server.Client()}, func(options *bedrockruntime.Options) { options.BaseEndpoint = aws.String(server.URL) })
	provider, err := NewBedrock(context.Background(), BedrockConfig{Client: client})
	if err != nil {
		t.Fatal(err)
	}
	result, err := provider.Generate(context.Background(), Request{Model: "model.test", MaxOutputTokens: 32, Messages: []Message{{Role: "user", Content: "hello"}}})
	if err != nil {
		t.Fatal(err)
	}
	if result.Text != "bedrock ok" || result.Usage.InputTokens != 4 || result.Usage.OutputTokens != 2 {
		t.Fatalf("unexpected Bedrock response: %#v", result)
	}
}
