package tel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// PostgresStore implements shared checkpoints and durable workflow queue storage.
// Pass a configured *sql.DB; the application controls driver, pool, and lifecycle.
type PostgresStore struct {
	DB               *sql.DB
	OperationTimeout time.Duration
}

func NewPostgresStore(db *sql.DB) (*PostgresStore, error) {
	if db == nil {
		return nil, errors.New("postgres database is required")
	}
	return &PostgresStore{DB: db, OperationTimeout: 10 * time.Second}, nil
}

func (s *PostgresStore) ctx() (context.Context, context.CancelFunc) {
	t := s.OperationTimeout
	if t <= 0 {
		t = 10 * time.Second
	}
	return context.WithTimeout(context.Background(), t)
}

// EnsureSchema creates the tables used by checkpoints, leases, and workflow runs.
func (s *PostgresStore) EnsureSchema(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS tel_checkpoints (run_id text PRIMARY KEY, payload jsonb NOT NULL, updated_at timestamptz NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tel_checkpoint_claims (run_id text PRIMARY KEY, token text NOT NULL, expires_at timestamptz NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS tel_workflows (id text PRIMARY KEY, name text NOT NULL, version text NOT NULL, input jsonb NOT NULL, outputs jsonb NOT NULL DEFAULT '[]'::jsonb, step integer NOT NULL DEFAULT 0, status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','waiting_approval','succeeded','failed','cancelled')), attempts integer NOT NULL DEFAULT 0, approved_step integer NOT NULL DEFAULT -1, available_at timestamptz NOT NULL DEFAULT now(), lease_token text, lease_until timestamptz, error text, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now())`,
		`ALTER TABLE tel_workflows ADD COLUMN IF NOT EXISTS idempotency_key text`,
		`ALTER TABLE tel_workflows ADD COLUMN IF NOT EXISTS approved_step integer NOT NULL DEFAULT -1`,
		`CREATE UNIQUE INDEX IF NOT EXISTS tel_workflows_idempotency_idx ON tel_workflows(idempotency_key) WHERE idempotency_key IS NOT NULL`,
		`DO $$ BEGIN IF EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tel_workflows'::regclass AND conname='tel_workflows_status_check' AND (pg_get_constraintdef(oid) NOT LIKE '%cancelled%' OR pg_get_constraintdef(oid) NOT LIKE '%waiting_approval%')) THEN ALTER TABLE tel_workflows DROP CONSTRAINT tel_workflows_status_check; END IF; IF NOT EXISTS (SELECT 1 FROM pg_constraint WHERE conrelid='tel_workflows'::regclass AND conname='tel_workflows_status_check') THEN ALTER TABLE tel_workflows ADD CONSTRAINT tel_workflows_status_check CHECK (status IN ('queued','running','waiting_approval','succeeded','failed','cancelled')); END IF; END $$`,
		`CREATE INDEX IF NOT EXISTS tel_workflows_claim_idx ON tel_workflows(status, available_at, created_at)`,
	}
	for _, q := range statements {
		if _, err := s.DB.ExecContext(ctx, q); err != nil {
			return fmt.Errorf("initialize tel-ai postgres schema: %w", err)
		}
	}
	return nil
}

func (s *PostgresStore) Load(runID string) (RunCheckpoint, error) {
	if err := validateRunID(runID); err != nil {
		return RunCheckpoint{}, err
	}
	ctx, cancel := s.ctx()
	defer cancel()
	var raw []byte
	err := s.DB.QueryRowContext(ctx, `SELECT payload FROM tel_checkpoints WHERE run_id=$1`, runID).Scan(&raw)
	if err != nil {
		return RunCheckpoint{}, err
	}
	var cp RunCheckpoint
	if err = json.Unmarshal(raw, &cp); err != nil {
		return cp, fmt.Errorf("decode postgres checkpoint: %w", err)
	}
	if cp.RunID != runID {
		return cp, errors.New("checkpoint run ID mismatch")
	}
	if cp.Version != CurrentCheckpointVersion {
		return cp, fmt.Errorf("unsupported checkpoint version %d", cp.Version)
	}
	return cp, nil
}
func (s *PostgresStore) Save(cp RunCheckpoint) error {
	if err := validateRunID(cp.RunID); err != nil {
		return err
	}
	if cp.Version != 0 && cp.Version != CurrentCheckpointVersion {
		return fmt.Errorf("unsupported checkpoint version %d", cp.Version)
	}
	cp.Version = CurrentCheckpointVersion
	cp.UpdatedAt = time.Now().UTC()
	b, err := json.Marshal(cp)
	if err != nil {
		return err
	}
	ctx, cancel := s.ctx()
	defer cancel()
	_, err = s.DB.ExecContext(ctx, `INSERT INTO tel_checkpoints(run_id,payload,updated_at) VALUES($1,$2,$3) ON CONFLICT(run_id) DO UPDATE SET payload=EXCLUDED.payload,updated_at=EXCLUDED.updated_at`, cp.RunID, string(b), cp.UpdatedAt)
	return err
}
func (s *PostgresStore) Delete(runID string) error {
	if err := validateRunID(runID); err != nil {
		return err
	}
	ctx, cancel := s.ctx()
	defer cancel()
	_, err := s.DB.ExecContext(ctx, `DELETE FROM tel_checkpoints WHERE run_id=$1`, runID)
	return err
}
func (s *PostgresStore) Claim(runID string) (func(), error) {
	if err := validateRunID(runID); err != nil {
		return nil, err
	}
	tokenBytes := make([]byte, 16)
	if _, err := rand.Read(tokenBytes); err != nil {
		return nil, err
	}
	token := hex.EncodeToString(tokenBytes)
	ctx, cancel := s.ctx()
	defer cancel()
	res, err := s.DB.ExecContext(ctx, `INSERT INTO tel_checkpoint_claims(run_id,token,expires_at) VALUES($1,$2,now()+$3 * interval '1 second') ON CONFLICT(run_id) DO UPDATE SET token=EXCLUDED.token,expires_at=EXCLUDED.expires_at WHERE tel_checkpoint_claims.expires_at < now()`, runID, token, CheckpointClaimTTL.Seconds())
	if err != nil {
		return nil, fmt.Errorf("claim postgres checkpoint: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return nil, ErrRunAlreadyResuming
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			c, done := s.ctx()
			defer done()
			_, _ = s.DB.ExecContext(c, `DELETE FROM tel_checkpoint_claims WHERE run_id=$1 AND token=$2`, runID, token)
		})
	}, nil
}

// WorkflowStep is a registered, deterministic unit of work. Handlers should be
// idempotent: a worker crash after an external side effect but before commit may replay it.
type WorkflowStep func(context.Context, json.RawMessage, json.RawMessage) (json.RawMessage, error)
type WorkflowDefinition struct {
	Name, Version string
	Steps         []WorkflowStep
	ApprovalSteps []int
}
type WorkflowRun struct {
	ID           string            `json:"id"`
	Name         string            `json:"name"`
	Version      string            `json:"version"`
	Status       string            `json:"status"`
	Input        json.RawMessage   `json:"input"`
	Outputs      []json.RawMessage `json:"outputs"`
	Step         int               `json:"step"`
	Attempts     int               `json:"attempts"`
	ApprovedStep int               `json:"approved_step"`
	LeaseToken   string            `json:"lease_token,omitempty"`
	Error        string            `json:"error,omitempty"`
}
type WorkflowLease struct {
	Token string
	Until time.Time
}

// WorkflowStore is the durable, at-least-once execution contract for workers.
type WorkflowStore interface {
	Enqueue(context.Context, string, string, json.RawMessage) (string, error)
	ClaimNext(context.Context, time.Duration) (WorkflowRun, error)
	CommitStep(context.Context, string, string, json.RawMessage, bool, string, time.Duration, bool) error
	Get(context.Context, string) (WorkflowRun, error)
	Heartbeat(context.Context, string, string, time.Duration) error
	Cancel(context.Context, string, string) error
	Retry(context.Context, string) error
}

// IdempotentWorkflowStore adds keyed enqueue semantics without changing the
// base WorkflowStore contract for custom stores.
type IdempotentWorkflowStore interface {
	EnqueueWithKey(context.Context, string, string, json.RawMessage, string) (string, error)
}

// WorkflowApprovalStore persists an approval gate at the active workflow step.
type WorkflowApprovalStore interface {
	AwaitApproval(context.Context, string, string) error
	Approve(context.Context, string) error
	Reject(context.Context, string, string) error
}

// Cancel prevents future steps from committing and invalidates any active lease.
func (s *PostgresStore) Cancel(ctx context.Context, id, reason string) error {
	if reason == "" {
		reason = "cancelled by user"
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status='cancelled',error=$2,lease_token=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND status IN ('queued','running','waiting_approval')`, id, reason)
	return leaseRows(res, err)
}

// Retry requeues a terminally failed workflow from its current step.
func (s *PostgresStore) Retry(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status='queued',attempts=0,approved_step=-1,error=NULL,available_at=now(),lease_token=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND status='failed'`, id)
	return leaseRows(res, err)
}

// AwaitApproval releases the active lease and leaves the workflow durably paused.
func (s *PostgresStore) AwaitApproval(ctx context.Context, id, token string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status='waiting_approval',lease_token=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND status='running' AND lease_token=$2`, id, token)
	return leaseRows(res, err)
}

// Approve queues a workflow paused at its current step and records that step's approval.
func (s *PostgresStore) Approve(ctx context.Context, id string) error {
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status='queued',approved_step=step,error=NULL,available_at=now(),updated_at=now() WHERE id=$1 AND status='waiting_approval'`, id)
	return leaseRows(res, err)
}

