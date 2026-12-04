import assert from 'node:assert/strict';
import { test } from 'node:test';
import { Agent, FileMemoryStore, Provider, getMCPprompt, loadSkills, readMCPResource, retrieverTool, subagentTool, tool, toolsFromMCP } from '../dist/index.js';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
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

test('retriever helper bounds result count', async () => {
  const calls = [];
  const search = retrieverTool(async (query, limit) => {
    calls.push([query, limit]);
    return [{ text: 'relevant passage' }];
  }, { topK: 3 });
  assert.deepEqual(await search.execute(search.input.parse({ query: 'budget' })), [{ text: 'relevant passage' }]);
  assert.deepEqual(calls, [['budget', 3]]);
});
