import { accessSync, constants, existsSync } from 'node:fs';
import { spawn } from 'node:child_process';
import { dirname, join } from 'node:path';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { z } from 'zod';
import { FileMemoryStore, Thread, type ConversationMessage } from './memory.js';
import { Provider, type ProviderConfig } from './providers.js';
import { Skill } from './skills.js';
import { tool, type ToolDefinition } from './tools.js';

export type InferSchema<T extends z.ZodType> = z.infer<T>;

export interface RunResult<TOutput> {
  output: TOutput;
  traceId: string;
  steps: number;
  usage: { inputTokens: number; outputTokens: number };
  stopReason?: string;
  partial?: boolean;
  /** Tool calls waiting for a human decision when stopReason is 'awaiting_approval'. */
  pendingApprovals?: PendingApproval[];
}

export interface PendingApproval {
  run_id: string;
  call_id: string;
  tool: string;
  arguments?: Record<string, unknown>;
  requested_at: string;
}

export class AgentRunError extends Error {
  constructor(message: string, readonly runId?: string, options?: ErrorOptions) {
    super(message, options);
    this.name = 'AgentRunError';
  }
}

export interface AgentEvent {
  type: string;
  timestamp?: string;
  run_id?: string;
  step?: number;
  text?: string;
  tool?: string;
  call_id?: string;
  usage?: { input_tokens: number; output_tokens: number };
  error?: string;
  arguments?: Record<string, unknown>;
}

export interface AgentConfig<TOutput extends z.ZodType = z.ZodType> {
  name?: string;
  model: string;
  instructions: string;
  tools?: ToolDefinition[];
  /** Require each listed tool to be called at least once before a successful answer. */
  requiredTools?: string[];
  /** Execute these tool calls in order before asking the model to answer. */
  toolSequence?: ToolSequenceStep[];
  outputSchema?: TOutput;
  provider?: ProviderConfig;
  maxSteps?: number;
  maxOutputTokens?: number;
  timeout?: number;
  maxParallelTools?: number;
  /** Cap each tool result kept in the transcript; the Engine defaults to 32 KiB. */
  maxToolResultBytes?: number;
  /** Estimated transcript bound; older tool results are elided above it. */
  maxContextTokens?: number;
  stream?: boolean;
  maxDelegationDepth?: number;
  skills?: Skill[];
  maxRetries?: number;
  retryInitialBackoff?: number;
  retryMaxBackoff?: number;
  /** Return 'pending' to pause the run durably until approve()/deny() and resume(). */
  approveTool?: (request: { tool: string; arguments: Record<string, unknown>; callId: string }) => boolean | 'pending' | Promise<boolean | 'pending'>;
  /** Undecided pending approvals expire after this many milliseconds. */
  approvalTimeoutMs?: number;
}

export interface ToolSequenceStep {
  tool: string;
  arguments: Record<string, unknown>;
}

interface ToolCallEvent {
  type: 'tool.call';
  call_id: string;
  tool: string;
  arguments: Record<string, unknown>;
  delegation_depth?: number;
  max_delegation_depth?: number;
  remaining_steps?: number;
  remaining_output_tokens?: number;
  requires_approval?: boolean;
  child_run_id?: string;
}

interface EngineResult {
  type: 'result';
  run_id: string;
  output: string;
  steps: number;
  usage: { input_tokens: number; output_tokens: number };
  stop_reason?: string;
  partial?: boolean;
  pending_approvals?: PendingApproval[] | null;
}

export class Agent<TOutput extends z.ZodType = z.ZodType> {
  private readonly config: AgentConfig<TOutput>;

