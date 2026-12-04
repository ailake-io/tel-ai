package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

// CompatibleConfig configures an endpoint that implements the OpenAI Chat
// Completions request/response shape. APIKey is held only in memory and is
// never included in errors or traces.
type CompatibleConfig struct {
	Name         string
	BaseURL      string
	APIKey       string
	HTTPClient   *http.Client
	Capabilities Capabilities
	APIKeyHeader string
	APIVersion   string
}

// NewOpenRouter creates an OpenRouter provider using its OpenAI-compatible
// Chat Completions endpoint. Capabilities are enabled by default; model-specific
// limits can still be enforced by the caller through the selected model.
func NewOpenRouter(config CompatibleConfig) (*OpenAICompatible, error) {
	if strings.TrimSpace(config.BaseURL) == "" {
		config.BaseURL = "https://openrouter.ai/api/v1"
	}
	if config.Name == "" || config.Name == "openai-compatible" {
		config.Name = "openrouter"
	}
	if config.Capabilities == (Capabilities{}) {
		config.Capabilities = Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
	}
	return NewOpenAICompatible(config)
}

// OpenAICompatible calls hosted APIs and local servers that implement the
// OpenAI-compatible /chat/completions endpoint.
type OpenAICompatible struct {
	name         string
	endpoint     string
	apiKey       string
	client       *http.Client
	capabilities Capabilities
	apiKeyHeader string
}

func NewOpenAICompatible(config CompatibleConfig) (*OpenAICompatible, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if baseURL == "" {
		return nil, fmt.Errorf("OpenAI-compatible provider requires a base URL")
	}
	if config.Name == "" {
		config.Name = "openai-compatible"
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport, Timeout: 2 * time.Minute}
	}
	endpoint := baseURL + "/chat/completions"
	if config.APIVersion != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil {
			return nil, err
		}
		query := parsed.Query()
		query.Set("api-version", config.APIVersion)
		parsed.RawQuery = query.Encode()
		endpoint = parsed.String()
	}
	return &OpenAICompatible{
		name:         config.Name,
		endpoint:     endpoint,
		apiKey:       config.APIKey,
		client:       client,
		capabilities: config.Capabilities,
		apiKeyHeader: config.APIKeyHeader,
	}, nil
}

func (p *OpenAICompatible) Name() string { return p.name }

func (p *OpenAICompatible) Capabilities(string) Capabilities { return p.capabilities }

func (p *OpenAICompatible) Generate(ctx context.Context, request Request) (Response, error) {
	if err := p.validate(request, false); err != nil {
		return Response{}, err
	}
	body, err := p.encodeRequest(request, false)
	if err != nil {
		return Response{}, err
	}
	response, err := p.do(ctx, body)
	if err != nil {
		return Response{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, readProviderError(p.name, response)
	}
	var decoded compatibleResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 8<<20)).Decode(&decoded); err != nil {
		return Response{}, fmt.Errorf("decode provider %q response: %w", p.name, err)
	}
	if len(decoded.Choices) == 0 {
		return Response{}, fmt.Errorf("provider %q returned no choices", p.name)
	}
	choice := decoded.Choices[0]
	result := Response{Text: choice.Message.Content, StopReason: choice.FinishReason}
	result.Usage = Usage{InputTokens: decoded.Usage.PromptTokens, OutputTokens: decoded.Usage.CompletionTokens}
	for _, call := range choice.Message.ToolCalls {
		result.ToolCalls = append(result.ToolCalls, ToolCall{
			ID: call.ID, Name: call.Function.Name, Arguments: json.RawMessage(call.Function.Arguments),
		})
	}
	return result, nil
}

