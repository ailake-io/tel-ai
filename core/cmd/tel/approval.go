package main

import (
	"errors"
	"fmt"
	"strings"

	tel "github.com/tel-ai/tel/core"
)

// runApprovalCommand records a human decision for a tool call paused with
// pending approval. Resume the run afterwards to act on it.
func runApprovalCommand(args []string) error {
	if len(args) < 3 || len(args) > 4 || (args[0] != "approve" && args[0] != "deny") || (args[0] == "approve" && len(args) == 4) {
		return errors.New("usage: tel approval approve <run_id> <call_id> | tel approval deny <run_id> <call_id> [reason]")
	}
	store, db, err := configuredCheckpointStore()
	if err != nil {
		return err
	}
	if db != nil {
		defer db.Close()
	}
	reason := ""
	if len(args) == 4 {
		reason = strings.TrimSpace(args[3])
	}
	if err := tel.DecideToolApproval(store, args[1], args[2], args[0] == "approve", reason); err != nil {
		return err
	}
	fmt.Printf("%s: %s %s\n", map[bool]string{true: "approved", false: "denied"}[args[0] == "approve"], args[1], args[2])
	return nil
}
