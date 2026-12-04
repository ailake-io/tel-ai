package tel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// Document is one retrieval result that can be returned to the model.
type Document struct {
	ID       string         `json:"id,omitempty"`
	Text     string         `json:"text"`
	Metadata map[string]any `json:"metadata,omitempty"`
}

// Retriever is the small boundary used to plug in any vector store or search
// SDK without adding it to tel-ai's dependency graph.
type Retriever interface {
	Search(context.Context, string, uint32) ([]Document, error)
}

// RetrieverTool adapts a search backend to a bounded agent tool.
func RetrieverTool(name, description string, retriever Retriever, topK uint32) Tool {
	if topK == 0 {
		topK = 5
	}
	return Tool{
		Name: name, Description: description,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}},"required":["query"],"additionalProperties":false}`),
		Execute: func(ctx context.Context, input json.RawMessage) (json.RawMessage, error) {
			if retriever == nil {
				return nil, errors.New("retriever is required")
			}
			var request struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(input, &request); err != nil {
				return nil, fmt.Errorf("decode retrieval query: %w", err)
			}
			documents, err := retriever.Search(ctx, request.Query, topK)
			if err != nil {
				return nil, fmt.Errorf("retrieve documents: %w", err)
			}
			return json.Marshal(documents)
		},
	}
}
