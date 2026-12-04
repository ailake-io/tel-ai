package providers

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

type VertexConfig struct {
	Project    string
	Location   string
	BaseURL    string
	HTTPClient *http.Client
}
type Vertex struct {
	project, location, baseURL string
	client                     *http.Client
}

func NewVertex(ctx context.Context, c VertexConfig) (*Vertex, error) {
	if strings.TrimSpace(c.Project) == "" {
		return nil, errors.New("Vertex project is required")
	}
	if strings.TrimSpace(c.Location) == "" {
		return nil, errors.New("Vertex location is required")
	}
	client := c.HTTPClient
	if client == nil {
		creds, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
		if err != nil {
			return nil, fmt.Errorf("load Google Application Default Credentials: %w", err)
		}
		client = &http.Client{Transport: &oauth2Transport{base: http.DefaultTransport, source: creds.TokenSource}, Timeout: 2 * time.Minute}
	}
	base := strings.TrimRight(c.BaseURL, "/")
	if base == "" {
		base = "https://aiplatform.googleapis.com/v1"
	}
	return &Vertex{project: c.Project, location: c.Location, baseURL: base, client: client}, nil
}
func (p *Vertex) Name() string { return "vertex" }
func (p *Vertex) Capabilities(string) Capabilities {
	return Capabilities{Streaming: true, ToolCalling: true, StructuredOutput: true}
}
func (p *Vertex) Generate(ctx context.Context, r Request) (Response, error) {
	return p.generate(ctx, r, false, nil)
}
func (p *Vertex) Stream(ctx context.Context, r Request, emit func(Chunk) error) (Response, error) {
	if emit == nil {
		return Response{}, errors.New("Vertex stream callback is required")
	}
	return p.generate(ctx, r, true, emit)
}
func (p *Vertex) generate(ctx context.Context, r Request, streaming bool, emit func(Chunk) error) (Response, error) {
	if err := validateNativeRequest(r); err != nil {
		return Response{}, err
	}
	if r.Model == "" {
		return Response{}, errors.New("Vertex model is required")
	}
	type part struct {
		Text             string         `json:"text,omitempty"`
		FunctionCall     map[string]any `json:"functionCall,omitempty"`
		FunctionResponse map[string]any `json:"functionResponse,omitempty"`
	}
	type content struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}
	body := map[string]any{}
	contents := []content{}
	system := []part{}
	for _, m := range r.Messages {
		switch m.Role {
		case "system":
			system = append(system, part{Text: m.Content})
		case "tool":
			var data any
			_ = json.Unmarshal([]byte(m.Content), &data)
			name := "unknown"
			for _, prev := range r.Messages {
				for _, call := range prev.ToolCalls {
					if call.ID == m.ToolCallID {
						name = call.Name
					}
				}
			}
			contents = append(contents, content{Role: "user", Parts: []part{{FunctionResponse: map[string]any{"name": name, "response": map[string]any{"result": data}}}}})
		default:
			role := "user"
			if m.Role == "assistant" {
				role = "model"
			}
			c := content{Role: role}
			if m.Content != "" {
				c.Parts = append(c.Parts, part{Text: m.Content})
			}
			for _, call := range m.ToolCalls {
				var args map[string]any
				_ = json.Unmarshal(call.Arguments, &args)
				c.Parts = append(c.Parts, part{FunctionCall: map[string]any{"name": call.Name, "args": args}})
			}
			contents = append(contents, c)
		}
	}
	body["contents"] = contents
	if len(system) > 0 {
		body["systemInstruction"] = content{Parts: system}
	}
	gen := map[string]any{}
	if r.MaxOutputTokens > 0 {
		gen["maxOutputTokens"] = r.MaxOutputTokens
	}
	if r.Temperature != nil {
		gen["temperature"] = *r.Temperature
	}
	if len(r.OutputSchema) > 0 {
		var schema any
		_ = json.Unmarshal(r.OutputSchema, &schema)
		gen["responseMimeType"] = "application/json"
		gen["responseSchema"] = schema
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}
	if len(r.Tools) > 0 {
		declarations := make([]map[string]any, 0, len(r.Tools))
		for _, t := range r.Tools {
			var schema any
			if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
				return Response{}, fmt.Errorf("decode schema for tool %q: %w", t.Name, err)
			}
			declarations = append(declarations, map[string]any{"name": t.Name, "description": t.Description, "parameters": schema})
		}
		body["tools"] = []any{map[string]any{"functionDeclarations": declarations}}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return Response{}, err
	}
	method := "generateContent"
	if streaming {
		method = "streamGenerateContent"
	}
	endpoint := fmt.Sprintf("%s/projects/%s/locations/%s/publishers/google/models/%s:%s", p.baseURL, url.PathEscape(p.project), url.PathEscape(p.location), url.PathEscape(r.Model), method)
	if streaming {
		endpoint += "?alt=sse"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(encoded))
	if err != nil {
		return Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return Response{}, fmt.Errorf("Vertex %s: %w", method, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return Response{}, readProviderError(p.Name(), resp)
	}
	type vertexResponse struct {
		Candidates []struct {
			Content struct {
				Parts []struct {
					Text         string `json:"text"`
					FunctionCall struct {
						Name string          `json:"name"`
						Args json.RawMessage `json:"args"`
					} `json:"functionCall"`
				} `json:"parts"`
			} `json:"content"`
			FinishReason string `json:"finishReason"`
		} `json:"candidates"`
		Usage struct {
			Prompt int `json:"promptTokenCount"`
			Output int `json:"candidatesTokenCount"`
		} `json:"usageMetadata"`
	}
	consume := func(decoded vertexResponse, out *Response) error {
		out.Usage = Usage{InputTokens: uint32(decoded.Usage.Prompt), OutputTokens: uint32(decoded.Usage.Output)}
		if len(decoded.Candidates) == 0 {
			return nil
		}
		candidate := decoded.Candidates[0]
		if candidate.FinishReason != "" {
			out.StopReason = candidate.FinishReason
		}
		for partIndex, part := range candidate.Content.Parts {
			if part.Text != "" {
				out.Text += part.Text
				if streaming {
					if err := emit(Chunk{TextDelta: part.Text}); err != nil {
						return err
					}
				}
			}
			if part.FunctionCall.Name != "" {
				id := fmt.Sprintf("%s-%d", part.FunctionCall.Name, partIndex)
				call := ToolCall{ID: id, Name: part.FunctionCall.Name, Arguments: part.FunctionCall.Args}
				out.ToolCalls = append(out.ToolCalls, call)
				if streaming {
					if err := emit(Chunk{ToolCallDelta: &ToolCallDelta{Index: uint32(partIndex), ID: id, Name: call.Name, Arguments: string(call.Arguments)}}); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	out := Response{}
	if !streaming {
		var decoded vertexResponse
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			return Response{}, err
		}
		if err := consume(decoded, &out); err != nil {
			return Response{}, err
		}
		return out, nil
	}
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
		var decoded vertexResponse
		if err := json.Unmarshal([]byte(payload), &decoded); err != nil {
			return fmt.Errorf("decode Vertex stream event: %w", err)
		}
		return consume(decoded, &out)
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
		return Response{}, fmt.Errorf("read Vertex stream: %w", err)
	}
	if err := flush(); err != nil {
		return Response{}, err
	}
	return out, nil
}

type oauth2Transport struct {
	base   http.RoundTripper
	source interface{ Token() (*oauth2.Token, error) }
}

func (t *oauth2Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	token, err := t.source.Token()
	if err != nil {
		return nil, err
	}
	clone := r.Clone(r.Context())
	clone.Header = r.Header.Clone()
	token.SetAuthHeader(clone)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}
