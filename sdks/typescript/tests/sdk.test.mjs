import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { test } from 'node:test';
import { Agent, FileMemoryStore, FileVectorStore, InMemoryProjectConversation, PostgresProjectConversationStore, PostgresVectorStore, Provider, WorkflowWorker, getMCPprompt, loadSkills, projectConversationTools, readMCPResource, requireApproval, retrieverTool, subagentTool, tool, toolsFromMCP, vectorRetrieverTool, wasmTool } from '../dist/index.js';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { z } from 'zod';

test('tools expose Zod schemas for typed argument validation', () => {
  const multiply = tool({
    name: 'multiply',
    description: 'Multiply by seven',
    input: z.object({ value: z.number() }),
    execute: ({ value }) => ({ value: value * 7 }),
  });
  assert.deepEqual(multiply.input.parse({ value: 6 }), { value: 6 });
  assert.deepEqual(multiply.execute({ value: 6 }), { value: 42 });
  assert.throws(() => multiply.input.parse({ value: '6' }));
});

test('Agent validates positive runtime limits', () => {
  assert.throws(() => new Agent({ model: 'm', instructions: 'i', maxSteps: 0 }), /positive/);
  assert.doesNotThrow(() => new Agent({ model: 'm', instructions: 'i' }));
  const provider = Provider.openAICompatible({
    baseURL: 'http://localhost:11434/v1', capabilities: { streaming: false },
  });
  assert.equal(provider.capabilities.streaming, false);
  assert.equal(provider.capabilities.tool_calling, true);
  assert.equal(Provider.anthropic().protocol, 'anthropic');
  assert.equal(Provider.gemini().protocol, 'gemini');
  const openRouter = Provider.openRouter();
  assert.equal(openRouter.protocol, 'openai-compatible');
  assert.equal(openRouter.name, 'openrouter');
  assert.equal(openRouter.baseURL, 'https://openrouter.ai/api/v1');
  assert.equal(openRouter.apiKeyEnv, 'OPENROUTER_API_KEY');
  assert.equal(Provider.azureOpenAI({ baseURL: 'https://resource.openai.azure.com/openai/v1' }).apiKeyEnv, 'AZURE_OPENAI_API_KEY');
  assert.equal(Provider.cohere().apiKeyEnv, 'COHERE_API_KEY');
  assert.equal(Provider.mistral().apiKeyEnv, 'MISTRAL_API_KEY');
  assert.equal(Provider.xai().baseURL, 'https://api.x.ai/v1');
  assert.equal(Provider.deepseek().apiKeyEnv, 'DEEPSEEK_API_KEY');
  assert.equal(Provider.deepseek().capabilities.structured_output, false);
  assert.equal(Provider.bedrock().capabilities.streaming, true);
  assert.equal(Provider.vertex({ project: 'project' }).capabilities.streaming, true);
  const withFallback = Provider.withFallbacks(
    Provider.openAICompatible({ baseURL: 'http://primary/v1' }),
    { provider: Provider.openRouter(), model: 'openrouter/model-id' },
  );
  assert.equal(withFallback.fallbacks?.[0].provider.name, 'openrouter');
  assert.equal(withFallback.fallbacks?.[0].model, 'openrouter/model-id');
});

test('Agent validates required tools against configured tools', () => {
  const lookup = tool({ name: 'lookup', description: 'Lookup.', input: z.object({}), execute: () => ({}) });
  assert.throws(() => new Agent({ model: 'm', instructions: 'i', requiredTools: ['missing'] }), /not configured/);
  assert.throws(() => new Agent({ model: 'm', instructions: 'i', tools: [lookup], requiredTools: ['lookup', 'lookup'] }), /unique/);
  assert.doesNotThrow(() => new Agent({ model: 'm', instructions: 'i', tools: [lookup], requiredTools: ['lookup'] }));
});

test('Agent validates deterministic tool sequences', () => {
  const lookup = tool({ name: 'lookup', description: 'Lookup.', input: z.object({ query: z.string() }), execute: () => ({}) });
  assert.throws(() => new Agent({ model: 'm', instructions: 'i', toolSequence: [{ tool: 'lookup', arguments: {} }] }), /unconfigured/);
  assert.throws(() => new Agent({ model: 'm', instructions: 'i', tools: [lookup], maxSteps: 1, toolSequence: [{ tool: 'lookup', arguments: {} }] }), /leave at least one/);
  assert.doesNotThrow(() => new Agent({ model: 'm', instructions: 'i', tools: [lookup], toolSequence: [{ tool: 'lookup', arguments: { query: { $ref: 'input' } } }] }));
});

