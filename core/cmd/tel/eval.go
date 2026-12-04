package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	tel "github.com/tel-ai/tel/core"
)

type evalSpec struct {
	Model           string              `json:"model"`
	Instructions    string              `json:"instructions"`
	Provider        stdioProviderConfig `json:"provider"`
	MaxSteps        uint32              `json:"max_steps"`
	MaxOutputTokens uint32              `json:"max_output_tokens"`
	TimeoutMillis   uint32              `json:"timeout_millis"`
	OutputSchema    json.RawMessage     `json:"output_schema,omitempty"`
	Cases           []evalCase          `json:"cases"`
}

type evalCase struct {
	ID       string `json:"id,omitempty"`
	Input    string `json:"input"`
	Expected string `json:"expected"`
	Match    string `json:"match,omitempty"`
}

type evalCaseResult struct {
	ID       string `json:"id"`
	Passed   bool   `json:"passed"`
	Expected string `json:"expected"`
	Output   string `json:"output,omitempty"`
	RunID    string `json:"run_id,omitempty"`
	Error    string `json:"error,omitempty"`
}

type evalReport struct {
	Total  int              `json:"total"`
	Passed int              `json:"passed"`
	Failed int              `json:"failed"`
	Cases  []evalCaseResult `json:"cases"`
}

func runEval(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: tel eval <dataset.json>")
	}
	file, err := os.Open(args[0])
	if err != nil {
		return err
	}
	defer file.Close()
	var spec evalSpec
	if err := json.NewDecoder(io.LimitReader(file, 8<<20)).Decode(&spec); err != nil {
		return fmt.Errorf("decode eval dataset: %w", err)
	}
	if spec.Model == "" || len(spec.Cases) == 0 {
		return errors.New("dataset requires a model and at least one case")
	}
	for index, testCase := range spec.Cases {
		switch testCase.Match {
		case "", "exact", "contains":
		case "json":
			if !json.Valid([]byte(testCase.Expected)) {
				return fmt.Errorf("case %d has invalid expected JSON", index+1)
			}
		default:
			return fmt.Errorf("case %d uses unsupported match mode %q", index+1, testCase.Match)
		}
	}
	if spec.MaxSteps == 0 {
		spec.MaxSteps = 5
	}
	if spec.MaxOutputTokens == 0 {
		spec.MaxOutputTokens = 1024
	}
	if spec.TimeoutMillis == 0 {
		spec.TimeoutMillis = 60000
	}
	apiKey := ""
	if spec.Provider.APIKeyEnv != "" {
		apiKey = os.Getenv(spec.Provider.APIKeyEnv)
		if apiKey == "" {
			return fmt.Errorf("provider credential environment variable %q is empty", spec.Provider.APIKeyEnv)
		}
	}
	provider, err := newProvider(spec.Provider, apiKey)
	if err != nil {
		return err
	}
	traceStore, err := tel.NewFileTraceStore(traceDirectory())
	if err != nil {
		return err
	}
	agent, err := tel.NewAgent(tel.AgentConfig{
		Name: "eval", Model: spec.Model, Provider: provider, Instructions: spec.Instructions,
		OutputSchema: spec.OutputSchema, MaxSteps: spec.MaxSteps, MaxOutputTokens: spec.MaxOutputTokens,
		Timeout: time.Duration(spec.TimeoutMillis) * time.Millisecond, TraceStore: traceStore,
	})
	if err != nil {
		return err
	}
	report := evalReport{Total: len(spec.Cases), Cases: make([]evalCaseResult, 0, len(spec.Cases))}
	for index, testCase := range spec.Cases {
		id := testCase.ID
		if id == "" {
			id = fmt.Sprintf("case-%d", index+1)
		}
		caseResult := evalCaseResult{ID: id, Expected: testCase.Expected}
		result, runErr := agent.Run(context.Background(), testCase.Input, nil)
		if runErr != nil {
			caseResult.Error = runErr.Error()
		} else {
			caseResult.Output = result.Output
			caseResult.RunID = result.RunID
			caseResult.Passed, err = compareEvalOutput(testCase.Match, result.Output, testCase.Expected)
			if err != nil {
				return fmt.Errorf("case %s: %w", id, err)
			}
		}
		if caseResult.Passed {
			report.Passed++
		} else {
			report.Failed++
		}
		report.Cases = append(report.Cases, caseResult)
	}
	if err := json.NewEncoder(os.Stdout).Encode(report); err != nil {
		return err
	}
	if report.Failed > 0 {
		return fmt.Errorf("evaluation failed: %d/%d cases passed", report.Passed, report.Total)
	}
	return nil
}

func compareEvalOutput(mode, output, expected string) (bool, error) {
	switch mode {
	case "", "exact":
		return output == expected, nil
	case "contains":
		return strings.Contains(output, expected), nil
	case "json":
		var actualValue, expectedValue any
		if err := json.Unmarshal([]byte(output), &actualValue); err != nil {
			return false, fmt.Errorf("actual output is not valid JSON: %w", err)
		}
		if err := json.Unmarshal([]byte(expected), &expectedValue); err != nil {
			return false, fmt.Errorf("expected value is not valid JSON: %w", err)
		}
		return jsonEqual(actualValue, expectedValue), nil
	default:
		return false, fmt.Errorf("unsupported match mode %q (use exact, contains, or json)", mode)
	}
}

func jsonEqual(left, right any) bool {
	leftJSON, leftErr := json.Marshal(left)
	rightJSON, rightErr := json.Marshal(right)
	return leftErr == nil && rightErr == nil && string(leftJSON) == string(rightJSON)
}