  constructor(config: AgentConfig<TOutput>) {
    const skillTools: ToolDefinition[] = [];
    if (config.skills?.length) {
      const names = config.skills.map((skill) => skill.name);
      const skillMap = new Map(config.skills.map((skill) => [skill.name, skill]));
      skillTools.push(tool({
        name: 'activate_skill',
        description: 'Load full instructions for a relevant skill.',
        input: z.object({ skill: z.enum(names as [string, ...string[]]), resource: z.string().optional() }),
        execute: ({ skill, resource }) => resource
          ? skillMap.get(skill)!.readResource(resource)
          : skillMap.get(skill)!.instructions(),
      }));
    }
    this.config = {
      ...config,
      instructions: config.skills?.length
        ? `${config.instructions}\n\nAvailable skills (activate only when relevant using activate_skill):\n${config.skills.map((skill) => `- ${skill.name}: ${skill.description}`).join('\n')}`
        : config.instructions,
      tools: [...(config.tools ?? []), ...skillTools],
      requiredTools: [...(config.requiredTools ?? [])],
      toolSequence: [...(config.toolSequence ?? [])],
      maxSteps: config.maxSteps ?? 5,
      maxOutputTokens: config.maxOutputTokens ?? 1024,
      timeout: config.timeout ?? 60,
      maxParallelTools: config.maxParallelTools ?? 8,
      maxDelegationDepth: config.maxDelegationDepth ?? 0,
      maxRetries: config.maxRetries ?? 0,
      retryInitialBackoff: config.retryInitialBackoff ?? 0.1,
      retryMaxBackoff: config.retryMaxBackoff ?? 2,
      provider: config.provider ?? Provider.openAICompatible({ baseURL: 'https://api.openai.com/v1', apiKeyEnv: 'OPENAI_API_KEY' }),
    };
    if (
      !Number.isInteger(this.config.maxSteps) || this.config.maxSteps! <= 0 ||
      !Number.isInteger(this.config.maxOutputTokens) || this.config.maxOutputTokens! <= 0 ||
      !Number.isInteger(this.config.maxParallelTools) || this.config.maxParallelTools! <= 0 ||
      !Number.isFinite(this.config.timeout) || this.config.timeout! <= 0
      || !Number.isInteger(this.config.maxDelegationDepth) || this.config.maxDelegationDepth! < 0
      || !Number.isInteger(this.config.maxRetries) || this.config.maxRetries! < 0 || this.config.maxRetries! > 9
      || !Number.isFinite(this.config.retryInitialBackoff) || this.config.retryInitialBackoff! <= 0
      || !Number.isFinite(this.config.retryMaxBackoff) || this.config.retryMaxBackoff! < this.config.retryInitialBackoff!
    ) {
      throw new Error('maxSteps, maxOutputTokens, maxParallelTools, and timeout must be positive');
    }
    if (config.maxToolResultBytes !== undefined && !(Number.isInteger(config.maxToolResultBytes) && config.maxToolResultBytes > 0)) {
      throw new Error('maxToolResultBytes must be a positive integer');
    }
    if (config.maxContextTokens !== undefined && !(Number.isInteger(config.maxContextTokens) && config.maxContextTokens > 0)) {
      throw new Error('maxContextTokens must be a positive integer');
    }
    if (config.approvalTimeoutMs !== undefined && !(Number.isFinite(config.approvalTimeoutMs) && config.approvalTimeoutMs > 0)) {
      throw new Error('approvalTimeoutMs must be positive');
    }
    if ((this.config.tools ?? []).some((item) => item.subagent !== undefined) && this.config.maxDelegationDepth === 0) {
      throw new Error('subagent tools require maxDelegationDepth > 0');
    }
    const requiredTools = this.config.requiredTools ?? [];
    if (requiredTools.some((name) => !name.trim()) || new Set(requiredTools).size !== requiredTools.length) {
      throw new Error('requiredTools must contain unique, non-empty tool names');
    }
    const availableTools = new Set((this.config.tools ?? []).map((item) => item.name));
    const missingRequired = requiredTools.filter((name) => !availableTools.has(name));
    if (missingRequired.length) throw new Error(`requiredTools are not configured: ${missingRequired.join(', ')}`);
    if (this.config.toolSequence!.length >= this.config.maxSteps!) {
      throw new Error('toolSequence must leave at least one model step');
    }
    for (const [index, step] of this.config.toolSequence!.entries()) {
      if (!step || typeof step.tool !== 'string' || !availableTools.has(step.tool)) {
        throw new Error(`toolSequence step ${index} references an unconfigured tool`);
      }
      if (!step.arguments || typeof step.arguments !== 'object' || Array.isArray(step.arguments)) {
        throw new Error(`toolSequence step ${index} arguments must be an object`);
      }
    }
  }

