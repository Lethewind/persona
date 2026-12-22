import { common } from '@kit.AbilityKit';
import { relationalStore } from '@kit.ArkData';
import type {
  ArchiveSearchCandidate,
  ArchiveSearchHit,
  ArchiveSearchKind
} from '../core/OfflineArchiveSearch';
import {
  ARCHIVE_DEFAULT_SEARCH_LIMIT,
  ARCHIVE_MAX_CONVERSATIONS_PER_HUB,
  ARCHIVE_MAX_KNOWLEDGE_PER_HUB,
  ARCHIVE_MAX_MESSAGES_PER_HUB,
  archiveScopeHubPrefix,
  buildArchiveScope,
  buildFts5MatchQuery,
  buildLikePatterns,
  parseArchiveScope,
  rankArchiveHits,
  tokenizeArchiveQuery
} from '../core/OfflineArchiveSearch';

export const ARCHIVE_DB_NAME: string = 'persona_archive.db';
const ARCHIVE_EPOCH_META_PREFIX: string = 'epoch:';
const FTS_PROBE_QUERY: string = 'SELECT scope FROM archive_fts WHERE archive_fts MATCH ? LIMIT 1';

export interface ArchiveResultSetLike {
  goToFirstRow(): boolean;
  goToNextRow(): boolean;
  getString(columnIndex: number): string;
  getLong(columnIndex: number): number;
  close(): void;
}

export interface ArchiveRdbLike {
  executeSql(sql: string, bindArgs?: Array<relationalStore.ValueType>): Promise<void>;
  querySql(sql: string, bindArgs?: Array<relationalStore.ValueType>): Promise<ArchiveResultSetLike>;
  beginTransaction(): void | Promise<void>;
  commit(): void | Promise<void>;
  rollBack(): void | Promise<void>;
  close(): Promise<void>;
}

export interface ArchiveConversationInput {
  readonly id: string;
  readonly title: string;
  readonly summary: string;
  readonly updatedAt: number;
}

export interface ArchiveMessageInput {
  readonly itemId: string;
  readonly role: string;
  readonly seq: number;
  readonly body: string;
  readonly createdAt: number;
}

export interface ArchiveKnowledgeInput {
  readonly itemId: string;
  readonly title: string;
  readonly body: string;
  readonly updatedAt: number;
}

export interface ArchiveSearchOptions {
  readonly kinds?: readonly ArchiveSearchKind[];
  readonly limit?: number;
}

interface RawFtsRow {
  readonly scope: string;
  readonly kind: ArchiveSearchKind;
  readonly refId: string;
  readonly chatKey: string;
  readonly title: string;
  readonly body: string;
}

let testRdbFactory: ((dbName: string) => Promise<ArchiveRdbLike>) | undefined = undefined;

export function setIndexedArchiveRdbFactoryForTest(
  factory?: (dbName: string) => Promise<ArchiveRdbLike>
): void {
  testRdbFactory = factory;
}

export class IndexedArchiveStore {
  private readonly name: string;
  private store: ArchiveRdbLike | undefined;
  private writeQueue: Promise<void> = Promise.resolve();
  private fts5Enabled: boolean = false;
  private fts5Probed: boolean = false;
  private retiredHubs: Set<string> = new Set();
  private hubEpochs: Map<string, number> = new Map();
  private pendingPurges: Set<string> = new Set();
  private openPromise: Promise<void> | undefined;

  constructor(name: string = ARCHIVE_DB_NAME) {
    if (!/^[a-zA-Z0-9_-]+\.db$/.test(name) || name.length > 96) {
      throw new Error('invalid_store_name');
    }
    this.name = name;
  }

  isOpen(): boolean {
    return this.store !== undefined;
  }

  isFts5Available(): boolean {
    return this.fts5Enabled;
  }

  allowHub(hubId: string): void {
    const clean = (hubId || '').trim();
    if (!clean) return;
    this.retiredHubs.delete(clean);
  }

  hubEpoch(hubId: string): number {
    const clean = (hubId || '').trim();
    if (!clean) return 0;
    return this.hubEpochs.get(clean) || 0;
  }

