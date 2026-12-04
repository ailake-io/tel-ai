package budget

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConsumeStepEnforcesConcurrentLimit(t *testing.T) {
	run, err := New(context.Background(), Limits{MaxSteps: 17})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	var succeeded atomic.Uint32
	var wg sync.WaitGroup
	for range 100 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if run.ConsumeStep() == nil {
				succeeded.Add(1)
			}
		}()
	}
	wg.Wait()
	if succeeded.Load() != 17 || run.Steps() != 17 {
		t.Fatalf("reserved %d/%d steps, want exactly 17", succeeded.Load(), run.Steps())
	}
	if err := run.ConsumeStep(); !errors.Is(err, ErrStepsExhausted) {
		t.Fatalf("expected ErrStepsExhausted, got %v", err)
	}
}

func TestTimeoutCancelsRunContext(t *testing.T) {
	run, err := New(context.Background(), Limits{MaxSteps: 1, Timeout: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	select {
	case <-run.Context().Done():
		if !errors.Is(run.Context().Err(), context.DeadlineExceeded) {
			t.Fatalf("timeout context error = %v", run.Context().Err())
		}
	case <-time.After(time.Second):
		t.Fatal("run context did not time out")
	}
}
