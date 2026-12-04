package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"time"

	tel "github.com/tel-ai/tel/core"
)

func traceDirectory() string {
	if dir := os.Getenv("TEL_TRACE_DIR"); dir != "" {
		return dir
	}
	return ".tel/runs"
}

func inspectTrace(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: tel trace <run_id>")
	}
	trace, err := tel.LoadTrace(traceDirectory(), args[0])
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(trace)
}

func replayTrace(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: tel replay <run_id>")
	}
	trace, err := tel.LoadTrace(traceDirectory(), args[0])
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	for _, event := range trace.Events {
		if err := encoder.Encode(event); err != nil {
			return err
		}
	}
	if trace.Error != "" {
		return fmt.Errorf("replayed failed run %s: %s", trace.RunID, trace.Error)
	}
	return encoder.Encode(map[string]any{
		"type": "result", "run_id": trace.RunID, "output": trace.Result.Output,
		"steps": trace.Result.Steps, "usage": trace.Result.Usage,
		"stop_reason": trace.Result.StopReason, "replayed_at": time.Now().UTC(),
	})
}
