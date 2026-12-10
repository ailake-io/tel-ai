package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
)

type BedrockConfig struct {
	Region string
	Client *bedrockruntime.Client
	// PromptCaching adds Converse cache points after the system prompt, the
	// tools and the transcript. Enable it only for models that support
	// prompt caching; Bedrock rejects cache points on other models.
	PromptCaching bool
}
type Bedrock struct {
	client        *bedrockruntime.Client
	promptCaching bool
}

func NewBedrock(ctx context.Context, c BedrockConfig) (*Bedrock, error) {
	client := c.Client
	if client == nil {
		opts := []func(*awsconfig.LoadOptions) error{}
		if strings.TrimSpace(c.Region) != "" {
			opts = append(opts, awsconfig.WithRegion(c.Region))
		}
		cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
		if err != nil {
			return nil, fmt.Errorf("load AWS credentials: %w", err)
		}
		client = bedrockruntime.NewFromConfig(cfg)
	}
	return &Bedrock{client: client, promptCaching: c.PromptCaching}, nil
}
func (p *Bedrock) Name() string { return "bedrock" }
func (p *Bedrock) Capabilities(string) Capabilities {
	return Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
}
func (p *Bedrock) Generate(ctx context.Context, r Request) (Response, error) {
	input, err := p.input(r)
	if err != nil {
		return Response{}, err
	}
	result, err := p.client.Converse(ctx, input)
	if err != nil {
		return Response{}, fmt.Errorf("Bedrock Converse: %w", err)
	}
	out := Response{Usage: bedrockUsage(result.Usage), StopReason: string(result.StopReason)}
	outputMessage, ok := result.Output.(*types.ConverseOutputMemberMessage)
	if !ok {
		return Response{}, errors.New("Bedrock returned no message output")
	}
	for _, block := range outputMessage.Value.Content {
		switch b := block.(type) {
		case *types.ContentBlockMemberText:
			out.Text += b.Value
		case *types.ContentBlockMemberToolUse:
			args, e := json.Marshal(b.Value.Input)
			if e != nil {
				return Response{}, e
			}
			out.ToolCalls = append(out.ToolCalls, ToolCall{ID: aws.ToString(b.Value.ToolUseId), Name: aws.ToString(b.Value.Name), Arguments: args})
		}
	}
	return out, nil
}

func (p *Bedrock) Stream(ctx context.Context, r Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, errors.New("Bedrock stream callback is required")
	}
	input, err := p.input(r)
	if err != nil {
		return Response{}, err
	}
	streamInput := &bedrockruntime.ConverseStreamInput{ModelId: input.ModelId, Messages: input.Messages, System: input.System, InferenceConfig: input.InferenceConfig, ToolConfig: input.ToolConfig, OutputConfig: input.OutputConfig}
	stream, err := p.client.ConverseStream(ctx, streamInput)
	if err != nil {
		return Response{}, fmt.Errorf("Bedrock ConverseStream: %w", err)
	}
	defer stream.GetStream().Close()
	out := Response{}
	tools := map[uint32]*streamTool{}
	for event := range stream.GetStream().Events() {
		if err := consumeBedrockStreamEvent(event, &out, tools, emit); err != nil {
			return Response{}, err
		}
	}
	if err := stream.GetStream().Err(); err != nil {
		return Response{}, fmt.Errorf("read Bedrock ConverseStream: %w", err)
	}
	return finishBedrockStream(out, tools)
}

func consumeBedrockStreamEvent(event types.ConverseStreamOutput, out *Response, tools map[uint32]*streamTool, emit func(Chunk) error) error {
	switch e := event.(type) {
	case *types.ConverseStreamOutputMemberContentBlockStart:
		if b, ok := e.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
			idx := uint32(aws.ToInt32(e.Value.ContentBlockIndex))
			tools[idx] = &streamTool{call: ToolCall{ID: aws.ToString(b.Value.ToolUseId), Name: aws.ToString(b.Value.Name)}}
		}
	case *types.ConverseStreamOutputMemberContentBlockDelta:
		idx := uint32(aws.ToInt32(e.Value.ContentBlockIndex))
		switch d := e.Value.Delta.(type) {
		case *types.ContentBlockDeltaMemberText:
			out.Text += d.Value
			if err := emit(Chunk{TextDelta: d.Value}); err != nil {
				return err
			}
		case *types.ContentBlockDeltaMemberToolUse:
			tool := tools[idx]
			if tool == nil {
				tool = &streamTool{}
				tools[idx] = tool
			}
			if d.Value.Input != nil {
				tool.arguments.WriteString(*d.Value.Input)
				if err := emit(Chunk{ToolCallDelta: &ToolCallDelta{Index: idx, ID: tool.call.ID, Name: tool.call.Name, Arguments: *d.Value.Input}}); err != nil {
					return err
				}
			}
		}
	case *types.ConverseStreamOutputMemberMessageStop:
		out.StopReason = string(e.Value.StopReason)
	case *types.ConverseStreamOutputMemberMetadata:
		if e.Value.Usage != nil {
			out.Usage = bedrockUsage(e.Value.Usage)
		}
	}
	return nil
}