  scopeFor(hubId: string, managerId: string, explicitEpoch?: number): string {
    const cleanHub = (hubId || '').trim();
    if (!cleanHub) return '';
    const epoch = explicitEpoch !== undefined ? explicitEpoch : this.hubEpoch(cleanHub);
    return buildArchiveScope(cleanHub, managerId, epoch);
  }

  isScopeCurrent(scope: string): boolean {
    const parsed = parseArchiveScope(scope);
    if (!parsed) return false;
    if (this.retiredHubs.has(parsed.hubId)) return false;
    return parsed.epoch === this.hubEpoch(parsed.hubId);
  }

  private queue<T>(work: () => Promise<T>): Promise<T> {
    const next = this.writeQueue.then(work, work);
    this.writeQueue = next.then(() => {}, () => {});
    return next;
  }

  async open(context?: common.Context): Promise<void> {
    if (this.store) return;
    if (this.openPromise) return this.openPromise;
    this.openPromise = this.openInternal(context);
    try {
      await this.openPromise;
    } finally {
      this.openPromise = undefined;
    }
  }

  private async openInternal(context?: common.Context): Promise<void> {
    let db: ArchiveRdbLike | undefined;
    if (testRdbFactory) {
      db = await testRdbFactory(this.name);
    } else if (context && typeof relationalStore.getRdbStore === 'function') {
      const rdb = await relationalStore.getRdbStore(context, {
        name: this.name,
        securityLevel: relationalStore.SecurityLevel.S3
      });
      db = rdb as Object as ArchiveRdbLike;
    }
    if (!db) return;

    try {
      await db.executeSql('PRAGMA journal_mode=WAL');
    } catch (_) {}

    await db.executeSql(
      'CREATE TABLE IF NOT EXISTS archive_meta (k TEXT PRIMARY KEY, v TEXT NOT NULL)'
    );
    await db.executeSql(
      'CREATE TABLE IF NOT EXISTS archive_conversations (' +
        'scope TEXT NOT NULL, ' +
        'id TEXT NOT NULL, ' +
        'title TEXT NOT NULL, ' +
        'summary TEXT NOT NULL, ' +
        'updated_at INTEGER NOT NULL, ' +
        'PRIMARY KEY(scope, id)' +
      ')'
    );
    await db.executeSql(
      'CREATE TABLE IF NOT EXISTS archive_messages (' +
        'scope TEXT NOT NULL, ' +
        'chat_key TEXT NOT NULL, ' +
        'item_id TEXT NOT NULL, ' +
        'role TEXT NOT NULL, ' +
        'seq INTEGER NOT NULL, ' +
        'body TEXT NOT NULL, ' +
        'created_at INTEGER NOT NULL, ' +
        'PRIMARY KEY(scope, chat_key, item_id)' +
      ')'
    );
    await db.executeSql(
      'CREATE TABLE IF NOT EXISTS archive_knowledge (' +
        'scope TEXT NOT NULL, ' +
        'kind TEXT NOT NULL, ' +
        'item_id TEXT NOT NULL, ' +
        'title TEXT NOT NULL, ' +
        'body TEXT NOT NULL, ' +
        'updated_at INTEGER NOT NULL, ' +
        'PRIMARY KEY(scope, kind, item_id)' +
      ')'
    );
    await db.executeSql(
      'CREATE INDEX IF NOT EXISTS idx_archive_conv_scope_time ON archive_conversations(scope, updated_at)'
    );
    await db.executeSql(
      'CREATE INDEX IF NOT EXISTS idx_archive_msg_scope_time ON archive_messages(scope, created_at, seq)'
    );
    await db.executeSql(
      'CREATE INDEX IF NOT EXISTS idx_archive_know_scope_time ON archive_knowledge(scope, updated_at)'
    );

    const persistedEpochs = await this.loadPersistedEpochs(db);
    this.fts5Enabled = await this.probeFts5(db);
    this.fts5Probed = true;
    await this.flushPendingPurges(db, persistedEpochs);
    this.store = db;
  }

