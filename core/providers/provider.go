// Package providers defines the public model-provider contract used by tel-ai.
package providers

import (
	"context"
	"encoding/json"
	"fmt"
)

// HTTPStatusError retains the provider status so callers can retry only
// transient rate-limit and server failures.
type HTTPStatusError struct {
	Provider   string
	StatusCode int
	Message    string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("provider %q returned HTTP %d: %s", e.Provider, e.StatusCode, e.Message)
}

func (e *HTTPStatusError) Retryable() bool { return e.StatusCode == 429 || e.StatusCode >= 500 }

type Capabilities struct {
	Streaming        bool `json:"streaming" yaml:"streaming"`
	ToolCalling      bool `json:"tool_calling" yaml:"tool_calling"`
	StructuredOutput bool `json:"structured_output" yaml:"structured_output"`
	Vision           bool `json:"vision" yaml:"vision"`
}

type Message struct {
	Role       string
	Content    string
	ToolCallID string
	ToolCalls  []ToolCall
}

type Tool struct {
	Name        string
	Description string
	InputSchema json.RawMessage
}

type Request struct {
	Model           string
	Messages        []Message
	Tools           []Tool
	OutputSchema    json.RawMessage
	MaxOutputTokens uint32
	Temperature     *float64
	Extra           map[string]json.RawMessage
}

type ToolCall struct {
	ID        string
	Name      string
	Arguments json.RawMessage
	// Signature is opaque provider state that must be sent back with the
	// call on the next turn (Gemini thought signatures).
	Signature string `json:",omitempty"`
}

type Usage struct {
	InputTokens  uint32 `json:"input_tokens"`
	OutputTokens uint32 `json:"output_tokens"`
	// Prompt-cache accounting, when the provider reports it. InputTokens
	// excludes these for providers (Anthropic, Bedrock) that bill them apart.
	CacheReadTokens  uint32 `json:"cache_read_tokens,omitempty"`
	CacheWriteTokens uint32 `json:"cache_write_tokens,omitempty"`
}

type Response struct {
	Text       string
	ToolCalls  []ToolCall
	Usage      Usage
	StopReason string
}

type Chunk struct {
	TextDelta     string
	ToolCallDelta *ToolCallDelta
	Usage         *Usage
}

type ToolCallDelta struct {
	Index     uint32
	ID        string
	Name      string
	Arguments string
}

type Provider interface {
	Name() string
	Capabilities(model string) Capabilities
	Generate(context.Context, Request) (Response, error)
}

type StreamProvider interface {
	Provider
	Stream(context.Context, Request, func(Chunk) error) (Response, error)
}
