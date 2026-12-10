package tel

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func testPostgresStore(t testing.TB) *PostgresStore {
	t.Helper()
	dsn := os.Getenv("TEL_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEL_TEST_DATABASE_URL is not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	admin, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.PingContext(ctx); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	schema := fmt.Sprintf("tel_test_%x", random[:])
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		admin.Close()
		t.Fatal(err)
	}
	config.RuntimeParams["search_path"] = schema + ",public"
	db := stdlib.OpenDB(*config)
	db.SetMaxOpenConns(16)
	store, err := NewPostgresStore(db)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureSchema(ctx); err != nil {
		db.Close()
		admin.ExecContext(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		db.Close()
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, _ = admin.ExecContext(cleanup, "DROP SCHEMA IF EXISTS "+schema+" CASCADE")
		_ = admin.Close()
	})
	return store
}

func TestPostgresWorkersDrainQueueConcurrently(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	const jobs = 512
	const workers = 16
	for i := 0; i < jobs; i++ {
		if _, err := store.Enqueue(ctx, "load-test", "v1", json.RawMessage(fmt.Sprintf(`{"n":%d}`, i))); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	var seenMu sync.Mutex
	seen := make(map[string]struct{}, jobs)
	failures := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				run, err := store.ClaimNext(ctx, 10*time.Second)
				if errors.Is(err, sql.ErrNoRows) {
					return
				}
				if err != nil {
					failures <- err
					return
				}
				seenMu.Lock()
				if _, duplicate := seen[run.ID]; duplicate {
					seenMu.Unlock()
					failures <- fmt.Errorf("run %s was claimed more than once", run.ID)
					return
				}
				seen[run.ID] = struct{}{}
				seenMu.Unlock()
				if err := store.CommitStep(ctx, run.ID, run.LeaseToken, json.RawMessage(`{"done":true}`), true, "", 0, false); err != nil {
					failures <- err
					return
				}
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	if len(seen) != jobs {
		t.Fatalf("workers claimed %d of %d queued runs", len(seen), jobs)
	}
	var succeeded int
	if err := store.DB.QueryRowContext(ctx, `SELECT count(*) FROM tel_workflows WHERE name='load-test' AND status='succeeded'`).Scan(&succeeded); err != nil {
		t.Fatal(err)
	}
	if succeeded != jobs {
		t.Fatalf("succeeded runs=%d, want %d", succeeded, jobs)
	}
}

func TestPostgresWorkflowEnqueueIdempotency(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	first, err := store.EnqueueWithKey(ctx, "invoice", "v1", json.RawMessage(`{"id":"i-1","amount":12}`), "invoice:i-1")
	if err != nil {
		t.Fatal(err)
	}
	retry, err := store.EnqueueWithKey(ctx, "invoice", "v1", json.RawMessage(`{"amount":12,"id":"i-1"}`), "invoice:i-1")
	if err != nil {
		t.Fatal(err)
	}
	if retry != first {
		t.Fatalf("duplicate request created run %q; want %q", retry, first)
	}
	if _, err := store.EnqueueWithKey(ctx, "invoice", "v1", json.RawMessage(`{"id":"i-1","amount":13}`), "invoice:i-1"); err == nil {
		t.Fatal("reusing an idempotency key for different input should fail")
	}
	if _, err := store.EnqueueWithKey(ctx, "invoice", "v1", json.RawMessage(`null`), " "); err == nil {
		t.Fatal("blank idempotency key should fail")
	}
}

func TestPostgresWorkflowApprovalPersistsAcrossWorkerClaims(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	id, err := store.Enqueue(ctx, "invoice", "v1", json.RawMessage(`{"id":"i-2"}`))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if claimed.ID != id {
		t.Fatalf("claimed %s, want %s", claimed.ID, id)
	}
	if err := store.AwaitApproval(ctx, claimed.ID, claimed.LeaseToken); err != nil {
		t.Fatal(err)
	}
	waiting, err := store.Get(ctx, id)
	if err != nil || waiting.Status != "waiting_approval" {
		t.Fatalf("waiting run = %+v, err=%v", waiting, err)
	}
	if err := store.Approve(ctx, id); err != nil {
		t.Fatal(err)
	}
	resumed, err := store.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if resumed.ID != id || resumed.ApprovedStep != resumed.Step {
		t.Fatalf("resumed run = %+v", resumed)
	}
}

func TestPostgresConversationAndPgvectorAdapters(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	room, err := NewPostgresProjectConversationStore(store.DB)
	if err != nil {
		t.Fatal(err)
	}
	if err := room.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := room.Send(ctx, "planner", "reviewer", "inspect record A"); err != nil {
		t.Fatal(err)
	}
	if _, err := room.Send(ctx, "planner", "", "broadcast"); err != nil {
		t.Fatal(err)
	}
	reviewerMessages, err := room.Read(ctx, "reviewer", 0, 50)
	if err != nil || len(reviewerMessages) != 2 {
		t.Fatalf("reviewer should see direct and broadcast messages: messages=%v err=%v", reviewerMessages, err)
	}
	otherMessages, err := room.Read(ctx, "other", 0, 50)
	if err != nil || len(otherMessages) != 1 || otherMessages[0].Content != "broadcast" {
		t.Fatalf("unrelated agent should only see broadcasts: messages=%v err=%v", otherMessages, err)
	}
	separateRoom, err := NewPostgresProjectConversationStore(store.DB, "other-project")
	if err != nil {
		t.Fatal(err)
	}
	if err := separateRoom.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if messages, err := separateRoom.Read(ctx, "reviewer", 0, 50); err != nil || len(messages) != 0 {
		t.Fatalf("messages must not cross project rooms: messages=%v err=%v", messages, err)
	}

	vectors, err := NewPostgresVectorStore(store.DB, "tel_test_vectors", 2)
	if err != nil {
		t.Fatal(err)
	}
	if err := vectors.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := vectors.Upsert(ctx, []VectorRecord{
		{ID: "shipping", Text: "Shipping policy", Vector: []float64{1, 0}, Metadata: map[string]any{"kind": "policy", "active": true}},
		{ID: "billing", Text: "Billing note", Vector: []float64{0, 1}, Metadata: map[string]any{"kind": "note", "active": true}},
		{ID: "generic", Text: "Unclassified note", Vector: []float64{0.8, 0.2}},
	}); err != nil {
		t.Fatal(err)
	}
	matches, err := vectors.SearchVectorFiltered(ctx, []float64{1, 0}, 5, VectorMetadataFilter{"kind": "policy"})
	if err != nil || len(matches) != 1 || matches[0].Document.ID != "shipping" || matches[0].Score < 0.99 {
		t.Fatalf("pgvector search did not rank/filter records: matches=%v err=%v", matches, err)
	}
	if err := vectors.Delete(ctx, []string{"shipping"}); err != nil {
		t.Fatal(err)
	}
	matches, err = vectors.SearchVector(ctx, []float64{1, 0}, 5)
	if err != nil || len(matches) != 2 || matches[0].Document.ID != "generic" || matches[1].Document.ID != "billing" {
		t.Fatalf("pgvector delete failed: matches=%v err=%v", matches, err)
	}
}

func TestPostgresVectorStoreDimensionIndexes(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	for _, dimension := range []int{2001, 4001} {
		t.Run(fmt.Sprintf("dimension_%d", dimension), func(t *testing.T) {
			vectors, err := NewPostgresVectorStore(store.DB, fmt.Sprintf("tel_test_vectors_%d", dimension), dimension)
			if err != nil {
				t.Fatal(err)
			}
			if err := vectors.EnsureSchema(ctx); err != nil {
				t.Fatalf("create schema and dimension-aware HNSW index: %v", err)
			}
			query := make([]float64, dimension)
			query[0] = 1
			other := make([]float64, dimension)
			other[1] = 1
			if err := vectors.Upsert(ctx, []VectorRecord{
				{ID: "closest", Text: "closest", Vector: query},
				{ID: "other", Text: "other", Vector: other},
			}); err != nil {
				t.Fatalf("insert dimension-aware vectors: %v", err)
			}
			matches, err := vectors.SearchVector(ctx, query, 1)
			if err != nil {
				t.Fatalf("search using dimension-aware index path: %v", err)
			}
			if len(matches) != 1 || matches[0].Document.ID != "closest" {
				t.Fatalf("dimension-aware search returned wrong result: %+v", matches)
			}
		})
	}
}

func BenchmarkPostgresWorkflowClaimCommit(b *testing.B) {
	store := testPostgresStore(b)
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		id, err := store.Enqueue(ctx, "benchmark", "v1", json.RawMessage(`{"benchmark":true}`))
		if err != nil {
			b.Fatal(err)
		}
		run, err := store.ClaimNext(ctx, time.Minute)
		if err != nil {
			b.Fatal(err)
		}
		if run.ID != id {
			b.Fatalf("claimed run %s, want %s", run.ID, id)
		}
		if err := store.CommitStep(ctx, id, run.LeaseToken, json.RawMessage(`{"done":true}`), true, "", 0, false); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(1, "completed-workflows/op")
}

func BenchmarkPostgresWorkflowConcurrentWorkers(b *testing.B) {
	store := testPostgresStore(b)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const workers = 8
	start := make(chan struct{})
	var completed atomic.Uint64
	var wg sync.WaitGroup
	failures := make(chan error, workers)
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for ctx.Err() == nil {
				run, err := store.ClaimNext(ctx, time.Minute)
				if errors.Is(err, sql.ErrNoRows) {
					time.Sleep(100 * time.Microsecond)
					continue
				}
				if err != nil {
					if ctx.Err() == nil {
						failures <- err
						cancel()
					}
					return
				}
				if err := store.CommitStep(ctx, run.ID, run.LeaseToken, json.RawMessage(`{"done":true}`), true, "", 0, false); err != nil {
					if ctx.Err() == nil {
						failures <- err
						cancel()
					}
					return
				}
				completed.Add(1)
			}
		}()
	}

	b.StopTimer()
	b.ResetTimer()
	started := time.Now()
	close(start)
	for i := 0; i < b.N; i++ {
		if _, err := store.Enqueue(ctx, "concurrent-benchmark", "v1", json.RawMessage(`{"benchmark":true}`)); err != nil {
			cancel()
			b.Fatal(err)
		}
	}
	for completed.Load() < uint64(b.N) && ctx.Err() == nil {
		time.Sleep(100 * time.Microsecond)
	}
	elapsed := time.Since(started).Seconds()
	b.StopTimer()
	cancel()
	wg.Wait()
	close(failures)
	for err := range failures {
		b.Fatal(err)
	}
	if got := completed.Load(); got != uint64(b.N) {
		b.Fatalf("completed %d of %d queued workflows", got, b.N)
	}
	b.ReportMetric(float64(completed.Load())/elapsed, "workflows/s")
}

