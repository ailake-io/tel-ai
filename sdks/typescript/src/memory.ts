import { chmodSync, existsSync, mkdirSync, readFileSync, renameSync, unlinkSync, writeFileSync } from 'node:fs';
import { createHash, randomUUID } from 'node:crypto';
import { join } from 'node:path';
import { z } from 'zod';
import type { Agent, AgentEvent, InferSchema, RunResult } from './agent.js';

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
