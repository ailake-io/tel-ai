import { accessSync, chmodSync, closeSync, constants, existsSync, mkdirSync, openSync, readFileSync, readSync, readdirSync, realpathSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { createHash, randomUUID } from 'node:crypto';
import { spawn } from 'node:child_process';
import { dirname, isAbsolute, join, relative, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { fromJSONSchema, z } from 'zod';

type InferSchema<T extends z.ZodType> = z.infer<T>;

export interface ProviderConfig {
  protocol: 'openai-compatible' | 'anthropic' | 'gemini';
  name: string;
  baseURL: string;
  apiKeyEnv?: string;
  capabilities: {
    streaming: boolean;
    tool_calling: boolean;
    structured_output: boolean;
  };
}

export const Provider = {
  openAICompatible(config: {
    baseURL: string;
    name?: string;
    apiKeyEnv?: string;
    capabilities?: Partial<ProviderConfig['capabilities']>;
  }): ProviderConfig {
    return {
      protocol: 'openai-compatible',
      name: config.name ?? 'openai-compatible',
      baseURL: config.baseURL,
      apiKeyEnv: config.apiKeyEnv,
      capabilities: {
        streaming: config.capabilities?.streaming ?? true,
        tool_calling: config.capabilities?.tool_calling ?? true,
        structured_output: config.capabilities?.structured_output ?? true,
      },
    };
  },
  openRouter(config: {
    baseURL?: string;
    apiKeyEnv?: string;
    capabilities?: Partial<ProviderConfig['capabilities']>;
  } = {}): ProviderConfig {
    return Provider.openAICompatible({
      baseURL: config.baseURL ?? 'https://openrouter.ai/api/v1',
      name: 'openrouter',
      apiKeyEnv: config.apiKeyEnv ?? 'OPENROUTER_API_KEY',
      capabilities: config.capabilities,
    });
  },
  anthropic(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return {
      protocol: 'anthropic',
      name: 'anthropic',
      baseURL: config.baseURL ?? 'https://api.anthropic.com',
      apiKeyEnv: config.apiKeyEnv ?? 'ANTHROPIC_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  gemini(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return {
      protocol: 'gemini',
      name: 'gemini',
      baseURL: config.baseURL ?? 'https://generativelanguage.googleapis.com/v1beta',
      apiKeyEnv: config.apiKeyEnv ?? 'GEMINI_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
};

export interface ToolDefinition<TInput extends z.ZodType = z.ZodType> {
  name: string;
  description: string;
  input: TInput;
  execute(input: z.infer<TInput>): unknown | Promise<unknown>;
  subagent?: Agent;
}

export function tool<TInput extends z.ZodType>(definition: ToolDefinition<TInput>): ToolDefinition<TInput> {
  return definition;
}

export interface RunResult<TOutput> {
  output: TOutput;
  traceId: string;
  steps: number;
  usage: { inputTokens: number; outputTokens: number };
  stopReason?: string;
}

export class AgentRunError extends Error {
  constructor(message: string, readonly runId?: string, options?: ErrorOptions) {
    super(message, options);
    this.name = 'AgentRunError';
  }
}

export interface ConversationMessage {
  role: 'user' | 'assistant';
  content: string;
}

export class FileMemoryStore {
  constructor(readonly directory = process.env.TEL_MEMORY_DIR ?? '.tel/memory') {}

  load(threadId: string): ConversationMessage[] {
    try {
      return JSON.parse(readFileSync(this.path(threadId), 'utf8')) as ConversationMessage[];
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return [];
      throw error;
    }
  }

  save(threadId: string, history: ConversationMessage[]): void {
    mkdirSync(this.directory, { recursive: true, mode: 0o700 });
    chmodSync(this.directory, 0o700);
    const target = this.path(threadId);
    const temporary = `${target}.${randomUUID()}.tmp`;
    try {
      writeFileSync(temporary, JSON.stringify(history), { encoding: 'utf8', mode: 0o600 });
      renameSync(temporary, target);
    } finally {
      if (existsSync(temporary)) unlinkSync(temporary);
    }
  }

  private path(threadId: string): string {
    if (!threadId.trim()) throw new Error('threadId is required');
    const safeName = createHash('sha256').update(threadId).digest('hex');
    return join(this.directory, `${safeName}.json`);
  }
}

export class Skill {
  constructor(readonly name: string, readonly description: string, readonly path: string) {}

  instructions(maxBytes = 256_000): string {
    const content = readFileSync(this.path);
    if (content.byteLength > maxBytes) throw new Error(`skill ${this.name} exceeds the ${maxBytes}-byte load limit`);
    return content.toString('utf8');
  }

  readResource(relativePath: string, maxBytes = 256_000): string {
    if (isAbsolute(relativePath)) throw new Error('skill resource path must be relative');
    const root = realpathSync(dirname(this.path));
    const candidate = resolve(root, relativePath);
    const lexical = relative(root, candidate);
    if (lexical === '' || lexical === '..' || lexical.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(lexical)) {
      throw new Error('skill resource must stay inside its skill directory');
    }
    const target = realpathSync(candidate);
    const escaped = relative(root, target);
    if (escaped === '' || escaped === '..' || escaped.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(escaped)) {
      throw new Error('skill resource must stay inside its skill directory');
    }
    const content = readFileSync(target);
    if (content.byteLength > maxBytes) throw new Error(`skill resource exceeds the ${maxBytes}-byte load limit`);
    return content.toString('utf8');
  }
}

export function loadSkills(directory: string): Skill[] {
  const root = realpathSync(directory);
  const names = new Set<string>();
  const skills: Skill[] = [];
  for (const entry of readdirSync(root, { withFileTypes: true })) {
    if (!entry.isDirectory()) continue;
    const candidate = join(root, entry.name, 'SKILL.md');
    if (!existsSync(candidate)) continue;
    const skillPath = realpathSync(candidate);
    if (!skillPath.startsWith(`${root}/`)) throw new Error(`skill path escapes the skills directory: ${entry.name}`);
    const descriptor = openSync(skillPath, 'r');
    let header: string;
    try {
      const buffer = Buffer.alloc(8192);
      const count = readSync(descriptor, buffer, 0, buffer.length, 0);
      header = buffer.subarray(0, count).toString('utf8');
    } finally {
      closeSync(descriptor);
    }
    const match = header.match(/^---\s*\n([\s\S]*?)\n---\s*\n/);
    if (!match) throw new Error(`skill ${entry.name} must start with YAML frontmatter`);
    const fields = new Map<string, string>();
    for (const line of match[1].split('\n')) {
      const field = line.match(/^([\w-]+):\s*(.*?)\s*$/);
      if (field) fields.set(field[1], field[2].replace(/^['"]|['"]$/g, ''));
    }
    const name = fields.get('name');
    const description = fields.get('description');
    if (!name || !description || names.has(name)) throw new Error(`skill ${entry.name} needs a unique name and description`);
    names.add(name);
    skills.push(new Skill(name, description, skillPath));
  }
  return skills;
}

export class Thread<TOutput extends z.ZodType = z.ZodType> {
  private pending: Promise<unknown> = Promise.resolve();

  constructor(
    private readonly agent: Agent<TOutput>,
    readonly id: string,
    private readonly memory: FileMemoryStore,
    private readonly maxMessages: number,
  ) {
    if (!id.trim() || !Number.isInteger(maxMessages) || maxMessages < 2) {
      throw new Error('thread id is required and maxMessages must be at least 2');
    }
  }

  run(input: string, options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {}): Promise<RunResult<InferSchema<TOutput>>> {
    const execute = async () => {
      const history = this.trim(this.memory.load(this.id));
      const result = await this.agent.runWithHistory(input, history, options, { threadId: this.id });
      const output = typeof result.output === 'string' ? result.output : JSON.stringify(result.output);
      history.push({ role: 'user', content: input }, { role: 'assistant', content: output });
      this.memory.save(this.id, this.trim(history));
      return result;
    };
    const current = this.pending.then(execute, execute);
    this.pending = current.then(() => undefined, () => undefined);
    return current as Promise<RunResult<InferSchema<TOutput>>>;
  }

  resume(runId: string, input: string, options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {}): Promise<RunResult<InferSchema<TOutput>>> {
    const execute = async () => {
      const history = this.trim(this.memory.load(this.id));
      const result = await this.agent.runWithHistory(input, history, options, { threadId: this.id, resumeRunId: runId });
      const output = typeof result.output === 'string' ? result.output : JSON.stringify(result.output);
      history.push({ role: 'user', content: input }, { role: 'assistant', content: output });
      this.memory.save(this.id, this.trim(history));
      return result;
    };
    const current = this.pending.then(execute, execute);
    this.pending = current.then(() => undefined, () => undefined);
    return current as Promise<RunResult<InferSchema<TOutput>>>;
  }

  private trim(history: ConversationMessage[]): ConversationMessage[] {
    const trimmed = history.slice(-this.maxMessages);
    if (trimmed[0]?.role === 'assistant') trimmed.shift();
    return trimmed;
  }
}

export interface AgentEvent {
  type: string;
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
  outputSchema?: TOutput;
  provider?: ProviderConfig;
  maxSteps?: number;
  maxOutputTokens?: number;
  timeout?: number;
  maxParallelTools?: number;
  stream?: boolean;
  maxDelegationDepth?: number;
  skills?: Skill[];
  maxRetries?: number;
  retryInitialBackoff?: number;
  retryMaxBackoff?: number;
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
}

interface EngineResult {
  type: 'result';
  run_id: string;
  output: string;
  steps: number;
  usage: { input_tokens: number; output_tokens: number };
  stop_reason?: string;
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
    if ((this.config.tools ?? []).some((item) => item.subagent !== undefined) && this.config.maxDelegationDepth === 0) {
      throw new Error('subagent tools require maxDelegationDepth > 0');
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

  async runWithHistory(
    input: string,
    history: ConversationMessage[],
    options: { onEvent?: (event: AgentEvent) => void | Promise<void>; signal?: AbortSignal } = {},
    runtime: { delegationDepth?: number; maxDelegationDepth?: number; maxSteps?: number; maxOutputTokens?: number; threadId?: string; resumeRunId?: string } = {},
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
      max_steps: maxSteps,
      max_output_tokens: maxOutputTokens,
      timeout_millis: Math.max(1, Math.trunc(this.config.timeout! * 1000)),
      max_parallel_tools: this.config.maxParallelTools,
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
        capabilities: provider.capabilities,
      },
      tools: (this.config.tools ?? []).map((item) => ({
        name: item.name,
        description: item.description,
        input_schema: z.toJSONSchema(item.input),
        delegates: item.subagent !== undefined,
      })),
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
    let runId: string | undefined;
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
    const output = this.config.outputSchema
      ? this.config.outputSchema.parse(JSON.parse(final.output))
      : final.output;
    return {
      output: output as InferSchema<TOutput>,
      traceId: final.run_id,
      steps: final.steps,
      usage: { inputTokens: final.usage.input_tokens, outputTokens: final.usage.output_tokens },
      stopReason: final.stop_reason,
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
    try {
      if (!selected) throw new Error(`tool ${event.tool} is not registered`);
      const parsed = selected.input.parse(event.arguments);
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
          },
        );
        await writeLine(stdin, {
          type: 'tool.result', call_id: event.call_id,
          output: { output: child.output, trace_id: child.traceId },
          delegated: true, steps: child.steps,
          usage: { input_tokens: child.usage.inputTokens, output_tokens: child.usage.outputTokens },
        });
        return;
      }
      const output = await selected.execute(parsed as never);
      await writeLine(stdin, { type: 'tool.result', call_id: event.call_id, output });
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error);
      await writeLine(stdin, {
        type: 'tool.result', call_id: event.call_id, error: message,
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

export function retrieverTool(
  search: (query: string, limit: number) => unknown | Promise<unknown>,
  options: { name?: string; description?: string; topK?: number } = {},
): ToolDefinition<z.ZodObject> {
  const topK = options.topK ?? 5;
  if (!Number.isInteger(topK) || topK <= 0) throw new Error('topK must be a positive integer');
  return {
    name: options.name ?? 'search_knowledge',
    description: options.description ?? 'Search the connected knowledge base.',
    input: z.object({ query: z.string() }),
    execute: ({ query }: { query: string }) => search(query, topK),
  };
}

export interface MCPClientLike {
  listTools(): Promise<{ tools: Array<{ name: string; description?: string; inputSchema?: Record<string, unknown> }> }>;
  callTool(request: { name: string; arguments: Record<string, unknown> }): Promise<unknown>;
  readResource?(request: { uri: string }): Promise<unknown>;
  getPrompt?(request: { name: string; arguments?: Record<string, unknown> }): Promise<unknown>;
}

export async function toolsFromMCP(client: MCPClientLike): Promise<ToolDefinition[]> {
  const listing = await client.listTools();
  const names = new Set<string>();
  return listing.tools.map((definition) => {
    if (!definition.name || names.has(definition.name)) throw new Error(`MCP tool name is missing or duplicated: ${definition.name}`);
    names.add(definition.name);
    const input = fromJSONSchema((definition.inputSchema ?? { type: 'object', properties: {} }) as never);
    return {
      name: definition.name,
      description: definition.description ?? '',
      input,
      execute: async (arguments_: Record<string, unknown>) => mcpResult(
        await client.callTool({ name: definition.name, arguments: arguments_ }),
      ),
    };
  });
}

export async function readMCPResource(client: MCPClientLike, uri: string): Promise<unknown> {
  if (!client.readResource) throw new Error('MCP client does not support resources');
  return mcpResult(await client.readResource({ uri }));
}

export async function getMCPprompt(
  client: MCPClientLike,
  name: string,
  arguments_: Record<string, unknown> = {},
): Promise<unknown> {
  if (!client.getPrompt) throw new Error('MCP client does not support prompts');
  return mcpResult(await client.getPrompt({ name, arguments: arguments_ }));
}

function mcpResult(value: unknown): unknown {
  if (value && typeof value === 'object') {
    const result = value as Record<string, unknown>;
    if (result.isError === true) throw new Error('MCP server returned an error');
    if (result.structuredContent !== undefined) return result.structuredContent;
    if (Array.isArray(result.messages)) return result.messages;
    const items = (result.content ?? result.contents ?? result.messages) as unknown[] | undefined;
    if (items) {
      const values = items.map((item) => {
        if (!item || typeof item !== 'object') return item;
        const block = item as Record<string, unknown>;
        if (typeof block.text !== 'string') return item;
        try { return JSON.parse(block.text); } catch { return block.text; }
      });
      return values.length === 1 ? values[0] : values;
    }
  }
  return value;
}

function writeLine(stream: NodeJS.WritableStream, value: unknown): Promise<void> {
  return new Promise((resolve, reject) => {
    stream.write(`${JSON.stringify(value)}\n`, (error?: Error | null) => error ? reject(error) : resolve());
  });
}

function resolveEngine(): string {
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