  private async loadPersistedEpochs(db: ArchiveRdbLike): Promise<Map<string, number>> {
    const persisted = new Map<string, number>();
    const rs = await db.querySql(
      'SELECT k, v FROM archive_meta WHERE substr(k, 1, length(?)) = ?',
      [ARCHIVE_EPOCH_META_PREFIX, ARCHIVE_EPOCH_META_PREFIX]
    );
    try {
      while (rs.goToNextRow()) {
        const key = rs.getString(0);
        const val = Number(rs.getString(1));
        const hubId = key.slice(ARCHIVE_EPOCH_META_PREFIX.length);
        if (hubId && Number.isInteger(val) && val >= 0) {
          persisted.set(hubId, val);
          const prev = this.hubEpochs.get(hubId) || 0;
          if (val > prev) this.hubEpochs.set(hubId, val);
        }
      }
    } finally {
      rs.close();
    }
    return persisted;
  }

  private async flushPendingPurges(db: ArchiveRdbLike, persistedEpochs: Map<string, number>): Promise<void> {
    while (this.pendingPurges.size > 0) {
      const batch = Array.from(this.pendingPurges.values());
      for (let i = 0; i < batch.length; i++) {
        const hubId = batch[i];
        this.pendingPurges.delete(hubId);
        const persisted = persistedEpochs.get(hubId) || 0;
        const nextEpoch = Math.max(persisted + 1, this.hubEpoch(hubId));
        this.hubEpochs.set(hubId, nextEpoch);
        try {
          await this.deleteHubRows(db, hubId, nextEpoch);
          persistedEpochs.set(hubId, nextEpoch);
        } catch (err) {
          this.pendingPurges.add(hubId);
          throw err as Error;
        }
      }
    }
  }

  private async probeFts5(db: ArchiveRdbLike): Promise<boolean> {
    try {
      await db.executeSql(
        'CREATE VIRTUAL TABLE IF NOT EXISTS archive_fts USING fts5(' +
          'scope UNINDEXED, ' +
          'kind UNINDEXED, ' +
          'ref_id UNINDEXED, ' +
          'chat_key UNINDEXED, ' +
          'title, ' +
          'body, ' +
          "tokenize='unicode61'" +
        ')'
      );
      const rs = await db.querySql(FTS_PROBE_QUERY, ['persona_fts_probe']);
      rs.close();
      return true;
    } catch (_) {
      return false;
    }
  }

  private async runTransaction(db: ArchiveRdbLike, action: () => Promise<void>): Promise<void> {
    await db.beginTransaction();
    try {
      await action();
      await db.commit();
    } catch (error) {
      try {
        await db.rollBack();
      } catch (_) {}
      throw error as Error;
    }
  }

  private async upsertFtsRow(
    db: ArchiveRdbLike,
    scope: string,
    kind: ArchiveSearchKind,
    refId: string,
    chatKey: string,
    title: string,
    body: string
  ): Promise<void> {
    if (!this.fts5Enabled) return;
    try {
      await db.executeSql(
        'DELETE FROM archive_fts WHERE scope = ? AND kind = ? AND ref_id = ? AND chat_key = ?',
        [scope, kind, refId, chatKey]
      );
      await db.executeSql(
        'INSERT INTO archive_fts(scope, kind, ref_id, chat_key, title, body) VALUES (?, ?, ?, ?, ?, ?)',
        [scope, kind, refId, chatKey, title, body]
      );
    } catch (_) {
      this.fts5Enabled = false;
    }
  }

  private async deleteFtsRow(
    db: ArchiveRdbLike,
    scope: string,
    kind: ArchiveSearchKind,
    refId: string,
    chatKey: string
  ): Promise<void> {
    if (!this.fts5Enabled) return;
    try {
      await db.executeSql(
        'DELETE FROM archive_fts WHERE scope = ? AND kind = ? AND ref_id = ? AND chat_key = ?',
        [scope, kind, refId, chatKey]
      );
    } catch (_) {
      this.fts5Enabled = false;
    }
  }

