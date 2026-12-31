// Deterministic in-file top-level test sharding for large node:test files (such as
// integrations/antigravity/test/queue-handoff.test.js) so one monolithic file cannot dominate a CI shard's
// wall-clock critical path.
//
// Activated via `node --import <this-file> --test ...` with:
//   PERSONA_NODE_TEST_SPLIT_FILE=<basename>   (e.g. queue-handoff.test.js)
//   PERSONA_NODE_TEST_SPLIT_SHARD=<idx>/<n>   (1-based, e.g. 1/2 or 2/2)
//
// When unset, the hook is a no-op. Every top-level `test`/`it`/`describe`/`suite` call in the target file is
// assigned deterministically in declaration order (`(counter++ % total) + 1 === index`), so the union across
// shards 1..n executes 100% of top-level tests (and all their subtests) with zero overlap or omission.
import { registerHooks } from 'node:module'
import { basename } from 'node:path'
import { fileURLToPath } from 'node:url'

const targetFile = (process.env.PERSONA_NODE_TEST_SPLIT_FILE || '').trim()
const shardSpec = (process.env.PERSONA_NODE_TEST_SPLIT_SHARD || '').trim()

if (targetFile && shardSpec) {
  const match = /^(\d+)\/(\d+)$/.exec(shardSpec)
  if (!match) {
    throw new Error(`Invalid PERSONA_NODE_TEST_SPLIT_SHARD=${shardSpec}; expected <index>/<total>`)
  }
  const shardIndex = Number(match[1])
  const shardTotal = Number(match[2])
  if (shardTotal < 1 || shardIndex < 1 || shardIndex > shardTotal) {
    throw new Error(`Invalid PERSONA_NODE_TEST_SPLIT_SHARD=${shardSpec}; index must be within 1..${shardTotal}`)
  }

  const wrapperUrl = 'persona-node-test-shard:node-test'
  registerHooks({
    resolve(specifier, context, nextResolve) {
      if (
        (specifier === 'node:test' || specifier === 'test') &&
        context.parentURL &&
        context.parentURL.startsWith('file:') &&
        basename(fileURLToPath(context.parentURL)) === targetFile
      ) {
        return { shortCircuit: true, url: wrapperUrl }
      }
      return nextResolve(specifier, context)
    },
    load(url, context, nextLoad) {
      if (url === wrapperUrl) {
        return {
          shortCircuit: true,
          format: 'module',
          source: `
import * as nt from 'node:test';
let __counter = 0;
const __index = ${shardIndex};
const __total = ${shardTotal};
function __wrap(fn) {
  const wrapped = function (...args) {
    const slot = (__counter++ % __total) + 1;
    if (slot !== __index) return Promise.resolve();
    return fn.apply(this, args);
  };
  return Object.assign(wrapped, fn);
}
export const test = __wrap(nt.test);
export const it = __wrap(nt.it);
export const describe = __wrap(nt.describe);
export const suite = __wrap(nt.suite);
export const before = nt.before;
export const after = nt.after;
export const beforeEach = nt.beforeEach;
export const afterEach = nt.afterEach;
export const mock = nt.mock;
export const snapshot = nt.snapshot;
export default test;
`,
        }
      }
      return nextLoad(url, context)
    },
  })
}