  thread(id: string, options: { memory?: FileMemoryStore; maxMessages?: number } = {}): Thread<TOutput> {
    return new Thread(this, id, options.memory ?? new FileMemoryStore(), options.maxMessages ?? 20);
  }

  async run(
    input: string,
    options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {},
  ): Promise<RunResult<InferSchema<TOutput>>> {
    return this.runWithHistory(input, [], options);
  }

  async resume(
    runId: string,
    options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {},
  ): Promise<RunResult<InferSchema<TOutput>>> {
    return this.runWithHistory('', [], options, { resumeRunId: runId });
  }

  /** Approve a tool call paused with 'pending'; call resume() afterwards. */
  async approve(runId: string, callId: string): Promise<void> {
    await decide(['approve', runId, callId]);
  }

  /** Deny a tool call paused with 'pending'; the model sees the reason on resume(). */
  async deny(runId: string, callId: string, reason = ''): Promise<void> {
    await decide(['deny', runId, callId, ...(reason ? [reason] : [])]);
  }

  async runWithHistory(
    input: string,
    history: ConversationMessage[],
    options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {},
    runtime: { delegationDepth?: number; maxDelegationDepth?: number; maxSteps?: number; maxOutputTokens?: number; threadId?: string; resumeRunId?: string; runId?: string } = {},
  ): Promise<RunResult<InferSchema<TOutput>>> {
    const executable = resolveEngine();
    const maxSteps = runtime.maxSteps === undefined ? this.config.maxSteps! : Math.min(this.config.maxSteps!, runtime.maxSteps);
    const maxOutputTokens = runtime.maxOutputTokens === undefined ? this.config.maxOutputTokens! : Math.min(this.config.maxOutputTokens!, runtime.maxOutputTokens);
    if (maxSteps <= 0 || maxOutputTokens <= 0) throw new Error('parent agent has no remaining budget for a subagent');
    const provider = this.config.provider!;
    const wireRequest = {
      name: this.config.name,
      model: this.config.model,
      instructions: this.config.instructions,
      input,
      thread_id: runtime.threadId,
      resume_run_id: runtime.resumeRunId,
      run_id: runtime.runId,
      approval_timeout_millis: this.config.approvalTimeoutMs === undefined ? undefined : Math.max(1, Math.trunc(this.config.approvalTimeoutMs)),
      max_steps: maxSteps,
      max_output_tokens: maxOutputTokens,
      timeout_millis: Math.max(1, Math.trunc(this.config.timeout! * 1000)),
      max_parallel_tools: this.config.maxParallelTools,
      ...(this.config.maxToolResultBytes === undefined ? {} : { max_tool_result_bytes: this.config.maxToolResultBytes }),
      ...(this.config.maxContextTokens === undefined ? {} : { max_context_tokens: this.config.maxContextTokens }),
      max_delegation_depth: runtime.maxDelegationDepth ?? this.config.maxDelegationDepth,
      delegation_depth: runtime.delegationDepth ?? 0,
      max_retries: this.config.maxRetries,
      retry_initial_millis: Math.max(1, Math.trunc(this.config.retryInitialBackoff! * 1000)),
      retry_max_millis: Math.max(1, Math.trunc(this.config.retryMaxBackoff! * 1000)),
      stream: this.config.stream ?? false,
      history,
      output_schema: this.config.outputSchema ? z.toJSONSchema(this.config.outputSchema) : undefined,
      provider: {
        type: provider.protocol,
        name: provider.name,
        base_url: provider.baseURL,
        api_key_env: provider.apiKeyEnv,
        region: provider.region,
        project: provider.project,
        location: provider.location,
        api_version: provider.apiVersion,
        capabilities: provider.capabilities,
        fallbacks: provider.fallbacks?.map(({ provider: fallback, model }) => ({
          ...(({ fallbacks: _nested, ...flat }) => flat)(fallback), model,
        })),
      },
      tools: (this.config.tools ?? []).map((item) => ({
        name: item.name,
        description: item.description,
        input_schema: z.toJSONSchema(item.input),
        delegates: item.subagent !== undefined,
        requires_approval: item.requiresApproval,
        sandbox_module: item.sandboxModule ? Buffer.from(item.sandboxModule).toString('base64') : undefined,
        sandbox: item.sandboxConfig,
      })),
      required_tools: this.config.requiredTools,
      tool_sequence: this.config.toolSequence,
    };

    const controller = new AbortController();
    const abortFromParent = () => controller.abort(options.signal?.reason);
    if (options.signal?.aborted) abortFromParent();
    else options.signal?.addEventListener('abort', abortFromParent, { once: true });
    const child = spawn(executable, ['run', '--stdio'], { stdio: ['pipe', 'pipe', 'pipe'], signal: controller.signal });
    if (!child.stdin || !child.stdout || !child.stderr) throw new Error('could not create tel engine pipes');
    const stdin = child.stdin;
    const lines = createInterface({ input: child.stdout });
    await writeLine(stdin, wireRequest);
    const registeredTools = new Map((this.config.tools ?? []).map((item) => [item.name, item]));
    const toolTasks = new Set<Promise<void>>();
    let final: EngineResult | undefined;
    let stderr = '';
    child.stderr.setEncoding('utf8').on('data', (chunk: string) => { stderr += chunk; });
    const childExit = new Promise<void>((resolve, reject) => {
      child.once('error', reject);
      child.once('close', (code) => code === 0 ? resolve() : reject(new Error(stderr || `tel exited with status ${code}`)));
    });

    const timer = setTimeout(() => controller.abort(new Error('agent timeout')), (this.config.timeout! + 1) * 1000);
    let runId: string | undefined = runtime.resumeRunId ?? runtime.runId;
    try {
      for await (const line of lines) {
        const event = JSON.parse(line) as ToolCallEvent | EngineResult | { type: string };
        runId = ('run_id' in event ? event.run_id : undefined) ?? runId;
        if (event.type === 'tool.call') {
          await options.onEvent?.(event as AgentEvent);
          const task = this.answerTool(child, event as ToolCallEvent, registeredTools, controller.signal);
          toolTasks.add(task);
          void task.then(() => toolTasks.delete(task), () => toolTasks.delete(task));
        } else if (event.type === 'result') {
          final = event as EngineResult;
          break;
        } else {
          await options.onEvent?.(event as AgentEvent);
        }
      }
      await Promise.all(toolTasks);
      await childExit;
    } catch (error) {
      controller.abort(error);
      child.kill();
      await Promise.allSettled(toolTasks);
      if (runId && !options.signal?.aborted) {
        const message = error instanceof Error ? error.message : String(error);
        throw new AgentRunError(`agent run ${runId} was interrupted: ${message}`, runId, { cause: error });
      }
      throw error;
    } finally {
      clearTimeout(timer);
      options.signal?.removeEventListener('abort', abortFromParent);
      lines.close();
    }
    if (!final) throw new AgentRunError(stderr.trim() || `tel engine ${executable} exited before returning a result`, runId);
    const awaiting = final.stop_reason === 'awaiting_approval';
    const output = this.config.outputSchema && !awaiting
      ? this.config.outputSchema.parse(JSON.parse(final.output))
      : final.output;
    return {
      output: output as InferSchema<TOutput>,
      traceId: final.run_id,
      steps: final.steps,
      usage: { inputTokens: final.usage.input_tokens, outputTokens: final.usage.output_tokens },
      stopReason: final.stop_reason,
      partial: final.partial ?? false,
      pendingApprovals: final.pending_approvals ?? [],
    };
  }

