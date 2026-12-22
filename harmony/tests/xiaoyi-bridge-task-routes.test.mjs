import test from 'node:test';
import assert from 'node:assert/strict';
import http from 'node:http';
import { PersonaHubClient, isLegacyTodoRouteAbsent } from '../scripts/xiaoyi-openclaw-bridge.mjs';

function mockHub(handler) {
  const requests = [];
  const server = http.createServer((req, res) => {
    let body = '';
    req.on('data', chunk => { body += chunk; });
    req.on('end', () => {
      requests.push({ method: req.method, url: req.url, body, headers: req.headers });
      handler(req, res, body);
    });
  });
  return {
    requests,
    async listen() {
      await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
      return `http://127.0.0.1:${server.address().port}`;
    },
    async close() { await new Promise(resolve => server.close(resolve)); }
  };
}

test('isLegacyTodoRouteAbsent accepts only verifiable pre-handler absence', () => {
  assert.equal(isLegacyTodoRouteAbsent({ status: 404, body: JSON.stringify({ code: 'not_found', error: 'Not Found' }) }), true);
  assert.equal(isLegacyTodoRouteAbsent({ status: 404, body: '404 page not found\n' }), true);
  assert.equal(isLegacyTodoRouteAbsent({ status: 409, code: 'tasks_contracts_unavailable' }), true);
  // Handler business 404 with the generic code but a domain sentence must never permit a write retry.
  assert.equal(isLegacyTodoRouteAbsent({ status: 404, body: JSON.stringify({ code: 'not_found', error: 'todo not found' }) }), false);
  assert.equal(isLegacyTodoRouteAbsent({ status: 404, body: JSON.stringify({ code: 'task_not_found', error: 'task not found' }) }), false);
  assert.equal(isLegacyTodoRouteAbsent({ status: 403, body: JSON.stringify({ code: 'forbidden' }) }), false);
  assert.equal(isLegacyTodoRouteAbsent({ status: 409, code: 'todo_close_active' }), false);
});

test('addTodo posts the personal-todos module first and decodes the item envelope (H1)', async () => {
  const hub = mockHub((req, res) => {
    if (req.url === '/api/v1/modules/personal-todos/items' && req.method === 'POST') {
      res.end(JSON.stringify({ item: { id: 'p-1', title: 'Write report' } }));
    } else {
      res.statusCode = 404; res.end('{}');
    }
  });
  const url = await hub.listen();
  try {
    const client = new PersonaHubClient({ hubUrl: url, hubToken: 't', manager: 'work' });
    const text = await client.addTodo('Write report');
    assert.equal(text, 'To-do saved: Write report');
    assert.equal(hub.requests.length, 1);
    assert.equal(hub.requests[0].url, '/api/v1/modules/personal-todos/items');
    assert.ok(hub.requests[0].body.includes('Write report'));
  } finally { await hub.close(); }
});

test('addTodo retries /todos once on a generic personal-module route absence (N-1 hub)', async () => {
  const hub = mockHub((req, res) => {
    if (req.url === '/api/v1/modules/personal-todos/items') {
      res.statusCode = 404;
      res.end(JSON.stringify({ code: 'not_found', error: 'Not Found' }));
      return;
    }
    if (req.url === '/api/v1/todos') {
      res.end(JSON.stringify({ todo: { id: 't-2', title: 'Legacy' } }));
      return;
    }
    res.statusCode = 404; res.end('{}');
  });
  const url = await hub.listen();
  try {
    const client = new PersonaHubClient({ hubUrl: url, hubToken: 't' });
    assert.equal(await client.addTodo('Legacy'), 'To-do saved: Legacy');
    assert.deepEqual(hub.requests.map(r => r.url), ['/api/v1/modules/personal-todos/items', '/api/v1/todos']);
    assert.equal(hub.requests[0].headers['x-persona-op-id'], hub.requests[1].headers['x-persona-op-id']);
  } finally { await hub.close(); }
});

test('addTodo never replays a write after a handler business 404', async () => {
  const hub = mockHub((req, res) => {
    res.statusCode = 404;
    res.end(JSON.stringify({ code: 'not_found', error: 'todo not found' }));
  });
  const url = await hub.listen();
  try {
    const client = new PersonaHubClient({ hubUrl: url, hubToken: 't' });
    await assert.rejects(client.addTodo('Dup?'), /Hub HTTP 404/);
    assert.equal(hub.requests.length, 1);
    assert.equal(hub.requests[0].url, '/api/v1/modules/personal-todos/items');
  } finally { await hub.close(); }
});

test('isLegacyTodoRouteAbsent applies the strict 405 router signature across languages', () => {
  assert.equal(isLegacyTodoRouteAbsent({ status: 405, code: 'http_error', body: 'Method Not Allowed\n' }), true);
  for (const error of [
    'Method Not Allowed',
    'This operation is not supported.',
    '当前操作不受支持。',
    'この操作はサポートされていません。'
  ]) {
    assert.equal(
      isLegacyTodoRouteAbsent({ status: 405, code: 'method_not_allowed', body: JSON.stringify({ code: 'method_not_allowed', error }) }),
      true,
      error
    );
    assert.equal(
      isLegacyTodoRouteAbsent({ status: 405, code: 'http_error', body: JSON.stringify({ error }) }),
      true,
      error
    );
  }
  // Bare code alone, or a handler custom sentence, must not permit replay.
  assert.equal(isLegacyTodoRouteAbsent({ status: 405, code: 'method_not_allowed', body: '' }), false);
  assert.equal(
    isLegacyTodoRouteAbsent({ status: 405, code: 'method_not_allowed', body: JSON.stringify({ code: 'method_not_allowed', error: 'custom handler refusal' }) }),
    false
  );
});

test('addTodo retries /todos on the strict 405 wildcard signature from the module route once', async () => {
  const cases = [
    { status: 405, body: 'Method Not Allowed\n' },
    { status: 405, body: JSON.stringify({ code: 'method_not_allowed', error: 'This operation is not supported.' }) },
    { status: 405, body: JSON.stringify({ code: 'method_not_allowed', error: '当前操作不受支持。' }) },
    { status: 405, body: JSON.stringify({ code: 'method_not_allowed', error: 'この操作はサポートされていません。' }) }
  ];
  for (const first of cases) {
    const hub = mockHub((req, res) => {
      if (req.url === '/api/v1/modules/personal-todos/items' && req.method === 'POST') {
        res.statusCode = first.status; res.end(first.body); return;
      }
      if (req.url === '/api/v1/todos' && req.method === 'POST') {
        res.end(JSON.stringify({ todo: { id: 't-4', title: 'Fallback' } })); return;
      }
      res.statusCode = 404; res.end('{}');
    });
    const url = await hub.listen();
    try {
      const client = new PersonaHubClient({ hubUrl: url, hubToken: 't' });
      assert.equal(await client.addTodo('Fallback'), 'To-do saved: Fallback');
      assert.deepEqual(hub.requests.map(r => r.url), ['/api/v1/modules/personal-todos/items', '/api/v1/todos']);
    } finally { await hub.close(); }
  }
});

test('addTodo does not retry on a handler custom 405', async () => {
  const hub = mockHub((req, res) => {
    res.statusCode = 405;
    res.end(JSON.stringify({ code: 'method_not_allowed', error: 'custom handler refusal' }));
  });
  const url = await hub.listen();
  try {
    const client = new PersonaHubClient({ hubUrl: url, hubToken: 't' });
    await assert.rejects(client.addTodo('X'), /Hub HTTP 405/);
    assert.equal(hub.requests.length, 1);
  } finally { await hub.close(); }
});
