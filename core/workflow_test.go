package tel

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

type fakeWorkflowStore struct {
	run       WorkflowRun
	commits   int
	calls     int
	heartbeat int
	commitErr error
}

type fakeWorkflowApprovalStore struct {
	*fakeWorkflowStore
	awaited bool
}

func (s *fakeWorkflowApprovalStore) AwaitApproval(context.Context, string, string) error {
	s.awaited = true
	return nil
}
func (s *fakeWorkflowApprovalStore) Approve(context.Context, string) error        { return nil }
func (s *fakeWorkflowApprovalStore) Reject(context.Context, string, string) error { return nil }

func (s *fakeWorkflowStore) Enqueue(context.Context, string, string, json.RawMessage) (string, error) {
	return "run", nil
}
func (s *fakeWorkflowStore) ClaimNext(context.Context, time.Duration) (WorkflowRun, error) {
	if s.calls > 0 {
		return WorkflowRun{}, sql.ErrNoRows
	}
	s.calls++
	return s.run, nil
}
func (s *fakeWorkflowStore) CommitStep(_ context.Context, _ string, _ string, _ json.RawMessage, _ bool, failure string, _ time.Duration, terminal bool) error {
	s.commits++
	if failure != "" && !terminal {
		return errors.New("retry expected in fake")
	}
	return s.commitErr
}
func (s *fakeWorkflowStore) Get(context.Context, string) (WorkflowRun, error) { return s.run, nil }
func (s *fakeWorkflowStore) Heartbeat(context.Context, string, string, time.Duration) error {
	s.heartbeat++
	return nil
}
func (s *fakeWorkflowStore) Cancel(context.Context, string, string) error { return nil }
func (s *fakeWorkflowStore) Retry(context.Context, string) error          { return nil }

func TestWorkflowWorkerCommitsVersionedStep(t *testing.T) {
	store := &fakeWorkflowStore{run: WorkflowRun{ID: "r1", Name: "task", Version: "v1", Status: "running", Input: json.RawMessage(`{"x":2}`), Step: 0, LeaseToken: "lease"}}
	worker := WorkflowWorker{Store: store, Lease: 30 * time.Millisecond, Definitions: map[string]WorkflowDefinition{"task": {Name: "task", Version: "v1", Steps: []WorkflowStep{func(_ context.Context, input, previous json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"y":3}`), nil
	}}}}}
	claimed, err := worker.RunOne(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunOne = %v, %v", claimed, err)
	}
	if store.commits != 1 {
		t.Fatalf("commits=%d", store.commits)
	}
}

func TestWorkflowWorkerStopsAfterAttemptLimit(t *testing.T) {
	store := &fakeWorkflowStore{run: WorkflowRun{ID: "r1", Name: "task", Version: "v1", Status: "running", Input: json.RawMessage(`null`), Step: 0, Attempts: 3, LeaseToken: "lease"}}
	worker := WorkflowWorker{Store: store, MaxAttempts: 3, Definitions: map[string]WorkflowDefinition{"task": {Name: "task", Version: "v1", Steps: []WorkflowStep{func(context.Context, json.RawMessage, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("temporary")
	}}}}}
	claimed, err := worker.RunOne(context.Background())
	if err != nil || !claimed {
		t.Fatalf("RunOne = %v, %v", claimed, err)
	}
	if store.commits != 1 {
		t.Fatalf("commits=%d", store.commits)
	}
}

func TestWorkflowWorkerPausesAtDurableApprovalStep(t *testing.T) {
	store := &fakeWorkflowApprovalStore{fakeWorkflowStore: &fakeWorkflowStore{run: WorkflowRun{ID: "r1", Name: "task", Version: "v1", Status: "running", Input: json.RawMessage(`{}`), Step: 0, LeaseToken: "lease", ApprovedStep: -1}}}
	called := false
	worker := WorkflowWorker{Store: store, Definitions: map[string]WorkflowDefinition{"task": {Name: "task", Version: "v1", ApprovalSteps: []int{0}, Steps: []WorkflowStep{func(context.Context, json.RawMessage, json.RawMessage) (json.RawMessage, error) {
		called = true
		return json.RawMessage(`null`), nil
	}}}}}
	if _, err := worker.RunOne(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !store.awaited || called {
		t.Fatalf("approval awaited=%t step called=%t", store.awaited, called)
	}
}
