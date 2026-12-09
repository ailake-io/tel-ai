package providers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"syscall"
	"time"
)

// RetryPolicy controls retries for transient provider failures. MaxAttempts
// includes the initial request; values below 1 are normalized to 1.
type RetryPolicy struct {
	MaxAttempts    uint32
	InitialBackoff time.Duration
	MaxBackoff     time.Duration
}

type retryProvider struct {
	inner  Provider
	policy RetryPolicy
}

// WithRetry wraps a provider with bounded retries. A one-attempt policy returns
// the original provider and adds no per-request wrapper work.
func WithRetry(provider Provider, policy RetryPolicy) (Provider, error) {
	if provider == nil {
		return nil, errors.New("provider is required")
	}
	if policy.MaxAttempts <= 1 {
		return provider, nil
	}
	if policy.MaxAttempts > 10 {
		return nil, errors.New("provider retry attempts cannot exceed 10")
	}
	if policy.InitialBackoff <= 0 {
		policy.InitialBackoff = 100 * time.Millisecond
	}
	if policy.MaxBackoff <= 0 {
		policy.MaxBackoff = 2 * time.Second
	}
	if policy.MaxBackoff < policy.InitialBackoff {
		return nil, errors.New("maximum retry backoff cannot be below initial backoff")
	}
	return &retryProvider{inner: provider, policy: policy}, nil
}

func (p *retryProvider) Name() string                           { return p.inner.Name() }
func (p *retryProvider) Capabilities(model string) Capabilities { return p.inner.Capabilities(model) }

func (p *retryProvider) Generate(ctx context.Context, request Request) (Response, error) {
	var lastErr error
	for attempt := uint32(1); attempt <= p.policy.MaxAttempts; attempt++ {
		response, err := p.inner.Generate(ctx, request)
		if err == nil || !retryable(err) || attempt == p.policy.MaxAttempts {
			return response, err
		}
		lastErr = err
		if err := waitRetry(ctx, p.policy.backoff(attempt)); err != nil {
			return Response{}, errors.Join(lastErr, err)
		}
	}
	return Response{}, lastErr
}

func (p *retryProvider) Stream(ctx context.Context, request Request, emit func(Chunk) error) (Response, error) {
	streamer, ok := p.inner.(StreamProvider)
	if !ok {
		return Response{}, fmt.Errorf("provider %q does not support streaming", p.inner.Name())
	}
	var lastErr error
	for attempt := uint32(1); attempt <= p.policy.MaxAttempts; attempt++ {
		emitted := false
		response, err := streamer.Stream(ctx, request, func(chunk Chunk) error {
			emitted = true
			return emit(chunk)
		})
		if err == nil || !retryable(err) || emitted || attempt == p.policy.MaxAttempts {
			return response, err
		}
		lastErr = err
		if err := waitRetry(ctx, p.policy.backoff(attempt)); err != nil {
			return Response{}, errors.Join(lastErr, err)
		}
	}
	return Response{}, lastErr
}

func retryable(err error) bool {
	var status *HTTPStatusError
	if errors.As(err, &status) {
		return status.Retryable()
	}
	var network net.Error
	if errors.As(err, &network) && network.Timeout() {
		return true
	}
	return errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED)
}

func (p RetryPolicy) backoff(attempt uint32) time.Duration {
	delay := p.InitialBackoff
	for i := uint32(1); i < attempt && delay < p.MaxBackoff; i++ {
		if delay > p.MaxBackoff/2 {
			return p.MaxBackoff
		}
		delay *= 2
	}
	if delay > p.MaxBackoff {
		return p.MaxBackoff
	}
	return delay
}

func waitRetry(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
