package providers

import (
	"context"
	"errors"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"
	"time"
)

type retryTestProvider struct {
	responses []Response
	errs      []error
	calls     int
}

func (p *retryTestProvider) Name() string                     { return "retry-test" }
func (p *retryTestProvider) Capabilities(string) Capabilities { return Capabilities{} }
func (p *retryTestProvider) Generate(context.Context, Request) (Response, error) {
	index := p.calls
	p.calls++
	if index < len(p.errs) && p.errs[index] != nil {
		return Response{}, p.errs[index]
	}
	return p.responses[index-len(p.errs)], nil
}

func TestWithRetryRetriesOnlyTransientStatus(t *testing.T) {
	inner := &retryTestProvider{
		errs:      []error{&HTTPStatusError{Provider: "test", StatusCode: http.StatusServiceUnavailable}},
		responses: []Response{{Text: "ok"}},
	}
	wrapped, err := WithRetry(inner, RetryPolicy{MaxAttempts: 2, InitialBackoff: time.Nanosecond, MaxBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	response, err := wrapped.Generate(context.Background(), Request{})
	if err != nil || response.Text != "ok" || inner.calls != 2 {
		t.Fatalf("transient failure was not retried: response=%+v calls=%d err=%v", response, inner.calls, err)
	}

	permanent := &retryTestProvider{errs: []error{&HTTPStatusError{Provider: "test", StatusCode: http.StatusUnauthorized}}}
	wrapped, err = WithRetry(permanent, RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Nanosecond, MaxBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = wrapped.Generate(context.Background(), Request{})
	if err == nil || permanent.calls != 1 {
		t.Fatalf("permanent failure should not retry: calls=%d err=%v", permanent.calls, err)
	}
}

func TestWithRetryStreamDoesNotRepeatEmittedChunks(t *testing.T) {
	inner := &retryTestStreamProvider{retryTestProvider: retryTestProvider{}}
	wrapped, err := WithRetry(inner, RetryPolicy{MaxAttempts: 3, InitialBackoff: time.Nanosecond, MaxBackoff: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	chunks := 0
	_, err = wrapped.(StreamProvider).Stream(context.Background(), Request{}, func(Chunk) error { chunks++; return nil })
	if err == nil || inner.calls != 1 || chunks != 1 {
		t.Fatalf("streaming failure after visible output must not retry: calls=%d chunks=%d err=%v", inner.calls, chunks, err)
	}
}

type retryTestStreamProvider struct{ retryTestProvider }

func (p *retryTestStreamProvider) Stream(_ context.Context, _ Request, emit func(Chunk) error) (Response, error) {
	p.calls++
	if err := emit(Chunk{TextDelta: "partial"}); err != nil {
		return Response{}, err
	}
	return Response{}, errors.New("temporary stream failure")
}

func TestRetryableConnectionReset(t *testing.T) {
	reset := &net.OpError{Op: "read", Net: "tcp", Err: os.NewSyscallError("read", syscall.ECONNRESET)}
	if !retryable(reset) {
		t.Fatal("connection reset should be retryable")
	}
	if retryable(&net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}) {
		t.Fatal("connection refused should not be retryable")
	}
}
