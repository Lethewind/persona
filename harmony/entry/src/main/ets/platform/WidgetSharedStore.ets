import { common } from '@kit.AbilityKit';
import { preferences, relationalStore } from '@kit.ArkData';
import {
  WIDGET_STORE_NAME, WIDGET_STORE_CARDS_KEY, WIDGET_STORE_SNAPSHOT_KEY,
  WIDGET_STORE_FORM_IDS_KEY, WIDGET_STORE_FORM_DIMS_KEY, WIDGET_STORE_FORM_NAMES_KEY
} from '../core/WidgetCards';

export const WIDGET_SHARED_DB_NAME: string = 'persona_widget_shared.db';

// Bound the widget namespace, not other clients of this WAL (such as share handoffs).
export const WIDGET_VALUE_LIMIT: number = 64 * 1024;

function boundedValue(value: string, name: string): string {
  if (typeof value !== 'string' || (name === WIDGET_STORE_NAME && value.length > WIDGET_VALUE_LIMIT)) return '';
  return value;
}

function checkWrites(entries: Record<string, string>, name: string): void {
  if (name !== WIDGET_STORE_NAME) return;
  const keys = Object.keys(entries);
  if (keys.length > 32) throw new Error('widget_batch_too_large');
  for (const key of keys) {
    if (key.length > 128 || boundedValue(entries[key], name) !== entries[key]) throw new Error('widget_value_too_large');
  }
}

const CLEAR_PENDING: string = 'widget_clear_pending';

function isSnapshotKey(key: string): boolean {
  return key === WIDGET_STORE_CARDS_KEY || key === WIDGET_STORE_SNAPSHOT_KEY;
}

/**
 * Multi-process-safe key-value store backed by SQLite WAL (`@kit.ArkData` `relationalStore`)
 * for sharing widget snapshots, form registries, interactive todo toggle queues,
 * WorkScheduler reconcile flags, and home launcher recent-chat metadata across
 * `EntryAbility`, `PersonaFormAbility`, and `PersonaWorkSchedulerAbility`.
 *
 * Avoids multi-process `@ohos.data.preferences` cache staleness & file clobbering.
 * A cache-invalidated preferences mirror supports synchronous initial renders,
 * clear suppression, and blanking rendered forms when the WAL is unavailable.
 */
class WidgetSharedStoreController {
  private stores: Map<string, relationalStore.RdbStore> = new Map();
  private opening: Map<string, Promise<relationalStore.RdbStore | undefined>> = new Map();
  private queues: Map<string, Promise<void>> = new Map();
  private resetEpoch: number = 0;

  private queue<T>(dbName: string, work: () => Promise<T>): Promise<T> {
    const prev = this.queues.get(dbName) || Promise.resolve();
    const next = prev.then(work, work);
    const tail = next.then(() => {}, () => {});
    this.queues.set(dbName, tail);
    tail.then((): void => {
      if (this.queues.get(dbName) === tail) {
        this.queues.delete(dbName);
      }
    });
    return next;
  }

  private hasRelationalStore(): boolean {
    try {
      return typeof relationalStore.getRdbStore === 'function';
    } catch (_) {
      return false;
    }
  }

  private async openDb(context: common.Context, dbName: string): Promise<relationalStore.RdbStore | undefined> {
    if (!this.hasRelationalStore()) return undefined;
    const existing = this.stores.get(dbName);
    if (existing) return existing;
    const inFlight = this.opening.get(dbName);
    if (inFlight) return inFlight;
    const epoch = this.resetEpoch;
    const openPromise = (async (): Promise<relationalStore.RdbStore | undefined> => {
      try {
        const store = await relationalStore.getRdbStore(context, {
          name: dbName,
          securityLevel: relationalStore.SecurityLevel.S2
        });
        await store.executeSql('CREATE TABLE IF NOT EXISTS widget_kv (k TEXT PRIMARY KEY, v TEXT NOT NULL)');
        if (epoch !== this.resetEpoch) return undefined;
        this.stores.set(dbName, store);
        return store;
      } catch (_) {
        return undefined;
      }
    })();
    this.opening.set(dbName, openPromise);
    try {
      return await openPromise;
    } finally {
      if (this.opening.get(dbName) === openPromise) {
        this.opening.delete(dbName);
      }
    }
  }

