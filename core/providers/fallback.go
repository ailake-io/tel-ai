package providers

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// FallbackConfig pairs a provider with an optional provider-specific model ID.
type FallbackConfig struct {
	Provider Provider
	Model    string
}

type fallbackTarget struct {
	provider Provider
	model    string
}

type fallbackProvider struct{ chain []fallbackTarget }

// WithFallback tries providers in order, reusing the primary model ID for each.
func WithFallback(primary Provider, backups ...Provider) (Provider, error) {
	fallbacks := make([]FallbackConfig, 0, len(backups))
	for _, backup := range backups {
		fallbacks = append(fallbacks, FallbackConfig{Provider: backup})
	}
	return WithFallbackModels(primary, fallbacks...)
}

// WithFallbackModels tries providers in order, with optional model-ID mapping.
func WithFallbackModels(primary Provider, fallbacks ...FallbackConfig) (Provider, error) {
	if primary == nil {
		return nil, errors.New("primary provider is required")
	}
	chain := []fallbackTarget{{provider: primary}}
	for _, fallback := range fallbacks {
		if fallback.Provider == nil {
			return nil, errors.New("fallback providers cannot be nil")
		}
		chain = append(chain, fallbackTarget{provider: fallback.Provider, model: fallback.Model})
	}
	if len(chain) == 1 {
		return primary, nil
	}
	return &fallbackProvider{chain: chain}, nil
}

func (p *fallbackProvider) Name() string {
	names := make([]string, len(p.chain))
	for index, target := range p.chain {
		names[index] = target.provider.Name()
		if target.model != "" {
			names[index] += "[" + target.model + "]"
		}
	}
	return strings.Join(names, " -> ")
}

func (p *fallbackProvider) Capabilities(model string) Capabilities {
	capabilities := p.chain[0].provider.Capabilities(model)
	for _, target := range p.chain[1:] {
		fallbackModel := target.model
		if fallbackModel == "" {
			fallbackModel = model
		}
		next := target.provider.Capabilities(fallbackModel)
		capabilities.Streaming = capabilities.Streaming && next.Streaming
		capabilities.ToolCalling = capabilities.ToolCalling && next.ToolCalling
		capabilities.StructuredOutput = capabilities.StructuredOutput && next.StructuredOutput
		capabilities.Vision = capabilities.Vision && next.Vision
	}
	return capabilities
}

func (p *fallbackProvider) Generate(ctx context.Context, request Request) (Response, error) {
	var failures []error
	for _, target := range p.chain {
		if err := ctx.Err(); err != nil {
			return Response{}, errors.Join(append(failures, err)...)
		}
		fallbackRequest := request
		if target.model != "" {
			fallbackRequest.Model = target.model
		}
		response, err := target.provider.Generate(ctx, fallbackRequest)
		if err == nil {
			return response, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", target.provider.Name(), err))
		if ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Response{}, errors.Join(append(failures, ctx.Err())...)
		}
	}
	return Response{}, fmt.Errorf("all configured providers failed: %w", errors.Join(failures...))
}

func (p *fallbackProvider) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	var failures []error
	for _, target := range p.chain {
		if err := ctx.Err(); err != nil {
			return Response{}, errors.Join(append(failures, err)...)
		}
		streamer, ok := target.provider.(StreamProvider)
		if !ok {
			failures = append(failures, fmt.Errorf("%s: streaming is not implemented", target.provider.Name()))
			continue
		}
		fallbackRequest := request
		if target.model != "" {
			fallbackRequest.Model = target.model
		}
		emitted := false
		response, err := streamer.Stream(ctx, fallbackRequest, func(chunk Chunk) error {
			emitted = true
			return emit(chunk)
		})
		if err == nil {
			return response, nil
		}
		failures = append(failures, fmt.Errorf("%s: %w", target.provider.Name(), err))
		if emitted || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return Response{}, errors.Join(failures...)
		}
	}
	return Response{}, fmt.Errorf("all configured providers failed: %w", errors.Join(failures...))
}
