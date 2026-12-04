package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

type CohereConfig struct {
	BaseURL, APIKey string
	HTTPClient      *http.Client
}
type Cohere struct {
	endpoint, apiKey string
	client           *http.Client
}

func NewCohere(config CohereConfig) (*Cohere, error) {
	base := strings.TrimRight(strings.TrimSpace(config.BaseURL), "/")
	if base == "" {
		base = "https://api.cohere.com"
	}
	client := config.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 2 * time.Minute}
	}
	return &Cohere{endpoint: base + "/v2/chat", apiKey: config.APIKey, client: client}, nil
}
func (p *Cohere) Name() string { return "cohere" }
func (p *Cohere) Capabilities(string) Capabilities {
	return Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
}

func (p *Cohere) Generate(ctx context.Context, request Request) (Response, error) {
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeCohereRequest(request, false)
	if err != nil {
		return Response{}, err
	}
	resp, err := p.do(ctx, body, false)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, readProviderError(p.Name(), resp)
	}
	var decoded cohereResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 8<<20)).Decode(&decoded); err != nil {
		return Response{}, fmt.Errorf("decode provider %q response: %w", p.Name(), err)
	}
	return decoded.result(), nil
}
func (p *Cohere) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, fmt.Errorf("provider %q requires a stream callback", p.Name())
	}
	if err := validateNativeRequest(request); err != nil {
		return Response{}, err
	}
	body, err := encodeCohereRequest(request, true)
	if err != nil {
		return Response{}, err
	}
	resp, err := p.do(ctx, body, true)
	if err != nil {
		return Response{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, readProviderError(p.Name(), resp)
	}
	result := Response{}
	calls := map[int]*ToolCall{}
	args := map[int]*strings.Builder{}
	scanner := bufio.NewScanner(resp.Body)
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
		var e cohereStreamEvent
		if err := json.Unmarshal([]byte(payload), &e); err != nil {
			return fmt.Errorf("decode provider %q stream event: %w", p.Name(), err)
		}
		switch e.Type {
		case "content-delta":
			d := e.Delta.Message.Content.Text
			result.Text += d
			if d != "" {
				return emit(Chunk{TextDelta: d})
			}
		case "tool-call-start":
			idx := e.Index
			call := e.Delta.Message.ToolCalls
			calls[idx] = &ToolCall{ID: call.ID, Name: call.Function.Name}
			args[idx] = &strings.Builder{}
		case "tool-call-delta":
			idx := e.Index
			if args[idx] == nil {
				args[idx] = &strings.Builder{}
			}
			fragment := e.Delta.Message.ToolCalls.Function.Arguments
			args[idx].WriteString(fragment)
			return emit(Chunk{ToolCallDelta: &ToolCallDelta{Index: uint32(idx), Arguments: fragment}})
		case "tool-call-end":
			idx := e.Index
			if calls[idx] == nil {
				calls[idx] = &ToolCall{}
			}
			if args[idx] != nil {
				calls[idx].Arguments = json.RawMessage(args[idx].String())
			}
			return emit(Chunk{ToolCallDelta: &ToolCallDelta{Index: uint32(idx), ID: calls[idx].ID, Name: calls[idx].Name}})
		case "message-end":
			result.StopReason = e.Delta.FinishReason
			u := Usage{InputTokens: e.Delta.Usage.Tokens.InputTokens, OutputTokens: e.Delta.Usage.Tokens.OutputTokens}
			result.Usage = u
			return emit(Chunk{Usage: &u})
		case "error":
			return fmt.Errorf("provider %q stream error: %s", p.Name(), e.Message)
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
	for i := 0; i < len(calls); i++ {
		if call := calls[i]; call != nil {
			raw := call.Arguments
			if len(raw) == 0 {
				raw = json.RawMessage("{}")
			}
			if !json.Valid(raw) {
				return Response{}, fmt.Errorf("provider %q returned invalid JSON arguments for tool %q", p.Name(), call.Name)
			}
			call.Arguments = raw
			result.ToolCalls = append(result.ToolCalls, *call)
		}
	}
	return result, nil
}
func (p *Cohere) do(ctx context.Context, body []byte, stream bool) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if stream {
		req.Header.Set("Accept", "text/event-stream")
	}
	if p.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+p.apiKey)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("provider %q request failed: %w", p.Name(), err)
	}
	return resp, nil
}

