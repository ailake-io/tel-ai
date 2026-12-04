// Package budget enforces the hard limits attached to an agent run.
package budget

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"
)

var (
	ErrStepsExhausted = errors.New("run step budget exhausted")
	ErrNoStepBudget   = errors.New("max steps must be greater than zero")
)

// Limits are immutable after a run starts. MaxSteps is required; Timeout is
// optional here because the caller may already provide a deadline in context.
type Limits struct {
	MaxSteps uint32
	Timeout  time.Duration
}

// Run tracks inexpensive, concurrency-safe step consumption for one run.
type Run struct {
	ctx    context.Context
	cancel context.CancelFunc
	max    uint32
	steps  atomic.Uint32
}

// New creates a budgeted run. A timeout of zero preserves the parent deadline.
func New(parent context.Context, limits Limits) (*Run, error) {
	if limits.MaxSteps == 0 {
		return nil, ErrNoStepBudget
	}
	if parent == nil {
		parent = context.Background()
	}
	ctx := parent
	var cancel context.CancelFunc
	if limits.Timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, limits.Timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	return &Run{ctx: ctx, cancel: cancel, max: limits.MaxSteps}, nil
}

// Context is canceled when the parent, timeout, or explicit Close ends the run.
func (r *Run) Context() context.Context { return r.ctx }

// Steps reports how many steps have been reserved so far.
func (r *Run) Steps() uint32 { return r.steps.Load() }

// ConsumeStep reserves one step. It is safe to call from concurrent tool work.
func (r *Run) ConsumeStep() error {
	if err := r.ctx.Err(); err != nil {
		return err
	}
	for {
		current := r.steps.Load()
		if current >= r.max {
			return fmt.Errorf("%w: maximum is %d", ErrStepsExhausted, r.max)
		}
		if r.steps.CompareAndSwap(current, current+1) {
			return nil
		}
	}
}

// Close releases resources created by New.
func (r *Run) Close() { r.cancel() }
