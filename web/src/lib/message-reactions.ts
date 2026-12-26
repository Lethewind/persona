import { api, ApiError, credentialOwner, subscribeCredentialOwner, sessionPath } from "./api";
import { uuid } from "./format";
import { stampedHeaders } from "./manager-choice";
import { onHubEvent } from "./store";
import { useMemo, useSyncExternalStore } from "react";

export type Reaction = {
  actor: "owner" | "assistant"; key: string; item_id: string; revision: number; source_fingerprint?: string;
};
type Page = { history: string; revision: number; can_write: boolean; items: Reaction[]; next_cursor?: string };
type Receipt = { history: string; revision: number; base_revision: number; replayed: boolean; changed: boolean; item?: Reaction };
type Intent = { key: string | null; fingerprint: string; failed: () => void };
type Pair = Partial<Record<Reaction["actor"], Reaction>>;
type View = { owner?: string; assistant?: string; canWrite: boolean; pending: boolean };

const caches = new Map<string, ReactionCache>();
const empty: View = { canWrite: false, pending: false };

export class ReactionCache {
  private rows = new Map<string, Pair>();
  private intents = new Map<string, Intent>();
  private listeners = new Map<string, Set<() => void>>();
  private views = new Map<string, View>();
  private unsubscribe?: () => void;
  private loading?: Promise<void>;
  private again = false;
  private canWrite = false;
  private history = "";
  private seenRevision = 0;
  private path: string;
  completeSnapshotRevision = -1;

  constructor(
    private mid: string, private sid: string, private expectedHistory?: string,
    private manager?: string, private owner = credentialOwner(),
  ) {
    this.path = sessionPath(mid, sid) + "/reactions";
  }

  private options() {
    return { headers: stampedHeaders(this.manager), tokenOwner: this.owner, isAuthContextCurrent: () => credentialOwner() === this.owner };
  }

  watch(id: string, listener: () => void) {
    if (!this.listeners.size) {
      const reload = () => { void this.refresh(); };
      const stop = onHubEvent("assistant_message_reactions", msg => {
        if (msg.machine_id !== this.mid || msg.session_id !== this.sid) return;
        if (typeof msg.revision === "number" && msg.revision <= this.completeSnapshotRevision && (!msg.history || msg.history === this.history)) return;
        reload();
      });
      const reconnect = onHubEvent("hello", reload);
      this.unsubscribe = () => { stop(); reconnect(); };
      reload();
    }
    const set = this.listeners.get(id) ?? new Set();
    this.listeners.set(id, set);
    set.add(listener);
    return () => {
      set.delete(listener);
      if (!set.size) this.listeners.delete(id);
      if (!this.listeners.size) this.unsubscribe?.();
    };
  }

  get idle() { return !this.listeners.size && !this.intents.size; }

  view(id: string, fingerprint: string): View {
    if (!this.history || (this.expectedHistory && this.history !== this.expectedHistory)) return empty;
    const pair = this.rows.get(id);
    const intent = this.intents.get(id);
    const matches = (entry?: Reaction) => !entry || (entry.source_fingerprint ?? "") === fingerprint;
    const owner = intent && intent.fingerprint === fingerprint ? intent.key ?? undefined : matches(pair?.owner) ? pair?.owner?.key : undefined;
    const assistant = matches(pair?.assistant) ? pair?.assistant?.key : undefined;
    const canWrite = this.canWrite && matches(pair?.owner) && matches(pair?.assistant) && (!intent || intent.fingerprint === fingerprint);
    const key = JSON.stringify([id, fingerprint]);
    const existing = this.views.get(key);
    if (existing && existing.owner === owner && existing.assistant === assistant && existing.canWrite === canWrite && existing.pending === !!intent) return existing;
    const view = { owner, assistant, canWrite, pending: !!intent };
    this.views.set(key, view);
    return view;
  }

  private emit(id?: string) {
    if (id) this.listeners.get(id)?.forEach(fn => fn());
    else this.listeners.forEach(set => set.forEach(fn => fn()));
  }

  // Publish one complete generation at a time. A partial read is only evidence for the requested items.
  private apply(page: Page, ids?: string[]) {
    if (this.history === page.history && page.revision < this.seenRevision) return;
    if (this.history !== page.history) {
      if (ids) return;
      this.completeSnapshotRevision = -1;
      this.history = page.history;
      this.views.clear();
    }
    this.seenRevision = page.revision;
    this.canWrite = page.can_write;
    if (ids) ids.forEach(id => this.rows.delete(id));
    else {
      this.rows.clear();
      this.completeSnapshotRevision = page.revision;
    }
    for (const row of page.items ?? []) {
      if (row.actor === "owner" || row.actor === "assistant") {
        this.rows.set(row.item_id, { ...this.rows.get(row.item_id), [row.actor]: row });
      }
    }
    this.emit();
  }

  refresh() {
    if (this.loading) {
      this.again = true;
      return this.loading;
    }
    this.loading = this.readPages().finally(() => {
      this.loading = undefined;
      if (this.again) {
        this.again = false;
        void this.refresh();
      }
    });
    return this.loading;
  }