func TestPostgresWorkflowClaimIsExclusiveAndExpiredLeaseIsReclaimed(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	id, err := store.Enqueue(ctx, "exclusive", "v1", json.RawMessage(`{"n":1}`))
	if err != nil {
		t.Fatal(err)
	}
	const workers = 12
	var wg sync.WaitGroup
	results := make(chan WorkflowRun, workers)
	failures := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			run, err := store.ClaimNext(ctx, 5*time.Second)
			if errors.Is(err, sql.ErrNoRows) {
				return
			}
			if err != nil {
				failures <- err
				return
			}
			results <- run
		}()
	}
	wg.Wait()
	close(results)
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	var claim WorkflowRun
	count := 0
	for run := range results {
		claim = run
		count++
	}
	if count != 1 {
		t.Fatalf("expected one exclusive claim; got %d", count)
	}
	if _, err := store.DB.ExecContext(ctx, `UPDATE tel_workflows SET lease_until=now()-interval '1 second' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := store.ClaimNext(ctx, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed.LeaseToken == claim.LeaseToken {
		t.Fatal("expired lease was not replaced")
	}
	if err := store.CommitStep(ctx, id, claim.LeaseToken, json.RawMessage(`null`), true, "", 0, false); err == nil {
		t.Fatal("stale worker committed after lease expiry")
	}
	if err := store.CommitStep(ctx, id, reclaimed.LeaseToken, json.RawMessage(`{"ok":true}`), true, "", 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresWorkflowWorkerRetriesAndPersistsSteps(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	failedID, err := store.Enqueue(ctx, "retry", "v1", json.RawMessage(`null`))
	if err != nil {
		t.Fatal(err)
	}
	worker := WorkflowWorker{Store: store, MaxAttempts: 2, RetryDelay: time.Millisecond, Definitions: map[string]WorkflowDefinition{"retry": {Name: "retry", Version: "v1", Steps: []WorkflowStep{func(context.Context, json.RawMessage, json.RawMessage) (json.RawMessage, error) {
		return nil, errors.New("transient")
	}}}}}
	for i := 0; i < 2; i++ {
		worked, err := worker.RunOne(ctx)
		if err != nil || !worked {
			t.Fatalf("retry attempt %d: worked=%v err=%v", i+1, worked, err)
		}
		if i == 0 {
			time.Sleep(5 * time.Millisecond)
		}
	}
	failed, err := store.Get(ctx, failedID)
	if err != nil {
		t.Fatal(err)
	}
	if failed.Status != "failed" || failed.Attempts != 2 {
		t.Fatalf("retry limit not enforced: %#v", failed)
	}
	completedID, err := store.Enqueue(ctx, "complete", "v1", json.RawMessage(`{"value":4}`))
	if err != nil {
		t.Fatal(err)
	}
	worker.Definitions["complete"] = WorkflowDefinition{Name: "complete", Version: "v1", Steps: []WorkflowStep{func(_ context.Context, input, _ json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"value":5}`), nil
	}, func(_ context.Context, _ json.RawMessage, previous json.RawMessage) (json.RawMessage, error) {
		var value map[string]int
		if err := json.Unmarshal(previous, &value); err != nil {
			return nil, err
		}
		return json.RawMessage(fmt.Sprintf(`{"value":%d}`, value["value"]+1)), nil
	}}}
	for i := 0; i < 2; i++ {
		worked, err := worker.RunOne(ctx)
		if err != nil || !worked {
			t.Fatalf("step %d: worked=%v err=%v", i+1, worked, err)
		}
	}
	completed, err := store.Get(ctx, completedID)
	if err != nil {
		t.Fatal(err)
	}
	if completed.Status != "succeeded" || completed.Step != 2 || len(completed.Outputs) != 2 {
		t.Fatalf("workflow steps not persisted: %#v", completed)
	}
}