  private async enforceConversationRetention(db: ArchiveRdbLike, hubId: string): Promise<void> {
    const prefix = archiveScopeHubPrefix(hubId);
    if (!prefix) return;
    const countRs = await db.querySql(
      'SELECT COUNT(*) FROM archive_conversations WHERE substr(scope, 1, length(?)) = ?',
      [prefix, prefix]
    );
    let total = 0;
    try {
      if (countRs.goToFirstRow()) total = countRs.getLong(0);
    } finally {
      countRs.close();
    }
    const excess = total - ARCHIVE_MAX_CONVERSATIONS_PER_HUB;
    if (excess <= 0) return;

    const victimsRs = await db.querySql(
      'SELECT scope, id FROM archive_conversations WHERE substr(scope, 1, length(?)) = ? ORDER BY updated_at ASC LIMIT ?',
      [prefix, prefix, excess]
    );
    const victims: Array<[string, string]> = [];
    try {
      while (victimsRs.goToNextRow()) {
        victims.push([victimsRs.getString(0), victimsRs.getString(1)]);
      }
    } finally {
      victimsRs.close();
    }
    for (let i = 0; i < victims.length; i++) {
      const pair = victims[i];
      await db.executeSql('DELETE FROM archive_conversations WHERE scope = ? AND id = ?', [pair[0], pair[1]]);
      await this.deleteFtsRow(db, pair[0], 'conversation', pair[1], pair[1]);
    }
  }

  private async enforceMessageRetention(db: ArchiveRdbLike, hubId: string): Promise<void> {
    const prefix = archiveScopeHubPrefix(hubId);
    if (!prefix) return;
    const countRs = await db.querySql(
      'SELECT COUNT(*) FROM archive_messages WHERE substr(scope, 1, length(?)) = ?',
      [prefix, prefix]
    );
    let total = 0;
    try {
      if (countRs.goToFirstRow()) total = countRs.getLong(0);
    } finally {
      countRs.close();
    }
    const excess = total - ARCHIVE_MAX_MESSAGES_PER_HUB;
    if (excess <= 0) return;

    const victimsRs = await db.querySql(
      'SELECT scope, chat_key, item_id FROM archive_messages WHERE substr(scope, 1, length(?)) = ? ORDER BY created_at ASC, seq ASC LIMIT ?',
      [prefix, prefix, excess]
    );
    const victims: Array<[string, string, string]> = [];
    try {
      while (victimsRs.goToNextRow()) {
        victims.push([victimsRs.getString(0), victimsRs.getString(1), victimsRs.getString(2)]);
      }
    } finally {
      victimsRs.close();
    }
    for (let i = 0; i < victims.length; i++) {
      const triple = victims[i];
      await db.executeSql(
        'DELETE FROM archive_messages WHERE scope = ? AND chat_key = ? AND item_id = ?',
        [triple[0], triple[1], triple[2]]
      );
      await this.deleteFtsRow(db, triple[0], 'message', triple[2], triple[1]);
    }
  }

  private async enforceKnowledgeRetention(db: ArchiveRdbLike, hubId: string): Promise<void> {
    const prefix = archiveScopeHubPrefix(hubId);
    if (!prefix) return;
    const countRs = await db.querySql(
      'SELECT COUNT(*) FROM archive_knowledge WHERE substr(scope, 1, length(?)) = ?',
      [prefix, prefix]
    );
    let total = 0;
    try {
      if (countRs.goToFirstRow()) total = countRs.getLong(0);
    } finally {
      countRs.close();
    }
    const excess = total - ARCHIVE_MAX_KNOWLEDGE_PER_HUB;
    if (excess <= 0) return;

    const victimsRs = await db.querySql(
      'SELECT scope, kind, item_id FROM archive_knowledge WHERE substr(scope, 1, length(?)) = ? ORDER BY updated_at ASC LIMIT ?',
      [prefix, prefix, excess]
    );
    const victims: Array<[string, string, string]> = [];
    try {
      while (victimsRs.goToNextRow()) {
        victims.push([victimsRs.getString(0), victimsRs.getString(1), victimsRs.getString(2)]);
      }
    } finally {
      victimsRs.close();
    }
    for (let i = 0; i < victims.length; i++) {
      const triple = victims[i];
      await db.executeSql(
        'DELETE FROM archive_knowledge WHERE scope = ? AND kind = ? AND item_id = ?',
        [triple[0], triple[1], triple[2]]
      );
      await this.deleteFtsRow(db, triple[0], 'knowledge', triple[2], triple[1]);
    }
  }