type cohereRequest struct {
	Model          string           `json:"model"`
	Messages       []map[string]any `json:"messages"`
	Tools          []map[string]any `json:"tools,omitempty"`
	MaxTokens      uint32           `json:"max_tokens"`
	Temperature    *float64         `json:"temperature,omitempty"`
	Stream         bool             `json:"stream,omitempty"`
	ResponseFormat json.RawMessage  `json:"response_format,omitempty"`
}

func encodeCohereRequest(r Request, stream bool) ([]byte, error) {
	out := cohereRequest{Model: r.Model, MaxTokens: r.MaxOutputTokens, Temperature: r.Temperature, Stream: stream}
	for _, m := range r.Messages {
		msg := map[string]any{"role": m.Role, "content": m.Content}
		if len(m.ToolCalls) > 0 {
			tc := make([]map[string]any, 0, len(m.ToolCalls))
			for _, c := range m.ToolCalls {
				tc = append(tc, map[string]any{"id": c.ID, "type": "function", "function": map[string]any{"name": c.Name, "arguments": string(c.Arguments)}})
			}
			msg["tool_calls"] = tc
			delete(msg, "content")
		}
		if m.ToolCallID != "" {
			msg["tool_call_id"] = m.ToolCallID
		}
		out.Messages = append(out.Messages, msg)
	}
	for _, t := range r.Tools {
		out.Tools = append(out.Tools, map[string]any{"type": "function", "function": map[string]any{"name": t.Name, "description": t.Description, "parameters": t.InputSchema}})
	}
	if len(r.OutputSchema) > 0 {
		var schema any
		if err := json.Unmarshal(r.OutputSchema, &schema); err != nil {
			return nil, fmt.Errorf("invalid output schema: %w", err)
		}
		out.ResponseFormat, _ = json.Marshal(map[string]any{"type": "json_object", "schema": schema})
	}
	return json.Marshal(out)
}

type cohereResponse struct {
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		ToolCalls []struct {
			ID       string `json:"id"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	} `json:"message"`
	FinishReason string `json:"finish_reason"`
	Usage        struct {
		Tokens struct {
			Input  uint32 `json:"input_tokens"`
			Output uint32 `json:"output_tokens"`
		} `json:"tokens"`
	} `json:"usage"`
}

func (r cohereResponse) result() Response {
	o := Response{StopReason: r.FinishReason, Usage: Usage{InputTokens: r.Usage.Tokens.Input, OutputTokens: r.Usage.Tokens.Output}}
	for _, c := range r.Message.Content {
		if c.Type == "text" {
			o.Text += c.Text
		}
	}
	for _, c := range r.Message.ToolCalls {
		a := c.Function.Arguments
		if a == "" {
			a = "{}"
		}
		o.ToolCalls = append(o.ToolCalls, ToolCall{ID: c.ID, Name: c.Function.Name, Arguments: json.RawMessage(a)})
	}
	return o
}

type cohereStreamEvent struct {
	Type    string `json:"type"`
	Index   int    `json:"index"`
	Message string `json:"message,omitempty"`
	Delta   struct {
		Message struct {
			Content struct {
				Text string `json:"text"`
			} `json:"content"`
			ToolCalls struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		} `json:"message"`
		FinishReason string `json:"finish_reason"`
		Usage        struct {
			Tokens struct {
				InputTokens  uint32 `json:"input_tokens"`
				OutputTokens uint32 `json:"output_tokens"`
			} `json:"tokens"`
		} `json:"usage"`
	} `json:"delta"`
}
