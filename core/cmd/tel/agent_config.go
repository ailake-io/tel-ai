package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	tel "github.com/tel-ai/tel/core"
	"github.com/tel-ai/tel/core/providers"
	"gopkg.in/yaml.v3"
)

const maxAgentConfigSize = 1 << 20

// agentFileConfig is the portable, declarative subset of AgentConfig. Tool
// implementations stay in application code and are not loaded from files.
type agentFileConfig struct {
	Version            int               `json:"version" yaml:"version"`
	Name               string            `json:"name,omitempty" yaml:"name,omitempty"`
	Model              string            `json:"model" yaml:"model"`
	Instructions       string            `json:"instructions" yaml:"instructions"`
	Provider           agentFileProvider `json:"provider" yaml:"provider"`
	MaxSteps           uint32            `json:"max_steps,omitempty" yaml:"max_steps,omitempty"`
	MaxOutputTokens    uint32            `json:"max_output_tokens,omitempty" yaml:"max_output_tokens,omitempty"`
	TimeoutMillis      uint32            `json:"timeout_millis,omitempty" yaml:"timeout_millis,omitempty"`
	MaxParallelTools   uint32            `json:"max_parallel_tools,omitempty" yaml:"max_parallel_tools,omitempty"`
	MaxToolResultBytes uint32            `json:"max_tool_result_bytes,omitempty" yaml:"max_tool_result_bytes,omitempty"`
	MaxContextTokens   uint32            `json:"max_context_tokens,omitempty" yaml:"max_context_tokens,omitempty"`
	MaxRetries         uint32            `json:"max_retries,omitempty" yaml:"max_retries,omitempty"`
	RetryInitialMillis uint32            `json:"retry_initial_millis,omitempty" yaml:"retry_initial_millis,omitempty"`
	RetryMaxMillis     uint32            `json:"retry_max_millis,omitempty" yaml:"retry_max_millis,omitempty"`
	Stream             bool              `json:"stream,omitempty" yaml:"stream,omitempty"`
	Temperature        *float64          `json:"temperature,omitempty" yaml:"temperature,omitempty"`
	OutputSchema       configJSON        `json:"output_schema,omitempty" yaml:"output_schema,omitempty"`
}

type configJSON json.RawMessage