  private async invalidatePrefsCache(context: common.Context, prefsName: string): Promise<boolean> {
    try {
      if (typeof preferences.removePreferencesFromCache === 'function') {
        await preferences.removePreferencesFromCache(context, { name: prefsName });
      }
      return true;
    } catch (_) {
      return false;
    }
  }

  private async mirrorToPreferences(
    context: common.Context,
    prefsName: string,
    entries: Record<string, string>,
    current: () => boolean
  ): Promise<void> {
    const keys = Object.keys(entries);
    if (keys.length === 0) return;
    try {
      await this.invalidatePrefsCache(context, prefsName);
      const pref = await preferences.getPreferences(context, prefsName);
      for (let i = 0; i < keys.length; i++) {
        if (!current()) return;
        await pref.put(keys[i], entries[keys[i]]);
      }
      if (prefsName === WIDGET_STORE_NAME && entries[CLEAR_PENDING] === undefined &&
        entries[WIDGET_STORE_SNAPSHOT_KEY] !== undefined && entries[WIDGET_STORE_CARDS_KEY] !== undefined && current()) {
        await pref.put(CLEAR_PENDING, '0');
      }
      if (current()) await pref.flush();
    } catch (_) {}
  }

  // A failed WAL clear must not let a cold form redisplay the previous owner's snapshot.
  async suppressSnapshots(context: common.Context, isCurrent: () => boolean): Promise<void> {
    const epoch = this.resetEpoch;
    const current = (): boolean => epoch === this.resetEpoch && isCurrent();
    await this.queue(WIDGET_SHARED_DB_NAME, async (): Promise<void> => {
      if (!current()) return;
      const empty: Record<string, string> = {};
      empty[CLEAR_PENDING] = '1';
      empty[WIDGET_STORE_SNAPSHOT_KEY] = '';
      empty[WIDGET_STORE_CARDS_KEY] = '';
      await this.mirrorToPreferences(context, WIDGET_STORE_NAME, empty, current);
    });
  }

  // Only registry metadata is safe to recover independently of the WAL during a clear.
  async readFormRegistryMirror(context: common.Context): Promise<Record<string, string>> {
    const registry: Record<string, string> = {};
    try {
      await this.invalidatePrefsCache(context, WIDGET_STORE_NAME);
      const pref = await preferences.getPreferences(context, WIDGET_STORE_NAME);
      for (const key of [WIDGET_STORE_FORM_IDS_KEY, WIDGET_STORE_FORM_DIMS_KEY, WIDGET_STORE_FORM_NAMES_KEY]) {
        registry[key] = boundedValue(pref.getSync(key, '') as string, WIDGET_STORE_NAME);
      }
    } catch (_) {}
    return registry;
  }

  private async suppressed(context: common.Context, name: string, keys: readonly string[]): Promise<boolean> {
    if (name !== WIDGET_STORE_NAME || !keys.some(isSnapshotKey)) return false;
    try {
      if (!await this.invalidatePrefsCache(context, name)) return true;
      const pref = await preferences.getPreferences(context, name);
      return pref.getSync(CLEAR_PENDING, '0') !== '0';
    } catch (_) {
      // A failed clear can leave the previous owner's snapshots in the WAL.
      return true;
    }
  }

  /**
   * Fresh cross-process read of a single key from SQLite WAL.
   * Falls back to cache-invalidated preferences only in minimal host test stubs without `relationalStore`.
   */
  async get(
    context: common.Context,
    key: string,
    prefsMirrorName: string = WIDGET_STORE_NAME,
    dbName: string = WIDGET_SHARED_DB_NAME
  ): Promise<string> {
    const db = await this.openDb(context, dbName);
    if (isSnapshotKey(key) && await this.suppressed(context, prefsMirrorName, [key])) return '';
    if (db) {
      try {
        const rs = await db.querySql('SELECT v FROM widget_kv WHERE k = ?', [key]);
        try {
          if (rs.goToFirstRow()) {
            return boundedValue(rs.getString(0), prefsMirrorName);
          }
          return '';
        } finally {
          rs.close();
        }
      } catch (_) {}
    }
    try {
      await this.invalidatePrefsCache(context, prefsMirrorName);
      const pref = await preferences.getPreferences(context, prefsMirrorName);
      return boundedValue(pref.getSync(key, '') as string, prefsMirrorName);
    } catch (_) {
      return '';
    }
  }

