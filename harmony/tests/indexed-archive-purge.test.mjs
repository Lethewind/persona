import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { registerHooks, stripTypeScriptTypes } from 'node:module';
import { DatabaseSync } from 'node:sqlite';
import { resolveArkTSImport } from './support/arkts-import.mjs';

registerHooks({
  resolve(specifier, context, next) {
    if (specifier.startsWith('@kit.') || specifier.startsWith('@ohos.')) {
      return { url: 'archive-purge-kit:' + specifier, shortCircuit: true };
    }
    if (specifier.startsWith('.') && context.parentURL?.includes('/entry/src/main/ets/')) {
      return resolveArkTSImport(specifier, context.parentURL);
    }
    return next(specifier, context);
  },
  load(url, context, next) {
    if (url.startsWith('archive-purge-kit:')) {
      return {
        format: 'module',
        shortCircuit: true,
        source: 'export const relationalStore = { SecurityLevel: { S3: 3 } }; export const common = {};'
      };
    }
    if (url.endsWith('.ets') || url.endsWith('.ts')) {
      const cleaned = readFileSync(new URL(url), 'utf8')
        .replace(/@ObservedV2\s*/g, '')
        .replace(/@Trace\s+/g, '');
      return { format: 'module', shortCircuit: true, source: stripTypeScriptTypes(cleaned, { mode: 'transform' }) };
    }
    return next(url, context);
  }
});

const { IndexedArchiveStore, setIndexedArchiveRdbFactoryForTest } = await import(
  '../entry/src/main/ets/platform/IndexedArchiveStore.ets'
);
const { archiveScopeHubPrefix } = await import(
  '../entry/src/main/ets/core/OfflineArchiveSearch.ts'
);

function countRows(db, table, hubId) {
  const prefix = archiveScopeHubPrefix(hubId);
  return db
    .prepare(`SELECT COUNT(*) AS n FROM ${table} WHERE substr(scope, 1, length(?)) = ?`)
    .get(prefix, prefix).n;
}

function createSqliteAdapter(db, hooks = {}) {
  return {
    async executeSql(sql, bindArgs = []) {
      if (hooks.onExecuteSql) hooks.onExecuteSql(sql, bindArgs);
      if (!bindArgs || bindArgs.length === 0) {
        db.exec(sql);
        return;
      }
      db.prepare(sql).run(...bindArgs);
    },
    async querySql(sql, bindArgs = []) {
      if (hooks.onQuerySql) hooks.onQuerySql(sql, bindArgs);
      const rows = db.prepare(sql).all(...(bindArgs || []));
      let index = -1;
      const valuesAt = (row) => (row ? Object.values(row) : []);
      return {
        goToFirstRow() {
          if (rows.length === 0) return false;
          index = 0;
          return true;
        },
        goToNextRow() {
          if (index + 1 >= rows.length) return false;
          index += 1;
          return true;
        },
        getString(col) {
          const v = valuesAt(rows[index])[col];
          return v === null || v === undefined ? '' : String(v);
        },
        getLong(col) {
          const v = valuesAt(rows[index])[col];
          return typeof v === 'number' ? Math.trunc(v) : Number(v || 0);
        },
        close() {}
      };
    },
    beginTransaction() {
      db.exec('BEGIN IMMEDIATE');
    },
    commit() {
      db.exec('COMMIT');
    },
    rollBack() {
      db.exec('ROLLBACK');
    },
    async close() {}
  };
}

