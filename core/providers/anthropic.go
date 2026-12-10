package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"
)

const anthropicVersion = "2023-06-01"

type AnthropicConfig struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

type Anthropic struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

func NewAnthropic(config AnthropicConfig) (*Anthropic, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://api.anthropic.com"
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport, Timeout: 2 * time.Minute}
	}
	return &Anthropic{endpoint: baseURL + "/v1/messages", apiKey: config.APIKey, client: client}, nil
}

func (p *Anthropic) Name() string { return "anthropic" }

func (p *Anthropic) Capabilities(string) Capabilities {
	return Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
}

func (p *Anthropic) Generate(ctx context.Context, request Request) (Response, error) {
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeAnthropicRequest(request, false)
	if err != nil {
		return Response{}, err
	}
	response, err := p.do(ctx, body)
	if err != nil {
		return Response{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, readProviderError(p.Name(), response)
	}
	var decoded anthropicResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&decoded); err != nil {
		return Response{}, fmt.Errorf("decode provider %q response: %w", p.Name(), err)
	}
	return decoded.response(), nil
}

func (p *Anthropic) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, fmt.Errorf("provider %q requires a stream callback", p.Name())
	}
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeAnthropicRequest(request, true)
	if err != nil {
		return Response{}, err
	}
	response, err := p.do(ctx, body)
	if err != nil {
		return Response{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, readProviderError(p.Name(), response)
	}
	result := Response{}
	toolCalls := make(map[int]*streamedAnthropicTool)
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), 4<<20)
	var data strings.Builder
	flush := func() error {
		if data.Len() == 0 {
			return nil
		}
		payload := strings.TrimSpace(data.String())
		data.Reset()
		if payload == "[DONE]" {
			return nil
		}
		var event anthropicStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("decode provider %q stream event: %w", p.Name(), err)
		}
		switch event.Type {
		case "message_start":
			started := event.Message.Usage.usage()
			result.Usage.InputTokens, result.Usage.CacheReadTokens, result.Usage.CacheWriteTokens = started.InputTokens, started.CacheReadTokens, started.CacheWriteTokens
		case "content_block_start":
			if event.ContentBlock.Type == "tool_use" {
				toolCalls[event.Index] = &streamedAnthropicTool{
					call:         ToolCall{ID: event.ContentBlock.ID, Name: event.ContentBlock.Name},
					initialInput: event.ContentBlock.Input,
				}
			}
		case "content_block_delta":
			switch event.Delta.Type {
			case "text_delta":
				result.Text += event.Delta.Text
				if err := emit(Chunk{TextDelta: event.Delta.Text}); err != nil {
					return err
				}
			case "input_json_delta":
				if call := toolCalls[event.Index]; call != nil {
					call.arguments.WriteString(event.Delta.PartialJSON)
					if err := emit(Chunk{ToolCallDelta: &ToolCallDelta{
						Index: uint32(event.Index), Arguments: event.Delta.PartialJSON,
					}}); err != nil {
						return err
					}
				}
			}
		case "message_delta":
			result.StopReason = event.Delta.StopReason
			result.Usage.OutputTokens = event.Usage.OutputTokens
		case "error":
			return fmt.Errorf("provider %q stream error: %s", p.Name(), event.Error.Message)
		}
		return nil
	}
	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flush(); err != nil {
				return Response{}, err
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return Response{}, fmt.Errorf("read provider %q stream: %w", p.Name(), err)
	}
	if err := flush(); err != nil {
		return Response{}, err
	}
	indices := make([]int, 0, len(toolCalls))
	for index := range toolCalls {
		indices = append(indices, index)
	}
	sort.Ints(indices)
	for _, index := range indices {
		call := toolCalls[index]
		arguments := call.arguments.String()
		if arguments == "" {
			arguments = string(call.initialInput)
		}
		if arguments == "" || arguments == "null" {
			arguments = "{}"
		}
		if !json.Valid([]byte(arguments)) {
			return Response{}, fmt.Errorf("provider %q returned invalid JSON arguments for tool %q", p.Name(), call.call.Name)
		}
		call.call.Arguments = json.RawMessage(arguments)
		result.ToolCalls = append(result.ToolCalls, call.call)
	}
	return result, nil
}

func (p *Anthropic) do(ctx context.Context, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("anthropic-version", anthropicVersion)
	if p.apiKey != "" {
		request.Header.Set("x-api-key", p.apiKey)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("provider %q request failed: %w", p.Name(), err)
	}
	return response, nil
}