func finishBedrockStream(out Response, tools map[uint32]*streamTool) (Response, error) {
	indices := make([]int, 0, len(tools))
	for idx := range tools {
		indices = append(indices, int(idx))
	}
	sort.Ints(indices)
	for _, index := range indices {
		tool := tools[uint32(index)]
		if tool.arguments.Len() == 0 {
			tool.call.Arguments = json.RawMessage(`{}`)
		} else {
			tool.call.Arguments = json.RawMessage(tool.arguments.String())
		}
		if !json.Valid(tool.call.Arguments) {
			return Response{}, fmt.Errorf("Bedrock returned invalid tool arguments for %q", tool.call.Name)
		}
		out.ToolCalls = append(out.ToolCalls, tool.call)
	}
	return out, nil
}

type streamTool struct {
	call      ToolCall
	arguments strings.Builder
}

func bedrockUsage(u *types.TokenUsage) Usage {
	if u == nil {
		return Usage{}
	}
	return Usage{
		InputTokens: uint32(aws.ToInt32(u.InputTokens)), OutputTokens: uint32(aws.ToInt32(u.OutputTokens)),
		CacheReadTokens: uint32(aws.ToInt32(u.CacheReadInputTokens)), CacheWriteTokens: uint32(aws.ToInt32(u.CacheWriteInputTokens)),
	}
}

func (p *Bedrock) input(r Request) (*bedrockruntime.ConverseInput, error) {
	if err := validateNativeRequest(r); err != nil {
		return nil, err
	}
	if r.Model == "" {
		return nil, errors.New("Bedrock model ID is required")
	}
	var system []types.SystemContentBlock
	messages := make([]types.Message, 0, len(r.Messages))
	for _, m := range r.Messages {
		if m.Role == "system" {
			system = append(system, &types.SystemContentBlockMemberText{Value: m.Content})
			continue
		}
		role := types.ConversationRoleUser
		if m.Role == "assistant" {
			role = types.ConversationRoleAssistant
		}
		var blocks []types.ContentBlock
		if m.ToolCallID != "" {
			var value map[string]any
			_ = json.Unmarshal([]byte(m.Content), &value)
			if value == nil {
				value = map[string]any{"result": m.Content}
			}
			blocks = append(blocks, &types.ContentBlockMemberToolResult{Value: types.ToolResultBlock{ToolUseId: aws.String(m.ToolCallID), Content: []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberJson{Value: document.NewLazyDocument(value)}}}})
		} else if m.Content != "" {
			blocks = append(blocks, &types.ContentBlockMemberText{Value: m.Content})
		}
		for _, call := range m.ToolCalls {
			var input map[string]any
			if err := json.Unmarshal(call.Arguments, &input); err != nil {
				return nil, fmt.Errorf("decode Bedrock tool arguments: %w", err)
			}
			blocks = append(blocks, &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{ToolUseId: aws.String(call.ID), Name: aws.String(call.Name), Input: document.NewLazyDocument(input)}})
		}
		messages = append(messages, types.Message{Role: role, Content: blocks})
	}
	input := &bedrockruntime.ConverseInput{ModelId: aws.String(r.Model), Messages: messages, System: system}
	if r.MaxOutputTokens > 0 || r.Temperature != nil {
		input.InferenceConfig = &types.InferenceConfiguration{}
		if r.MaxOutputTokens > 0 {
			input.InferenceConfig.MaxTokens = aws.Int32(int32(r.MaxOutputTokens))
		}
		if r.Temperature != nil {
			input.InferenceConfig.Temperature = aws.Float32(float32(*r.Temperature))
		}
	}
	if len(r.OutputSchema) > 0 {
		input.OutputConfig = &types.OutputConfig{TextFormat: &types.OutputFormat{Type: types.OutputFormatTypeJsonSchema, Structure: &types.OutputFormatStructureMemberJsonSchema{Value: types.JsonSchemaDefinition{Name: aws.String("tel_output"), Schema: aws.String(string(r.OutputSchema))}}}}
	}
	if len(r.Tools) > 0 {
		specs := make([]types.Tool, len(r.Tools))
		for i, t := range r.Tools {
			var schema any
			if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
				return nil, fmt.Errorf("decode schema for tool %q: %w", t.Name, err)
			}
			specs[i] = &types.ToolMemberToolSpec{Value: types.ToolSpecification{Name: aws.String(t.Name), Description: aws.String(t.Description), InputSchema: &types.ToolInputSchemaMemberJson{Value: document.NewLazyDocument(schema)}}}
		}
		input.ToolConfig = &types.ToolConfiguration{Tools: specs}
	}
	if p.promptCaching {
		cachePoint := types.CachePointBlock{Type: types.CachePointTypeDefault}
		if len(input.System) > 0 {
			input.System = append(input.System, &types.SystemContentBlockMemberCachePoint{Value: cachePoint})
		}
		if input.ToolConfig != nil {
			input.ToolConfig.Tools = append(input.ToolConfig.Tools, &types.ToolMemberCachePoint{Value: cachePoint})
		}
		if n := len(input.Messages); n > 0 {
			input.Messages[n-1].Content = append(input.Messages[n-1].Content, &types.ContentBlockMemberCachePoint{Value: cachePoint})
		}
	}
	return input, nil
}
