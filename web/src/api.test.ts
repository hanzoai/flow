import assert from 'node:assert/strict';
import { test } from 'node:test';

import { ApiError, client, init, reason, record, req, send, type Deps } from './api.ts';

type Call = { url: string; init: RequestInit };

function fake(status: number, body: unknown, calls: Call[] = []): Deps & { refused: number } {
  const deps = {
    refused: 0,
    token: async () => 'tok',
    // A plain function: it fails the way a browser fetch does when called as a method.
    fetch: function (this: unknown, url: string, i: RequestInit) {
      if (this !== undefined) throw new TypeError('Illegal invocation');
      calls.push({ url, init: i });
      const text = typeof body === 'string' ? body : JSON.stringify(body);
      return Promise.resolve(new Response(status === 204 ? null : text, { status }));
    },
    unauthorized: () => {
      deps.refused++;
    },
  };
  return deps;
}

test('req shapes paths, queries and bodies', () => {
  assert.deepEqual(req.list(), { method: 'GET', path: '/v1/flow/workflows?page=1&size=50' });
  assert.deepEqual(req.list(3, 10), { method: 'GET', path: '/v1/flow/workflows?page=3&size=10' });
  assert.deepEqual(req.create('Triage'), { method: 'POST', path: '/v1/flow/workflows', body: { name: 'Triage' } });
  assert.deepEqual(req.create('Triage', 'Sort mail'), {
    method: 'POST',
    path: '/v1/flow/workflows',
    body: { name: 'Triage', description: 'Sort mail' },
  });
  assert.deepEqual(req.get('wf_ab'), { method: 'GET', path: '/v1/flow/workflows/wf_ab' });
  assert.deepEqual(req.update('wf_ab', { locked: true }), {
    method: 'PATCH',
    path: '/v1/flow/workflows/wf_ab',
    body: { locked: true },
  });
  assert.deepEqual(req.remove('wf/../x'), { method: 'DELETE', path: '/v1/flow/workflows/wf%2F..%2Fx' });
  assert.deepEqual(req.run('wf_ab', 'hello', 'k1'), {
    method: 'POST',
    path: '/v1/flow/runs',
    body: { workflow: 'wf_ab', input: 'hello' },
    key: 'k1',
  });
  assert.deepEqual(req.runs('wf_ab'), { method: 'GET', path: '/v1/flow/runs?workflow=wf_ab' });
});

test('init sends the bearer, JSON only with a body, and the idempotency key', () => {
  assert.deepEqual(init(req.get('wf_a'), 't'), {
    method: 'GET',
    headers: { Accept: 'application/json', Authorization: 'Bearer t' },
    body: undefined,
  });
  assert.deepEqual(init(req.run('wf_a', 'hi', 'k'), 't'), {
    method: 'POST',
    headers: {
      Accept: 'application/json',
      Authorization: 'Bearer t',
      'Content-Type': 'application/json',
      'Idempotency-Key': 'k',
    },
    body: '{"workflow":"wf_a","input":"hi"}',
  });
});

test('send calls fetch bare and returns the parsed body', async () => {
  const calls: Call[] = [];
  const page = { items: [], total: 0, page: 1, size: 50, pages: 0 };
  const out = await send(req.list(), fake(200, page, calls));
  assert.deepEqual(out, page);
  assert.equal(calls[0].url, 'https://api.hanzo.ai/v1/flow/workflows?page=1&size=50');
});

test('a 401 reports the refusal and throws', async () => {
  const deps = fake(401, { error: 'invalid token' });
  await assert.rejects(send(req.list(), deps), (e: unknown) => e instanceof ApiError && e.status === 401);
  assert.equal(deps.refused, 1);
});

test('no token means signed out, without a request', async () => {
  const calls: Call[] = [];
  const deps = { ...fake(200, {}, calls), token: async () => null };
  await assert.rejects(send(req.list(), deps), /Signed out/);
  assert.equal(calls.length, 0);
});

test('an error states the body reason, else the status', async () => {
  await assert.rejects(send(req.get('x'), fake(409, { error: 'workflow is locked' })), /workflow is locked/);
  await assert.rejects(send(req.get('x'), fake(400, { error: { message: 'empty graph' } })), /empty graph/);
  await assert.rejects(send(req.get('x'), fake(502, '<html>bad gateway</html>')), /^ApiError: 502/);
  assert.equal(reason({ detail: 'nope' }), 'nope');
  assert.equal(reason(null), null);
});

test('client.run fills missing step and output lists', async () => {
  const flow = client(fake(200, { run_id: 'r1', status: 'completed' }));
  const run = await flow.run('wf_a', 'hi', 'k');
  assert.deepEqual(run.steps, []);
  assert.deepEqual(run.outputs, []);
});

test('client.runs maps records whichever spelling they use', async () => {
  const flow = client(
    fake(200, {
      engine: 'native',
      schema: 'hanzo.flow/v1',
      runs: [
        { run_id: 'r1', status: 'completed', startedAt: '2026-12-13T10:00:00Z', totalLatencyMs: 42, summary: 'ok' },
        { id: 'r2', status: 'failed', created_at: 1765620000000, latency_ms: 7 },
      ],
    }),
  );
  assert.deepEqual(await flow.runs('wf_a'), [
    { id: 'r1', status: 'completed', at: Date.parse('2026-12-13T10:00:00Z'), latencyMs: 42, summary: 'ok' },
    { id: 'r2', status: 'failed', at: 1765620000000, latencyMs: 7, summary: '' },
  ]);
  assert.deepEqual(record(null), { id: '', status: '', at: null, latencyMs: null, summary: '' });
});