// Stream emits text and tool-call deltas as they arrive, then returns the
// assembled response. Returning an error from emit cancels consumption.
func (p *OpenAICompatible) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, fmt.Errorf("provider %q requires a stream callback", p.name)
	}
	if err := p.validate(request, true); err != nil {
		return Response{}, err
	}
	body, err := p.encodeRequest(request, true)
	if err != nil {
		return Response{}, err
	}
	response, err := p.do(ctx, body)
	if err != nil {
		return Response{}, err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return Response{}, readProviderError(p.name, response)
	}

	assembled := Response{}
	toolCalls := make(map[uint32]*ToolCall)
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
		var event compatibleStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("decode provider %q stream event: %w", p.name, err)
		}
		if event.Error != nil {
			return fmt.Errorf("provider %q stream error: %s", p.name, event.Error.Message)
		}
		if len(event.Choices) == 0 {
			if event.Usage != nil {
				usage := Usage{InputTokens: event.Usage.PromptTokens, OutputTokens: event.Usage.CompletionTokens}
				assembled.Usage = usage
				return emit(Chunk{Usage: &usage})
			}
			return nil
		}
		choice := event.Choices[0]
		if choice.Delta.Content != "" {
			assembled.Text += choice.Delta.Content
			if err := emit(Chunk{TextDelta: choice.Delta.Content}); err != nil {
				return err
			}
		}
		if choice.FinishReason != "" {
			assembled.StopReason = choice.FinishReason
		}
		for _, delta := range choice.Delta.ToolCalls {
			call := toolCalls[delta.Index]
			if call == nil {
				call = &ToolCall{}
				toolCalls[delta.Index] = call
			}
			call.ID += delta.ID
			call.Name += delta.Function.Name
			argumentDelta := delta.Function.Arguments
			if len(argumentDelta) > 0 {
				call.Arguments = append(call.Arguments, argumentDelta...)
			}
			chunk := Chunk{ToolCallDelta: &ToolCallDelta{
				Index: delta.Index, ID: delta.ID, Name: delta.Function.Name, Arguments: argumentDelta,
			}}
			if err := emit(chunk); err != nil {
				return err
			}
		}
		if event.Usage != nil {
			usage := Usage{InputTokens: event.Usage.PromptTokens, OutputTokens: event.Usage.CompletionTokens}
			assembled.Usage = usage
			if err := emit(Chunk{Usage: &usage}); err != nil {
				return err
			}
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
		return Response{}, fmt.Errorf("read provider %q stream: %w", p.name, err)
	}
	if err := flush(); err != nil {
		return Response{}, err
	}
	indices := make([]int, 0, len(toolCalls))
	for index := range toolCalls {
		indices = append(indices, int(index))
	}
	sort.Ints(indices)
	for _, index := range indices {
		call := toolCalls[uint32(index)]
		if len(call.Arguments) == 0 {
			call.Arguments = json.RawMessage(`{}`)
		}
		if !json.Valid(call.Arguments) {
			return Response{}, fmt.Errorf("provider %q returned invalid JSON arguments for tool %q", p.name, call.Name)
		}
		assembled.ToolCalls = append(assembled.ToolCalls, *call)
	}
	return assembled, nil
}

func (p *OpenAICompatible) validate(request Request, streaming bool) error {
	if request.Model == "" {
		return fmt.Errorf("provider %q requires a model name", p.name)
	}
	if len(request.Tools) > 0 && !p.capabilities.ToolCalling {
		return fmt.Errorf("provider %q does not declare tool-calling support", p.name)
	}
	if len(request.OutputSchema) > 0 && !p.capabilities.StructuredOutput {
		return fmt.Errorf("provider %q does not declare structured-output support", p.name)
	}
	if streaming && !p.capabilities.Streaming {
		return fmt.Errorf("provider %q does not declare streaming support", p.name)
	}
	return nil
}

func (p *OpenAICompatible) encodeRequest(request Request, streaming bool) ([]byte, error) {
	body := compatibleRequest{
		Model:       request.Model,
		Messages:    make([]compatibleMessage, 0, len(request.Messages)),
		Tools:       make([]compatibleTool, 0, len(request.Tools)),
		MaxTokens:   request.MaxOutputTokens,
		Temperature: request.Temperature,
		Stream:      streaming,
	}
	if streaming {
		body.StreamOptions = &compatibleStreamOptions{IncludeUsage: true}
	}
	for _, message := range request.Messages {
		wireMessage := compatibleMessage{
			Role: message.Role, Content: message.Content, ToolCallID: message.ToolCallID,
		}
		for _, call := range message.ToolCalls {
			wireMessage.ToolCalls = append(wireMessage.ToolCalls, compatibleMessageToolCall{
				ID: call.ID, Type: "function",
				Function: compatibleMessageFunction{
					Name: call.Name, Arguments: string(call.Arguments),
				},
			})
		}
		body.Messages = append(body.Messages, wireMessage)
	}
	for _, tool := range request.Tools {
		body.Tools = append(body.Tools, compatibleTool{
			Type: "function",
			Function: compatibleFunction{
				Name: tool.Name, Description: tool.Description, Parameters: tool.InputSchema,
			},
		})
	}
	if len(request.OutputSchema) > 0 {
		body.ResponseFormat = &compatibleResponseFormat{
			Type: "json_schema",
			JSONSchema: &compatibleJSONSchema{
				Name: "tel_output", Strict: true, Schema: request.OutputSchema,
			},
		}
	}
	if len(request.Extra) > 0 {
		body.Extra = request.Extra
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode provider request: %w", err)
	}
	return encoded, nil
}