// Reject fails a workflow paused for approval. Retry can reopen it for another decision.
func (s *PostgresStore) Reject(ctx context.Context, id, reason string) error {
	if strings.TrimSpace(reason) == "" {
		reason = "workflow approval rejected"
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status='failed',error=$2,updated_at=now() WHERE id=$1 AND status='waiting_approval'`, id, reason)
	return leaseRows(res, err)
}

func (s *PostgresStore) Heartbeat(ctx context.Context, id, token string, lease time.Duration) error {
	if lease <= 0 {
		lease = 30 * time.Second
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET lease_until=now()+$3 * interval '1 second',updated_at=now() WHERE id=$1 AND status='running' AND lease_token=$2`, id, token, lease.Seconds())
	return leaseRows(res, err)
}

func (s *PostgresStore) Enqueue(ctx context.Context, name, version string, input json.RawMessage) (string, error) {
	return s.enqueue(ctx, name, version, input, "")
}

// EnqueueWithKey returns the original run when the same key and request are
// submitted again. Reusing a key for a different workflow request is rejected.
func (s *PostgresStore) EnqueueWithKey(ctx context.Context, name, version string, input json.RawMessage, key string) (string, error) {
	if strings.TrimSpace(key) == "" || len(key) > 255 {
		return "", errors.New("idempotency key must contain 1 to 255 non-whitespace characters")
	}
	return s.enqueue(ctx, name, version, input, key)
}