  /**
   * Fresh cross-process batch read from SQLite WAL.
   */
  async getMany(
    context: common.Context,
    keys: readonly string[],
    prefsMirrorName: string = WIDGET_STORE_NAME,
    dbName: string = WIDGET_SHARED_DB_NAME
  ): Promise<Record<string, string>> {
    const out: Record<string, string> = {};
    for (let i = 0; i < keys.length; i++) {
      out[keys[i]] = '';
    }
    if (keys.length === 0) return out;
    const db = await this.openDb(context, dbName);
    const suppressed = await this.suppressed(context, prefsMirrorName, keys);
    if (db) {
      try {
        for (let i = 0; i < keys.length; i++) {
          const k = keys[i];
          if (suppressed && isSnapshotKey(k)) continue;
          const rs = await db.querySql('SELECT v FROM widget_kv WHERE k = ?', [k]);
          try {
            if (rs.goToFirstRow()) {
              out[k] = boundedValue(rs.getString(0), prefsMirrorName);
            }
          } finally {
            rs.close();
          }
        }
        return out;
      } catch (_) {}
    }
    try {
      await this.invalidatePrefsCache(context, prefsMirrorName);
      const pref = await preferences.getPreferences(context, prefsMirrorName);
      for (let i = 0; i < keys.length; i++) {
        if (suppressed && isSnapshotKey(keys[i])) continue;
        out[keys[i]] = boundedValue(pref.getSync(keys[i], '') as string, prefsMirrorName);
      }
    } catch (_) {}
    return out;
  }

  /**
   * Atomic cross-process batch write inside a SQLite WAL transaction.
   */
  async putMany(
    context: common.Context,
    entries: Record<string, string>,
    prefsMirrorName: string = WIDGET_STORE_NAME,
    dbName: string = WIDGET_SHARED_DB_NAME
  ): Promise<void> {
    checkWrites(entries, prefsMirrorName);
    const keys = Object.keys(entries);
    if (keys.length === 0) return;
    const epoch = this.resetEpoch;
    const current = (): boolean => epoch === this.resetEpoch;
    const batch: Record<string, string> = {};
    for (const key of keys) batch[key] = entries[key];
    await this.queue(dbName, async (): Promise<void> => {
      const db = await this.openDb(context, dbName);
      if (!current() || (!db && prefsMirrorName === WIDGET_STORE_NAME && this.hasRelationalStore())) throw new Error('widget_store_unavailable');
      if (db) {
        db.beginTransaction();
        try {
          for (let i = 0; i < keys.length; i++) {
            const k = keys[i];
            await db.executeSql('INSERT OR REPLACE INTO widget_kv(k, v) VALUES (?, ?)', [k, batch[k]]);
          }
          if (!current()) throw new Error('widget_write_superseded');
          db.commit();
        } catch (err) {
          try { db.rollBack(); } catch (_) {}
          throw err as Error;
        }
        await this.mirrorToPreferences(context, prefsMirrorName, batch, current);
        return;
      }
      await this.mirrorToPreferences(context, prefsMirrorName, batch, current);
    });
  }