test('IndexedArchiveStore.purgeHub still removes archive_fts rows after a transient FTS5 failure', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  let failNextFtsMatch = false;
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(db, {
    onQuerySql(sql) {
      if (failNextFtsMatch && /archive_fts MATCH/i.test(sql)) {
        failNextFtsMatch = false;
        throw new Error('transient_fts_error');
      }
    }
  }));

  const store = new IndexedArchiveStore('test_fts_purge.db');
  await store.open();
  const secretScope = store.scopeFor('hub-secret', 'mgr');
  const keepScope = store.scopeFor('hub-keep', 'mgr');
  await store.indexConversations(secretScope, [
    { id: 'c1', title: 'Confidential roadmap', summary: 'Top secret token', updatedAt: 1000 }
  ]);
  await store.indexMessages(secretScope, 'c1', [
    { itemId: 'm1', role: 'assistant', seq: 1, body: 'Private deployment credentials', createdAt: 1001 }
  ]);
  await store.indexConversations(keepScope, [
    { id: 'c2', title: 'Public notes', summary: 'Keep this hub', updatedAt: 1002 }
  ]);

  // Trigger a transient FTS5 error during search(), which flips fts5Enabled = false.
  failNextFtsMatch = true;
  const fallbackHits = await store.search(secretScope, 'Confidential');
  assert.equal(fallbackHits.length, 1);
  assert.equal(store.isFts5Available(), false);

  await store.purgeHub('hub-secret');

  assert.equal(countRows(db, 'archive_fts', 'hub-secret'), 0, 'forgotten hub must not leave rows behind in archive_fts');
  assert.equal(countRows(db, 'archive_fts', 'hub-keep'), 1, 'other hubs must remain indexed in archive_fts');
});

test('IndexedArchiveStore.purgeHub called before open() or while open() is in flight purges SQLite rows and advances persisted epoch', async (t) => {
  const db = new DatabaseSync(':memory:');
  t.after(() => {
    setIndexedArchiveRdbFactoryForTest(undefined);
    db.close();
  });

  // Seed persisted data and an existing non-zero persisted epoch for hub-pre and hub-race.
  setIndexedArchiveRdbFactoryForTest(async () => createSqliteAdapter(db));
  const seed = new IndexedArchiveStore('test_preopen_purge.db');
  await seed.open();
  await seed.purgeHub('hub-pre');
  await seed.purgeHub('hub-pre');
  seed.allowHub('hub-pre');
  const preScope = seed.scopeFor('hub-pre', 'mgr');
  const raceScope = seed.scopeFor('hub-race', 'mgr');
  const keepScope = seed.scopeFor('hub-keep', 'mgr');
  await seed.indexConversations(preScope, [
    { id: 'c-pre', title: 'Pre-open secret', summary: 'Must be purged on open', updatedAt: 2000 }
  ]);
  await seed.indexMessages(raceScope, 'c-race', [
    { itemId: 'm-race', role: 'user', seq: 1, body: 'Concurrent open secret', createdAt: 2001 }
  ]);
  await seed.indexKnowledge(keepScope, 'projects', [
    { itemId: 'k-keep', title: 'Keep project', body: 'Stays intact', updatedAt: 2002 }
  ]);
  await seed.close();

  // Simulate app restart with a slow open().
  let releaseOpen;
  const openGate = new Promise((resolve) => { releaseOpen = resolve; });
  setIndexedArchiveRdbFactoryForTest(async () => {
    await openGate;
    return createSqliteAdapter(db);
  });

  const restarted = new IndexedArchiveStore('test_preopen_purge.db');
  // 1. purgeHub before open() starts
  await restarted.purgeHub('hub-pre');
  // 2. open() starts, and purgeHub runs concurrently while open() is in flight
  const opening = restarted.open();
  const concurrentPurge = restarted.purgeHub('hub-race');
  releaseOpen();
  await Promise.all([opening, concurrentPurge]);

  const preEpochRow = db.prepare("SELECT v FROM archive_meta WHERE k = 'epoch:hub-pre'").get();
  const raceEpochRow = db.prepare("SELECT v FROM archive_meta WHERE k = 'epoch:hub-race'").get();

  assert.equal(countRows(db, 'archive_conversations', 'hub-pre'), 0, 'pre-open purged hub conversations must be deleted on open');
  assert.equal(countRows(db, 'archive_fts', 'hub-pre'), 0, 'pre-open purged hub FTS rows must be deleted on open');
  assert.equal(countRows(db, 'archive_messages', 'hub-race'), 0, 'concurrently purged hub messages must be deleted when open finishes');
  assert.equal(countRows(db, 'archive_fts', 'hub-race'), 0, 'concurrently purged hub FTS rows must be deleted when open finishes');
  assert.equal(countRows(db, 'archive_knowledge', 'hub-keep'), 1, 'unrelated hub data must stay intact');
  assert.equal(Number(preEpochRow?.v), 3, 'pre-open purge must advance persisted epoch past 2 to 3');
  assert.equal(Number(raceEpochRow?.v), 1, 'concurrent purge must persist incremented epoch');
});
