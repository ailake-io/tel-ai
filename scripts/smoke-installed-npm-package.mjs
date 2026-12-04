import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { createServer } from 'node:http';
import { mkdtempSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { pathToFileURL } from 'node:url';

const packageDirectory = process.argv[2];
if (!packageDirectory) throw new Error('usage: smoke-installed-npm-package.mjs <directory-with-tgz>');
const tarballs = (await import('node:fs')).readdirSync(packageDirectory)
  .filter((name) => name.endsWith('.tgz'))
  .map((name) => resolve(packageDirectory, name));
assert.equal(tarballs.length, 1, `expected one npm tarball, found ${tarballs.length}`);

const installDirectory = mkdtempSync(join(tmpdir(), 'tel-npm-package-smoke-'));
try {
  const npm = process.platform === 'win32' ? 'npm.cmd' : 'npm';
  const install = spawnSync(npm, ['install', '--prefix', installDirectory, '--no-audit', '--no-fund', tarballs[0]], {
    encoding: 'utf8',
    shell: process.platform === 'win32',
  });
  if (install.status !== 0) throw new Error(`npm install failed:\n${install.stdout}\n${install.stderr}`);

  delete process.env.TEL_BIN;
  const { Agent, Provider } = await import(pathToFileURL(join(installDirectory, 'node_modules', '@tel-ai', 'sdk', 'dist', 'index.js')).href);
  const server = createServer(async (request, response) => {
    if (request.method !== 'POST' || request.url !== '/v1/chat/completions') {
      response.writeHead(404).end();
      return;
    }
    let body = '';
    for await (const chunk of request) body += chunk;
    const model = JSON.parse(body).model;
    if (model !== 'packaged-npm-smoke') {
      response.writeHead(400).end('unexpected model');
      return;
    }
    const payload = JSON.stringify({
      choices: [{ message: { role: 'assistant', content: 'npm-engine-ok' }, finish_reason: 'stop' }],
      usage: { prompt_tokens: 2, completion_tokens: 3 },
    });
    response.writeHead(200, { 'content-type': 'application/json', 'content-length': Buffer.byteLength(payload) }).end(payload);
  });
  await new Promise((resolveListen, reject) => {
    server.once('error', reject);
    server.listen(0, '127.0.0.1', resolveListen);
  });
  try {
    const address = server.address();
    const agent = new Agent({
      model: 'packaged-npm-smoke',
      instructions: 'Return a short answer.',
      provider: Provider.openAICompatible({ baseURL: `http://127.0.0.1:${address.port}/v1` }),
      maxSteps: 1,
      maxOutputTokens: 16,
    });
    const result = await agent.run('smoke');
    assert.equal(result.output, 'npm-engine-ok');
    process.stdout.write(`npm SDK and bundled Engine passed (${result.output})\n`);
  } finally {
    server.close();
  }
} finally {
  rmSync(installDirectory, { recursive: true, force: true });
}