func encodeAnthropicRequest(request Request, streaming bool) ([]byte, error) {
	body := anthropicRequest{
		Model: request.Model, MaxTokens: request.MaxOutputTokens, Stream: streaming,
		Messages: make([]anthropicMessage, 0, len(request.Messages)),
	}
	system := ""
	for index := 0; index < len(request.Messages); index++ {
		message := request.Messages[index]
		switch message.Role {
		case "system":
			if system == "" {
				system = message.Content
			} else if message.Content != "" {
				system += "\n\n" + message.Content
			}
		case "user":
			body.Messages = append(body.Messages, anthropicMessage{Role: "user", Content: []anthropicBlock{{Type: "text", Text: message.Content}}})
		case "assistant":
			content := make([]anthropicBlock, 0, 1+len(message.ToolCalls))
			if message.Content != "" {
				content = append(content, anthropicBlock{Type: "text", Text: message.Content})
			}
			for _, call := range message.ToolCalls {
				arguments := call.Arguments
				if len(arguments) == 0 {
					arguments = json.RawMessage(`{}`)
				}
				content = append(content, anthropicBlock{Type: "tool_use", ID: call.ID, Name: call.Name, Input: arguments})
			}
			if len(content) > 0 {
				body.Messages = append(body.Messages, anthropicMessage{Role: "assistant", Content: content})
			}
		case "tool":
			content := make([]anthropicBlock, 0)
			for index < len(request.Messages) && request.Messages[index].Role == "tool" {
				result := request.Messages[index]
				content = append(content, anthropicBlock{
					Type: "tool_result", ToolUseID: result.ToolCallID, Content: result.Content,
				})
				index++
			}
			index--
			body.Messages = append(body.Messages, anthropicMessage{Role: "user", Content: content})
		}
	}
	for _, tool := range request.Tools {
		body.Tools = append(body.Tools, anthropicTool{Name: tool.Name, Description: tool.Description, InputSchema: tool.InputSchema})
	}
	// Prompt caching: the agent loop resends instructions, tools and the
	// growing transcript every step, so mark the end of each stable prefix.
	// Prefixes below the model's minimum cacheable size are ignored by the API.
	ephemeral := &anthropicCacheControl{Type: "ephemeral"}
	if system != "" {
		body.System = []anthropicBlock{{Type: "text", Text: system, CacheControl: ephemeral}}
	}
	if len(body.Tools) > 0 {
		body.Tools[len(body.Tools)-1].CacheControl = ephemeral
	}
	if n := len(body.Messages); n > 0 {
		last := body.Messages[n-1].Content
		if len(last) > 0 {
			last[len(last)-1].CacheControl = ephemeral
		}
	}
	if len(request.OutputSchema) > 0 {
		body.OutputConfig = &anthropicOutputConfig{Format: anthropicOutputFormat{Type: "json_schema", Schema: request.OutputSchema}}
	}
	if request.Temperature != nil {
		body.Temperature = request.Temperature
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode provider request: %w", err)
	}
	return encoded, nil
}

type anthropicRequest struct {
	Model        string                 `json:"model"`
	MaxTokens    uint32                 `json:"max_tokens"`
	System       []anthropicBlock       `json:"system,omitempty"`
	Messages     []anthropicMessage     `json:"messages"`
	Tools        []anthropicTool        `json:"tools,omitempty"`
	OutputConfig *anthropicOutputConfig `json:"output_config,omitempty"`
	Temperature  *float64               `json:"temperature,omitempty"`
	Stream       bool                   `json:"stream,omitempty"`
}

type anthropicMessage struct {
	Role    string           `json:"role"`
	Content []anthropicBlock `json:"content"`
}

type anthropicBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Content   any             `json:"content,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`

	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicUsage struct {
	InputTokens              uint32 `json:"input_tokens"`
	OutputTokens             uint32 `json:"output_tokens"`
	CacheReadInputTokens     uint32 `json:"cache_read_input_tokens"`
	CacheCreationInputTokens uint32 `json:"cache_creation_input_tokens"`
}

func (u anthropicUsage) usage() Usage {
	return Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadInputTokens, CacheWriteTokens: u.CacheCreationInputTokens}
}

type anthropicTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`

	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicOutputConfig struct {
	Format anthropicOutputFormat `json:"format"`
}

type anthropicOutputFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type anthropicResponse struct {
	Content    []anthropicBlock `json:"content"`
	StopReason string           `json:"stop_reason"`
	Usage      anthropicUsage   `json:"usage"`
}

func (response anthropicResponse) response() Response {
	result := Response{
		StopReason: response.StopReason,
		Usage:      response.Usage.usage(),
	}
	for _, block := range response.Content {
		switch block.Type {
		case "text":
			result.Text += block.Text
		case "tool_use":
			arguments := block.Input
			if len(arguments) == 0 || string(arguments) == "null" {
				arguments = json.RawMessage(`{}`)
			}
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: block.ID, Name: block.Name, Arguments: arguments})
		}
	}
	return result
}

type anthropicStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message struct {
		Usage anthropicUsage `json:"usage"`
	} `json:"message"`
	ContentBlock struct {
		Type  string          `json:"type"`
		ID    string          `json:"id"`
		Name  string          `json:"name"`
		Input json.RawMessage `json:"input"`
	} `json:"content_block"`
	Delta struct {
		Type        string `json:"type"`
		Text        string `json:"text"`
		PartialJSON string `json:"partial_json"`
		StopReason  string `json:"stop_reason"`
	} `json:"delta"`
	Usage struct {
		OutputTokens uint32 `json:"output_tokens"`
	} `json:"usage"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

type streamedAnthropicTool struct {
	call         ToolCall
	initialInput json.RawMessage
	arguments    strings.Builder
}

func validateNativeRequest(request Request) error {
	if request.Model == "" {
		return fmt.Errorf("provider request requires a model name")
	}
	if request.MaxOutputTokens == 0 {
		return fmt.Errorf("provider request requires a positive output-token limit")
	}
	return nil
}
