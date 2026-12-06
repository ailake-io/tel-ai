package providers

import (
	"context"
	"errors"
	"testing"
)

type fallbackTestProvider struct {
	name     string
	caps     Capabilities
	response Response
	err      error
	calls    int
	models   []string
}

func (p *fallbackTestProvider) Name() string                     { return p.name }
func (p *fallbackTestProvider) Capabilities(string) Capabilities { return p.caps }
func (p *fallbackTestProvider) Generate(_ context.Context, request Request) (Response, error) {
	p.calls++
	p.models = append(p.models, request.Model)
	return p.response, p.err
}

func TestWithFallbackModelsMapsProviderModelID(t *testing.T) {
	primary := &fallbackTestProvider{name: "primary", err: errors.New("offline")}
	backup := &fallbackTestProvider{name: "backup", response: Response{Text: "ok"}}
	provider, err := WithFallbackModels(primary, FallbackConfig{Provider: backup, Model: "backup-specific-model"})
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Generate(context.Background(), Request{Model: "primary-model"})
	if err != nil || response.Text != "ok" || len(backup.models) != 1 || backup.models[0] != "backup-specific-model" {
		t.Fatalf("response=%+v backup models=%v err=%v", response, backup.models, err)
	}
}

func TestWithFallbackUsesNextProviderAfterFailure(t *testing.T) {
	first := &fallbackTestProvider{name: "primary", caps: Capabilities{ToolCalling: true}, err: errors.New("offline")}
	backup := &fallbackTestProvider{name: "backup", caps: Capabilities{ToolCalling: true}, response: Response{Text: "ok"}}
	provider, err := WithFallback(first, backup)
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.Generate(context.Background(), Request{Model: "same-model"})
	if err != nil || response.Text != "ok" || first.calls != 1 || backup.calls != 1 {
		t.Fatalf("response=%+v calls=(%d,%d) err=%v", response, first.calls, backup.calls, err)
	}
	if provider.Name() != "primary -> backup" || provider.Capabilities("").ToolCalling != true {
		t.Fatalf("fallback metadata name=%q capabilities=%+v", provider.Name(), provider.Capabilities(""))
	}
}

func TestWithFallbackIntersectsCapabilitiesAndStopsAfterCancellation(t *testing.T) {
	primary := &fallbackTestProvider{name: "primary", caps: Capabilities{Streaming: true, Vision: true}}
	backup := &fallbackTestProvider{name: "backup", caps: Capabilities{Streaming: true}}
	provider, err := WithFallback(primary, backup)
	if err != nil {
		t.Fatal(err)
	}
	if capabilities := provider.Capabilities(""); capabilities.Vision {
		t.Fatalf("fallback chain advertised unsupported capability: %+v", capabilities)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = provider.Generate(ctx, Request{})
	if err == nil || backup.calls != 0 {
		t.Fatalf("canceled request called fallback: calls=%d err=%v", backup.calls, err)
	}
}

type fallbackStreamStub struct {
	fallbackTestProvider
	chunks []Chunk
	err    error
}

func (p *fallbackStreamStub) Stream(_ context.Context, request Request, emit func(Chunk) error) (Response, error) {
	p.calls++
	p.models = append(p.models, request.Model)
	for _, chunk := range p.chunks {
		if err := emit(chunk); err != nil {
			return Response{}, err
		}
	}
	return p.response, p.err
}

func TestWithFallbackStreamOnlySwitchesBeforeFirstChunk(t *testing.T) {
	primary := &fallbackStreamStub{fallbackTestProvider: fallbackTestProvider{name: "primary"}, err: errors.New("offline")}
	backup := &fallbackStreamStub{fallbackTestProvider: fallbackTestProvider{name: "backup", response: Response{Text: "ok"}}}
	provider, err := WithFallbackModels(primary, FallbackConfig{Provider: backup, Model: "backup-model"})
	if err != nil {
		t.Fatal(err)
	}
	response, err := provider.(StreamProvider).Stream(context.Background(), Request{Model: "primary-model"}, func(Chunk) error { return nil })
	if err != nil || response.Text != "ok" || backup.calls != 1 || backup.models[0] != "backup-model" {
		t.Fatalf("response=%+v backup calls=%d models=%v err=%v", response, backup.calls, backup.models, err)
	}
	partialPrimary := &fallbackStreamStub{
		fallbackTestProvider: fallbackTestProvider{name: "partial-primary"},
		chunks:               []Chunk{{TextDelta: "visible"}}, err: errors.New("stream interrupted"),
	}
	unusedBackup := &fallbackStreamStub{fallbackTestProvider: fallbackTestProvider{name: "unused-backup", response: Response{Text: "no"}}}
	partial, _ := WithFallback(partialPrimary, unusedBackup)
	chunks := 0
	_, err = partial.(StreamProvider).Stream(context.Background(), Request{}, func(Chunk) error { chunks++; return nil })
	if err == nil || chunks != 1 || unusedBackup.calls != 0 {
		t.Fatalf("stream retried after visible chunk: chunks=%d backup calls=%d err=%v", chunks, unusedBackup.calls, err)
	}
}