func TestPostgresWorkflowCancelInvalidatesLeaseAndRetryRequeuesFailure(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	cancelID, err := store.Enqueue(ctx, "cancel", "v1", json.RawMessage(`null`))
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Cancel(ctx, cancelID, "operator requested stop"); err != nil {
		t.Fatal(err)
	}
	if err := store.CommitStep(ctx, cancelID, claimed.LeaseToken, json.RawMessage(`true`), true, "", 0, false); err == nil {
		t.Fatal("cancelled workflow accepted stale commit")
	}
	cancelled, err := store.Get(ctx, cancelID)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.Status != "cancelled" || cancelled.Error != "operator requested stop" {
		t.Fatalf("cancel result=%+v", cancelled)
	}

	failedID, err := store.Enqueue(ctx, "failed", "v1", json.RawMessage(`null`))
	if err != nil {
		t.Fatal(err)
	}
	failedClaim, err := store.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CommitStep(ctx, failedID, failedClaim.LeaseToken, nil, false, "permanent failure", time.Second, true); err != nil {
		t.Fatal(err)
	}
	if err := store.Retry(ctx, failedID); err != nil {
		t.Fatal(err)
	}
	retried, err := store.ClaimNext(ctx, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if retried.ID != failedID || retried.Attempts != 1 || retried.Step != 0 {
		t.Fatalf("retry claim=%+v", retried)
	}
}

func TestPostgresEnsureSchemaMigratesLegacyWorkflowStatusConstraint(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	if _, err := store.DB.ExecContext(ctx, `DROP TABLE tel_workflows`); err != nil {
		t.Fatal(err)
	}
	_, err := store.DB.ExecContext(ctx, `CREATE TABLE tel_workflows (id text PRIMARY KEY, name text NOT NULL, version text NOT NULL, input jsonb NOT NULL, outputs jsonb NOT NULL DEFAULT '[]'::jsonb, step integer NOT NULL DEFAULT 0, status text NOT NULL DEFAULT 'queued' CHECK (status IN ('queued','running','succeeded','failed')), attempts integer NOT NULL DEFAULT 0, available_at timestamptz NOT NULL DEFAULT now(), lease_token text, lease_until timestamptz, error text, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now())`)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	id, err := store.Enqueue(ctx, "legacy", "v1", json.RawMessage(`null`))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Cancel(ctx, id, "migration checked"); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresWorkflowLeaseRecoversAfterWorkerProcessExit(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	var schema string
	if err := store.DB.QueryRowContext(ctx, `SELECT current_schema()`).Scan(&schema); err != nil {
		t.Fatal(err)
	}
	id, err := store.Enqueue(ctx, "crash-recovery", "v1", json.RawMessage(`{"ok":true}`))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command(os.Args[0], "-test.run=^TestWorkflowCrashChild$", "-test.v")
	command.Env = append(os.Environ(), "TEL_WORKFLOW_CRASH_SCHEMA="+schema, "TEL_WORKFLOW_CRASH_EXPECTED_ID="+id)
	if output, err := command.CombinedOutput(); err == nil {
		t.Fatalf("crash helper unexpectedly exited cleanly: %s", output)
	} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 73 {
		t.Fatalf("crash helper result: err=%v output=%s", err, output)
	}
	time.Sleep(250 * time.Millisecond)
	reclaimed, err := store.ClaimNext(ctx, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed.ID != id || reclaimed.Attempts != 2 {
		t.Fatalf("recovered run = %+v", reclaimed)
	}
	if err := store.CommitStep(ctx, id, reclaimed.LeaseToken, json.RawMessage(`{"recovered":true}`), true, "", 0, false); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresCancelSignalsRunningGoStep(t *testing.T) {
	store := testPostgresStore(t)
	ctx := context.Background()
	id, err := store.Enqueue(ctx, "cooperative-cancel", "v1", json.RawMessage(`null`))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	stepCancelled := make(chan struct{})
	worker := WorkflowWorker{Store: store, Lease: 300 * time.Millisecond, Definitions: map[string]WorkflowDefinition{"cooperative-cancel": {
		Name: "cooperative-cancel", Version: "v1", Steps: []WorkflowStep{func(ctx context.Context, _, _ json.RawMessage) (json.RawMessage, error) {
			close(started)
			<-ctx.Done()
			close(stepCancelled)
			return nil, ctx.Err()
		}},
	}}}
	workerDone := make(chan error, 1)
	go func() { _, runErr := worker.RunOne(ctx); workerDone <- runErr }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("workflow step did not start")
	}
	if err := store.Cancel(ctx, id, "stop active step"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stepCancelled:
	case <-time.After(2 * time.Second):
		t.Fatal("Go workflow step did not observe cancellation context")
	}
	select {
	case <-workerDone:
	case <-time.After(2 * time.Second):
		t.Fatal("worker did not finish after cancellation")
	}
	result, err := store.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != "cancelled" {
		t.Fatalf("cancelled workflow status=%q", result.Status)
	}
}

func TestWorkflowCrashChild(t *testing.T) {
	schema := os.Getenv("TEL_WORKFLOW_CRASH_SCHEMA")
	if schema == "" {
		return
	}
	for _, char := range schema {
		if !(char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9') {
			os.Exit(71)
		}
	}
	db, err := sql.Open("pgx", os.Getenv("TEL_TEST_DATABASE_URL"))
	if err != nil {
		os.Exit(71)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`SET search_path TO ` + schema); err != nil {
		os.Exit(71)
	}
	store, err := NewPostgresStore(db)
	if err != nil {
		os.Exit(71)
	}
	run, err := store.ClaimNext(context.Background(), 200*time.Millisecond)
	if err != nil || run.ID != os.Getenv("TEL_WORKFLOW_CRASH_EXPECTED_ID") {
		os.Exit(72)
	}
	// Exit after claim without committing or releasing the lease, as a crashed worker does.
	os.Exit(73)
}

func TestPostgresDurableApproval(t *testing.T) {
	store := testPostgresStore(t)
	f := newApprovalFixture(t, 0, pauseStep(), textResponse("done"))
	agent := f.newAgent(t, 0, store)
	paused, err := agent.Run(context.Background(), "go", nil)
	if err != nil || paused.StopReason != StopAwaitingApproval || len(paused.PendingApprovals) != 1 {
		t.Fatalf("paused=%+v err=%v", paused, err)
	}
	if err := DecideToolApproval(store, paused.RunID, "d1", true, ""); err != nil {
		t.Fatal(err)
	}
	if err := DecideToolApproval(store, paused.RunID, "d1", false, "late"); err == nil {
		t.Fatal("second decision must fail")
	}
	final, err := agent.Resume(context.Background(), paused.RunID, nil)
	if err != nil || final.Output != "done" || f.deletes.Load() != 1 {
		t.Fatalf("final=%+v err=%v deletes=%d", final, err, f.deletes.Load())
	}
}