test('project conversation tools let agents exchange direct messages', async () => {
  const room = new InMemoryProjectConversation();
  const workerTools = projectConversationTools(room, 'worker');
  const reviewerTools = projectConversationTools(room, 'reviewer');
  await workerTools[0].execute(workerTools[0].input.parse({ recipient: 'reviewer', content: 'Parser is ready for review.' }));
  const received = await reviewerTools[1].execute(reviewerTools[1].input.parse({}));
  assert.equal(received[0].sender, 'worker');
  assert.equal(received[0].content, 'Parser is ready for review.');
  assert.deepEqual(room.read('other'), []);
  const protectedTool = requireApproval(tool({ name: 'delete_file', description: 'Delete a file.', input: z.object({ path: z.string() }), execute: () => true }));
  assert.equal(protectedTool.requiresApproval, true);
});

test('project conversation bounds in-memory message retention', () => {
  const room = new InMemoryProjectConversation(2);
  room.send('agent', 'one');
  room.send('agent', 'two');
  room.send('agent', 'three');
  assert.deepEqual(room.read('agent').map(({ id }) => id), [2, 3]);
});

test('PostgreSQL conversation and pgvector adapters use a supplied query client', async () => {
  const queries = [];
  const db = {
    async query(text, values = []) {
      queries.push({ text, values });
      if (text.includes('INSERT INTO "tel_project_messages"')) return { rows: [{ id: '3', sender: 'planner', recipient: 'reviewer', content: 'check this', created_at: new Date('2026-01-01T00:00:00Z') }] };
      if (text.startsWith('SELECT id, sender, recipient')) return { rows: [{ id: '3', sender: 'planner', recipient: 'reviewer', content: 'check this', created_at: new Date('2026-01-01T00:00:00Z') }] };
      if (text.startsWith('SELECT id, text_content')) return { rows: [{ id: 'doc', text: 'note', metadata: { kind: 'note' }, score: 0.99 }] };
      return { rows: [] };
    },
  };
  const room = new PostgresProjectConversationStore(db);
  await room.ensureSchema();
  assert.equal((await room.send('planner', 'check this', 'reviewer')).id, 3);
  assert.equal((await room.read('reviewer'))[0].content, 'check this');

  const store = new PostgresVectorStore(db, 2);
  await store.ensureSchema();
  await store.upsert([{ id: 'doc', text: 'note', vector: [1, 0], metadata: { kind: 'note' } }]);
  assert.equal((await store.search([1, 0], 5, { kind: 'note' }))[0].id, 'doc');
  assert.ok(queries.some(({ text }) => text.includes('CREATE EXTENSION IF NOT EXISTS vector')));
  assert.ok(queries.some(({ text }) => text.includes('<=>') && text.includes('@>')));
  assert.ok(queries.some(({ text }) => text.includes('USING hnsw (embedding vector_cosine_ops)')));
  const half = new PostgresVectorStore(db, 2001);
  await half.ensureSchema();
  await half.search([1, ...Array(2000).fill(0)]);
  assert.ok(queries.some(({ text }) => text.includes('embedding::halfvec(2001)')));
  const binary = new PostgresVectorStore(db, 4001);
  await binary.ensureSchema();
  await binary.search([1, ...Array(4000).fill(0)]);
  assert.ok(queries.some(({ text }) => text.includes('binary_quantize(embedding)::bit(4001)')));
  assert.ok(queries.some(({ text }) => text.includes('binary_quantize($1::vector)::bit(4001)')));
  assert.throws(() => new PostgresVectorStore(db, 2, 'vectors;DROP TABLE users'));
});