  private async readPages() {
    for (let attempt = 0; attempt < 3; attempt++) {
      try {
        const first = await api<Page>(this.path, this.options());
        let cursor = first.next_cursor;
        const collected = [...first.items ?? []];
        while (cursor) {
          const next = await api<Page>(this.path, { ...this.options(), query: { cursor } });
          if (first.history !== next.history || first.revision !== next.revision) throw new ApiError(409, "stale_snapshot", {});
          collected.push(...next.items);
          cursor = next.next_cursor;
        }
        this.apply({ ...first, items: collected });
        return;
      } catch (err) {
        if (err instanceof ApiError && err.status === 409) continue;
        if (err instanceof ApiError && [401, 403, 404, 410].includes(err.status)) {
          this.history = "";
          this.rows.clear();
          this.completeSnapshotRevision = -1;
          this.emit();
        }
        return;
      }
    }
  }

  async window(ids: string[]) {
    this.apply(await api<Page>(this.path, { ...this.options(), query: { item_ids: ids.join(",") } }), ids);
  }

  choose(id: string, fingerprint: string, key: string, failed: () => void) {
    const current = this.view(id, fingerprint);
    if (!current.canWrite) return;
    const intent = { key: current.owner === key ? null : key, fingerprint, failed };
    this.intents.set(id, intent);
    this.emit(id);
    if (!current.pending) return this.flush(id, this.history);
  }

  // Coalesce taps per item. A queued choice may only follow its own confirmed predecessor.
  private async flush(id: string, history: string) {
    while (this.intents.has(id)) {
      const intent = this.intents.get(id)!;
      const old = this.rows.get(id)?.owner;
      if ((old?.key ?? null) === intent.key) break;
      const json = {
        history, item_id: id, key: intent.key ?? old?.key, source_fingerprint: intent.fingerprint,
        expected_item_revision: old?.revision ?? 0, op_id: uuid(),
      };
      const write = () => api<Receipt>(this.path, { ...this.options(), method: intent.key ? "PUT" : "DELETE", json });
      try {
        const result = await write().catch(err => {
          if (err instanceof ApiError && err.status < 500 && !err.bodyReadFailed) throw err;
          return write();
        });
        if (result.history !== this.history || history !== this.history) {
          intent.failed();
          await this.refresh();
          break;
        }
        // A newer broadcast may have completed its read before our HTTP receipt arrived.
        if (result.revision < this.seenRevision) {
          await this.refresh();
          if (history !== this.history || this.rows.get(id)?.owner?.revision !== result.item?.revision) {
            intent.failed();
            break;
          }
          if (intent === this.intents.get(id)) break;
          continue;
        }
        this.rows.set(id, { ...this.rows.get(id), owner: result.item });
        this.seenRevision = result.revision;
        if (result.changed && !result.replayed && result.base_revision === this.completeSnapshotRevision &&
          result.revision === result.base_revision + 1) this.completeSnapshotRevision = result.revision;
        else if (this.completeSnapshotRevision < this.seenRevision) void this.refresh();
        if (intent === this.intents.get(id)) break;
      } catch {
        intent.failed();
        await this.window([id]).catch(() => undefined);
        void this.refresh();
        break;
      }
    }
    this.intents.delete(id);
    this.emit(id);
  }
}

function getReactionCache(mid: string, sid: string, history: string | undefined, manager: string | undefined, owner: string) {
  const key = JSON.stringify([owner, manager, mid, sid, history]);
  if (!caches.has(key)) {
    for (const [k, prior] of caches) {
      if (caches.size < 16) break;
      if (prior.idle) caches.delete(k);
    }
    caches.set(key, new ReactionCache(mid, sid, history, manager, owner));
  }
  return caches.get(key)!;
}

export function useReactions(mid: string, sid: string, history: string | undefined, manager: string | undefined, id: string, fingerprint: string) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const cache = useMemo(() => getReactionCache(mid, sid, history, manager, owner), [owner, manager, mid, sid, history]);
  const subscribe = useMemo(() => (fn: () => void) => cache.watch(id, fn), [cache, id]);
  const current = () => cache.view(id, fingerprint);
  const view = useSyncExternalStore(subscribe, current, current);
  return { view, choose: (key: string, failed: () => void) => cache.choose(id, fingerprint, key, failed) };
}

const noopSubscribe = () => () => {};
const alwaysFalse = () => false;

export function useReactionCanWrite(
  source: { mid: string; sid: string; item: string; fingerprint?: string } | undefined,
  history: string | undefined,
  manager: string | undefined,
  enabled: boolean,
): boolean {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const mid = source?.mid;
  const sid = source?.sid;
  const item = source?.item ?? "";
  const fingerprint = source?.fingerprint ?? "";
  const cache = useMemo(
    () => (enabled && mid && sid ? getReactionCache(mid, sid, history, manager, owner) : null),
    [enabled, owner, manager, mid, sid, history],
  );
  const subscribe = useMemo(() => (cache ? (fn: () => void) => cache.watch(item, fn) : noopSubscribe), [cache, item]);
  const snapshot = useMemo(() => (cache ? () => cache.view(item, fingerprint).canWrite : alwaysFalse), [cache, item, fingerprint]);
  return useSyncExternalStore(subscribe, snapshot, snapshot);
}