func (s *PostgresStore) enqueue(ctx context.Context, name, version string, input json.RawMessage, key string) (string, error) {
	if name == "" || version == "" {
		return "", errors.New("workflow name and version are required")
	}
	if len(input) == 0 {
		input = json.RawMessage(`null`)
	}
	if !json.Valid(input) {
		return "", errors.New("workflow input must be valid JSON")
	}
	idb := make([]byte, 16)
	if _, err := rand.Read(idb); err != nil {
		return "", err
	}
	id := hex.EncodeToString(idb)
	if key == "" {
		_, err := s.DB.ExecContext(ctx, `INSERT INTO tel_workflows(id,name,version,input) VALUES($1,$2,$3,$4)`, id, name, version, string(input))
		return id, err
	}
	var inserted string
	err := s.DB.QueryRowContext(ctx, `INSERT INTO tel_workflows(id,name,version,input,idempotency_key) VALUES($1,$2,$3,$4,$5) ON CONFLICT (idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING RETURNING id`, id, name, version, string(input), key).Scan(&inserted)
	if err == nil {
		return inserted, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	var existingID, existingName, existingVersion string
	var sameInput bool
	err = s.DB.QueryRowContext(ctx, `SELECT id,name,version,input=$2::jsonb FROM tel_workflows WHERE idempotency_key=$1`, key, string(input)).Scan(&existingID, &existingName, &existingVersion, &sameInput)
	if err != nil {
		return "", err
	}
	if existingName != name || existingVersion != version || !sameInput {
		return "", errors.New("idempotency key already belongs to a different workflow request")
	}
	return existingID, nil
}
func (s *PostgresStore) ClaimNext(ctx context.Context, lease time.Duration) (WorkflowRun, error) {
	if lease <= 0 {
		lease = 30 * time.Second
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return WorkflowRun{}, err
	}
	defer tx.Rollback()
	var r WorkflowRun
	var input, outputs []byte
	var token string
	err = tx.QueryRowContext(ctx, `SELECT id,name,version,input,outputs,step,attempts,approved_step FROM tel_workflows WHERE ((status='queued' AND available_at<=now()) OR (status='running' AND lease_until<now())) ORDER BY available_at,created_at FOR UPDATE SKIP LOCKED LIMIT 1`).Scan(&r.ID, &r.Name, &r.Version, &input, &outputs, &r.Step, &r.Attempts, &r.ApprovedStep)
	if err != nil {
		return r, err
	}
	b := make([]byte, 16)
	if _, err = rand.Read(b); err != nil {
		return r, err
	}
	token = hex.EncodeToString(b)
	r.LeaseToken = token
	r.Status = "running"
	r.Attempts++
	r.Input = json.RawMessage(input)
	_ = json.Unmarshal(outputs, &r.Outputs)
	_, err = tx.ExecContext(ctx, `UPDATE tel_workflows SET status='running',attempts=$2,lease_token=$3,lease_until=now()+$4 * interval '1 second',updated_at=now() WHERE id=$1`, r.ID, r.Attempts, token, lease.Seconds())
	if err != nil {
		return r, err
	}
	return r, tx.Commit()
}
func (s *PostgresStore) CommitStep(ctx context.Context, id, token string, output json.RawMessage, done bool, failure string, retryAfter time.Duration, terminal bool) error {
	if len(output) == 0 {
		output = json.RawMessage(`null`)
	}
	if !json.Valid(output) {
		return errors.New("workflow step output must be valid JSON")
	}
	if failure != "" {
		status := "queued"
		if terminal {
			status = "failed"
		}
		if retryAfter <= 0 {
			retryAfter = time.Second
		}
		res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET status=$5,error=$3,available_at=now()+$4 * interval '1 second',lease_token=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND status='running' AND lease_token=$2`, id, token, failure, retryAfter.Seconds(), status)
		return leaseRows(res, err)
	}
	var outputs []byte
	var step int
	var name, version string
	err := s.DB.QueryRowContext(ctx, `SELECT outputs,step,name,version FROM tel_workflows WHERE id=$1 AND status='running' AND lease_token=$2`, id, token).Scan(&outputs, &step, &name, &version)
	if err != nil {
		return err
	}
	var list []json.RawMessage
	_ = json.Unmarshal(outputs, &list)
	list = append(list, output)
	encoded, _ := json.Marshal(list)
	status := "queued"
	if done {
		status = "succeeded"
	}
	res, err := s.DB.ExecContext(ctx, `UPDATE tel_workflows SET outputs=$3,step=$4,status=$5,attempts=0,error=NULL,lease_token=NULL,lease_until=NULL,updated_at=now() WHERE id=$1 AND lease_token=$2`, id, token, string(encoded), step+1, status)
	return leaseRows(res, err)
}
func (s *PostgresStore) Get(ctx context.Context, id string) (WorkflowRun, error) {
	var r WorkflowRun
	var input, outputs []byte
	err := s.DB.QueryRowContext(ctx, `SELECT id,name,version,input,outputs,step,attempts,approved_step,status,COALESCE(error,'') FROM tel_workflows WHERE id=$1`, id).Scan(&r.ID, &r.Name, &r.Version, &input, &outputs, &r.Step, &r.Attempts, &r.ApprovedStep, &r.Status, &r.Error)
	r.Input = json.RawMessage(input)
	_ = json.Unmarshal(outputs, &r.Outputs)
	return r, err
}
func leaseRows(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, e := res.RowsAffected()
	if e != nil {
		return e
	}
	if n != 1 {
		return errors.New("workflow lease lost")
	}
	return nil
}

// WorkflowWorker executes registered definitions one step at a time.
type WorkflowWorker struct {
	Store       WorkflowStore
	Definitions map[string]WorkflowDefinition
	Lease       time.Duration
	RetryDelay  time.Duration
	MaxAttempts int
}

func (w *WorkflowWorker) RunOne(ctx context.Context) (bool, error) {
	if w.Store == nil {
		return false, errors.New("workflow store is required")
	}
	run, err := w.Store.ClaimNext(ctx, w.Lease)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	def, ok := w.Definitions[run.Name]
	if !ok || def.Version != run.Version {
		return true, w.Store.CommitStep(ctx, run.ID, run.LeaseToken, nil, false, fmt.Sprintf("workflow definition %s@%s is unavailable", run.Name, run.Version), 0, true)
	}
	if run.Step < 0 || run.Step >= len(def.Steps) {
		return true, w.Store.CommitStep(ctx, run.ID, run.LeaseToken, nil, true, "", 0, false)
	}
	if containsWorkflowStep(def.ApprovalSteps, run.Step) && run.ApprovedStep != run.Step {
		approvalStore, ok := w.Store.(WorkflowApprovalStore)
		if !ok {
			return true, errors.New("workflow store does not support approval gates")
		}
		return true, approvalStore.AwaitApproval(ctx, run.ID, run.LeaseToken)
	}
	stepCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	heartbeatErr := make(chan error, 1)
	heartbeatInterval := w.Lease / 3
	if heartbeatInterval <= 0 {
		heartbeatInterval = 10 * time.Second
	}
	go func() {
		defer close(done)
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-stepCtx.Done():
				return
			case <-ticker.C:
				if err := w.Store.Heartbeat(stepCtx, run.ID, run.LeaseToken, w.Lease); err != nil {
					heartbeatErr <- err
					cancel()
					return
				}
			}
		}
	}()
	var prev json.RawMessage
	if run.Step > 0 && run.Step-1 < len(run.Outputs) {
		prev = run.Outputs[run.Step-1]
	}
	output, stepErr := def.Steps[run.Step](stepCtx, run.Input, prev)
	cancel()
	<-done
	select {
	case err := <-heartbeatErr:
		if stepErr == nil {
			stepErr = fmt.Errorf("workflow lease heartbeat failed: %w", err)
		}
	default:
	}
	if stepErr != nil {
		maxAttempts := w.MaxAttempts
		if maxAttempts <= 0 {
			maxAttempts = 5
		}
		return true, w.Store.CommitStep(ctx, run.ID, run.LeaseToken, nil, false, stepErr.Error(), w.RetryDelay, run.Attempts >= maxAttempts)
	}
	return true, w.Store.CommitStep(ctx, run.ID, run.LeaseToken, output, run.Step+1 >= len(def.Steps), "", 0, false)
}

func containsWorkflowStep(steps []int, target int) bool {
	for _, step := range steps {
		if step == target {
			return true
		}
	}
	return false
}
