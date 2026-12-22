import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import test from 'node:test';
import { resolveArkTSImport } from './support/arkts-import.mjs';

const dbs = new Map();

function createFakeRdb(dbName) {
  let db = dbs.get(dbName);
  if (!db) {
    db = new DatabaseSync(':memory:');
    dbs.set(dbName, db);
  }
  return {
    async executeSql(sql, params = []) {
      db.prepare(sql).run(...params);
    },
    async insert(table, values) {
      db.prepare(`INSERT OR REPLACE INTO ${table} (key, value) VALUES (?, ?)`).run(values.key, values.value);
    },
    async querySql(sql, params = []) {
      const rows = db.prepare(sql).all(...params);
      let idx = -1;
      return {
        goToFirstRow() {
          if (rows.length === 0) return false;
          idx = 0;
          return true;
        },
        goToNextRow() {
          if (idx + 1 >= rows.length) return false;
          idx++;
          return true;
        },
        getString(col) {
          const vals = Object.values(rows[idx]);
          return String(vals[col] ?? '');
        },
        close() {}
      };
    },
    async beginTransaction() {
      db.exec('BEGIN');
    },
    async commit() {
      db.exec('COMMIT');
    },
    async rollBack() {
      db.exec('ROLLBACK');
    },
    async close() {}
  };
}

globalThis.__lsDeferredTestGetRdb = async (_ctx, cfg) => createFakeRdb(cfg.name);

registerHooks({
  resolve(specifier, context, next) {
    if (specifier === '@kit.AbilityKit' || specifier === '@kit.ArkData') {
      return { url: 'ls-purge-stub:' + specifier, shortCircuit: true };
    }
    if (context.parentURL?.endsWith('.ets') && specifier.startsWith('.')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url === 'ls-purge-stub:@kit.AbilityKit') {
      return { format: 'module', source: 'export const common = {};', shortCircuit: true };
    }
    if (url === 'ls-purge-stub:@kit.ArkData') {
      return {
        format: 'module',
        source: `export const relationalStore = {
          SecurityLevel: { S3: 3 },
          ConflictResolution: { ON_CONFLICT_REPLACE: 1 },
          getRdbStore: (...args) => globalThis.__lsDeferredTestGetRdb(...args)
        };`,
        shortCircuit: true
      };
    }
    if (url.endsWith('.ets')) {
      const src = readFileSync(new URL(url), 'utf8').replace(/@ObservedV2\s*|@Trace\s+/g, '');
      return { format: 'module', source: stripTypeScriptTypes(src, { mode: 'transform' }), shortCircuit: true };
    }
    return next(url, context);
  }
});

const { LocalStore } = await import('../entry/src/main/ets/platform/LocalStore.ets');

test('LocalStore.purgeHub called before open() deletes pre-unpair SQLite rows when opened, even after allowHub()', async (t) => {
  const dbName = 'deferred_purge_test.db';
  t.after(() => {
    const db = dbs.get(dbName);
    if (db) {
      db.close();
      dbs.delete(dbName);
    }
  });

  const hubASnap = 'snapshot:["hub-a","default"]';
  const hubADraft = 'draft:["[\\"hub-a\\",\\"default\\"]","m1","s1"]';
  const hubBSnap = 'snapshot:["hub-b","default"]';

  // Seed persisted data for Hub A and Hub B, then close the DB (e.g. cold restart or background teardown).
  const store1 = new LocalStore(dbName, true);
  await store1.open({});
  await store1.put(hubASnap, '{"sessions":["secret-a"]}');
  await store1.put(hubADraft, '{"text":"unsent secret draft"}');
  await store1.put(hubBSnap, '{"sessions":["keep-b"]}');
  await store1.close();

  // Forget Hub A on an unopened LocalStore instance, then re-pair Hub A before opening the DB again.
  const store2 = new LocalStore(dbName, true);
  await store2.purgeHub('hub-a');
  store2.allowHub('hub-a');
  await store2.open({});

  assert.equal(
    await store2.get(hubASnap),
    '',
    'pre-unpair Hub A snapshot must be deleted on open() instead of resurfacing after re-pair'
  );
  assert.equal(
    await store2.get(hubADraft),
    '',
    'pre-unpair Hub A draft must be deleted on open() instead of resurfacing after re-pair'
  );
  assert.equal(
    await store2.get(hubBSnap),
    '{"sessions":["keep-b"]}',
    'unrelated Hub B data must remain intact'
  );

  // Fresh writes after re-pair must succeed cleanly.
  await store2.put(hubASnap, '{"sessions":["fresh-a"]}');
  assert.equal(await store2.get(hubASnap), '{"sessions":["fresh-a"]}');
  await store2.close();
});

test('LocalStore.keys() filters retired hub keys and purgeHub() on an unopened handle sweeps open handles', async (t) => {
  const dbName = 'retired_keys_test.db';
  t.after(() => {
    const db = dbs.get(dbName);
    if (db) {
      db.close();
      dbs.delete(dbName);
    }
  });

  const hubASnap = 'snapshot:["hub-a","default"]';
  const hubBSnap = 'snapshot:["hub-b","default"]';

  const openStore = new LocalStore(dbName, true);
  await openStore.open({});
  await openStore.put(hubASnap, '{"secret":true}');
  await openStore.put(hubBSnap, '{"keep":true}');

  // Another unopened LocalStore handle targeting the same DB requests purgeHub('hub-a').
  const unopenedHandle = new LocalStore(dbName, true);
  await unopenedHandle.purgeHub('hub-a');

  const listedAfterPurge = await openStore.keys();
  assert.deepEqual(
    listedAfterPurge,
    [hubBSnap],
    'keys() must not expose retired Hub A keys after purgeHub()'
  );

  // Even if an external/cross-process write left a row for a retired hub in SQLite, keys() must filter it out.
  dbs.get(dbName).prepare('INSERT OR REPLACE INTO client_state (key, value) VALUES (?, ?)').run(hubASnap, '{"late":true}');
  const listedWithStrayRow = await openStore.keys();
  assert.deepEqual(
    listedWithStrayRow,
    [hubBSnap],
    'keys() must filter out any key belonging to a retired hub'
  );

  await openStore.close();
});
