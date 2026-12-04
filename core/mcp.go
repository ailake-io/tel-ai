package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// MCPTool describes a tool returned by an MCP server. Adapters can map their
// MCP SDK's tool definition to this small interface without adding a runtime
// dependency to tel-ai.
type MCPTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// MCPClient is the minimal MCP client contract needed to expose server tools.
// The application owns the connection, transport, authorization and lifecycle.
type MCPClient interface {
	ListTools(context.Context) ([]MCPTool, error)
	CallTool(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

// MCPResourceClient and MCPPromptClient are optional capabilities implemented
// by MCP adapters that expose resources or prompt templates.
type MCPResourceClient interface {
	ReadResource(context.Context, string) (json.RawMessage, error)
}

type MCPPromptClient interface {
	GetPrompt(context.Context, string, json.RawMessage) (json.RawMessage, error)
}

func ReadMCPResource(ctx context.Context, client MCPResourceClient, uri string) (json.RawMessage, error) {
	if client == nil {
		return nil, errors.New("MCP resource client is required")
	}
	return client.ReadResource(ctx, uri)
}

func GetMCPprompt(ctx context.Context, client MCPPromptClient, name string, arguments json.RawMessage) (json.RawMessage, error) {
	if client == nil {
		return nil, errors.New("MCP prompt client is required")
	}
	return client.GetPrompt(ctx, name, arguments)
}

// ToolsFromMCP discovers an MCP server's tools and adapts them to native tel
// tools. The live MCP session stays in the application and is reused per call.
func ToolsFromMCP(ctx context.Context, client MCPClient) ([]Tool, error) {
	if client == nil {
		return nil, errors.New("MCP client is required")
	}
	definitions, err := client.ListTools(ctx)
	if err != nil {
		return nil, fmt.Errorf("list MCP tools: %w", err)
	}
	tools := make([]Tool, 0, len(definitions))
	seen := make(map[string]struct{}, len(definitions))
	for _, definition := range definitions {
		if definition.Name == "" {
			return nil, errors.New("MCP tool name is required")
		}
		if _, exists := seen[definition.Name]; exists {
			return nil, fmt.Errorf("duplicate MCP tool %q", definition.Name)
		}
		seen[definition.Name] = struct{}{}
		if len(definition.InputSchema) > 0 && !json.Valid(definition.InputSchema) {
			return nil, fmt.Errorf("MCP tool %q has invalid JSON schema", definition.Name)
		}
		name := definition.Name
		tools = append(tools, Tool{
			Name: name, Description: definition.Description,
			InputSchema: append(json.RawMessage(nil), definition.InputSchema...),
			Execute: func(callCtx context.Context, arguments json.RawMessage) (json.RawMessage, error) {
				result, callErr := client.CallTool(callCtx, name, arguments)
				if callErr != nil {
					return nil, fmt.Errorf("call MCP tool %q: %w", name, callErr)
				}
				if len(result) > 0 && !json.Valid(result) {
					return nil, fmt.Errorf("MCP tool %q returned invalid JSON", name)
				}
				return result, nil
			},
		})
	}
	return tools, nil
}
