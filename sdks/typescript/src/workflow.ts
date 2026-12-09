import { spawn } from 'node:child_process';
import { resolveEngine, writeLine } from './agent.js';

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