  async indexConversations(scope: string, rows: readonly ArchiveConversationInput[]): Promise<void> {
    if (!this.store || !scope || rows.length === 0 || !this.isScopeCurrent(scope)) return;
    const parsed = parseArchiveScope(scope);
    if (!parsed) return;
    const db = this.store;
    const captured = rows.slice(0, ARCHIVE_MAX_CONVERSATIONS_PER_HUB);
    await this.queue(async (): Promise<void> => {
      if (!this.store || !this.isScopeCurrent(scope)) return;
      await this.runTransaction(db, async (): Promise<void> => {
        for (let i = 0; i < captured.length; i++) {
          const item = captured[i];
          if (!item.id || (!item.title && !item.summary)) continue;
          const ts = Number.isFinite(item.updatedAt) ? Math.floor(item.updatedAt) : 0;
          await db.executeSql(
            'INSERT OR REPLACE INTO archive_conversations(scope, id, title, summary, updated_at) VALUES (?, ?, ?, ?, ?)',
            [scope, item.id, item.title || '', item.summary || '', ts]
          );
          await this.upsertFtsRow(db, scope, 'conversation', item.id, item.id, item.title || '', item.summary || '');
        }
        await this.enforceConversationRetention(db, parsed.hubId);
      });
    });
  }

  async indexMessages(scope: string, chatKey: string, rows: readonly ArchiveMessageInput[]): Promise<void> {
    if (!this.store || !scope || !chatKey || rows.length === 0 || !this.isScopeCurrent(scope)) return;
    const parsed = parseArchiveScope(scope);
    if (!parsed) return;
    const db = this.store;
    const captured = rows.slice(-ARCHIVE_MAX_MESSAGES_PER_HUB);
    await this.queue(async (): Promise<void> => {
      if (!this.store || !this.isScopeCurrent(scope)) return;
      await this.runTransaction(db, async (): Promise<void> => {
        for (let i = 0; i < captured.length; i++) {
          const item = captured[i];
          if (!item.itemId || !item.body || !item.body.trim()) continue;
          const seq = Number.isFinite(item.seq) ? Math.floor(item.seq) : 0;
          const ts = Number.isFinite(item.createdAt) ? Math.floor(item.createdAt) : 0;
          await db.executeSql(
            'INSERT OR REPLACE INTO archive_messages(scope, chat_key, item_id, role, seq, body, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)',
            [scope, chatKey, item.itemId, item.role || 'assistant', seq, item.body, ts]
          );
          await this.upsertFtsRow(db, scope, 'message', item.itemId, chatKey, '', item.body);
        }
        await this.enforceMessageRetention(db, parsed.hubId);
      });
    });
  }

  async indexKnowledge(scope: string, kind: string, rows: readonly ArchiveKnowledgeInput[]): Promise<void> {
    const cleanKind = (kind || '').trim() || 'projects';
    if (!this.store || !scope || rows.length === 0 || !this.isScopeCurrent(scope)) return;
    const parsed = parseArchiveScope(scope);
    if (!parsed) return;
    const db = this.store;
    const captured = rows.slice(0, ARCHIVE_MAX_KNOWLEDGE_PER_HUB);
    await this.queue(async (): Promise<void> => {
      if (!this.store || !this.isScopeCurrent(scope)) return;
      await this.runTransaction(db, async (): Promise<void> => {
        for (let i = 0; i < captured.length; i++) {
          const item = captured[i];
          if (!item.itemId || (!item.title && !item.body)) continue;
          const ts = Number.isFinite(item.updatedAt) ? Math.floor(item.updatedAt) : 0;
          await db.executeSql(
            'INSERT OR REPLACE INTO archive_knowledge(scope, kind, item_id, title, body, updated_at) VALUES (?, ?, ?, ?, ?, ?)',
            [scope, cleanKind, item.itemId, item.title || '', item.body || '', ts]
          );
          await this.upsertFtsRow(db, scope, 'knowledge', item.itemId, cleanKind, item.title || '', item.body || '');
        }
        await this.enforceKnowledgeRetention(db, parsed.hubId);
      });
    });
  }