func (raw *configJSON) UnmarshalYAML(node *yaml.Node) error {
	var value any
	if err := node.Decode(&value); err != nil {
		return err
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	*raw = configJSON(encoded)
	return nil
}

type agentFileProvider struct {
	Type          string                 `json:"type" yaml:"type"`
	Name          string                 `json:"name,omitempty" yaml:"name,omitempty"`
	BaseURL       string                 `json:"base_url,omitempty" yaml:"base_url,omitempty"`
	APIKeyEnv     string                 `json:"api_key_env,omitempty" yaml:"api_key_env,omitempty"`
	Capabilities  providers.Capabilities `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	Region        string                 `json:"region,omitempty" yaml:"region,omitempty"`
	PromptCaching bool                   `json:"prompt_caching,omitempty" yaml:"prompt_caching,omitempty"`
	Project       string                 `json:"project,omitempty" yaml:"project,omitempty"`
	Location      string                 `json:"location,omitempty" yaml:"location,omitempty"`
	APIVersion    string                 `json:"api_version,omitempty" yaml:"api_version,omitempty"`
	Fallbacks     []agentFileProvider    `json:"fallbacks,omitempty" yaml:"fallbacks,omitempty"`
	Model         string                 `json:"model,omitempty" yaml:"model,omitempty"`
}

func runConfiguredAgent(args []string) error {
	flags := flag.NewFlagSet("tel run", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "", "agent definition (.yaml, .yml, or .json)")
	inputFlag := flags.String("input", "", "user input; reads stdin when omitted")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || strings.TrimSpace(*configPath) == "" {
		return errors.New("usage: tel run --config <agent.yaml|agent.json> [--input <text>]")
	}

	config, err := readAgentFileConfig(*configPath)
	if err != nil {
		return err
	}
	input := *inputFlag
	if input == "" {
		stat, statErr := os.Stdin.Stat()
		if statErr != nil {
			return fmt.Errorf("inspect stdin: %w", statErr)
		}
		if stat.Mode()&os.ModeCharDevice != 0 {
			return errors.New("provide --input or pipe the input on stdin")
		}
		data, readErr := io.ReadAll(io.LimitReader(os.Stdin, (4<<20)+1))
		if readErr != nil {
			return fmt.Errorf("read input: %w", readErr)
		}
		if len(data) > 4<<20 {
			return errors.New("input exceeds 4 MiB")
		}
		input = strings.TrimRight(string(data), "\r\n")
	}
	if strings.TrimSpace(input) == "" {
		return errors.New("input cannot be empty")
	}
	if config.MaxRetries > 9 {
		return errors.New("max_retries cannot exceed 9")
	}

	provider, err := configuredProvider(stdioProviderConfigFromFile(config.Provider))
	if err != nil {
		return err
	}
	traceStore, shutdownTrace, err := configuredTraceStore()
	if err != nil {
		return err
	}
	defer shutdownTrace()
	checkpointStore, checkpointDB, err := configuredCheckpointStore()
	if err != nil {
		return err
	}
	if checkpointDB != nil {
		defer checkpointDB.Close()
	}
	if config.MaxSteps == 0 {
		config.MaxSteps = 5
	}
	if config.MaxOutputTokens == 0 {
		config.MaxOutputTokens = 1024
	}
	if config.TimeoutMillis == 0 {
		config.TimeoutMillis = 60000
	}
	if config.MaxParallelTools == 0 {
		config.MaxParallelTools = 8
	}
	if config.RetryMaxMillis == 0 {
		config.RetryMaxMillis = 2000
	}
	agent, err := tel.NewAgent(tel.AgentConfig{
		Name: config.Name, Model: config.Model, Provider: provider, Instructions: config.Instructions,
		MaxSteps: config.MaxSteps, MaxOutputTokens: config.MaxOutputTokens,
		Timeout:          time.Duration(config.TimeoutMillis) * time.Millisecond,
		MaxParallelTools: config.MaxParallelTools, MaxToolResultBytes: config.MaxToolResultBytes, MaxContextTokens: config.MaxContextTokens, Stream: config.Stream,
		Temperature: config.Temperature, OutputSchema: json.RawMessage(config.OutputSchema),
		RetryPolicy: providers.RetryPolicy{
			MaxAttempts:    config.MaxRetries + 1,
			InitialBackoff: time.Duration(config.RetryInitialMillis) * time.Millisecond,
			MaxBackoff:     time.Duration(config.RetryMaxMillis) * time.Millisecond,
		},
		TraceStore: traceStore, CheckpointStore: checkpointStore,
	})
	if err != nil {
		return err
	}
	var onEvent func(tel.Event)
	streamed := false
	if config.Stream {
		onEvent = func(event tel.Event) {
			if event.Type == "text.delta" && event.Text != "" {
				_, _ = fmt.Fprint(os.Stdout, event.Text)
				streamed = true
			}
		}
	}
	result, err := agent.Run(context.Background(), input, onEvent)
	if err != nil {
		return err
	}
	if streamed {
		if _, err := fmt.Fprintln(os.Stdout); err != nil {
			return err
		}
	} else if _, err := fmt.Fprintln(os.Stdout, result.Output); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "run_id:", result.RunID)
	return nil
}

func stdioProviderConfigFromFile(config agentFileProvider) stdioProviderConfig {
	result := stdioProviderConfig{
		Type: config.Type, Name: config.Name, BaseURL: config.BaseURL,
		APIKeyEnv: config.APIKeyEnv, Capabilities: config.Capabilities,
		Region: config.Region, Project: config.Project, Location: config.Location,
		APIVersion: config.APIVersion, Model: config.Model, PromptCaching: config.PromptCaching,
	}
	for _, fallback := range config.Fallbacks {
		result.Fallbacks = append(result.Fallbacks, stdioProviderConfigFromFile(fallback))
	}
	return result
}

func readAgentFileConfig(path string) (agentFileConfig, error) {
	ext := strings.ToLower(filepath.Ext(path))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return agentFileConfig{}, fmt.Errorf("agent config must use .yaml, .yml, or .json: %s", path)
	}
	file, err := os.Open(path)
	if err != nil {
		return agentFileConfig{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxAgentConfigSize+1))
	if err != nil {
		return agentFileConfig{}, fmt.Errorf("read agent config: %w", err)
	}
	if len(data) > maxAgentConfigSize {
		return agentFileConfig{}, errors.New("agent config exceeds 1 MiB")
	}
	var config agentFileConfig
	decoder := yaml.NewDecoder(strings.NewReader(string(data)))
	decoder.KnownFields(true)
	if err := decoder.Decode(&config); err != nil {
		return agentFileConfig{}, fmt.Errorf("decode agent config: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return agentFileConfig{}, errors.New("agent config must contain a single document")
		}
		return agentFileConfig{}, fmt.Errorf("decode agent config: %w", err)
	}
	if config.Version != 1 {
		return agentFileConfig{}, fmt.Errorf("unsupported agent config version %d (expected 1)", config.Version)
	}
	if strings.TrimSpace(config.Model) == "" {
		return agentFileConfig{}, errors.New("agent config requires model")
	}
	if strings.TrimSpace(config.Instructions) == "" {
		return agentFileConfig{}, errors.New("agent config requires instructions")
	}
	if strings.TrimSpace(config.Provider.Type) == "" {
		return agentFileConfig{}, errors.New("agent config requires provider.type")
	}
	if len(config.OutputSchema) > 0 {
		var schema map[string]any
		if !json.Valid(config.OutputSchema) || json.Unmarshal(config.OutputSchema, &schema) != nil || schema == nil {
			return agentFileConfig{}, errors.New("agent config output_schema must be a JSON Schema object")
		}
	}
	if config.Temperature != nil && (*config.Temperature < 0 || *config.Temperature > 2) {
		return agentFileConfig{}, errors.New("agent config temperature must be between 0 and 2")
	}
	return config, nil
}
