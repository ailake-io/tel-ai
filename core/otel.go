package tel

import (
	"context"
	"errors"
	"strings"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/semconv/v1.37.0"
	"go.opentelemetry.io/otel/trace"
)

// OTLPTraceStore exports run-level spans over OTLP/HTTP. Prompt, input, output,
// tool arguments, and results are intentionally omitted from exported spans.
type OTLPTraceStore struct {
	tracer   trace.Tracer
	provider *sdktrace.TracerProvider
}

func NewOTLPTraceStore(ctx context.Context, endpoint string, headers map[string]string) (*OTLPTraceStore, error) {
	if strings.TrimSpace(endpoint) == "" {
		return nil, errors.New("OTLP endpoint is required")
	}
	opts := []otlptracehttp.Option{otlptracehttp.WithEndpointURL(endpoint)}
	if len(headers) > 0 {
		opts = append(opts, otlptracehttp.WithHeaders(headers))
	}
	exporter, err := otlptracehttp.New(ctx, opts...)
	if err != nil {
		return nil, err
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exporter), sdktrace.WithResource(resource.NewWithAttributes(semconv.SchemaURL, semconv.ServiceName("tel-ai"))))
	return &OTLPTraceStore{tracer: tp.Tracer("github.com/tel-ai/tel"), provider: tp}, nil
}

func (s *OTLPTraceStore) Save(t Trace) error {
	ctx := context.Background()
	started, finished := t.StartedAt, t.FinishedAt
	if started.IsZero() {
		started = time.Now().UTC()
	}
	if finished.IsZero() || finished.Before(started) {
		finished = started
	}
	attrs := []attribute.KeyValue{attribute.String("tel.run.id", t.RunID), attribute.String("tel.provider", t.Provider), attribute.String("gen_ai.request.model", t.Model), attribute.Int("tel.agent.steps", int(t.Result.Steps)), attribute.Int("gen_ai.usage.input_tokens", int(t.Result.Usage.InputTokens)), attribute.Int("gen_ai.usage.output_tokens", int(t.Result.Usage.OutputTokens))}
	ctx, span := s.tracer.Start(ctx, "agent.run", trace.WithTimestamp(started), trace.WithAttributes(attrs...))
	defer span.End(trace.WithTimestamp(finished))
	var stepSpan trace.Span
	toolSpans := map[string]trace.Span{}
	var modelSpan trace.Span
	end := func(span trace.Span, at time.Time, status string) {
		if span == nil {
			return
		}
		if status != "" {
			span.SetStatus(codes.Error, "")
		}
		span.End(trace.WithTimestamp(at))
	}
	for _, ev := range t.Events {
		at := ev.Timestamp
		if at.IsZero() {
			at = finished
		}
		eventAttrs := []attribute.KeyValue{attribute.String("tel.event.type", ev.Type)}
		if ev.Step > 0 {
			eventAttrs = append(eventAttrs, attribute.Int("tel.step", int(ev.Step)))
		}
		if ev.Tool != "" {
			eventAttrs = append(eventAttrs, attribute.String("tel.tool.name", ev.Tool))
		}
		if ev.Usage.InputTokens > 0 {
			eventAttrs = append(eventAttrs, attribute.Int("gen_ai.usage.input_tokens", int(ev.Usage.InputTokens)))
		}
		if ev.Usage.OutputTokens > 0 {
			eventAttrs = append(eventAttrs, attribute.Int("gen_ai.usage.output_tokens", int(ev.Usage.OutputTokens)))
		}
		span.AddEvent("agent.event", trace.WithTimestamp(at), trace.WithAttributes(eventAttrs...))
		switch ev.Type {
		case "step.started":
			end(stepSpan, at, "")
			_, stepSpan = s.tracer.Start(ctx, "agent.step", trace.WithTimestamp(at), trace.WithAttributes(attribute.Int("tel.step", int(ev.Step))))
		case "model.request.started":
			_, modelSpan = s.tracer.Start(ctx, "gen_ai.chat", trace.WithTimestamp(at), trace.WithAttributes(attribute.String("gen_ai.provider.name", t.Provider), attribute.String("gen_ai.request.model", t.Model), attribute.String("gen_ai.operation.name", "chat")))
		case "model.request.completed":
			if modelSpan != nil {
				modelSpan.SetAttributes(attribute.Int("gen_ai.usage.input_tokens", int(ev.Usage.InputTokens)), attribute.Int("gen_ai.usage.output_tokens", int(ev.Usage.OutputTokens)))
				end(modelSpan, at, "")
				modelSpan = nil
			}
		case "model.request.failed":
			if modelSpan != nil {
				end(modelSpan, at, ev.Error)
				modelSpan = nil
			}
		case "tool.started":
			if ev.CallID != "" {
				_, toolSpan := s.tracer.Start(ctx, "execute_tool", trace.WithTimestamp(at), trace.WithAttributes(attribute.String("tel.tool.name", ev.Tool), attribute.String("tel.tool.call_id", ev.CallID), attribute.Int("tel.step", int(ev.Step))))
				toolSpans[ev.CallID] = toolSpan
			}
		case "tool.completed":
			if toolSpan := toolSpans[ev.CallID]; toolSpan != nil {
				end(toolSpan, at, "")
				delete(toolSpans, ev.CallID)
			}
		}
	}
	end(stepSpan, finished, "")
	for _, child := range toolSpans {
		end(child, finished, "tool did not complete before run ended")
	}
	if modelSpan != nil {
		end(modelSpan, finished, "model request did not complete before run ended")
	}
	if t.Error != "" {
		span.SetStatus(codes.Error, "")
	} else {
		span.SetStatus(codes.Ok, "")
	}
	_ = ctx
	return nil
}
func (s *OTLPTraceStore) Shutdown(ctx context.Context) error { return s.provider.Shutdown(ctx) }

// MultiTraceStore fans traces out to local or remote destinations.
type MultiTraceStore []TraceStore

func (s MultiTraceStore) Save(t Trace) error {
	var first error
	for _, store := range s {
		if store == nil {
			continue
		}
		if err := store.Save(t); err != nil && first == nil {
			first = err
		}
	}
	return first
}
