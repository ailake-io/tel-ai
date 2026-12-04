package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	tel "github.com/tel-ai/tel/core"
)

type workflowCommand struct {
	Action           string          `json:"action"`
	Name             string          `json:"name,omitempty"`
	Version          string          `json:"version,omitempty"`
	Input            json.RawMessage `json:"input,omitempty"`
	ID               string          `json:"id,omitempty"`
	LeaseToken       string          `json:"lease_token,omitempty"`
	LeaseMillis      int64           `json:"lease_millis,omitempty"`
	Output           json.RawMessage `json:"output,omitempty"`
	Done             bool            `json:"done,omitempty"`
	Failure          string          `json:"failure,omitempty"`
	RetryAfterMillis int64           `json:"retry_after_millis,omitempty"`
	Terminal         bool            `json:"terminal,omitempty"`
	Reason           string          `json:"reason,omitempty"`
}

func runWorkflowCommand(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: tel workflow <JSON command on stdin>")
	}
	var command workflowCommand
	if err := json.NewDecoder(io.LimitReader(os.Stdin, 4<<20)).Decode(&command); err != nil {
		return fmt.Errorf("decode workflow command: %w", err)
	}
	store, db, err := configuredCheckpointStore()
	if err != nil {
		return err
	}
	if db != nil {
		defer db.Close()
	}
	workflowStore, ok := store.(tel.WorkflowStore)
	if !ok {
		return errors.New("workflow commands require TEL_DATABASE_URL with PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var result any
	switch command.Action {
	case "enqueue":
		id, err := workflowStore.Enqueue(ctx, command.Name, command.Version, command.Input)
		if err != nil {
			return err
		}
		result = map[string]string{"id": id}
	case "claim":
		lease := time.Duration(command.LeaseMillis) * time.Millisecond
		run, err := workflowStore.ClaimNext(ctx, lease)
		if errors.Is(err, sql.ErrNoRows) {
			result = map[string]any{"claimed": false}
		} else if err != nil {
			return err
		} else {
			result = map[string]any{"claimed": true, "run": run}
		}
	case "get":
		run, err := workflowStore.Get(ctx, command.ID)
		if err != nil {
			return err
		}
		result = run
	case "heartbeat":
		err := workflowStore.Heartbeat(ctx, command.ID, command.LeaseToken, time.Duration(command.LeaseMillis)*time.Millisecond)
		if err != nil {
			return err
		}
		result = map[string]bool{"ok": true}
	case "commit":
		err := workflowStore.CommitStep(ctx, command.ID, command.LeaseToken, command.Output, command.Done, command.Failure, time.Duration(command.RetryAfterMillis)*time.Millisecond, command.Terminal)
		if err != nil {
			return err
		}
		result = map[string]bool{"ok": true}
	case "cancel":
		if err := workflowStore.Cancel(ctx, command.ID, command.Reason); err != nil {
			return err
		}
		result = map[string]bool{"ok": true}
	case "retry":
		if err := workflowStore.Retry(ctx, command.ID); err != nil {
			return err
		}
		result = map[string]bool{"ok": true}
	default:
		return fmt.Errorf("unsupported workflow action %q", command.Action)
	}
	return json.NewEncoder(os.Stdout).Encode(result)
}