test('PostgreSQL adapters work against a pgvector database', { skip: !process.env.TEL_TEST_DATABASE_URL }, async () => {
  const { Pool } = await import('pg');
  const pool = new Pool({ connectionString: process.env.TEL_TEST_DATABASE_URL });
  const suffix = randomUUID().replaceAll('-', '').slice(0, 12);
  const messageTable = `ts_messages_${suffix}`;
  const vectorTable = `ts_vectors_${suffix}`;
  const halfTable = `ts_half_${suffix}`;
  const binaryTable = `ts_binary_${suffix}`;
  try {
    const room = new PostgresProjectConversationStore(pool, messageTable);
    await room.ensureSchema();
    await room.send('planner', 'review', 'reviewer');
    await room.send('planner', 'broadcast');
    assert.deepEqual((await room.read('reviewer')).map((message) => message.content), ['review', 'broadcast']);
    assert.deepEqual((await room.read('other')).map((message) => message.content), ['broadcast']);
    const otherRoom = new PostgresProjectConversationStore(pool, messageTable, 'another-project');
    assert.deepEqual(await otherRoom.read('reviewer'), []);

    const store = new PostgresVectorStore(pool, 2, vectorTable);
    await store.ensureSchema();
    await store.upsert([
      { id: 'policy', text: 'policy', vector: [1, 0], metadata: { kind: 'policy' } },
      { id: 'note', text: 'note', vector: [0, 1], metadata: { kind: 'note' } },
      { id: 'generic', text: 'generic', vector: [0.8, 0.2] },
    ]);
    assert.deepEqual((await store.search([1, 0], 5, { kind: 'policy' })).map(({ id }) => id), ['policy']);
    await store.delete(['policy']);
    assert.deepEqual((await store.search([1, 0])).map(({ id }) => id), ['generic', 'note']);

    for (const [dimension, table] of [[2001, halfTable], [4001, binaryTable]]) {
      const highDimension = new PostgresVectorStore(pool, dimension, table);
      await highDimension.ensureSchema();
      const closest = [1, ...Array(dimension - 1).fill(0)];
      const other = [0, 1, ...Array(dimension - 2).fill(0)];
      await highDimension.upsert([
        { id: 'closest', text: 'closest', vector: closest },
        { id: 'other', text: 'other', vector: other },
      ]);
      assert.equal((await highDimension.search(closest, 1))[0].id, 'closest');
    }
  } finally {
    await pool.query(`DROP TABLE IF EXISTS "${messageTable}"`);
    await pool.query(`DROP TABLE IF EXISTS "${vectorTable}"`);
    await pool.query(`DROP TABLE IF EXISTS "${halfTable}"`);
    await pool.query(`DROP TABLE IF EXISTS "${binaryTable}"`);
    await pool.end();
  }
});

test('approval callback gates protected TypeScript tools', async () => {
  let calls = 0;
  const protectedTool = requireApproval(tool({
    name: 'change_setting', description: 'Change a setting.', input: z.object({ value: z.string() }),
    execute: ({ value }) => { calls++; return { saved: value }; },
  }));
  const event = { type: 'tool.call', call_id: 'call-1', tool: 'change_setting', arguments: { value: 'new' }, requires_approval: true };
  const invoke = async (allowed) => {
    const writes = [];
    const child = { stdin: { write(data, callback) { writes.push(JSON.parse(data)); callback?.(); } } };
    const agent = new Agent({ model: 'local', instructions: 'Review.', approveTool: () => allowed });
    await agent.answerTool(child, event, new Map([[protectedTool.name, protectedTool]]), new AbortController().signal);
    return writes[0];
  };
  const denied = await invoke(false);
  const approved = await invoke(true);
  assert.match(denied.error, /denied/);
  assert.equal(approved.approved, true);
  assert.equal(calls, 1);
});

test('durable workflow worker executes versioned steps and commits outputs', async () => {
  const worker = new WorkflowWorker([{ name: 'sum', version: 'v1', steps: [
    (input) => ({ value: input.value }),
    (_input, previous) => ({ total: previous.value + 2 }),
  ] }]);
  const claims = [
    { claimed: true, run: { id: 'r1', name: 'sum', version: 'v1', step: 0, attempts: 1, input: { value: 5 }, outputs: [], lease_token: 'l1' } },
    { claimed: true, run: { id: 'r1', name: 'sum', version: 'v1', step: 1, attempts: 1, input: { value: 5 }, outputs: [{ value: 5 }], lease_token: 'l2' } },
  ];
  const commits = [];
  worker.command = async (payload) => payload.action === 'claim' ? claims.shift() : (commits.push(payload), { ok: true });
  assert.equal(await worker.runOnce(), true);
  assert.equal(await worker.runOnce(), true);
  assert.deepEqual(commits.map((entry) => entry.output), [{ value: 5 }, { total: 7 }]);
  assert.equal(commits[1].done, true);
});