  private async answerTool(
    child: ReturnType<typeof spawn>,
    event: ToolCallEvent,
    tools: Map<string, ToolDefinition>,
    signal: AbortSignal,
  ): Promise<void> {
    const stdin = child.stdin;
    if (!stdin) throw new Error('tel engine input stream is closed');
    const selected = tools.get(event.tool);
    let approved = false;
    try {
      if (!selected) throw new Error(`tool ${event.tool} is not registered`);
      const parsed = selected.input.parse(event.arguments);
      // The Engine sends requires_approval=false for calls already approved durably.
      if (event.requires_approval ?? selected.requiresApproval) {
        if (!this.config.approveTool) throw new Error(`tool ${selected.name} requires approval but no approveTool callback is configured`);
        const allowed = await this.config.approveTool({ tool: selected.name, arguments: parsed as Record<string, unknown>, callId: event.call_id });
        if (allowed === 'pending') {
          await writeLine(stdin, { type: 'tool.result', call_id: event.call_id, pending: true });
          return;
        }
        if (allowed !== true) throw new Error(`tool ${selected.name} was denied`);
        approved = true;
      }
      if (selected.subagent) {
        const depth = event.delegation_depth ?? 0;
        const maximum = event.max_delegation_depth ?? this.config.maxDelegationDepth ?? 0;
        if (depth > maximum) throw new Error(`maximum agent delegation depth ${maximum} reached`);
        const child = await selected.subagent.runWithHistory(
          (parsed as { input: string }).input,
          [],
          { signal },
          {
            delegationDepth: depth,
            maxDelegationDepth: maximum,
            maxSteps: event.remaining_steps ?? 0,
            maxOutputTokens: event.remaining_output_tokens ?? 0,
            ...(event.child_run_id ? { runId: event.child_run_id } : {}),
          },
        );
        const usage = { input_tokens: child.usage.inputTokens, output_tokens: child.usage.outputTokens };
        if (child.stopReason === 'awaiting_approval') {
          await writeLine(stdin, {
            type: 'tool.result', call_id: event.call_id, pending: true,
            pending_approvals: child.pendingApprovals, delegated: true, steps: child.steps, usage,
          });
          return;
        }
        await writeLine(stdin, {
          type: 'tool.result', call_id: event.call_id,
          output: { output: child.output, trace_id: child.traceId },
          delegated: true, steps: child.steps,
          usage: { input_tokens: child.usage.inputTokens, output_tokens: child.usage.outputTokens },
          ...(approved ? { approved: true } : {}),
        });
        return;
      }
      const output = await selected.execute(parsed as never);
      await writeLine(stdin, { type: 'tool.result', call_id: event.call_id, output, ...(approved ? { approved: true } : {}) });
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      await writeLine(stdin, {
        type: 'tool.result', call_id: event.call_id, error: message,
        ...(approved ? { approved: true } : {}),
        ...(selected?.subagent ? {
          delegated: true,
          steps: event.remaining_steps ?? 0,
          usage: { output_tokens: event.remaining_output_tokens ?? 0 },
        } : {}),
      });
    }
  }
}

