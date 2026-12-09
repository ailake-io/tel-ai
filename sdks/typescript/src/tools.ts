import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import { z } from 'zod';
import type { Agent } from './agent.js';

export interface ToolDefinition<TInput extends z.ZodType = z.ZodType> {
  name: string;
  description: string;
  input: TInput;
  execute(input: z.infer<TInput>): unknown | Promise<unknown>;
  subagent?: Agent;
  sandboxModule?: Uint8Array;
  sandboxConfig?: {
    timeout_millis: number;
    memory_pages: number;
    max_input_bytes: number;
    max_output_bytes: number;
  };
  requiresApproval?: boolean;
}

export function tool<TInput extends z.ZodType>(definition: ToolDefinition<TInput>): ToolDefinition<TInput> {
  return definition;
}

export function requireApproval<TInput extends z.ZodType>(definition: ToolDefinition<TInput>): ToolDefinition<TInput> {
  return { ...definition, requiresApproval: true };
}

export function wasmTool<TInput extends z.ZodType>(options: {
  name: string;
  description: string;
  input: TInput;
  modulePath: string;
  timeout?: number;
  memoryPages?: number;
  maxInputBytes?: number;
  maxOutputBytes?: number;
}): ToolDefinition<TInput> {
  const timeout = options.timeout ?? 5;
  const memoryPages = options.memoryPages ?? 64;
  const maxInputBytes = options.maxInputBytes ?? 1 << 20;
  const maxOutputBytes = options.maxOutputBytes ?? 1 << 20;
  if (!options.name.trim() || !options.description.trim()) throw new Error('WASM tool requires name and description');
  if (!Number.isFinite(timeout) || timeout < 0.001 || timeout > 60 || !Number.isInteger(memoryPages) || memoryPages < 1 || memoryPages > 1024) {
    throw new Error('WASM timeout must be 1ms..60s and memoryPages 1..1024');
  }
  if (!Number.isInteger(maxInputBytes) || maxInputBytes < 1 || maxInputBytes > 1 << 20 ||
      !Number.isInteger(maxOutputBytes) || maxOutputBytes < 1 || maxOutputBytes > 1 << 20) {
    throw new Error('WASM input and output limits must be 1..1048576 bytes');
  }
  const module = readFileSync(resolve(options.modulePath));
  if (!module.length || module.length > 16 << 20) throw new Error('WASM module must be between 1 byte and 16 MiB');
  return {
    name: options.name,
    description: options.description,
    input: options.input,
    execute: () => { throw new Error('sandboxed tools must be executed by the tel Engine'); },
    sandboxModule: new Uint8Array(module),
    sandboxConfig: {
      timeout_millis: Math.max(1, Math.trunc(timeout * 1000)),
      memory_pages: memoryPages,
      max_input_bytes: maxInputBytes,
      max_output_bytes: maxOutputBytes,
    },
  };
}