  async search(scope: string, query: string, options?: ArchiveSearchOptions): Promise<ArchiveSearchHit[]> {
    if (!this.store || !scope || !this.isScopeCurrent(scope)) return [];
    const tokens = tokenizeArchiveQuery(query);
    if (tokens.length === 0) return [];
    const limit = options?.limit && options.limit > 0 ? Math.floor(options.limit) : ARCHIVE_DEFAULT_SEARCH_LIMIT;
    const allowedKinds = options?.kinds && options.kinds.length > 0
      ? new Set<ArchiveSearchKind>(options.kinds)
      : undefined;

    await this.writeQueue;
    if (!this.store || !this.isScopeCurrent(scope)) return [];

    const db = this.store;
    let candidates: ArchiveSearchCandidate[] = [];
    let usedFts = false;

    if (this.fts5Enabled) {
      const matchExpr = buildFts5MatchQuery(query);
      if (matchExpr) {
        try {
          candidates = await this.queryFtsCandidates(db, scope, matchExpr, Math.max(limit * 3, 60), allowedKinds);
          usedFts = candidates.length > 0 || !/[^\x00-\x7f]/.test(query);
        } catch (_) {
          this.fts5Enabled = false;
        }
      }
    }

    if (!usedFts) {
      const patterns = buildLikePatterns(query);
      if (patterns.length > 0) {
        candidates = await this.queryLikeFallbackCandidates(db, scope, patterns, Math.max(limit * 3, 60), allowedKinds);
      }
    }

    if (!this.isScopeCurrent(scope)) return [];
    return rankArchiveHits(candidates, query, limit);
  }

  private async queryFtsCandidates(
    db: ArchiveRdbLike,
    scope: string,
    matchExpr: string,
    fetchLimit: number,
    allowedKinds?: Set<ArchiveSearchKind>
  ): Promise<ArchiveSearchCandidate[]> {
    const args: Array<relationalStore.ValueType> = [scope, matchExpr];
    let kindClause = '';
    if (allowedKinds && allowedKinds.size > 0) {
      const kindsList = Array.from(allowedKinds.values());
      const placeholders: string[] = [];
      for (let i = 0; i < kindsList.length; i++) {
        placeholders.push('?');
        args.push(kindsList[i]);
      }
      kindClause = ' AND kind IN (' + placeholders.join(', ') + ')';
    }
    args.push(fetchLimit);
    const rs = await db.querySql(
      'SELECT scope, kind, ref_id, chat_key, title, body FROM archive_fts WHERE scope = ? AND archive_fts MATCH ?' +
        kindClause +
        ' LIMIT ?',
      args
    );
    const rawRows: RawFtsRow[] = [];
    try {
      while (rs.goToNextRow()) {
        const kindRaw = rs.getString(1);
        const kind: ArchiveSearchKind =
          kindRaw === 'conversation' || kindRaw === 'message' || kindRaw === 'knowledge'
            ? kindRaw
            : 'message';
        if (allowedKinds && !allowedKinds.has(kind)) continue;
        rawRows.push({
          scope: rs.getString(0),
          kind,
          refId: rs.getString(2),
          chatKey: rs.getString(3),
          title: rs.getString(4),
          body: rs.getString(5)
        });
      }
    } finally {
      rs.close();
    }

    const candidates: ArchiveSearchCandidate[] = [];
    for (let i = 0; i < rawRows.length; i++) {
      const r = rawRows[i];
      let timestamp = 0;
      let role: string | undefined = undefined;
      let seq: number | undefined = undefined;
      let title = r.title;
      if (r.kind === 'conversation') {
        const metaRs = await db.querySql(
          'SELECT updated_at FROM archive_conversations WHERE scope = ? AND id = ?',
          [scope, r.refId]
        );
        try {
          if (metaRs.goToFirstRow()) timestamp = metaRs.getLong(0);
        } finally {
          metaRs.close();
        }
      } else if (r.kind === 'message') {
        const metaRs = await db.querySql(
          'SELECT role, seq, created_at FROM archive_messages WHERE scope = ? AND chat_key = ? AND item_id = ?',
          [scope, r.chatKey, r.refId]
        );
        try {
          if (metaRs.goToFirstRow()) {
            role = metaRs.getString(0);
            seq = metaRs.getLong(1);
            timestamp = metaRs.getLong(2);
          }
        } finally {
          metaRs.close();
        }
        const convTitle = await this.lookupConversationTitle(db, scope, r.chatKey);
        if (convTitle) title = convTitle;
      } else if (r.kind === 'knowledge') {
        const metaRs = await db.querySql(
          'SELECT updated_at FROM archive_knowledge WHERE scope = ? AND kind = ? AND item_id = ?',
          [scope, r.chatKey, r.refId]
        );
        try {
          if (metaRs.goToFirstRow()) timestamp = metaRs.getLong(0);
        } finally {
          metaRs.close();
        }
      }
      candidates.push({
        scope: r.scope,
        kind: r.kind,
        refId: r.refId,
        chatKey: r.chatKey,
        title,
        body: r.body,
        role,
        seq,
        timestamp
      });
    }
    return candidates;
  }

