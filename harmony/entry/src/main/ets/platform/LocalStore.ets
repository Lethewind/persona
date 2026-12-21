import { common } from '@kit.AbilityKit';
import { relationalStore } from '@kit.ArkData';
import { isHubStateKey } from '../core/StorageOwnership';
import { feedMemoryCacheFor, purgeFeedMemoryCacheForHub } from '../core/FeedCacheSync';

export interface UniqueLocalKey {
  prefix:string;
  suffix:string;
  valueContains:string;
  key:string;
}

// Application-sandbox data only. Credentials are kept separately in Asset Store.
export class LocalStore {
  private static retired: Map<string, Set<string>> = new Map();
  private static writes: Map<string, Promise<void>> = new Map();
  private static epochs: Map<string, Map<string, number>> = new Map();
  private static pendingPurges: Map<string, Set<string>> = new Map();
  private static openStores: Map<string, Set<LocalStore>> = new Map();
  private store: relationalStore.RdbStore | undefined;
  private readonly name: string;
  private readonly persist: boolean;
  constructor(name: string = 'persona.db', persist: boolean = true) {
    this.persist = persist;
    if (!/^[a-zA-Z0-9_-]+\.db$/.test(name) || name.length > 96) throw new Error('invalid_store_name');
    this.name = name;
  }
  private pendingWrites(): Promise<void> { return LocalStore.writes.get(this.name) || Promise.resolve(); }
  private queue(action: () => Promise<void>): Promise<void> {
    const write = this.pendingWrites().then(action); LocalStore.writes.set(this.name, write.catch(() => {})); return write;
  }
  private retiredKey(key: string): boolean {
    const hubs = LocalStore.retired.get(this.name); if (!hubs) return false;
    for (const hub of hubs) if (isHubStateKey(key, hub)) return true;
    return false;
  }
  allowHub(hub: string): void { LocalStore.retired.get(this.name)?.delete(hub); }
  private keyEpoch(key: string): number {
    const epochs = LocalStore.epochs.get(this.name); if (!epochs) return 0;
    for (const hub of epochs.keys()) if (isHubStateKey(key, hub)) return epochs.get(hub) || 0;
    return 0;
  }
  revision(key: string): number { return this.keyEpoch(key); }
  accepts(key: string, revision: number): boolean { return revision === this.keyEpoch(key) && !this.retiredKey(key); }
  private activeRdbStore(): relationalStore.RdbStore | undefined {
    if (this.store) return this.store;
    const open = LocalStore.openStores.get(this.name);
    if (!open) return undefined;
    for (const inst of open) {
      if (inst.store) return inst.store;
    }
    return undefined;
  }
  private async deleteHubRows(store: relationalStore.RdbStore, hub: string): Promise<void> {
    const result = await store.querySql('SELECT key FROM client_state');
    const keys: string[] = [];
    try { while (result.goToNextRow()) { const key = result.getString(0); if (isHubStateKey(key, hub)) keys.push(key); } } finally { result.close(); }
    for (const key of keys) await store.executeSql('DELETE FROM client_state WHERE key = ?', [key]);
  }
  async open(context: common.Context): Promise<void> {
    try {
      const opened = await relationalStore.getRdbStore(context, {
        name: this.name, securityLevel: relationalStore.SecurityLevel.S3, persist: this.persist
      });
      await opened.executeSql('CREATE TABLE IF NOT EXISTS client_state (key TEXT PRIMARY KEY, value TEXT NOT NULL)');
      await this.queue(async () => {
        while (true) {
          const pending = LocalStore.pendingPurges.get(this.name);
          if (!pending || pending.size === 0) break;
          const batch = Array.from(pending);
          for (const hub of batch) {
            await this.deleteHubRows(opened, hub);
            pending.delete(hub);
          }
          if (pending.size === 0) LocalStore.pendingPurges.delete(this.name);
        }
        this.store = opened;
        let active = LocalStore.openStores.get(this.name);
        if (!active) { active = new Set(); LocalStore.openStores.set(this.name, active); }
        active.add(this);
      });
    } catch (error) { throw error as Error; }
  }
  async get(key: string): Promise<string> {
    if (!this.store || this.retiredKey(key)) return '';
    const epoch = this.keyEpoch(key), result = await this.store.querySql('SELECT value FROM client_state WHERE key = ?', [key]);
    try { return epoch === this.keyEpoch(key) && !this.retiredKey(key) && result.goToFirstRow() ? result.getString(0) : ''; } finally { result.close(); }
  }
  async put(key: string, value: string, expectedEpoch: number = this.keyEpoch(key)): Promise<void> {
    if (!this.store) throw new Error('storage_unavailable');
    const store = this.store, epoch = expectedEpoch;
    await this.queue(async () => {
      if (epoch !== this.keyEpoch(key) || this.retiredKey(key)) throw new Error('scope_retired');
      await store.insert('client_state', { key: key, value: value }, relationalStore.ConflictResolution.ON_CONFLICT_REPLACE);
    });
  }
  /** Commit related records together, optionally requiring the original values to remain unchanged. */
  async updateRecords(mainKey:string,epoch:number,values:Map<string,string>,deletions:string[],current:()=>boolean,
    expected?:Map<string,string>,unique?:UniqueLocalKey):Promise<void> {
    const store=this.store;if(!store)throw new Error('cache_unavailable');
    await this.queue(async():Promise<void>=>{
      if (!current() || !this.accepts(mainKey,epoch)) throw new Error('scope_retired');
      await store.beginTransaction();
      try {
        if(expected) {
          for(const pair of expected) {
            const previous=await store.querySql('SELECT value FROM client_state WHERE key = ?', [pair[0]]);
            try { if ((previous.goToFirstRow()?previous.getString(0):'')!==pair[1]) throw new Error('request_updated'); }
            finally { previous.close(); }
          }
        }
        if(unique) {
          const matches=await store.querySql(
            'SELECT key FROM client_state WHERE substr(key,1,length(?)) = ? AND substr(key,-length(?)) = ? AND instr(value,?) > 0 LIMIT 2',
            [unique.prefix,unique.prefix,unique.suffix,unique.suffix,unique.valueContains]);
          try {
            if(!matches.goToFirstRow() || matches.getString(0)!==unique.key || matches.goToNextRow()) throw new Error('request_updated');
          } finally { matches.close(); }
        }
        for(const pair of values) await store.executeSql('INSERT OR REPLACE INTO client_state(key, value) VALUES (?, ?)',[pair[0],pair[1]]);
        for(const key of deletions) await store.executeSql('DELETE FROM client_state WHERE key = ?',[key]);
        if(!current() || !this.accepts(mainKey,epoch))throw new Error('scope_retired');
        await store.commit();
      } catch(error) { await store.rollBack();throw error as Error; }
    });
  }
  async remove(key: string, expectedEpoch: number = this.keyEpoch(key), expectedValue?: string): Promise<void> {
    if (!this.store) {
      if (key.startsWith('transcript:') && expectedValue === undefined) {
        feedMemoryCacheFor(this as Object).delete(key.slice('transcript:'.length));
      }
      return;
    }
    const store = this.store, epoch = expectedEpoch;
    await this.queue(async () => {
      if (epoch !== this.keyEpoch(key)) {
        if (key.startsWith('transcript:')) {
          feedMemoryCacheFor(this as Object).delete(key.slice('transcript:'.length));
        }
        return;
      }
      if (expectedValue === undefined) {
        await store.executeSql('DELETE FROM client_state WHERE key = ?', [key]);
        if (key.startsWith('transcript:')) {
          feedMemoryCacheFor(this as Object).delete(key.slice('transcript:'.length));
        }
      } else if (!this.retiredKey(key)) {
        await store.executeSql('DELETE FROM client_state WHERE key = ? AND value = ?', [key, expectedValue]);
        if (key.startsWith('transcript:')) {
          const check = await store.querySql('SELECT value FROM client_state WHERE key = ?', [key]);
          try {
            if (!check.goToFirstRow()) {
              feedMemoryCacheFor(this as Object).delete(key.slice('transcript:'.length));
            }
          } finally {
            check.close();
          }
        }
      }
    });
  }
  async keys(prefix?:string, valueContains:string = ''): Promise<string[]> {
    if (!this.store) return [];
    await this.pendingWrites();
    const result = prefix === undefined ? await this.store.querySql('SELECT key FROM client_state') :
      await this.store.querySql('SELECT key FROM client_state WHERE substr(key,1,length(?)) = ? AND instr(value,?) > 0',
        [prefix,prefix,valueContains]);
    const keys: string[] = [];
    try {
      while (result.goToNextRow()) {
        const key = result.getString(0);
        if (!this.retiredKey(key)) keys.push(key);
      }
    } finally { result.close(); }
    return keys;
  }
  async purgeHub(hub: string): Promise<void> {
    if (!hub) return;
    purgeFeedMemoryCacheForHub(this as Object, hub);
    let hubs = LocalStore.retired.get(this.name);
    if (!hubs) { hubs = new Set(); LocalStore.retired.set(this.name, hubs); }
    hubs.add(hub);
    let epochs = LocalStore.epochs.get(this.name);
    if (!epochs) { epochs = new Map(); LocalStore.epochs.set(this.name, epochs); }
    epochs.set(hub, (epochs.get(hub) || 0) + 1);
    const store = this.activeRdbStore();
    if (!store) {
      let pending = LocalStore.pendingPurges.get(this.name);
      if (!pending) { pending = new Set(); LocalStore.pendingPurges.set(this.name, pending); }
      pending.add(hub);
      return;
    }
    await this.queue(async () => {
      await this.deleteHubRows(store, hub);
      const pending = LocalStore.pendingPurges.get(this.name);
      if (pending) {
        pending.delete(hub);
        if (pending.size === 0) LocalStore.pendingPurges.delete(this.name);
      }
    });
  }
  async close(): Promise<void> {
    await this.pendingWrites();
    const store = this.store;
    this.store = undefined;
    const active = LocalStore.openStores.get(this.name);
    if (active) {
      active.delete(this);
      if (active.size === 0) LocalStore.openStores.delete(this.name);
    }
    if (!this.persist) {
      LocalStore.writes.delete(this.name);
      LocalStore.epochs.delete(this.name);
      LocalStore.retired.delete(this.name);
      LocalStore.pendingPurges.delete(this.name);
    }
    try { if (store) await store.close(); }
    catch (error) { throw error as Error; }
  }
}
