package tel

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

const (
	defaultWASMTimeout      = 5 * time.Second
	defaultWASMMemoryPages  = 64
	defaultWASMInputBytes   = 1 << 20
	defaultWASMOutputBytes  = 1 << 20
	maxWASMModuleBytes      = 16 << 20
	maxWASMMemoryPages      = 1024
	maxWASMExecutionTimeout = time.Minute
)

// WASMSandboxConfig bounds a WebAssembly tool invocation. Modules receive no
// WASI imports, filesystem, network, or host functions.
type WASMSandboxConfig struct {
	Timeout        time.Duration
	MemoryPages    uint32
	MaxInputBytes  uint32
	MaxOutputBytes uint32
}

// WASMTool creates a tool implemented by a capability-free WebAssembly module.
// The module must export memory, alloc(i32) -> i32 and run(i32, i32) -> i64.
// run returns (pointer << 32) | output_length; input and output are JSON bytes.
func WASMTool(name, description string, inputSchema json.RawMessage, module []byte, config WASMSandboxConfig) (Tool, error) {
	if name == "" || description == "" {
		return Tool{}, errors.New("WASM tool requires a name and description")
	}
	if !json.Valid(inputSchema) || len(inputSchema) == 0 {
		return Tool{}, errors.New("WASM tool requires a valid input schema")
	}
	if len(module) == 0 || len(module) > maxWASMModuleBytes {
		return Tool{}, fmt.Errorf("WASM module size must be between 1 byte and %d MiB", maxWASMModuleBytes>>20)
	}
	if err := normalizeWASMSandboxConfig(&config); err != nil {
		return Tool{}, err
	}
	return Tool{
		Name: name, Description: description, InputSchema: append(json.RawMessage(nil), inputSchema...),
		SandboxModule: append([]byte(nil), module...), SandboxConfig: config,
	}, nil
}

func normalizeWASMSandboxConfig(config *WASMSandboxConfig) error {
	if config.Timeout == 0 {
		config.Timeout = defaultWASMTimeout
	}
	if config.MemoryPages == 0 {
		config.MemoryPages = defaultWASMMemoryPages
	}
	if config.MaxInputBytes == 0 {
		config.MaxInputBytes = defaultWASMInputBytes
	}
	if config.MaxOutputBytes == 0 {
		config.MaxOutputBytes = defaultWASMOutputBytes
	}
	if config.Timeout < time.Millisecond || config.Timeout > maxWASMExecutionTimeout {
		return fmt.Errorf("WASM timeout must be between 1ms and %s", maxWASMExecutionTimeout)
	}
	if config.MemoryPages == 0 || config.MemoryPages > maxWASMMemoryPages {
		return fmt.Errorf("WASM memory limit must be between 1 and %d pages", maxWASMMemoryPages)
	}
	if config.MaxInputBytes == 0 || config.MaxInputBytes > defaultWASMInputBytes {
		return fmt.Errorf("WASM input limit must be between 1 and %d bytes", defaultWASMInputBytes)
	}
	if config.MaxOutputBytes == 0 || config.MaxOutputBytes > defaultWASMOutputBytes {
		return fmt.Errorf("WASM output limit must be between 1 and %d bytes", defaultWASMOutputBytes)
	}
	return nil
}

func executeWASMTool(ctx context.Context, moduleBytes, input []byte, config WASMSandboxConfig) (json.RawMessage, error) {
	if len(input) > int(config.MaxInputBytes) {
		return nil, fmt.Errorf("WASM tool input exceeds %d bytes", config.MaxInputBytes)
	}
	if !json.Valid(input) {
		return nil, errors.New("WASM tool input must be valid JSON")
	}
	ctx, cancel := context.WithTimeout(ctx, config.Timeout)
	defer cancel()
	runtimeConfig := wazero.NewRuntimeConfig().
		WithMemoryLimitPages(config.MemoryPages).
		WithCloseOnContextDone(true)
	runtime := wazero.NewRuntimeWithConfig(ctx, runtimeConfig)
	defer runtime.Close(context.Background())
	compiled, err := runtime.CompileModule(ctx, moduleBytes)
	if err != nil {
		return nil, fmt.Errorf("compile WASM tool: %w", err)
	}
	defer compiled.Close(context.Background())
	if len(compiled.ImportedFunctions()) > 0 || len(compiled.ImportedMemories()) > 0 {
		return nil, errors.New("WASM tool imports are disabled; modules must not import host functions or memory")
	}
	module, err := runtime.InstantiateModule(ctx, compiled, wazero.NewModuleConfig().WithStartFunctions())
	if err != nil {
		return nil, fmt.Errorf("instantiate WASM tool without host capabilities: %w", err)
	}
	defer module.Close(context.Background())
	memory := module.ExportedMemory("memory")
	alloc := module.ExportedFunction("alloc")
	run := module.ExportedFunction("run")
	if memory == nil || alloc == nil || run == nil {
		return nil, errors.New("WASM tool must export memory, alloc(i32)->i32, and run(i32,i32)->i64")
	}
	if !wasmFunctionSignature(alloc, []api.ValueType{api.ValueTypeI32}, []api.ValueType{api.ValueTypeI32}) ||
		!wasmFunctionSignature(run, []api.ValueType{api.ValueTypeI32, api.ValueTypeI32}, []api.ValueType{api.ValueTypeI64}) {
		return nil, errors.New("WASM tool exports have invalid signatures")
	}
	allocated, err := alloc.Call(ctx, uint64(len(input)))
	if err != nil {
		return nil, fmt.Errorf("allocate WASM tool input: %w", err)
	}
	inputOffset := uint32(allocated[0])
	if !memory.Write(inputOffset, input) {
		return nil, errors.New("WASM tool allocated input outside its memory")
	}
	returned, err := run.Call(ctx, uint64(inputOffset), uint64(len(input)))
	if err != nil {
		return nil, fmt.Errorf("run WASM tool: %w", err)
	}
	packed := returned[0]
	outputOffset, outputLength := uint32(packed>>32), uint32(packed)
	if outputLength == 0 || outputLength > config.MaxOutputBytes {
		return nil, fmt.Errorf("WASM tool output length %d is outside the allowed range", outputLength)
	}
	output, ok := memory.Read(outputOffset, outputLength)
	if !ok {
		return nil, errors.New("WASM tool returned output outside its memory")
	}
	result := append(json.RawMessage(nil), output...)
	if !json.Valid(result) {
		return nil, errors.New("WASM tool must return valid JSON")
	}
	return result, nil
}

func wasmFunctionSignature(function api.Function, parameters, results []api.ValueType) bool {
	definition := function.Definition()
	if len(definition.ParamTypes()) != len(parameters) || len(definition.ResultTypes()) != len(results) {
		return false
	}
	for index, valueType := range parameters {
		if definition.ParamTypes()[index] != valueType {
			return false
		}
	}
	for index, valueType := range results {
		if definition.ResultTypes()[index] != valueType {
			return false
		}
	}
	return true
}

func wasmModuleFingerprint(module []byte) string {
	if len(module) == 0 {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(module))
}
