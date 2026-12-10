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

type GeminiConfig struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

type GeminiInteractions struct {
	endpoint string
	apiKey   string
	client   *http.Client
}

func NewGeminiInteractions(config GeminiConfig) (*GeminiInteractions, error) {
	baseURL := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if baseURL == "" {
		baseURL = "https://generativelanguage.googleapis.com/v1beta"
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Transport: http.DefaultTransport, Timeout: 2 * time.Minute}
	}
	return &GeminiInteractions{endpoint: baseURL + "/interactions", apiKey: config.APIKey, client: client}, nil
}

func (p *GeminiInteractions) Name() string { return "gemini" }

func (p *GeminiInteractions) Capabilities(string) Capabilities {
	return Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
}

func (p *GeminiInteractions) Generate(ctx context.Context, request Request) (Response, error) {
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeGeminiRequest(request, false)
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
	var decoded geminiInteractionResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, 16<<20)).Decode(&decoded); err != nil {
		return Response{}, fmt.Errorf("decode provider %q response: %w", p.Name(), err)
	}
	if decoded.Error.Message != "" {
		return Response{}, fmt.Errorf("provider %q error %s: %s", p.Name(), decoded.Error.Code, decoded.Error.Message)
	}
	return decoded.response(), nil
}

func (p *GeminiInteractions) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, fmt.Errorf("provider %q requires a stream callback", p.Name())
	}
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeGeminiRequest(request, true)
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
	toolCalls := make(map[uint32]*streamedGeminiTool)
	signature := ""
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
		var event geminiStreamEvent
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			return fmt.Errorf("decode provider %q stream event: %w", p.Name(), err)
		}
		if event.Error.Message != "" {
			return fmt.Errorf("provider %q stream error: %s", p.Name(), event.Error.Message)
		}
		switch event.EventType {
		case "step.start":
			if event.Step.Type == "function_call" {
				toolCalls[event.Index] = &streamedGeminiTool{
					call:        ToolCall{ID: event.Step.ID, Name: event.Step.Name, Signature: signature},
					initialArgs: event.Step.Arguments,
				}
				signature = ""
			}
		case "step.delta":
			switch event.Delta.Type {
			case "text":
				result.Text += event.Delta.Text
				if err := emit(Chunk{TextDelta: event.Delta.Text}); err != nil {
					return err
				}
			case "thought_signature":
				signature = event.Delta.Signature
			case "arguments_delta":
				if call := toolCalls[event.Index]; call != nil {
					call.arguments.WriteString(event.Delta.Arguments)
					if err := emit(Chunk{ToolCallDelta: &ToolCallDelta{Index: event.Index, Arguments: event.Delta.Arguments}}); err != nil {
						return err
					}
				}
			}
		case "interaction.completed":
			result.StopReason = event.Interaction.Status
			result.Usage = Usage{
				InputTokens:  event.Interaction.Usage.TotalInputTokens,
				OutputTokens: event.Interaction.Usage.TotalOutputTokens,

				CacheReadTokens: event.Interaction.Usage.TotalCachedTokens,
			}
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
	indices := make([]uint32, 0, len(toolCalls))
	for index := range toolCalls {
		indices = append(indices, index)
	}
	sort.Slice(indices, func(i, j int) bool { return indices[i] < indices[j] })
	for _, index := range indices {
		call := toolCalls[index]
		arguments := call.arguments.String()
		if arguments == "" {
			arguments = string(call.initialArgs)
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

func (p *GeminiInteractions) do(ctx context.Context, body []byte) (*http.Response, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("create provider request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		request.Header.Set("x-goog-api-key", p.apiKey)
	}
	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("provider %q request failed: %w", p.Name(), err)
	}
	return response, nil
}

func encodeGeminiRequest(request Request, streaming bool) ([]byte, error) {
	body := geminiInteractionRequest{
		Model: request.Model, Store: false, Stream: streaming,
		GenerationConfig: geminiGenerationConfig{MaxOutputTokens: request.MaxOutputTokens, Temperature: request.Temperature},
	}
	toolNames := make(map[string]string)
	for _, message := range request.Messages {
		for _, call := range message.ToolCalls {
			toolNames[call.ID] = call.Name
		}
	}
	for _, message := range request.Messages {
		switch message.Role {
		case "system":
			if body.SystemInstruction == "" {
				body.SystemInstruction = message.Content
			} else if message.Content != "" {
				body.SystemInstruction += "\n\n" + message.Content
			}
		case "user":
			body.Input = append(body.Input, map[string]any{
				"type": "user_input", "content": []any{map[string]any{"type": "text", "text": message.Content}},
			})
		case "assistant":
			if message.Content != "" {
				body.Input = append(body.Input, map[string]any{
					"type": "model_output", "content": []any{map[string]any{"type": "text", "text": message.Content}},
				})
			}
			for _, call := range message.ToolCalls {
				arguments := call.Arguments
				if len(arguments) == 0 {
					arguments = json.RawMessage(`{}`)
				}
				var decodedArguments any
				if err := json.Unmarshal(arguments, &decodedArguments); err != nil {
					return nil, fmt.Errorf("decode tool arguments for %q: %w", call.Name, err)
				}
				if call.Signature != "" {
					body.Input = append(body.Input, map[string]any{"type": "thought", "signature": call.Signature})
				}
				body.Input = append(body.Input, map[string]any{
					"type": "function_call", "id": call.ID, "name": call.Name, "arguments": decodedArguments,
				})
			}
		case "tool":
			var result any
			if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
				result = message.Content
			}
			encodedResult, err := json.Marshal(result)
			if err != nil {
				return nil, fmt.Errorf("encode tool result: %w", err)
			}
			body.Input = append(body.Input, map[string]any{
				"type": "function_result", "name": toolNames[message.ToolCallID],
				"call_id": message.ToolCallID,
				"result":  []any{map[string]any{"type": "text", "text": string(encodedResult)}},
			})
		}
	}
	for _, tool := range request.Tools {
		body.Tools = append(body.Tools, geminiTool{
			Type: "function", Name: tool.Name, Description: tool.Description, Parameters: tool.InputSchema,
		})
	}
	if len(request.OutputSchema) > 0 {
		body.ResponseFormat = &geminiResponseFormat{
			Type: "text", MIMEType: "application/json", Schema: request.OutputSchema,
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("encode provider request: %w", err)
	}
	return encoded, nil
}

type geminiInteractionRequest struct {
	Model             string                 `json:"model"`
	Input             []any                  `json:"input"`
	Tools             []geminiTool           `json:"tools,omitempty"`
	Store             bool                   `json:"store"`
	Stream            bool                   `json:"stream,omitempty"`
	SystemInstruction string                 `json:"system_instruction,omitempty"`
	GenerationConfig  geminiGenerationConfig `json:"generation_config"`
	ResponseFormat    *geminiResponseFormat  `json:"response_format,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens uint32   `json:"max_output_tokens"`
	Temperature     *float64 `json:"temperature,omitempty"`
}

type geminiTool struct {
	Type        string          `json:"type"`
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters,omitempty"`
}

type geminiResponseFormat struct {
	Type     string          `json:"type"`
	MIMEType string          `json:"mime_type"`
	Schema   json.RawMessage `json:"schema"`
}

type geminiInteractionResponse struct {
	OutputText string `json:"output_text"`
	Status     string `json:"status"`
	Usage      struct {
		TotalInputTokens  uint32 `json:"total_input_tokens"`
		TotalOutputTokens uint32 `json:"total_output_tokens"`
		TotalCachedTokens uint32 `json:"total_cached_tokens"`
	} `json:"usage"`
	Steps []struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
		Signature string          `json:"signature"`
		Content   []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"steps"`
	Error struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

func (response geminiInteractionResponse) response() Response {
	result := Response{
		Text: response.OutputText, StopReason: response.Status,
		Usage: Usage{InputTokens: response.Usage.TotalInputTokens, OutputTokens: response.Usage.TotalOutputTokens, CacheReadTokens: response.Usage.TotalCachedTokens},
	}
	signature := ""
	for _, step := range response.Steps {
		switch step.Type {
		case "thought":
			signature = step.Signature
		case "model_output":
			if result.Text == "" {
				for _, block := range step.Content {
					if block.Type == "text" {
						result.Text += block.Text
					}
				}
			}
		case "function_call":
			arguments := step.Arguments
			if len(arguments) == 0 || string(arguments) == "null" {
				arguments = json.RawMessage(`{}`)
			}
			result.ToolCalls = append(result.ToolCalls, ToolCall{ID: step.ID, Name: step.Name, Arguments: arguments, Signature: signature})
			signature = ""
		}
	}
	return result
}

type geminiStreamEvent struct {
	EventType string `json:"event_type"`
	Index     uint32 `json:"index"`
	Step      struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"step"`
	Delta struct {
		Type      string `json:"type"`
		Text      string `json:"text"`
		Arguments string `json:"arguments"`
		Signature string `json:"signature"`
	} `json:"delta"`
	Interaction struct {
		Status string `json:"status"`
		Usage  struct {
			TotalInputTokens  uint32 `json:"total_input_tokens"`
			TotalOutputTokens uint32 `json:"total_output_tokens"`
			TotalCachedTokens uint32 `json:"total_cached_tokens"`
		} `json:"usage"`
	} `json:"interaction"`
	Error struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

type streamedGeminiTool struct {
	call        ToolCall
	initialArgs json.RawMessage
	arguments   strings.Builder
}
