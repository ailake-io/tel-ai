import { performance } from 'node:perf_hooks';
import process from 'node:process';

type ChatMessage = { role: 'user' | 'tool'; content: string };
type ToolCall = { id: string; name: 'lookup'; arguments: string };
type ModelResponse = { text: string; toolCalls?: never } | { text?: never; toolCalls: ToolCall[] };

function modelTurn(messages: ChatMessage[], toolsEnabled = false): ModelResponse {
  if (messages.some((message) => message.role === 'tool')) return { text: 'ok' };
  if (!toolsEnabled) return { text: 'ok' };
  return {
    toolCalls: Array.from({ length: 4 }, (_, index) => ({
      id: `call-${index}`,
      name: 'lookup' as const,
      arguments: JSON.stringify({ id: index }),
    })),
  };
}

function runNoTools(): string {
  const messages: ChatMessage[] = [{ role: 'user', content: 'hello' }];
  const response = modelTurn(messages);
  if (!response.text) throw new Error('mock model did not return final text');
  return response.text;
}

async function executeTool(argumentsJSON: string): Promise<string> {
  const arguments_ = JSON.parse(argumentsJSON) as { id: number };
  return JSON.stringify({ id: arguments_.id, status: 'ok' });
}

async function runWithParallelTools(): Promise<string> {
  const messages: ChatMessage[] = [{ role: 'user', content: 'lookup four records' }];
  const response = modelTurn(messages, true);
  if (!response.toolCalls) throw new Error('mock model did not return tool calls');
  const results = await Promise.all(response.toolCalls.map((call) => executeTool(call.arguments)));
  messages.push(...results.map((content) => ({ role: 'tool' as const, content })));
  const finalResponse = modelTurn(messages);
  if (!finalResponse.text) throw new Error('mock model did not finish after tools');
  return finalResponse.text;
}

function argument(name: string, fallback: number): number {
  const index = process.argv.indexOf(name);
  return index >= 0 ? Number(process.argv[index + 1]) : fallback;
}

const iterations = argument('--iterations', 0);
const warmup = argument('--warmup', 1000);
if (!Number.isInteger(iterations) || iterations <= 0 || !Number.isInteger(warmup) || warmup < 0) {
  throw new Error('iterations must be positive and warmup cannot be negative');
}
for (let index = 0; index < Math.min(iterations, warmup); index++) {
  runNoTools();
  await runWithParallelTools();
}
const results: Record<string, number> = {};
let started = performance.now();
for (let index = 0; index < iterations; index++) runNoTools();
results.no_tools = (performance.now() - started) * 1e6 / iterations;
started = performance.now();
for (let index = 0; index < iterations; index++) await runWithParallelTools();
results.parallel_tools = (performance.now() - started) * 1e6 / iterations;
process.stdout.write(`${JSON.stringify({ runtime: `Node ${process.versions.node}`, results_ns_per_op: results })}\n`);