  private async lookupConversationTitle(db: ArchiveRdbLike, scope: string, chatKey: string): Promise<string> {
    const rs = await db.querySql(
      'SELECT title FROM archive_conversations WHERE scope = ? AND id = ?',
      [scope, chatKey]
    );
    try {
      return rs.goToFirstRow() ? rs.getString(0) : '';
    } finally {
      rs.close();
    }
  }

  private async queryLikeFallbackCandidates(
    db: ArchiveRdbLike,
    scope: string,
    patterns: readonly string[],
    fetchLimit: number,
    allowedKinds?: Set<ArchiveSearchKind>
  ): Promise<ArchiveSearchCandidate[]> {
    const candidates: ArchiveSearchCandidate[] = [];

    if (!allowedKinds || allowedKinds.has('conversation')) {
      const clauses: string[] = [];
      const args: Array<relationalStore.ValueType> = [scope];
      for (let i = 0; i < patterns.length; i++) {
        clauses.push("(lower(title) LIKE ? ESCAPE '\\' OR lower(summary) LIKE ? ESCAPE '\\')");
        args.push(patterns[i], patterns[i]);
      }
      args.push(fetchLimit);
      const rs = await db.querySql(
        'SELECT id, title, summary, updated_at FROM archive_conversations WHERE scope = ? AND ' +
          clauses.join(' AND ') +
          ' ORDER BY updated_at DESC LIMIT ?',
        args
      );
      try {
        while (rs.goToNextRow()) {
          const id = rs.getString(0);
          candidates.push({
            scope,
            kind: 'conversation',
            refId: id,
            chatKey: id,
            title: rs.getString(1),
            body: rs.getString(2),
            timestamp: rs.getLong(3)
          });
        }
      } finally {
        rs.close();
      }
    }

    if (!allowedKinds || allowedKinds.has('message')) {
      const clauses: string[] = [];
      const args: Array<relationalStore.ValueType> = [scope];
      for (let i = 0; i < patterns.length; i++) {
        clauses.push("lower(body) LIKE ? ESCAPE '\\'");
        args.push(patterns[i]);
      }
      args.push(fetchLimit);
      const rs = await db.querySql(
        'SELECT chat_key, item_id, role, seq, body, created_at FROM archive_messages WHERE scope = ? AND ' +
          clauses.join(' AND ') +
          ' ORDER BY created_at DESC, seq DESC LIMIT ?',
        args
      );
      const titleCache = new Map<string, string>();
      try {
        while (rs.goToNextRow()) {
          const chatKey = rs.getString(0);
          let title = titleCache.get(chatKey);
          if (title === undefined) {
            title = await this.lookupConversationTitle(db, scope, chatKey);
            titleCache.set(chatKey, title);
          }
          candidates.push({
            scope,
            kind: 'message',
            refId: rs.getString(1),
            chatKey,
            title,
            role: rs.getString(2),
            seq: rs.getLong(3),
            body: rs.getString(4),
            timestamp: rs.getLong(5)
          });
        }
      } finally {
        rs.close();
      }
    }

    if (!allowedKinds || allowedKinds.has('knowledge')) {
      const clauses: string[] = [];
      const args: Array<relationalStore.ValueType> = [scope];
      for (let i = 0; i < patterns.length; i++) {
        clauses.push("(lower(title) LIKE ? ESCAPE '\\' OR lower(body) LIKE ? ESCAPE '\\')");
        args.push(patterns[i], patterns[i]);
      }
      args.push(fetchLimit);
      const rs = await db.querySql(
        'SELECT kind, item_id, title, body, updated_at FROM archive_knowledge WHERE scope = ? AND ' +
          clauses.join(' AND ') +
          ' ORDER BY updated_at DESC LIMIT ?',
        args
      );
      try {
        while (rs.goToNextRow()) {
          candidates.push({
            scope,
            kind: 'knowledge',
            refId: rs.getString(1),
            chatKey: rs.getString(0),
            title: rs.getString(2),
            body: rs.getString(3),
            timestamp: rs.getLong(4)
          });
        }
      } finally {
        rs.close();
      }
    }

    return candidates;
  }