func (p *OpenAICompatible) do(ctx context.Context, body []byte) (*http.Response, error) {
	httpRequest, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	httpRequest.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		if p.apiKeyHeader != "" {
			httpRequest.Header.Set(p.apiKeyHeader, p.apiKey)
		} else {
			httpRequest.Header.Set("Authorization", "Bearer "+p.apiKey)
		}
	}
	response, err := p.client.Do(httpRequest)
	if err != nil {
		return nil, fmt.Errorf("provider %q request failed: %w", p.name, err)
	}
	return response, nil
}

func readProviderError(name string, response *http.Response) error {
	message, _ := io.ReadAll(io.LimitReader(response.Body, 4096))
	return &HTTPStatusError{Provider: name, StatusCode: response.StatusCode, Message: strings.TrimSpace(string(message))}
}

type compatibleRequest struct {
	Model          string                     `json:"model"`
	Messages       []compatibleMessage        `json:"messages"`
	Tools          []compatibleTool           `json:"tools,omitempty"`
	MaxTokens      uint32                     `json:"max_tokens,omitempty"`
	Temperature    *float64                   `json:"temperature,omitempty"`
	ResponseFormat *compatibleResponseFormat  `json:"response_format,omitempty"`
	Stream         bool                       `json:"stream,omitempty"`
	StreamOptions  *compatibleStreamOptions   `json:"stream_options,omitempty"`
	Extra          map[string]json.RawMessage `json:"-"`
}

type compatibleStreamOptions struct {
	IncludeUsage bool `json:"include_usage"`
}

type compatibleMessage struct {
	Role       string                      `json:"role"`
	Content    string                      `json:"content"`
	ToolCallID string                      `json:"tool_call_id,omitempty"`
	ToolCalls  []compatibleMessageToolCall `json:"tool_calls,omitempty"`
}

type compatibleMessageToolCall struct {
	ID       string                    `json:"id"`
	Type     string                    `json:"type"`
	Function compatibleMessageFunction `json:"function"`
}

type compatibleMessageFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// MarshalJSON preserves provider-specific request parameters without adding a
// map allocation to requests that do not use Extra.
func (r compatibleRequest) MarshalJSON() ([]byte, error) {
	type requestAlias compatibleRequest
	base, err := json.Marshal(requestAlias(r))
	if err != nil || len(r.Extra) == 0 {
		return base, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(base, &fields); err != nil {
		return nil, err
	}
	for key, value := range r.Extra {
		if _, exists := fields[key]; !exists {
			fields[key] = value
		}
	}
	return json.Marshal(fields)
}

type compatibleTool struct {
	Type     string             `json:"type"`
	Function compatibleFunction `json:"function"`
}

type compatibleFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type compatibleResponseFormat struct {
	Type       string                `json:"type"`
	JSONSchema *compatibleJSONSchema `json:"json_schema,omitempty"`
}

type compatibleJSONSchema struct {
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

type compatibleResponse struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Message      struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     uint32 `json:"prompt_tokens"`
		CompletionTokens uint32 `json:"completion_tokens"`
	} `json:"usage"`
}

type compatibleStreamEvent struct {
	Choices []struct {
		FinishReason string `json:"finish_reason"`
		Delta        struct {
			Content   string `json:"content"`
			ToolCalls []struct {
				Index    uint32 `json:"index"`
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens     uint32 `json:"prompt_tokens"`
		CompletionTokens uint32 `json:"completion_tokens"`
	} `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}
