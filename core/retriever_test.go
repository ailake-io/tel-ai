package tel

import (
	"context"
	"encoding/json"
	"testing"
)

type fakeRetriever struct {
	query string
	limit uint32
}

func (r *fakeRetriever) Search(_ context.Context, query string, limit uint32) ([]Document, error) {
	r.query, r.limit = query, limit
	return []Document{{ID: "doc-1", Text: "relevant passage"}}, nil
}

func TestRetrieverToolUsesBoundedSearchAndReturnsDocuments(t *testing.T) {
	retriever := &fakeRetriever{}
	tool := RetrieverTool("search", "Search documents.", retriever, 3)
	output, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"budget"}`))
	if err != nil || retriever.query != "budget" || retriever.limit != 3 {
		t.Fatalf("retriever was not called with the configured limit: output=%s retriever=%+v err=%v", output, retriever, err)
	}
	var documents []Document
	if err := json.Unmarshal(output, &documents); err != nil || len(documents) != 1 || documents[0].Text != "relevant passage" {
		t.Fatalf("unexpected retrieval output: docs=%+v err=%v", documents, err)
	}
}