  private async deleteHubRows(db: ArchiveRdbLike, hubId: string, epoch: number): Promise<void> {
    const prefix = archiveScopeHubPrefix(hubId);
    await this.runTransaction(db, async (): Promise<void> => {
      await db.executeSql(
        'INSERT OR REPLACE INTO archive_meta(k, v) VALUES (?, ?)',
        [ARCHIVE_EPOCH_META_PREFIX + hubId, String(epoch)]
      );
      await db.executeSql(
        'DELETE FROM archive_conversations WHERE substr(scope, 1, length(?)) = ?',
        [prefix, prefix]
      );
      await db.executeSql(
        'DELETE FROM archive_messages WHERE substr(scope, 1, length(?)) = ?',
        [prefix, prefix]
      );
      await db.executeSql(
        'DELETE FROM archive_knowledge WHERE substr(scope, 1, length(?)) = ?',
        [prefix, prefix]
      );
      try {
        await db.executeSql(
          'DELETE FROM archive_fts WHERE substr(scope, 1, length(?)) = ?',
          [prefix, prefix]
        );
      } catch (_) {
        this.fts5Enabled = false;
      }
    });
  }

  async purgeHub(hubId: string): Promise<void> {
    const clean = (hubId || '').trim();
    if (!clean) return;
    this.retiredHubs.add(clean);
    const nextEpoch = this.hubEpoch(clean) + 1;
    this.hubEpochs.set(clean, nextEpoch);
    this.pendingPurges.add(clean);
    if (!this.store && this.openPromise) {
      try {
        await this.openPromise;
      } catch (_) {}
    }
    if (!this.store) return;

    const db = this.store;
    await this.queue(async (): Promise<void> => {
      if (this.store !== db || !this.pendingPurges.has(clean)) return;
      this.pendingPurges.delete(clean);
      try {
        await this.deleteHubRows(db, clean, this.hubEpoch(clean));
      } catch (err) {
        this.pendingPurges.add(clean);
        throw err as Error;
      }
    });
  }

  async clearOnDemo(): Promise<void> {
    await this.purgeHub('demo');
  }

  async close(): Promise<void> {
    await this.writeQueue;
    if (this.store) {
      await this.store.close();
      this.store = undefined;
    }
    this.fts5Probed = false;
  }
}