export function subagentTool(name: string, description: string, agent: Agent): ToolDefinition<z.ZodObject> {
  return {
    name,
    description,
    input: z.object({ input: z.string() }),
    execute: async ({ input }) => ({ input }),
    subagent: agent,
  };
}

async function decide(args: string[]): Promise<void> {
  const child = spawn(resolveEngine(), ['approval', ...args], { stdio: ['ignore', 'ignore', 'pipe'] });
  let stderr = '';
  child.stderr!.setEncoding('utf8').on('data', (chunk: string) => { stderr += chunk; });
  await new Promise<void>((resolve, reject) => {
    child.once('error', reject);
    child.once('close', (code) => code === 0 ? resolve() : reject(new Error(stderr.trim() || `tel approval ${args[0]} failed`)));
  });
}

export function writeLine(stream: NodeJS.WritableStream, value: unknown): Promise<void> {
  return new Promise((resolve, reject) => {
    stream.write(`${JSON.stringify(value)}\n`, (error?: Error | null) => error ? reject(error) : resolve());
  });
}

export function resolveEngine(): string {
  if (process.env.TEL_BIN) return process.env.TEL_BIN;
  const platform = process.platform;
  const architecture = process.arch === 'x64' ? 'amd64' : process.arch === 'arm64' ? 'arm64' : process.arch;
  const suffix = platform === 'win32' ? '.exe' : '';
  const bundled = join(dirname(fileURLToPath(import.meta.url)), '..', 'bin', `tel-${platform === 'win32' ? 'windows' : platform}-${architecture}${suffix}`);
  if (existsSync(bundled)) {
    if (platform !== 'win32') accessSync(bundled, constants.X_OK);
    return bundled;
  }
  return 'tel';
}
