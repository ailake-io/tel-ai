// End-to-end durable approval against a real Engine binary (set TEL_BIN).
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { z } from 'zod';
import { Agent, Provider, requireApproval, subagentTool, tool } from '../dist/index.js';

const skip = !process.env.TEL_BIN;
const scripts = {};

async function withServer(fn) {
  const server = createServer((request, response) => {
    let body = '';
    request.on('data', (chunk) => { body += chunk; });
    request.on('end', () => {
      const reply = scripts[JSON.parse(body).model].shift();
      const message = Array.isArray(reply)
        ? { role: 'assistant', content: '', tool_calls: [{ id: `call-${reply[0]}`, type: 'function', function: { name: reply[0], arguments: JSON.stringify(reply[1]) } }] }
        : { role: 'assistant', content: reply };
      response.setHeader('Content-Type', 'application/json');
      response.end(JSON.stringify({ choices: [{ message, finish_reason: 'stop' }], usage: { prompt_tokens: 1, completion_tokens: 1 } }));
    });
  });
  await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  const traces = mkdtempSync(join(tmpdir(), 'tel-approval-'));
  const previous = process.env.TEL_TRACE_DIR;
  process.env.TEL_TRACE_DIR = traces;
  try {
    await fn(Provider.openAICompatible({ baseURL: `http://127.0.0.1:${server.address().port}/v1`, capabilities: { streaming: false, toolCalling: true, structuredOutput: true } }));
  } finally {
    if (previous === undefined) delete process.env.TEL_TRACE_DIR; else process.env.TEL_TRACE_DIR = previous;
    rmSync(traces, { recursive: true, force: true });
    server.close();
  }
}

function payTool(paid) {
  return requireApproval(tool({
    name: 'pay', description: 'Pay.', input: z.object({ amount: z.number() }),
    execute: ({ amount }) => { paid.push(amount); return { ok: true }; },
  }));
}

test('pending approval pauses, then approve and resume runs the tool once', { skip }, async () => {
  await withServer(async (provider) => {
    scripts.leaf = [['pay', { amount: 5 }], 'paid'];
    const paid = [];
    const agent = new Agent({ model: 'leaf', instructions: 'Pay.', provider, tools: [payTool(paid)], approveTool: () => 'pending' });
    const paused = await agent.run('pay 5');
    assert.equal(paused.stopReason, 'awaiting_approval');
    assert.equal(paused.partial, true);
    const [pending] = paused.pendingApprovals;
    assert.equal(pending.run_id, paused.traceId);
    assert.equal((await agent.resume(paused.traceId)).stopReason, 'awaiting_approval');
    await agent.approve(pending.run_id, pending.call_id);
    await assert.rejects(agent.approve(pending.run_id, pending.call_id));
    const final = await agent.resume(paused.traceId);
    assert.equal(final.output, 'paid');
    assert.deepEqual(paid, [5]);
  });
});

test('pending approval inside a subagent pauses the parent', { skip }, async () => {
  await withServer(async (provider) => {
    scripts.leaf = [['pay', { amount: 7 }], 'paid'];
    scripts.parent = [['child', { input: 'pay 7' }], 'all done'];
    const paid = [];
    const child = new Agent({ model: 'leaf', instructions: 'Pay.', provider, tools: [payTool(paid)], approveTool: () => 'pending' });
    const parent = new Agent({ model: 'parent', instructions: 'Delegate.', provider, maxDelegationDepth: 1, tools: [subagentTool('child', 'Pays.', child)] });
    const paused = await parent.run('go');
    assert.equal(paused.stopReason, 'awaiting_approval');
    const [pending] = paused.pendingApprovals;
    assert.notEqual(pending.run_id, paused.traceId);
    await child.approve(pending.run_id, pending.call_id);
    const final = await parent.resume(paused.traceId);
    assert.equal(final.output, 'all done');
    assert.deepEqual(paid, [7]);
  });
});
