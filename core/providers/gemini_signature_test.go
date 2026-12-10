package providers

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestGeminiThoughtSignatureRoundTrip(t *testing.T) {
	var decoded geminiInteractionResponse
	raw := `{"status":"requires_action","steps":[{"type":"thought","signature":"sig-1"},{"type":"function_call","id":"c1","name":"get_price","arguments":{"item":"bread"}}],"usage":{"total_cached_tokens":5}}`
	if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
		t.Fatal(err)
	}
	response := decoded.response()
	if len(response.ToolCalls) != 1 || response.ToolCalls[0].Signature != "sig-1" || response.Usage.CacheReadTokens != 5 {
		t.Fatalf("response = %+v", response)
	}
	body, err := encodeGeminiRequest(Request{Model: "m", MaxOutputTokens: 10, Messages: []Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolCalls: response.ToolCalls},
		{Role: "tool", ToolCallID: "c1", Content: `{"price":3.5}`},
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	thought, call := strings.Index(string(body), `"signature":"sig-1"`), strings.Index(string(body), `"type":"function_call"`)
	if thought < 0 || call < thought {
		t.Fatalf("thought signature must precede the function call: %s", body)
	}
}
