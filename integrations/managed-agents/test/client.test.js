import assert from 'node:assert/strict'
import { test } from 'node:test'
import { createClient } from '../lib/client.js'
import { parseConfig } from '../lib/config.js'
import { createSecrets } from '../lib/secrets.js'

test('client replaces case-insensitive profile headers for Accept, Content-Type, and model_headers', async () => {
  const { profiles, problems } = parseConfig({
    profiles: [{
      id: 'lab',
      mode: 'self',
      base_url: 'http://127.0.0.1:9999',
      api_key: 'env:MA_KEY',
      headers: {
        accept: 'text/plain',
        'content-type': 'text/plain',
        'x-user-model-header-openai-key': 'stale-placeholder',
      },
      model_headers: {
        'OpenAI-Key': 'env:BYOK_KEY',
      },
    }],
  })
  assert.deepEqual(problems, [])
  const secrets = createSecrets({ env: { MA_KEY: 'ma-secret', BYOK_KEY: 'byok-secret' } })
  const seen = []
  const client = createClient(profiles[0], secrets, {
    fetch: async (url, init) => {
      seen.push({ url: String(url), headers: init.headers })
      if (String(url).includes('/events/stream')) {
        return new Response(new ReadableStream({ start(c) { c.close() } }), { status: 200 })
      }
      return new Response(JSON.stringify({ data: [] }), { status: 200, headers: { 'Content-Type': 'application/json' } })
    },
  })

  await client.sendEvents('s1', [{ type: 'user.message', content: [{ type: 'text', text: 'hi' }] }])
  const postHeaders = seen[0].headers
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'content-type').length, 1)
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'accept').length, 1)
  assert.equal(Object.keys(postHeaders).filter((k) => k.toLowerCase() === 'x-user-model-header-openai-key').length, 1)
  const postNormalized = new Headers(postHeaders)
  assert.equal(postNormalized.get('content-type'), 'application/json')
  assert.equal(postNormalized.get('accept'), 'application/json')
  assert.equal(postNormalized.get('x-user-model-header-openai-key'), 'byok-secret')

  await client.stream('s1', () => {})
  const streamHeaders = seen[1].headers
  assert.equal(Object.keys(streamHeaders).filter((k) => k.toLowerCase() === 'accept').length, 1)
  assert.equal(new Headers(streamHeaders).get('accept'), 'text/event-stream')
})
