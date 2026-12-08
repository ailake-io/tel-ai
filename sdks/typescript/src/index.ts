import { accessSync, chmodSync, closeSync, constants, existsSync, fsyncSync, mkdirSync, openSync, readFileSync, readSync, readdirSync, realpathSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { createHash, randomUUID } from 'node:crypto';
import { spawn } from 'node:child_process';
import { dirname, isAbsolute, join, relative, resolve } from 'node:path';
import { createInterface } from 'node:readline';
import { fileURLToPath } from 'node:url';
import { fromJSONSchema, z } from 'zod';

type InferSchema<T extends z.ZodType> = z.infer<T>;

export interface ProviderConfig {
  protocol: 'openai-compatible' | 'anthropic' | 'cohere' | 'mistral' | 'xai' | 'deepseek' | 'gemini' | 'bedrock' | 'vertex' | 'azure-openai';
  name: string;
  baseURL: string;
  apiKeyEnv?: string;
  region?: string;
  project?: string;
  location?: string;
  apiVersion?: string;
  capabilities: {
    streaming: boolean;
    tool_calling: boolean;
    structured_output: boolean;
  };
  fallbacks?: ProviderFallbackConfig[];
}

export interface ProviderFallbackConfig {
  provider: ProviderConfig;
  model?: string;
}

export const Provider = {
  withFallbacks(primary: ProviderConfig, ...fallbacks: Array<ProviderConfig | ProviderFallbackConfig>): ProviderConfig {
    if (!fallbacks.length) return primary;
    const normalized = fallbacks.map((fallback) => 'provider' in fallback ? fallback : { provider: fallback });
    if (normalized.some((fallback) => fallback.provider.fallbacks?.length)) throw new Error('nested provider fallbacks are not supported');
    return { ...primary, fallbacks: [...(primary.fallbacks ?? []), ...normalized] };
  },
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
  cohere(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'cohere', name: 'cohere', baseURL: config.baseURL ?? 'https://api.cohere.com',
      apiKeyEnv: config.apiKeyEnv ?? 'COHERE_API_KEY',
      capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  mistral(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'mistral', name: 'mistral', baseURL: config.baseURL ?? 'https://api.mistral.ai/v1',
      apiKeyEnv: config.apiKeyEnv ?? 'MISTRAL_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  xai(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'xai', name: 'xai', baseURL: config.baseURL ?? 'https://api.x.ai/v1',
      apiKeyEnv: config.apiKeyEnv ?? 'XAI_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: true } };
  },
  deepseek(config: { baseURL?: string; apiKeyEnv?: string } = {}): ProviderConfig {
    return { protocol: 'deepseek', name: 'deepseek', baseURL: config.baseURL ?? 'https://api.deepseek.com',
      apiKeyEnv: config.apiKeyEnv ?? 'DEEPSEEK_API_KEY', capabilities: { streaming: true, tool_calling: true, structured_output: false } };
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
  bedrock(config: { region?: string } = {}): ProviderConfig {
    return {
      protocol: 'bedrock', name: 'bedrock', baseURL: '',
      region: config.region,
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  vertex(config: { project: string; location?: string; baseURL?: string }): ProviderConfig {
    if (!config.project.trim()) throw new Error('Vertex project is required');
    return {
      protocol: 'vertex', name: 'vertex', baseURL: config.baseURL ?? '',
      project: config.project, location: config.location ?? 'us-central1',
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
  azureOpenAI(config: { baseURL: string; apiKeyEnv?: string; apiVersion?: string }): ProviderConfig {
    if (!config.baseURL.trim()) throw new Error('Azure OpenAI baseURL is required');
    return {
      protocol: 'azure-openai', name: 'azure-openai', baseURL: config.baseURL,
      apiKeyEnv: config.apiKeyEnv ?? 'AZURE_OPENAI_API_KEY', apiVersion: config.apiVersion,
      capabilities: { streaming: true, tool_calling: true, structured_output: true },
    };
  },
};

export interface WorkflowDefinition {
  name: string;
  version: string;
  steps: Array<(input: unknown, previous: unknown, signal?: AbortSignal) => unknown | Promise<unknown>>;
  approvalSteps?: number[];
}

export interface WorkflowRun {
  id: string;
  name: string;
  version: string;
  status: 'queued' | 'running' | 'waiting_approval' | 'succeeded' | 'failed' | 'cancelled';
  input: unknown;
  outputs: unknown[];
  step: number;
  attempts: number;
  approved_step?: number;
  lease_token?: string;
  error?: string;
}

/** Poll a shared tel-ai PostgreSQL workflow queue and execute local handlers. */
export class WorkflowWorker {
  private readonly definitions = new Map<string, WorkflowDefinition>();
  constructor(definitions: WorkflowDefinition[], private readonly options: {
    leaseSeconds?: number; retryDelaySeconds?: number; maxAttempts?: number;
  } = {}) {
    for (const definition of definitions) {
      const key = `${definition.name}@${definition.version}`;
      if (this.definitions.has(key)) throw new Error(`duplicate workflow definition ${key}`);
      if (definition.approvalSteps?.some((step) => !Number.isInteger(step) || step < 0 || step >= definition.steps.length)) {
        throw new Error(`approvalSteps for ${key} must reference valid zero-based step indexes`);
      }
      this.definitions.set(key, definition);
    }
    if ((options.leaseSeconds ?? 30) <= 0 || (options.retryDelaySeconds ?? 1) < 0 ||
        !Number.isInteger(options.maxAttempts ?? 5) || (options.maxAttempts ?? 5) <= 0) {
      throw new Error('leaseSeconds and maxAttempts must be positive; retryDelaySeconds cannot be negative');
    }
  }

  async enqueue(name: string, version: string, input: unknown, options: { idempotencyKey?: string } = {}): Promise<string> {
    const response = await this.command({ action: 'enqueue', name, version, input, idempotency_key: options.idempotencyKey });
    return String(response.id);
  }

  async get(id: string): Promise<WorkflowRun> { return await this.command({ action: 'get', id }) as WorkflowRun; }

  async cancel(id: string, reason?: string): Promise<void> { await this.command({ action: 'cancel', id, reason }); }

  async retry(id: string): Promise<void> { await this.command({ action: 'retry', id }); }

  async approve(id: string): Promise<void> { await this.command({ action: 'approve', id }); }

  async reject(id: string, reason?: string): Promise<void> { await this.command({ action: 'reject', id, reason }); }

  async runOnce(): Promise<boolean> {
    const leaseMillis = Math.trunc((this.options.leaseSeconds ?? 30) * 1000);
    const claim = await this.command({ action: 'claim', lease_millis: leaseMillis });
    if (!claim.claimed) return false;
    const run = claim.run as WorkflowRun;
    const definition = this.definitions.get(`${run.name}@${run.version}`);
    if (!definition) {
      await this.commit(run, { failure: `workflow definition ${run.name}@${run.version} is unavailable`, terminal: true });
      return true;
    }
    if (definition.approvalSteps?.includes(run.step) && run.approved_step !== run.step) {
      await this.command({ action: 'await_approval', id: run.id, lease_token: run.lease_token });
      return true;
    }
    if (run.step >= definition.steps.length) { await this.commit(run, { done: true }); return true; }
    const previous = run.step > 0 ? run.outputs[run.step - 1] : undefined;
    const heartbeatMs = Math.max(250, leaseMillis / 3);
    let heartbeatError: Error | undefined;
    let heartbeatBusy = false;
    const cancellation = new AbortController();
    let rejectLeaseLost: (error: Error) => void = () => {};
    const leaseLost = new Promise<never>((_resolve, reject) => { rejectLeaseLost = reject; });
    const timer = setInterval(() => {
      if (heartbeatBusy) return;
      heartbeatBusy = true;
      void this.command({ action: 'heartbeat', id: run.id, lease_token: run.lease_token, lease_millis: leaseMillis })
        .catch((error: unknown) => {
          heartbeatError = error instanceof Error ? error : new Error(String(error));
          cancellation.abort(heartbeatError);
          rejectLeaseLost(new Error('workflow lease heartbeat failed', { cause: heartbeatError }));
          clearInterval(timer);
        })
        .finally(() => { heartbeatBusy = false; });
    }, heartbeatMs);
    let output: unknown;
    let failure = '';
    try {
      output = await Promise.race([Promise.resolve(definition.steps[run.step](run.input, previous, cancellation.signal)), leaseLost]);
      JSON.stringify(output);
    } catch (error) {
      failure = error instanceof Error ? error.message : String(error);
    } finally {
      clearInterval(timer);
      while (heartbeatBusy) await new Promise((resolve) => setTimeout(resolve, 5));
    }
    if (heartbeatError) throw new Error('workflow lease heartbeat failed', { cause: heartbeatError });
    await this.commit(run, {
      output, done: run.step + 1 >= definition.steps.length, failure,
      terminal: Boolean(failure && run.attempts >= (this.options.maxAttempts ?? 5)),
    });
    return true;
  }

  async runForever(options: { pollIntervalSeconds?: number; signal?: AbortSignal; onError?: (error: Error) => void | Promise<void> } = {}): Promise<void> {
    const poll = options.pollIntervalSeconds ?? 1;
    if (poll <= 0) throw new Error('pollIntervalSeconds must be positive');
    while (!options.signal?.aborted) {
      let worked = false;
      try { worked = await this.runOnce(); }
      catch (error) {
        const normalized = error instanceof Error ? error : new Error(String(error));
        if (!options.onError) throw normalized;
        await options.onError(normalized);
      }
      if (!worked) await new Promise<void>((resolve) => {
        let timer: NodeJS.Timeout;
        const cleanup = () => { clearTimeout(timer); options.signal?.removeEventListener('abort', abort); };
        const abort = () => { cleanup(); resolve(); };
        timer = setTimeout(() => { cleanup(); resolve(); }, poll * 1000);
        options.signal?.addEventListener('abort', abort, { once: true });
      });
    }
  }

  private async commit(run: WorkflowRun, result: { output?: unknown; done?: boolean; failure?: string; terminal?: boolean }): Promise<void> {
    await this.command({ action: 'commit', id: run.id, lease_token: run.lease_token, output: result.output,
      done: result.done ?? false, failure: result.failure ?? '', terminal: result.terminal ?? false,
      retry_after_millis: Math.trunc((this.options.retryDelaySeconds ?? 1) * 1000) });
  }

  private async command(payload: Record<string, unknown>): Promise<Record<string, any>> {
    const child = spawn(resolveEngine(), ['workflow'], { stdio: ['pipe', 'pipe', 'pipe'] });
    let stdout = ''; let stderr = '';
    child.stdout.setEncoding('utf8').on('data', (chunk: string) => { stdout += chunk; });
    child.stderr.setEncoding('utf8').on('data', (chunk: string) => { stderr += chunk; });
    const exit = new Promise<void>((resolve, reject) => {
      child.once('error', reject);
      child.once('close', (code) => code === 0 ? resolve() : reject(new Error(stderr || `tel workflow exited with status ${code}`)));
    });
    if (!child.stdin) throw new Error('could not open tel workflow input pipe');
    await writeLine(child.stdin, payload);
    await exit;
    return JSON.parse(stdout) as Record<string, any>;
  }
}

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

export interface ProjectMessage {
  id: number;
  sender: string;
  recipient?: string;
  content: string;
  created_at: string;
}

/** Thread-safe project room for agents hosted by the same Node.js process. */
export interface ProjectConversationStore {
  send(sender: string, content: string, recipient?: string): ProjectMessage | Promise<ProjectMessage>;
  read(reader: string, afterId?: number, limit?: number): ProjectMessage[] | Promise<ProjectMessage[]>;
}

export interface PostgresQueryResult<Row = Record<string, unknown>> { rows: Row[]; rowCount?: number | null; }
/** Minimal interface implemented by node-postgres Pool and Client. */
export interface PostgresQueryClient {
  query<Row = Record<string, unknown>>(text: string, values?: unknown[]): Promise<PostgresQueryResult<Row>>;
}

function quotePostgresIdentifier(value: string): string {
  if (!/^[A-Za-z_][A-Za-z0-9_]{0,62}$/.test(value)) throw new Error('table must be a simple SQL identifier of at most 63 characters');
  return `"${value}"`;
}

export class InMemoryProjectConversation implements ProjectConversationStore {
  private nextId = 0;
  private messages: ProjectMessage[] = [];

  constructor(private readonly maxMessages = 10000) {
    if (!Number.isInteger(maxMessages) || maxMessages < 1) throw new Error('maxMessages must be a positive integer');
  }

  send(sender: string, content: string, recipient?: string): ProjectMessage {
    if (!sender.trim() || !content.trim() || Buffer.byteLength(content, 'utf8') > 64 * 1024) {
      throw new Error('project message requires a sender and content up to 64 KiB');
    }
    const message: ProjectMessage = {
      id: ++this.nextId, sender, content, created_at: new Date().toISOString(),
      ...(recipient ? { recipient } : {}),
    };
    this.messages.push(message);
    this.messages = this.messages.slice(-this.maxMessages);
    return { ...message };
  }

  read(reader: string, afterId = 0, limit = 50): ProjectMessage[] {
    if (!reader.trim()) throw new Error('reader agent ID is required');
    if (!Number.isInteger(afterId) || afterId < 0 || !Number.isInteger(limit) || limit < 1 || limit > 100) {
      throw new Error('afterId must be non-negative and limit must be between 1 and 100');
    }
    return this.messages.filter((message) => message.id > afterId &&
      (!message.recipient || message.recipient === reader || message.sender === reader))
      .slice(0, limit).map((message) => ({ ...message }));
  }
}

/** PostgreSQL-backed room; pass a node-postgres Pool or Client. */
export class PostgresProjectConversationStore implements ProjectConversationStore {
  private readonly table: string;
  constructor(private readonly db: PostgresQueryClient, table = 'tel_project_messages', readonly roomId = 'default') {
    this.table = quotePostgresIdentifier(table);
    if (!roomId.trim()) throw new Error('project room ID is required');
  }

  async ensureSchema(): Promise<void> {
    await this.db.query(`CREATE TABLE IF NOT EXISTS ${this.table} (
      id bigserial PRIMARY KEY, room_id text NOT NULL DEFAULT 'default', sender text NOT NULL, recipient text,
      content text NOT NULL CHECK (octet_length(content) <= 65536), created_at timestamptz NOT NULL DEFAULT now())`);
    await this.db.query(`ALTER TABLE ${this.table} ADD COLUMN IF NOT EXISTS room_id text NOT NULL DEFAULT 'default'`);
    const digest = createHash('sha256').update(this.table).digest('hex').slice(0, 10);
    const index = `tel_msg_${digest}_room_recipient_idx`;
    await this.db.query(`CREATE INDEX IF NOT EXISTS ${quotePostgresIdentifier(index)} ON ${this.table}(room_id, recipient, id)`);
  }

  async send(sender: string, content: string, recipient?: string): Promise<ProjectMessage> {
    if (!sender.trim() || !content.trim() || Buffer.byteLength(content, 'utf8') > 64 * 1024) {
      throw new Error('project message requires a sender and content up to 64 KiB');
    }
    const result = await this.db.query<ProjectMessage>(
      `WITH room_lock AS MATERIALIZED (SELECT pg_advisory_xact_lock(hashtextextended($1, 0))) INSERT INTO ${this.table}(room_id, sender, recipient, content) SELECT $1, $2, $3, $4 FROM room_lock RETURNING id, sender, recipient, content, created_at`,
      [this.roomId, sender, recipient?.trim() ? recipient : null, content],
    );
    const row = result.rows[0];
    if (!row) throw new Error('PostgreSQL did not return the inserted project message');
    return { ...row, id: Number(row.id), created_at: new Date(row.created_at).toISOString() };
  }

  async read(reader: string, afterId = 0, limit = 50): Promise<ProjectMessage[]> {
    if (!reader.trim()) throw new Error('reader agent ID is required');
    if (!Number.isInteger(afterId) || afterId < 0 || !Number.isInteger(limit) || limit < 1 || limit > 100) {
      throw new Error('afterId must be non-negative and limit must be between 1 and 100');
    }
    const result = await this.db.query<ProjectMessage>(
      `SELECT id, sender, recipient, content, created_at FROM ${this.table} WHERE room_id = $1 AND id > $2 AND (recipient IS NULL OR recipient = $3 OR sender = $3) ORDER BY id LIMIT $4`,
      [this.roomId, afterId, reader, limit],
    );
    return result.rows.map((row) => ({ ...row, id: Number(row.id), created_at: new Date(row.created_at).toISOString() }));
  }
}

export function projectConversationTools(room: ProjectConversationStore, agentId: string): ToolDefinition[] {
  if (!agentId.trim()) throw new Error('agentId is required');
  return [
    {
      name: 'send_project_message',
      description: 'Send a message to one agent or broadcast to the project room.',
      input: z.object({ recipient: z.string().optional(), content: z.string().min(1) }),
      execute: async ({ recipient, content }: { recipient?: string; content: string }) => room.send(agentId, content, recipient),
    },
    {
      name: 'read_project_conversation',
      description: 'Read project-room messages visible to this agent.',
      input: z.object({ after_id: z.number().int().nonnegative().optional(), limit: z.number().int().min(1).max(100).optional() }),
      execute: async ({ after_id, limit }: { after_id?: number; limit?: number }) => room.read(agentId, after_id ?? 0, limit ?? 50),
    },
  ];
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
    const skillRelative = relative(root, skillPath);
    if (!skillRelative || skillRelative === '..' || skillRelative.startsWith(`..${process.platform === 'win32' ? '\\' : '/'}`) || isAbsolute(skillRelative)) {
      throw new Error(`skill path escapes the skills directory: ${entry.name}`);
    }
    const descriptor = openSync(skillPath, 'r');
    let header: string;
    try {
    const buffer = Buffer.alloc(65536);
      const count = readSync(descriptor, buffer, 0, buffer.length, 0);
      header = buffer.subarray(0, count).toString('utf8');
    } finally {
      closeSync(descriptor);
    }
    const [name, description] = parseSkillMetadata(header, entry.name);
    if (names.has(name)) throw new Error(`skill ${entry.name} has a duplicate name: ${name}`);
    names.add(name);
    skills.push(new Skill(name, description, skillPath));
  }
  return skills;
}

function parseSkillMetadata(content: string, directoryName: string): [string, string] {
  const lines = content.replace(/\r\n/g, '\n').split('\n');
  if (lines.length < 3 || lines[0].trim() !== '---') throw new Error(`skill ${directoryName} must start with YAML frontmatter`);
  const end = lines.findIndex((line, index) => index > 0 && line.trim() === '---');
  if (end < 0) throw new Error(`skill ${directoryName} has unterminated YAML frontmatter`);
  const fields = new Map<string, string>();
  let descriptionLines: string[] = [];
  let descriptionStyle = '';
  let collecting = false;
  for (const line of lines.slice(1, end)) {
    if (collecting) {
      if (!line || /^[ \t]/.test(line)) { descriptionLines.push(line.trim()); continue; }
      fields.set('description', finishYAMLBlock(descriptionLines, descriptionStyle));
      collecting = false;
    }
    const trimmed = line.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const colon = line.indexOf(':');
    if (colon < 0) continue;
    const key = line.slice(0, colon).trim();
    const value = line.slice(colon + 1).trim();
    if (key === 'description' && ['>', '>-', '>+', '|', '|-', '|+'].includes(value)) {
      collecting = true;
      descriptionStyle = value[0];
      descriptionLines = [];
    } else if (key === 'name' || key === 'description') fields.set(key, parseYAMLString(value));
  }
  if (collecting) fields.set('description', finishYAMLBlock(descriptionLines, descriptionStyle));
  const name = fields.get('name') ?? '';
  const description = fields.get('description') ?? '';
  const nameLength = [...name].length;
  if (nameLength < 1 || nameLength > 64 || !/^[\p{Ll}\p{N}]+(?:-[\p{Ll}\p{N}]+)*$/u.test(name) || name !== directoryName) {
    throw new Error(`skill name ${JSON.stringify(name)} must match directory ${JSON.stringify(directoryName)} and use lowercase letters, numbers, and single hyphens`);
  }
  if (!description.trim() || [...description].length > 1024) throw new Error(`skill ${name} requires a description of 1 to 1024 characters`);
  return [name, description];
}

function parseYAMLString(value: string): string {
  value = stripYAMLComment(value);
  if (value.length >= 2 && value.startsWith('"') && value.endsWith('"')) {
    try { const decoded: unknown = JSON.parse(value); if (typeof decoded === 'string') return decoded; } catch { /* keep scalar text */ }
  }
  if (value.length >= 2 && value.startsWith("'") && value.endsWith("'")) return value.slice(1, -1).replace(/''/g, "'");
  return value.trim();
}

function stripYAMLComment(value: string): string {
  let quote = '';
  let escaped = false;
  for (let index = 0; index < value.length; index++) {
    const char = value[index];
    if (quote === '"') {
      if (escaped) escaped = false;
      else if (char === '\\') escaped = true;
      else if (char === '"') quote = '';
    } else if (quote === "'") {
      if (char === "'") {
        if (value[index + 1] === "'") index++;
        else quote = '';
      }
    } else if (char === '"' || char === "'") quote = char;
    else if (char === '#' && index > 0 && /[ \t]/.test(value[index - 1])) return value.slice(0, index).trim();
  }
  return value.trim();
}

function finishYAMLBlock(lines: string[], style: string): string {
  if (style === '|') return lines.join('\n').trim();
  const paragraphs: string[] = [];
  let words: string[] = [];
  const flush = () => { if (words.length) { paragraphs.push(words.join(' ')); words = []; } };
  for (const line of lines) { if (!line) flush(); else words.push(line); }
  flush();
  return paragraphs.join('\n\n');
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
  stream?: boolean;
  maxDelegationDepth?: number;
  skills?: Skill[];
  maxRetries?: number;
  retryInitialBackoff?: number;
  retryMaxBackoff?: number;
  approveTool?: (request: { tool: string; arguments: Record<string, unknown>; callId: string }) => boolean | Promise<boolean>;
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
    let approved = false;
    try {
      if (!selected) throw new Error(`tool ${event.tool} is not registered`);
      const parsed = selected.input.parse(event.arguments);
      if (selected.requiresApproval || event.requires_approval) {
        if (!this.config.approveTool) throw new Error(`tool ${selected.name} requires approval but no approveTool callback is configured`);
        const allowed = await this.config.approveTool({ tool: selected.name, arguments: parsed as Record<string, unknown>, callId: event.call_id });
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
          },
        );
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

export interface VectorRecord {
  id: string;
  text: string;
  vector: number[];
  metadata?: Record<string, unknown>;
}

export interface VectorMatch extends Omit<VectorRecord, 'vector'> {
  score: number;
}

export interface VectorSearchStore {
  upsert(records: VectorRecord[]): void | Promise<void>;
  delete(ids: string[]): void | Promise<void>;
  search(vector: number[], topK?: number, metadataFilter?: Record<string, string | number | boolean | null>): VectorMatch[] | Promise<VectorMatch[]>;
}

interface VectorIndexFile {
  version: 1;
  dimension: number;
  records: VectorRecord[];
}

/** Local single-process vector index with exact cosine search. */
export class FileVectorStore {
  private records = new Map<string, VectorRecord>();
  private dimension = 0;

  constructor(readonly path: string) {
    if (!existsSync(path)) return;
    let index: VectorIndexFile;
    try { index = JSON.parse(readFileSync(path, 'utf8')) as VectorIndexFile; }
    catch (error) { throw new Error(`could not read vector index: ${String(error)}`); }
    if (index.version !== 1 || !Array.isArray(index.records) || !Number.isInteger(index.dimension) ||
        index.dimension < 0 || (index.dimension === 0 && index.records.length > 0)) {
      throw new Error('unsupported or invalid vector index');
    }
    this.dimension = index.dimension;
    for (const record of index.records) {
      this.validateRecord(record, this.dimension);
      if (this.records.has(record.id)) throw new Error(`duplicate vector record id ${record.id}`);
      this.records.set(record.id, this.cloneRecord(record));
    }
  }

  upsert(records: VectorRecord[]): void {
    if (!records.length) return;
    const dimension = this.dimension || records[0].vector.length;
    const seen = new Set<string>();
    for (const record of records) {
      this.validateRecord(record, dimension);
      if (seen.has(record.id)) throw new Error(`duplicate vector record id ${record.id} in upsert`);
      seen.add(record.id);
    }
    const updated = new Map(this.records);
    for (const record of records) updated.set(record.id, this.cloneRecord(record));
    this.writeIndex(dimension, updated);
    this.records = updated;
    this.dimension = dimension;
  }

  delete(ids: string[]): void {
    if (!this.dimension && !this.records.size) return;
    const updated = new Map(this.records);
    for (const id of ids) updated.delete(id);
    this.writeIndex(this.dimension, updated);
    this.records = updated;
  }

  search(
    vector: number[], topK = 5,
    metadataFilter?: Record<string, string | number | boolean | null>,
  ): VectorMatch[] {
    if (!Number.isInteger(topK) || topK < 1 || topK > 100) throw new Error('topK must be between 1 and 100');
    const queryNorm = this.norm(vector);
    if (!this.dimension || vector.length !== this.dimension) {
      throw new Error(`query vector dimension ${vector.length} does not match index dimension ${this.dimension}`);
    }
    return [...this.records.values()].filter((record) => !metadataFilter ||
      Object.entries(metadataFilter).every(([key, expected]) => record.metadata?.[key] === expected)).map((record) => {
      const score = record.vector.reduce((sum, value, index) => sum + vector[index] * value, 0) /
        (queryNorm * this.norm(record.vector));
      return {
        id: record.id, text: record.text,
        ...(record.metadata ? { metadata: record.metadata } : {}),
        score,
      };
    }).sort((left, right) => right.score - left.score || left.id.localeCompare(right.id)).slice(0, topK);
  }

  private validateRecord(record: VectorRecord, dimension: number): void {
    if (!record || typeof record.id !== 'string' || !record.id.trim() || typeof record.text !== 'string' || !record.text.trim()) {
      throw new Error('vector record requires a non-empty id and text');
    }
    if (!Array.isArray(record.vector) || !dimension || record.vector.length !== dimension) {
      throw new Error(`vector dimension must be ${dimension}`);
    }
    this.norm(record.vector);
  }

  private norm(vector: number[]): number {
    if (!vector.length || vector.some((value) => !Number.isFinite(value))) throw new Error('vector values must be finite numbers');
    const norm = Math.hypot(...vector);
    if (!Number.isFinite(norm) || !norm) throw new Error('vector norm must be finite and greater than zero');
    return norm;
  }

  private cloneRecord(record: VectorRecord): VectorRecord {
    return JSON.parse(JSON.stringify(record)) as VectorRecord;
  }

  private writeIndex(dimension: number, records: Map<string, VectorRecord>): void {
    const directory = dirname(resolve(this.path));
    mkdirSync(directory, { recursive: true, mode: 0o700 });
    const index: VectorIndexFile = {
      version: 1,
      dimension,
      records: [...records.keys()].sort().map((id) => records.get(id)!),
    };
    const temporary = join(directory, `.tel-vectors-${randomUUID()}.tmp`);
    const fd = openSync(temporary, 'wx', 0o600);
    try {
      writeFileSync(fd, JSON.stringify(index));
      fsyncSync(fd);
    } finally {
      closeSync(fd);
    }
    try { renameSync(temporary, resolve(this.path)); }
    finally { try { unlinkSync(temporary); } catch { /* rename consumed the temporary path */ } }
  }
}

/** pgvector-backed vector store compatible with node-postgres Pool and Client. */
export class PostgresVectorStore implements VectorSearchStore {
  private readonly table: string;
  constructor(private readonly db: PostgresQueryClient, readonly dimension: number, table = 'tel_vectors') {
    this.table = quotePostgresIdentifier(table);
    if (!Number.isInteger(dimension) || dimension < 1 || dimension > 16000) throw new Error('vector dimension must be between 1 and 16000');
  }

  async ensureSchema(): Promise<void> {
    await this.db.query('CREATE EXTENSION IF NOT EXISTS vector');
    await this.db.query(`CREATE TABLE IF NOT EXISTS ${this.table} (
      id text PRIMARY KEY, text_content text NOT NULL, embedding vector(${this.dimension}) NOT NULL,
      metadata jsonb NOT NULL DEFAULT '{}'::jsonb)`);
    const index = `tel_hnsw_${createHash('sha256').update(`${this.table.slice(1, -1)}:${this.dimension}`).digest('hex').slice(0, 16)}`;
    if (this.dimension <= 2000) {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw (embedding vector_cosine_ops)`);
    } else if (this.dimension <= 4000) {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw ((embedding::halfvec(${this.dimension})) halfvec_cosine_ops)`);
    } else {
      await this.db.query(`CREATE INDEX IF NOT EXISTS "${index}" ON ${this.table} USING hnsw ((binary_quantize(embedding)::bit(${this.dimension})) bit_hamming_ops)`);
    }
  }

  async upsert(records: VectorRecord[]): Promise<void> {
    const seen = new Set<string>();
    for (const record of records) {
      this.validateRecord(record);
      if (seen.has(record.id)) throw new Error(`duplicate vector record id ${record.id} in upsert`);
      seen.add(record.id);
    }
    for (const record of records) await this.db.query(
      `INSERT INTO ${this.table}(id, text_content, embedding, metadata) VALUES ($1, $2, $3::vector, $4::jsonb) ON CONFLICT(id) DO UPDATE SET text_content=EXCLUDED.text_content, embedding=EXCLUDED.embedding, metadata=EXCLUDED.metadata`,
      [record.id, record.text, this.vectorLiteral(record.vector), JSON.stringify(record.metadata ?? {})],
    );
  }

  async delete(ids: string[]): Promise<void> {
    if (!ids.length) return;
    await this.db.query(`DELETE FROM ${this.table} WHERE id = ANY($1::text[])`, [ids]);
  }

  async search(vector: number[], topK = 5, metadataFilter?: Record<string, string | number | boolean | null>): Promise<VectorMatch[]> {
    this.validateVector(vector);
    if (!Number.isInteger(topK) || topK < 1 || topK > 100) throw new Error('topK must be between 1 and 100');
    const literal = this.vectorLiteral(vector);
    let query: string;
    let values: unknown[];
    if (this.dimension <= 2000) {
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM ${this.table} WHERE metadata @> $2::jsonb ORDER BY embedding <=> $1::vector LIMIT $3`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), topK];
    } else if (this.dimension <= 4000) {
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM ${this.table} WHERE metadata @> $2::jsonb ORDER BY embedding::halfvec(${this.dimension}) <=> $1::halfvec(${this.dimension}) LIMIT $3`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), topK];
    } else {
      const candidateLimit = Math.min(topK * 10, 1000);
      query = `SELECT id, text_content AS text, metadata, 1 - (embedding <=> $1::vector) AS score FROM (
        SELECT id, text_content, metadata, embedding FROM ${this.table} WHERE metadata @> $2::jsonb
        ORDER BY binary_quantize(embedding)::bit(${this.dimension}) <~> binary_quantize($1::vector)::bit(${this.dimension}) LIMIT $3
      ) AS candidates ORDER BY embedding <=> $1::vector LIMIT $4`;
      values = [literal, JSON.stringify(metadataFilter ?? {}), candidateLimit, topK];
    }
    const result = await this.db.query<VectorMatch>(query, values);
    return result.rows.map((row) => ({ ...row, ...(row.metadata && typeof row.metadata === 'string' ? { metadata: JSON.parse(row.metadata) as VectorRecord['metadata'] } : {}) }));
  }

  private validateRecord(record: VectorRecord): void {
    if (!record.id.trim() || !record.text.trim()) throw new Error('vector record requires a non-empty id and text');
    if (record.metadata !== undefined && (!record.metadata || typeof record.metadata !== 'object' || Array.isArray(record.metadata))) {
      throw new Error('vector record metadata must be an object');
    }
    this.validateVector(record.vector);
  }

  private validateVector(vector: number[]): void {
    if (!Array.isArray(vector) || vector.length !== this.dimension || vector.some((value) => !Number.isFinite(value))) {
      throw new Error(`vector dimension must be ${this.dimension} and values must be finite`);
    }
    if (Math.hypot(...vector) === 0) throw new Error('vector norm must be greater than zero');
  }

  private vectorLiteral(vector: number[]): string { return `[${vector.join(',')}]`; }
}

export function vectorRetrieverTool(
  store: VectorSearchStore,
  embed: (query: string) => number[] | Promise<number[]>,
  options: {
    name?: string; description?: string; topK?: number;
    metadataFilter?: Record<string, string | number | boolean | null>;
  } = {},
): ToolDefinition<z.ZodObject> {
  const topK = options.topK ?? 5;
  return retrieverTool(async (query) => await store.search(await embed(query), topK, options.metadataFilter), { ...options, topK });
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