test('workflow worker exposes cancel and retry actions', async () => {
  const worker = new WorkflowWorker([]);
  const actions = [];
  worker.command = async (payload) => (actions.push(payload), { ok: true });
  await worker.cancel('run-1', 'stop');
  await worker.retry('run-2');
  assert.deepEqual(actions, [{ action: 'cancel', id: 'run-1', reason: 'stop' }, { action: 'retry', id: 'run-2' }]);
});

test('workflow approval gate durably pauses before executing a protected step', async () => {
  let called = false;
  const worker = new WorkflowWorker([{ name: 'invoice', version: 'v1', approvalSteps: [0], steps: [() => { called = true; return { charged: true }; }] }]);
  const actions = [];
  worker.command = async (payload) => {
    actions.push(payload);
    if (payload.action === 'claim') return { claimed: true, run: { id: 'r1', name: 'invoice', version: 'v1', step: 0, attempts: 1, approved_step: -1, input: {}, outputs: [], lease_token: 'l1' } };
    return { ok: true };
  };
  assert.equal(await worker.runOnce(), true);
  assert.equal(called, false);
  assert.equal(actions[1].action, 'await_approval');
});

test('workflow enqueue follows the shared idempotency contract vector', async () => {
  const vector = JSON.parse(readFileSync(new URL('../../../testdata/contracts/workflow_enqueue.json', import.meta.url), 'utf8'));
  const worker = new WorkflowWorker([]);
  let command;
  worker.command = async (payload) => (command = payload, { id: 'run-1' });
  assert.equal(await worker.enqueue(vector.name, vector.version, vector.input, { idempotencyKey: vector.idempotency_key }), 'run-1');
  assert.deepEqual(command, vector);
});

test('workflow lease loss aborts a cooperative TypeScript step', async () => {
  let observedSignal;
  const worker = new WorkflowWorker([{ name: 'wait', version: 'v1', steps: [(_input, _previous, signal) => {
    observedSignal = signal;
    return new Promise((resolve) => signal.addEventListener('abort', () => resolve({ cancelled: true }), { once: true }));
  }] }], { leaseSeconds: 0.3 });
  worker.command = async (payload) => {
    if (payload.action === 'claim') return { claimed: true, run: { id: 'r1', name: 'wait', version: 'v1', step: 0, attempts: 1, input: null, outputs: [], lease_token: 'l1' } };
    if (payload.action === 'heartbeat') throw new Error('workflow lease lost');
    throw new Error(`unexpected ${payload.action}`);
  };
  await assert.rejects(worker.runOnce(), /workflow lease heartbeat failed/);
  assert.equal(observedSignal.aborted, true);
});

