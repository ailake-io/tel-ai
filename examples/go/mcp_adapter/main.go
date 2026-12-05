// Example MCP adapter with an in-memory session. Replace demoSession with the
// client/session created by the MCP SDK used by your application.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"

	tel "github.com/tel-ai/tel/core"
)

type demoSession struct{}

func (demoSession) ListTools(context.Context) ([]tel.MCPTool, error) {
	return []tel.MCPTool{{
		Name: "lookup_order",
		Description: "Look up a demo order.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"order_id":{"type":"string"}},"required":["order_id"],"additionalProperties":false}`),
	}}, nil
}

func (demoSession) CallTool(_ context.Context, name string, arguments json.RawMessage) (json.RawMessage, error) {
	if name != "lookup_order" {
		return nil, fmt.Errorf("unknown tool %q", name)
	}
	var input struct {
		OrderID string `json:"order_id"`
	}
	if err := json.Unmarshal(arguments, &input); err != nil {
		return nil, err
	}
	return json.Marshal(map[string]string{"order_id": input.OrderID, "status": "shipped"})
}

func main() {
	ctx := context.Background()
	tools, err := tel.ToolsFromMCP(ctx, demoSession{})
	if err != nil {
		log.Fatal(err)
	}
	result, err := tools[0].Execute(ctx, json.RawMessage(`{"order_id":"PED-123"}`))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Adapted tool %q returned %s\n", tools[0].Name, result)
}
