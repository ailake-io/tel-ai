package tel

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestOTLPTraceStoreExportsChildSpansWithoutPromptContent(t *testing.T) {
	var mu sync.Mutex
	var exported *collectortrace.ExportTraceServiceRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			return
		}
		var request collectortrace.ExportTraceServiceRequest
		if err := proto.Unmarshal(raw, &request); err != nil {
			t.Error(err)
			http.Error(w, "bad protobuf", 400)
			return
		}
		mu.Lock()
		exported = &request
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	store, err := NewOTLPTraceStore(context.Background(), server.URL+"/v1/traces", nil)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now().Add(-time.Second)
	finished := started.Add(900 * time.Millisecond)
	trace := Trace{RunID: "0123456789abcdef0123456789abcdef", Provider: "unit", Model: "model", Input: "secret prompt", Instructions: "do not export", Error: "private provider details", StartedAt: started, FinishedAt: finished, Result: RunResult{Steps: 1}, Events: []Event{
		{Type: "step.started", Step: 1, Timestamp: started.Add(10 * time.Millisecond)},
		{Type: "model.request.started", Timestamp: started.Add(20 * time.Millisecond)},
		{Type: "model.request.completed", Timestamp: started.Add(100 * time.Millisecond)},
		{Type: "tool.started", Step: 1, Tool: "lookup", CallID: "call-1", Arguments: []byte(`{"secret":"value"}`), Timestamp: started.Add(110 * time.Millisecond)},
		{Type: "tool.completed", Step: 1, Tool: "lookup", CallID: "call-1", Text: "private result", Timestamp: started.Add(200 * time.Millisecond)},
		{Type: "model.request.started", Timestamp: started.Add(210 * time.Millisecond)},
		{Type: "model.request.failed", Error: "private provider details", Timestamp: started.Add(220 * time.Millisecond)},
	}}
	if err := store.Save(trace); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	var names []string
	if exported == nil {
		t.Fatal("collector did not receive an OTLP request")
	}
	for _, resource := range exported.ResourceSpans {
		for _, scope := range resource.ScopeSpans {
			for _, span := range scope.Spans {
				names = append(names, span.Name)
				if span.Status != nil && span.Status.Message != "" {
					t.Errorf("span status contains a potentially sensitive description: %q", span.Status.Message)
				}
				for _, attribute := range span.Attributes {
					if attribute.Key == "input" || attribute.Key == "instructions" || attribute.Key == "tel.tool.arguments" {
						t.Errorf("sensitive content attribute exported: %s", attribute.Key)
					}
				}
			}
		}
	}
	wanted := map[string]bool{"agent.run": false, "agent.step": false, "gen_ai.chat": false, "execute_tool": false}
	for _, name := range names {
		if _, ok := wanted[name]; ok {
			wanted[name] = true
		}
	}
	for name, found := range wanted {
		if !found {
			t.Errorf("missing span %q in %v", name, names)
		}
	}
}

func TestOTLPTraceStoreReportsCollectorFailureOnShutdown(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	store, err := NewOTLPTraceStore(context.Background(), server.URL+"/v1/traces", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(Trace{RunID: "12345678901234567890123456789012", StartedAt: time.Now().Add(-time.Second), FinishedAt: time.Now()}); err != nil {
		t.Fatalf("queue trace: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	if err := store.Shutdown(ctx); err == nil {
		t.Fatal("expected OTLP collector failure from shutdown")
	}
}