test('thread persists bounded conversation history', async () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-memory-'));
  try {
    const agent = new Agent({ model: 'local', instructions: 'Remember context.' });
    const seen = [];
    agent.runWithHistory = async (input, history) => {
      seen.push({ input, history: [...history] });
      return { output: `answer:${input}`, traceId: `trace-${seen.length}`, steps: 1, usage: { inputTokens: 0, outputTokens: 0 } };
    };
    const thread = agent.thread('customer-1', { memory: new FileMemoryStore(directory), maxMessages: 4 });
    await thread.run('first');
    await thread.run('second');
    assert.deepEqual(seen[1].history, [
      { role: 'user', content: 'first' },
      { role: 'assistant', content: 'answer:first' },
    ]);
    assert.equal(new FileMemoryStore(directory).load('customer-1').length, 4);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('thread resumes a checkpoint and commits the recovered answer', async () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-resume-memory-'));
  try {
    const agent = new Agent({ model: 'local', instructions: 'Resume safely.' });
    let request;
    agent.runWithHistory = async (input, history, options, runtime) => {
      request = { input, history, runtime };
      return { output: 'recovered', traceId: 'run-123', steps: 3, usage: { inputTokens: 4, outputTokens: 2 } };
    };
    const memory = new FileMemoryStore(directory);
    const thread = agent.thread('customer-resume', { memory });
    const result = await thread.resume('run-123', 'original question');
    assert.equal(result.traceId, 'run-123');
    assert.equal(request.runtime.resumeRunId, 'run-123');
    assert.equal(request.runtime.threadId, 'customer-resume');
    assert.deepEqual(memory.load('customer-resume'), [
      { role: 'user', content: 'original question' },
      { role: 'assistant', content: 'recovered' },
    ]);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('agent resume forwards the checkpoint ID to the Engine', async () => {
  const agent = new Agent({ model: 'local', instructions: 'Resume.' });
  let runtime;
  agent.runWithHistory = async (_input, _history, _options, settings) => {
    runtime = settings;
    return { output: 'ok', traceId: 'run-456', steps: 2, usage: { inputTokens: 1, outputTokens: 1 } };
  };
  const result = await agent.resume('run-456');
  assert.equal(runtime.resumeRunId, 'run-456');
  assert.equal(result.traceId, 'run-456');
});

test('subagent tool forwards bounded depth and reports child usage', async () => {
  const child = new Agent({ model: 'local', instructions: 'Research.' });
  child.runWithHistory = async (input, history, options, runtime) => {
    assert.equal(input, 'find facts');
    assert.deepEqual(runtime, {
      delegationDepth: 1, maxDelegationDepth: 1, maxSteps: 3, maxOutputTokens: 10,
    });
    return { output: { fact: '42' }, traceId: 'child-trace', steps: 2, usage: { inputTokens: 4, outputTokens: 2 } };
  };
  const delegated = subagentTool('research', 'Research facts.', child);
  assert.throws(() => new Agent({ model: 'local', instructions: 'Delegate.', tools: [delegated] }), /maxDelegationDepth/);
  const parent = new Agent({ model: 'local', instructions: 'Delegate.', tools: [delegated], maxDelegationDepth: 1 });
  const lines = [];
  const process = { stdin: { write: (line, callback) => { lines.push(line); callback?.(); } } };
  await parent.answerTool(process, {
    type: 'tool.call', tool: 'research', call_id: 'call-1', arguments: { input: 'find facts' },
    delegation_depth: 1, max_delegation_depth: 1, remaining_steps: 3, remaining_output_tokens: 10,
  }, new Map([['research', delegated]]));
  const response = JSON.parse(lines[0]);
  assert.equal(response.delegated, true);
  assert.equal(response.steps, 2);
  assert.equal(response.usage.output_tokens, 2);
});

test('MCP adapters discover tools and expose resources and prompts', async () => {
  const client = {
    async listTools() {
      return { tools: [{
        name: 'lookup', description: 'Look up a record.',
        inputSchema: { type: 'object', properties: { id: { type: 'integer' } }, required: ['id'] },
      }] };
    },
    async callTool({ name, arguments: args }) {
      return { content: [{ type: 'text', text: JSON.stringify({ name, id: args.id }) }] };
    },
    async readResource({ uri }) {
      return { contents: [{ uri, text: 'resource data' }] };
    },
    async getPrompt({ name }) {
      return { messages: [{ role: 'user', content: { type: 'text', text: name } }] };
    },
  };
  const available = await toolsFromMCP(client);
  const args = available[0].input.parse({ id: 7 });
  assert.deepEqual(await available[0].execute(args), { name: 'lookup', id: 7 });
  assert.equal(await readMCPResource(client, 'file://guide'), 'resource data');
  assert.equal((await getMCPprompt(client, 'summarize'))[0].role, 'user');
});

test('Agent Skills load metadata progressively and confine references', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-skills-'));
  try {
    const skillDirectory = join(directory, 'summarize');
    mkdirSync(join(skillDirectory, 'references'), { recursive: true });
    writeFileSync(join(skillDirectory, 'SKILL.md'), '---\nname: summarize\ndescription: Summarize reports.\n---\nUse concise bullets.\n');
    writeFileSync(join(skillDirectory, 'references', 'style.md'), 'Keep the language direct.');
    const skills = loadSkills(directory);
    const agent = new Agent({ model: 'local', instructions: 'Help.', skills });
    assert.match(agent.config.instructions, /summarize: Summarize reports/);
    assert.equal(skills[0].readResource('references/style.md'), 'Keep the language direct.');
    assert.throws(() => skills[0].readResource('../../outside.txt'), /inside its skill directory/);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('Agent Skills accept spec fixture with optional YAML metadata', () => {
  const directory = join(dirname(fileURLToPath(import.meta.url)), '../../../testdata/agent-skills');
  const skills = loadSkills(directory);
  assert.equal(skills.length, 2);
  const byName = new Map(skills.map((skill) => [skill.name, skill]));
  assert.match(byName.get('pdf-processing').description, /Use when working with PDF documents/);
  assert.equal(byName.get('literal-description').description, 'Preserve the first instruction sentence.\nKeep the second sentence on its own line.');
  assert.match(byName.get('pdf-processing').readResource('references/REFERENCE.md'), /searchable/);
});

test('Agent Skills accept quoted descriptions and CRLF frontmatter', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-skill-crlf-'));
  try {
    const skillDirectory = join(directory, 'quoted-description');
    mkdirSync(skillDirectory);
    writeFileSync(join(skillDirectory, 'SKILL.md'), Buffer.from('---\r\nname: quoted-description\r\ndescription: "Keep # inside the quoted value" # trailing comment\r\nmetadata:\r\n  author: fixture\r\n---\r\nInstructions.\r\n'));
    const skills = loadSkills(directory);
    assert.equal(skills.length, 1);
    assert.equal(skills[0].description, 'Keep # inside the quoted value');
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('retriever helper bounds result count', async () => {
  const calls = [];
  const search = retrieverTool(async (query, limit) => {
    calls.push([query, limit]);
    return [{ text: 'relevant passage' }];
  }, { topK: 3 });
  assert.deepEqual(await search.execute(search.input.parse({ query: 'budget' })), [{ text: 'relevant passage' }]);
  assert.deepEqual(calls, [['budget', 3]]);
});

test('file vector store persists records and ranks by cosine similarity', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-vectors-'));
  try {
    const path = join(directory, 'vectors', 'index.json');
    const store = new FileVectorStore(path);
    store.upsert([
      { id: 'guide', text: 'Closest guide', vector: [0.9, 0.1], metadata: { kind: 'guide' } },
      { id: 'other', text: 'Other direction', vector: [0, 1] },
    ]);
    const result = new FileVectorStore(path).search([1, 0], 1);
    assert.equal(result[0].id, 'guide');
    assert.deepEqual(result[0].metadata, { kind: 'guide' });
    store.delete(['guide']);
    assert.equal(new FileVectorStore(path).search([1, 0], 1)[0].id, 'other');
    assert.throws(() => store.upsert([{ id: 'bad', text: 'Bad dimension', vector: [1, 2, 3] }]));
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('file vector store can delete from an empty index and reopen it', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-vectors-'));
  try {
    const path = join(directory, 'index.json');
    const store = new FileVectorStore(path);
    store.upsert([{ id: 'one', text: 'one', vector: [1, 0] }]);
    store.delete(['one']);
    const reopened = new FileVectorStore(path);
    assert.deepEqual(reopened.search([1, 0]), []);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('file vector store filters metadata before ranking results', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-vectors-'));
  try {
    const store = new FileVectorStore(join(directory, 'index.json'));
    store.upsert([
      { id: 'other', text: 'other tenant', vector: [1, 0], metadata: { tenant: 'other' } },
      { id: 'target', text: 'target tenant', vector: [0.8, 0.2], metadata: { tenant: 'target', active: true } },
    ]);
    assert.deepEqual(store.search([1, 0], 5, { tenant: 'target', active: true }).map(({ id }) => id), ['target']);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('vector retriever embeds the query and searches the built-in store', async () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-vectors-'));
  try {
    const store = new FileVectorStore(join(directory, 'index.json'));
    store.upsert([{ id: 'one', text: 'matching text', vector: [1, 0] }]);
    const retriever = vectorRetrieverTool(store, async () => [1, 0], { topK: 1 });
    assert.equal((await retriever.execute({ query: 'match' }))[0].id, 'one');
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});

test('WASM tool loads a module and applies sandbox resource limits', () => {
  const directory = mkdtempSync(join(tmpdir(), 'tel-wasm-'));
  try {
    const modulePath = join(directory, 'echo.wasm');
    writeFileSync(modulePath, Buffer.from([0, 97, 115, 109, 1, 0, 0, 0]));
    const sandboxed = wasmTool({
      name: 'echo', description: 'Echo JSON input', input: z.object({ value: z.string() }),
      modulePath, timeout: 2, memoryPages: 4,
    });
    assert.deepEqual(sandboxed.sandboxConfig, {
      timeout_millis: 2000, memory_pages: 4, max_input_bytes: 1048576, max_output_bytes: 1048576,
    });
    assert.equal(Buffer.from(sandboxed.sandboxModule).toString('base64'), 'AGFzbQEAAAA=');
    assert.throws(() => wasmTool({
      name: 'bad', description: 'bad', input: z.object({}), modulePath, memoryPages: 1025,
    }), /memoryPages/);
  } finally {
    rmSync(directory, { recursive: true, force: true });
  }
});