  /**
   * Atomic cross-process read-modify-write inside a single SQLite WAL transaction so concurrent
   * updates from `EntryAbility`, `PersonaFormAbility`, and `PersonaWorkSchedulerAbility` never
   * clobber each other's keys.
   */
  async update<T>(
    context: common.Context,
    readKeys: readonly string[],
    mutator: (current: Record<string, string>) => WidgetStoreMutation<T>,
    prefsMirrorName: string = WIDGET_STORE_NAME,
    dbName: string = WIDGET_SHARED_DB_NAME,
    requireTransaction: boolean = false,
    isCurrent: () => boolean = (): boolean => true
  ): Promise<T> {
    const epoch = this.resetEpoch;
    const currentWrite = (): boolean => epoch === this.resetEpoch && isCurrent();
    return this.queue(dbName, async (): Promise<T> => {
      if (requireTransaction && !canIUse('SystemCapability.DistributedDataManager.RelationalStore.Core')) {
        throw new Error('transaction_unavailable');
      }
      const db = await this.openDb(context, dbName);
      if (!currentWrite() || (!db && prefsMirrorName === WIDGET_STORE_NAME && this.hasRelationalStore())) throw new Error('widget_store_unavailable');
      const suppressed = await this.suppressed(context, prefsMirrorName, readKeys);
      if (db) {
        let mutation: WidgetStoreMutation<T>;
        let writeKeys: string[] = [];
        db.beginTransaction();
        try {
          const current: Record<string, string> = {};
          for (let i = 0; i < readKeys.length; i++) {
            const k = readKeys[i];
            current[k] = '';
            if (suppressed && isSnapshotKey(k)) continue;
            const rs = await db.querySql('SELECT v FROM widget_kv WHERE k = ?', [k]);
            try {
              if (rs.goToFirstRow()) {
                current[k] = boundedValue(rs.getString(0), prefsMirrorName);
              }
            } finally {
              rs.close();
            }
          }
          mutation = mutator(current);
          checkWrites(mutation.writes, prefsMirrorName);
          writeKeys = Object.keys(mutation.writes);
          for (let i = 0; i < writeKeys.length; i++) {
            const wk = writeKeys[i];
            await db.executeSql('INSERT OR REPLACE INTO widget_kv(k, v) VALUES (?, ?)', [wk, mutation.writes[wk]]);
          }
          if (!currentWrite()) throw new Error('widget_write_superseded');
          db.commit();
        } catch (err) {
          try { db.rollBack(); } catch (_) {}
          throw err as Error;
        }
        if (!requireTransaction && writeKeys.length > 0) {
          await this.mirrorToPreferences(context, prefsMirrorName, mutation.writes, currentWrite);
        }
        return mutation.result;
      }

      // A consumable payload cannot safely use a second, independently cached copy.
      if (requireTransaction) throw new Error('transaction_unavailable');
      // Fallback for host unit tests without relationalStore stub
      const current: Record<string, string> = {};
      for (let i = 0; i < readKeys.length; i++) {
        current[readKeys[i]] = '';
      }
      try {
        await this.invalidatePrefsCache(context, prefsMirrorName);
        const pref = await preferences.getPreferences(context, prefsMirrorName);
        for (let i = 0; i < readKeys.length; i++) {
          if (suppressed && isSnapshotKey(readKeys[i])) continue;
          current[readKeys[i]] = boundedValue(pref.getSync(readKeys[i], '') as string, prefsMirrorName);
        }
      } catch (_) {}
      if (!currentWrite()) throw new Error('widget_write_superseded');
      const mutation = mutator(current);
      checkWrites(mutation.writes, prefsMirrorName);
      await this.mirrorToPreferences(context, prefsMirrorName, mutation.writes, currentWrite);
      return mutation.result;
    });
  }

  /**
   * Cold-render and launch-time registry reads must invalidate the preferences cache first.
   * FormExtensionAbility follows its initial binding with an authoritative async WAL refresh.
   */
  readSyncMirror(
    context: common.Context,
    key: string,
    prefsMirrorName: string = WIDGET_STORE_NAME
  ): string {
    try {
      if (typeof preferences.removePreferencesFromCacheSync === 'function') {
        preferences.removePreferencesFromCacheSync(context, { name: prefsMirrorName });
      }
      const pref = preferences.getPreferencesSync(context, { name: prefsMirrorName });
      if (prefsMirrorName === WIDGET_STORE_NAME && isSnapshotKey(key) && pref.getSync(CLEAR_PENDING, '0') !== '0') return '';
      return boundedValue(pref.getSync(key, '') as string, prefsMirrorName);
    } catch (_) {
      return '';
    }
  }

  resetForTests(): void {
    this.resetEpoch++;
    this.opening.clear();
    this.stores.clear();
    this.queues.clear();
  }
}

export interface WidgetStoreMutation<T> {
  writes: Record<string, string>;
  result: T;
}

export const widgetSharedStore: WidgetSharedStoreController = new WidgetSharedStoreController();
