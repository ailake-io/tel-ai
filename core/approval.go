package tel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// ErrApprovalPending is returned by a ToolApprovalFunc to pause the run until
// a human decision is recorded with ApproveToolCall or DenyToolCall.
var ErrApprovalPending = errors.New("tool approval pending")

// StopAwaitingApproval is the RunResult.StopReason of a paused run.
const StopAwaitingApproval = "awaiting_approval"

// PendingApproval identifies one tool call waiting for a human decision. RunID
// is the run that owns the call, which is a child run for delegated tools.
type PendingApproval struct {
	RunID       string          `json:"run_id"`
	CallID      string          `json:"call_id"`
	Tool        string          `json:"tool"`
	Arguments   json.RawMessage `json:"arguments,omitempty"`
	RequestedAt time.Time       `json:"requested_at"`
}

// ApprovalRequest is the durable state of one pending tool call.
type ApprovalRequest struct {
	RequestedAt time.Time         `json:"requested_at"`
	Decision    *ApprovalDecision `json:"decision,omitempty"`
}

type ApprovalDecision struct {
	Approved  bool      `json:"approved"`
	Reason    string    `json:"reason,omitempty"`
	DecidedAt time.Time `json:"decided_at"`
}

// ApprovalPendingError carries pending approvals raised by a delegated run.
type ApprovalPendingError struct {
	Approvals []PendingApproval
}

func (e *ApprovalPendingError) Error() string { return ErrApprovalPending.Error() }

func (e *ApprovalPendingError) Is(target error) bool { return target == ErrApprovalPending }

type preApprovedKey struct{}
type runIDKey struct{}

// ToolPreApproved reports whether the executing tool call already has a
// recorded human approval, so transports must not ask for approval again.
func ToolPreApproved(ctx context.Context) bool {
	approved, _ := ctx.Value(preApprovedKey{}).(bool)
	return approved
}

// ChildRunID derives the deterministic run ID of a delegated run.
func ChildRunID(parentRunID, callID string) string {
	sum := sha256.Sum256([]byte(parentRunID + ":" + callID))
	return hex.EncodeToString(sum[:16])
}

// WithRunID makes the next new run started with ctx use runID.
func WithRunID(ctx context.Context, runID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, runIDKey{}, runID)
}

func contextRunID(ctx context.Context) string {
	runID, _ := ctx.Value(runIDKey{}).(string)
	return runID
}

// DecideToolApproval records a decision for a pending tool call. Resume the
// run afterwards to act on it.
func DecideToolApproval(store CheckpointStore, runID, callID string, approved bool, reason string) error {
	if store == nil {
		return errors.New("no checkpoint store configured")
	}
	if claimer, ok := store.(CheckpointClaimer); ok {
		release, err := claimer.Claim(runID)
		if err != nil {
			return fmt.Errorf("claim run checkpoint: %w", err)
		}
		defer release()
	}
	checkpoint, err := store.Load(runID)
	if err != nil {
		return fmt.Errorf("load run checkpoint: %w", err)
	}
	request, ok := checkpoint.ApprovalRequests[callID]
	if !ok {
		return fmt.Errorf("tool call %q is not pending approval", callID)
	}
	if request.Decision != nil {
		return fmt.Errorf("tool call %q was already decided", callID)
	}
	request.Decision = &ApprovalDecision{Approved: approved, Reason: reason, DecidedAt: time.Now().UTC()}
	checkpoint.ApprovalRequests[callID] = request
	return store.Save(checkpoint)
}

// ApproveToolCall approves a pending tool call of runID.
func (a *Agent) ApproveToolCall(_ context.Context, runID, callID string) error {
	return DecideToolApproval(a.config.CheckpointStore, runID, callID, true, "")
}

// DenyToolCall denies a pending tool call of runID; the model sees reason.
func (a *Agent) DenyToolCall(_ context.Context, runID, callID, reason string) error {
	return DecideToolApproval(a.config.CheckpointStore, runID, callID, false, reason)
}

// approvalOutcome resolves a stored request: pending (no decision yet), or
// the tool output to use instead of running the tool (nil output = run it).
func (a *Agent) approvalOutcome(request ApprovalRequest) (pending bool, output json.RawMessage) {
	if request.Decision == nil {
		if a.config.ApprovalTimeout > 0 && time.Since(request.RequestedAt) > a.config.ApprovalTimeout {
			return false, toolError("approval expired")
		}
		return true, nil
	}
	if request.Decision.Approved {
		return false, nil
	}
	message := "approval denied"
	if request.Decision.Reason != "" {
		message += ": " + request.Decision.Reason
	}
	return false, toolError(message)
}

func toolError(message string) json.RawMessage {
	encoded, _ := json.Marshal(map[string]string{"error": message})
	return encoded
}

// ChildRunIDFromContext returns the run ID a delegated tool must give its
// child run, or "" outside delegated tools.
func ChildRunIDFromContext(ctx context.Context) string { return contextRunID(ctx) }
