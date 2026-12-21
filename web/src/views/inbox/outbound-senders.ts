import { useCallback, useEffect, useRef, useState } from "react";
import { api, ApiError, enc, onCredentialChange } from "../../lib/api";
import { isDone, type InboxItem } from "../../lib/inbox";
import { itemPath } from "../../lib/inbox-more";
import { itemHeaders, MANAGER_HEADER, onDefaultManager, otherManager, withManager } from "../../lib/manager-choice";
import type { SenderOption } from "../../lib/types";

export const SENDERS_TTL_MS = 30_000;
export const MAX_SENDERS_CACHE_ENTRIES = 100;

export interface InboxSendersResponse {
  options?: SenderOption[];
  default_sender?: string;
}

export interface InboxSendersSnapshot {
  options: SenderOption[];
  defaultSender: string;
}

const EMPTY_SENDERS: InboxSendersSnapshot = { options: [], defaultSender: "" };

interface CacheEntry {
  at: number;
  data: InboxSendersSnapshot;
}

interface InFlightEntry {
  token: number;
  promise: Promise<InboxSendersSnapshot | null>;
}

const cache = new Map<string, CacheEntry>();
const inFlight = new Map<string, InFlightEntry>();
const invalidationListeners = new Map<string, Set<() => void>>();
const focusCleared = new WeakMap<Event, Set<string>>();
const messagingCache = new Map<string, CacheEntry>();
const messagingInFlight = new Map<string, InFlightEntry>();
const messagingInvalidationListeners = new Map<string, Set<() => void>>();
const messagingFocusCleared = new WeakMap<Event, Set<string>>();
let nextToken = 0;

function clearSendersCache(): void {
  cache.clear();
  inFlight.clear();
  messagingCache.clear();
  messagingInFlight.clear();
}

if (typeof onCredentialChange === "function") {
  onCredentialChange(() => {
    clearSendersCache();
  });
}

if (typeof onDefaultManager === "function") {
  onDefaultManager(() => {
    clearSendersCache();
  });
}

function normalizedManager(manager?: string, headers?: Record<string, string>): string {
  const raw = headers?.[MANAGER_HEADER] ?? manager;
  return (typeof otherManager === "function" ? otherManager(raw) : raw) ?? "";
}

function itemScopeKey(itemId: string, manager?: string, headers?: Record<string, string>): string {
  return `${normalizedManager(manager, headers)}\0${itemId}`;
}

function cacheKeyOf(itemId: string, manager?: string, version?: number, headers?: Record<string, string>): string {
  return `${itemScopeKey(itemId, manager, headers)}\0${version === undefined ? "" : String(version)}`;
}

function sanitizeSendersResponse(raw: unknown): InboxSendersSnapshot {
  if (!raw || typeof raw !== "object") return EMPTY_SENDERS;
  const obj = raw as InboxSendersResponse;
  const options = Array.isArray(obj.options)
    ? obj.options.filter((o): o is SenderOption => Boolean(o && typeof o === "object" && typeof o.label === "string"))
    : [];
  const defaultSender = typeof obj.default_sender === "string" ? obj.default_sender : "";
  return { options, defaultSender };
}

function readFreshCacheFrom(store: Map<string, CacheEntry>, key: string, now = Date.now()): InboxSendersSnapshot | null {
  const entry = store.get(key);
  if (!entry) return null;
  if (now - entry.at >= SENDERS_TTL_MS) {
    store.delete(key);
    return null;
  }
  return entry.data;
}

function writeCacheTo(store: Map<string, CacheEntry>, key: string, data: InboxSendersSnapshot, now = Date.now()): void {
  store.delete(key);
  while (store.size >= MAX_SENDERS_CACHE_ENTRIES) {
    const oldest = store.keys().next().value;
    if (oldest === undefined) break;
    store.delete(oldest);
  }
  store.set(key, { at: now, data });
}

function readFreshCache(key: string, now = Date.now()): InboxSendersSnapshot | null {
  return readFreshCacheFrom(cache, key, now);
}

function writeCache(key: string, data: InboxSendersSnapshot, now = Date.now()): void {
  writeCacheTo(cache, key, data, now);
}

/** Whether a raw source name (e.g. on a task draft card before InboxItem loads) is an IM source supporting sender options. */
export function isEligibleSenderSource(source?: string): boolean {
  return source === "lark" || source === "larkcli";
}

/** Whether an open InboxItem is eligible for GET /api/v1/inbox/{id}/senders (mirrors server extractInboxOutboundSpec). */
export function isEligibleInboxSenderItem(item?: InboxItem): boolean {
  if (!item || isDone(item) || item.mail || item.doc || item.moment) return false;
  if (item.source === "lark" && item.lark && !item.connector) {
    return Boolean(item.lark.feed_id?.trim());
  }
  if (item.source === "larkcli" && item.connector?.can_reply) {
    return Boolean(item.connector.thread?.trim());
  }
  return false;
}

/** Error codes returned by /suggestion or /reply that mean cached sender options may be stale. */
export function isSenderInvalidationCode(code?: string): boolean {
  return code === "invalid_sender_selection"
    || code === "outbound_sender_changed"
    || code === "inbox_bot_not_in_chat"
    || code === "inbox_source_signed_out";
}

export interface FetchInboxSendersParams {
  itemId: string;
  manager?: string;
  version?: number;
  headers?: Record<string, string>;
  force?: boolean;
}

/** Lazily fetches GET /api/v1/inbox/{id}/senders with 30s TTL cache and in-flight Promise deduplication.
 *  Returns null on network/HTTP failure (e.g. 404 on an older hub) so callers fail open to default send without throwing. */
export function fetchInboxSenders({
  itemId,
  manager,
  version,
  headers,
  force = false,
}: FetchInboxSendersParams): Promise<InboxSendersSnapshot | null> {
  const key = cacheKeyOf(itemId, manager, version, headers);
  if (!force) {
    const cached = readFreshCache(key);
    if (cached) return Promise.resolve(cached);
    const pending = inFlight.get(key);
    if (pending) return pending.promise;
  } else {
    cache.delete(key);
    inFlight.delete(key);
  }

  const token = ++nextToken;
  const query = version !== undefined && Number.isInteger(version) && version >= 0
    ? `?version=${version}`
    : "";
  const reqHeaders = headers ?? itemHeaders(manager);
  const promise = api<InboxSendersResponse>(`${itemPath(itemId)}/senders${query}`, { headers: reqHeaders, dedupe: false })
    .then((res) => {
      const data = sanitizeSendersResponse(res);
      if (inFlight.get(key)?.token === token) {
        inFlight.delete(key);
        writeCache(key, data);
      }
      return data;
    })
    .catch(() => {
      if (inFlight.get(key)?.token === token) {
        inFlight.delete(key);
      }
      return null;
    });

  inFlight.set(key, { token, promise });
  return promise;
}

/** Evicts cached and in-flight sender entries for an inbox item and notifies mounted pickers to refresh. */
export function invalidateInboxSenders(itemId: string, manager?: string): void {
  const scope = itemScopeKey(itemId, manager);
  const prefix = `${scope}\0`;
  for (const key of [...cache.keys()]) {
    if (key.startsWith(prefix)) cache.delete(key);
  }
  for (const key of [...inFlight.keys()]) {
    if (key.startsWith(prefix)) inFlight.delete(key);
  }
  const listeners = invalidationListeners.get(scope);
  if (listeners) {
    for (const notify of [...listeners]) notify();
  }
}

/** Clears all cached sender entries, in-flight trackers, and listeners (test isolation). */
export function resetInboxSendersCacheForTests(): void {
  cache.clear();
  inFlight.clear();
  invalidationListeners.clear();
  messagingCache.clear();
  messagingInFlight.clear();
  messagingInvalidationListeners.clear();
  nextToken = 0;
}

/** Alias for clearing both inbox and messaging sender caches in tests. */
export function resetMessagingSendersCacheForTests(): void {
  resetInboxSendersCacheForTests();
}

export interface UseInboxSendersParams {
  itemId?: string;
  manager?: string;
  version?: number;
  headers?: Record<string, string>;
  enabled: boolean;
  /** Re-fetch on window focus so changes made in Settings or chat membership apply immediately. Default true. */
  refreshOnFocus?: boolean;
}

export interface UseInboxSendersResult {
  options: SenderOption[];
  defaultSender: string;
  loading: boolean;
  refresh: () => void;
}

/** React hook that lazily loads GET /api/v1/inbox/{id}/senders only when `enabled` is true.
 *  Ignores stale responses across item/manager/version changes or unmount, keeps callers gated while
 *  loading and unlocks default send after older-hub 404 or empty options, and refreshes on focus or invalidation. */
export function useInboxSenders({
  itemId,
  manager,
  version,
  headers,
  enabled,
  refreshOnFocus = true,
}: UseInboxSendersParams): UseInboxSendersResult {
  const effectiveManager = normalizedManager(manager, headers);
  const activeKey = enabled && itemId ? cacheKeyOf(itemId, effectiveManager, version) : "";
  const [state, setState] = useState<{ key: string; data: InboxSendersSnapshot; loading: boolean }>(() => {
    if (!activeKey) return { key: "", data: EMPTY_SENDERS, loading: false };
    const cached = readFreshCache(activeKey);
    return cached
      ? { key: activeKey, data: cached, loading: false }
      : { key: activeKey, data: EMPTY_SENDERS, loading: true };
  });

  const seqRef = useRef(0);
  const headersRef = useRef(headers);
  headersRef.current = headers;

  const load = useCallback((force: boolean) => {
    if (!enabled || !itemId || !activeKey) return;
    const seq = ++seqRef.current;
    if (!force) {
      const cached = readFreshCache(activeKey);
      if (cached) {
        setState((prev) => (prev.key === activeKey && !prev.loading && prev.data === cached ? prev : { key: activeKey, data: cached, loading: false }));
        return;
      }
    }
    setState((prev) => ({
      key: activeKey,
      data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
      loading: true,
    }));
    void fetchInboxSenders({
      itemId,
      manager: effectiveManager || undefined,
      version,
      headers: headersRef.current,
      force,
    }).then((data) => {
      if (seqRef.current !== seq) return;
      setState((prev) => {
        if (data === null) {
          // On failure (e.g. older server 404 or transient network blip), keep existing same-key options if any,
          // or stay empty so default send is never broken on legacy hubs.
          return {
            key: activeKey,
            data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
            loading: false,
          };
        }
        return { key: activeKey, data, loading: false };
      });
    });
  }, [activeKey, effectiveManager, enabled, itemId, version]);

  useEffect(() => {
    if (!enabled || !itemId || !activeKey) {
      seqRef.current++;
      setState((prev) => (prev.key === "" && !prev.loading && prev.data === EMPTY_SENDERS ? prev : { key: "", data: EMPTY_SENDERS, loading: false }));
      return;
    }
    load(false);
    const scope = itemScopeKey(itemId, effectiveManager);
    // invalidateInboxSenders already evicted cache & inFlight before notifying; share one fresh request across siblings.
    const onInvalidate = () => load(false);
    let set = invalidationListeners.get(scope);
    if (!set) {
      set = new Set();
      invalidationListeners.set(scope, set);
    }
    set.add(onInvalidate);
    const onFocus = (e: Event) => {
      let cleared = focusCleared.get(e);
      if (!cleared) {
        cleared = new Set();
        focusCleared.set(e, cleared);
      }
      if (!cleared.has(activeKey)) {
        cleared.add(activeKey);
        cache.delete(activeKey);
        inFlight.delete(activeKey);
      }
      load(false);
    };
    if (refreshOnFocus && typeof window !== "undefined") {
      window.addEventListener("focus", onFocus);
    }
    return () => {
      seqRef.current++;
      set?.delete(onInvalidate);
      if (set && set.size === 0) invalidationListeners.delete(scope);
      if (refreshOnFocus && typeof window !== "undefined") {
        window.removeEventListener("focus", onFocus);
      }
    };
  }, [activeKey, effectiveManager, enabled, itemId, load, refreshOnFocus]);

  const refresh = useCallback(() => {
    load(true);
  }, [load]);

  const current = state.key === activeKey
    ? state
    : activeKey
      ? { data: readFreshCache(activeKey) ?? EMPTY_SENDERS, loading: !readFreshCache(activeKey) }
      : { data: EMPTY_SENDERS, loading: false };

  return {
    options: current.data.options,
    defaultSender: current.data.defaultSender,
    loading: current.loading,
    refresh,
  };
}

// ── Surface 4: Messaging composer senders & outbound dispatch ────────────────

function messagingScopeKey(
  source: string,
  conversationId: string,
  manager?: string,
  headers?: Record<string, string>,
): string {
  return `${normalizedManager(manager, headers)}\0${source}\0${conversationId}`;
}

function messagingCacheKeyOf(
  source: string,
  conversationId: string,
  account?: string,
  replyTo?: string,
  thread?: boolean,
  manager?: string,
  headers?: Record<string, string>,
): string {
  const effectiveThread = Boolean(replyTo && thread);
  return `${messagingScopeKey(source, conversationId, manager, headers)}\0${account ?? ""}\0${replyTo ?? ""}\0${effectiveThread ? "1" : "0"}`;
}

function messagingSendersPath(
  source: string,
  conversationId: string,
  account?: string,
  replyTo?: string,
  thread?: boolean,
  manager?: string,
): string {
  const sp = new URLSearchParams();
  if (account) sp.set("account", account);
  if (replyTo) {
    sp.set("reply_to", replyTo);
    if (thread) sp.set("thread", "1");
  }
  const q = sp.toString();
  const base = `/messaging/${enc(source)}/conversations/${enc(conversationId)}/senders${q ? `?${q}` : ""}`;
  return withManager(base, manager);
}

export interface FetchMessagingSendersParams {
  source: string;
  conversationId: string;
  account?: string;
  replyTo?: string;
  thread?: boolean;
  manager?: string;
  headers?: Record<string, string>;
  force?: boolean;
}

/** Lazily fetches GET /api/v1/messaging/{source}/conversations/{id}/senders with 30s TTL cache,
 *  in-flight Promise deduplication, and `dedupe: false` so forced/focus refreshes never attach to stale GETs.
 *  Returns null on network/HTTP failure (e.g. older-hub 404) so callers fail open to native default send. */
export function fetchMessagingSenders({
  source,
  conversationId,
  account,
  replyTo,
  thread = false,
  manager,
  headers,
  force = false,
}: FetchMessagingSendersParams): Promise<InboxSendersSnapshot | null> {
  const effectiveManager = normalizedManager(manager, headers);
  const key = messagingCacheKeyOf(source, conversationId, account, replyTo, thread, effectiveManager || undefined, headers);
  if (!force) {
    const cached = readFreshCacheFrom(messagingCache, key);
    if (cached) return Promise.resolve(cached);
    const pending = messagingInFlight.get(key);
    if (pending) return pending.promise;
  } else {
    messagingCache.delete(key);
    messagingInFlight.delete(key);
  }

  const token = ++nextToken;
  const reqHeaders = headers ?? itemHeaders(effectiveManager || undefined);
  const path = messagingSendersPath(source, conversationId, account, replyTo, thread, effectiveManager || undefined);
  const promise = api<InboxSendersResponse>(path, { headers: reqHeaders, dedupe: false })
    .then((res) => {
      const data = sanitizeSendersResponse(res);
      if (messagingInFlight.get(key)?.token === token) {
        messagingInFlight.delete(key);
        writeCacheTo(messagingCache, key, data);
      }
      return data;
    })
    .catch(() => {
      if (messagingInFlight.get(key)?.token === token) {
        messagingInFlight.delete(key);
      }
      return null;
    });

  messagingInFlight.set(key, { token, promise });
  return promise;
}

/** Evicts cached and in-flight sender entries for a messaging conversation across all account/reply/thread keys
 *  and notifies mounted composer hooks to refresh (sharing one fresh request per key across siblings). */
export function invalidateMessagingSenders(source: string, conversationId: string, manager?: string): void {
  const scope = messagingScopeKey(source, conversationId, manager);
  const prefix = `${scope}\0`;
  for (const key of [...messagingCache.keys()]) {
    if (key.startsWith(prefix)) messagingCache.delete(key);
  }
  for (const key of [...messagingInFlight.keys()]) {
    if (key.startsWith(prefix)) messagingInFlight.delete(key);
  }
  const listeners = messagingInvalidationListeners.get(scope);
  if (listeners) {
    for (const notify of [...listeners]) notify();
  }
}

export interface UseMessagingSendersParams {
  source?: string;
  conversationId?: string;
  account?: string;
  replyTo?: string;
  thread?: boolean;
  manager?: string;
  headers?: Record<string, string>;
  enabled: boolean;
  /** Re-fetch on window focus so changes made in Settings or chat membership apply immediately. Default true. */
  refreshOnFocus?: boolean;
}

/** React hook that lazily loads GET /api/v1/messaging/{source}/conversations/{id}/senders when `enabled` is true.
 *  Re-fetches automatically when source, conversationId, account, replyTo, or thread changes, keeps send gated
 *  while loading, unlocks native default send on 404/empty options, and shares focus/invalidation refreshes. */
export function useMessagingSenders({
  source,
  conversationId,
  account,
  replyTo,
  thread = false,
  manager,
  headers,
  enabled,
  refreshOnFocus = true,
}: UseMessagingSendersParams): UseInboxSendersResult {
  const effectiveManager = normalizedManager(manager, headers);
  const effectiveThread = Boolean(replyTo && thread);
  const activeKey = enabled && source && conversationId
    ? messagingCacheKeyOf(source, conversationId, account, replyTo, effectiveThread, effectiveManager || undefined)
    : "";
  const [state, setState] = useState<{ key: string; data: InboxSendersSnapshot; loading: boolean }>(() => {
    if (!activeKey) return { key: "", data: EMPTY_SENDERS, loading: false };
    const cached = readFreshCacheFrom(messagingCache, activeKey);
    return cached
      ? { key: activeKey, data: cached, loading: false }
      : { key: activeKey, data: EMPTY_SENDERS, loading: true };
  });

  const seqRef = useRef(0);
  const headersRef = useRef(headers);
  headersRef.current = headers;

  const load = useCallback((force: boolean) => {
    if (!enabled || !source || !conversationId || !activeKey) return;
    const seq = ++seqRef.current;
    if (!force) {
      const cached = readFreshCacheFrom(messagingCache, activeKey);
      if (cached) {
        setState((prev) => (prev.key === activeKey && !prev.loading && prev.data === cached ? prev : { key: activeKey, data: cached, loading: false }));
        return;
      }
    }
    setState((prev) => ({
      key: activeKey,
      data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
      loading: true,
    }));
    void fetchMessagingSenders({
      source,
      conversationId,
      account,
      replyTo,
      thread: effectiveThread,
      manager: effectiveManager || undefined,
      headers: headersRef.current,
      force,
    }).then((data) => {
      if (seqRef.current !== seq) return;
      setState((prev) => {
        if (data === null) {
          return {
            key: activeKey,
            data: prev.key === activeKey ? prev.data : EMPTY_SENDERS,
            loading: false,
          };
        }
        return { key: activeKey, data, loading: false };
      });
    });
  }, [account, activeKey, conversationId, effectiveManager, effectiveThread, enabled, replyTo, source]);

  useEffect(() => {
    if (!enabled || !source || !conversationId || !activeKey) {
      seqRef.current++;
      setState((prev) => (prev.key === "" && !prev.loading && prev.data === EMPTY_SENDERS ? prev : { key: "", data: EMPTY_SENDERS, loading: false }));
      return;
    }
    load(false);
    const scope = messagingScopeKey(source, conversationId, effectiveManager || undefined);
    const onInvalidate = () => load(false);
    let set = messagingInvalidationListeners.get(scope);
    if (!set) {
      set = new Set();
      messagingInvalidationListeners.set(scope, set);
    }
    set.add(onInvalidate);
    const onFocus = (e: Event) => {
      let cleared = messagingFocusCleared.get(e);
      if (!cleared) {
        cleared = new Set();
        messagingFocusCleared.set(e, cleared);
      }
      if (!cleared.has(activeKey)) {
        cleared.add(activeKey);
        messagingCache.delete(activeKey);
        messagingInFlight.delete(activeKey);
      }
      load(false);
    };
    if (refreshOnFocus && typeof window !== "undefined") {
      window.addEventListener("focus", onFocus);
    }
    return () => {
      seqRef.current++;
      set?.delete(onInvalidate);
      if (set && set.size === 0) messagingInvalidationListeners.delete(scope);
      if (refreshOnFocus && typeof window !== "undefined") {
        window.removeEventListener("focus", onFocus);
      }
    };
  }, [activeKey, conversationId, effectiveManager, enabled, load, refreshOnFocus, source]);

  const refresh = useCallback(() => {
    load(true);
  }, [load]);

  const current = state.key === activeKey
    ? state
    : activeKey
      ? (() => {
          const cached = readFreshCacheFrom(messagingCache, activeKey);
          return cached ? { data: cached, loading: false } : { data: EMPTY_SENDERS, loading: true };
        })()
      : { data: EMPTY_SENDERS, loading: false };

  return {
    options: current.data.options,
    defaultSender: current.data.defaultSender,
    loading: current.loading,
    refresh,
  };
}

export interface MessagingOutboundMention {
  ref: string;
  name: string;
}

export interface MessagingOutboundRequest {
  selected_sender: string;
  text: string;
  client_id: string;
  account?: string;
  reply_to?: string;
  thread?: boolean;
  mentions?: MessagingOutboundMention[];
}

export interface MessagingOutboundResponse {
  message_ref?: string;
  message_id?: string;
  already?: boolean;
  outcome: string;
  connector?: string;
  ledger_row?: number;
}

/** Dispatches POST /api/v1/messaging/{source}/conversations/{id}/outbound with the exact wire fields
 *  expected by server/internal/extmgr/messaging_outbound.go. */
export function sendMessagingOutbound(
  source: string,
  conversationId: string,
  body: MessagingOutboundRequest,
  manager?: string,
  headers?: Record<string, string>,
): Promise<MessagingOutboundResponse> {
  const effectiveManager = normalizedManager(manager, headers);
  const reqHeaders = headers ?? itemHeaders(effectiveManager || undefined);
  const path = withManager(
    `/messaging/${enc(source)}/conversations/${enc(conversationId)}/outbound`,
    effectiveManager || undefined,
  );
  const payload: MessagingOutboundRequest = {
    selected_sender: body.selected_sender,
    text: body.text,
    client_id: body.client_id,
    ...(body.account ? { account: body.account } : {}),
    ...(body.reply_to ? { reply_to: body.reply_to } : {}),
    ...(body.reply_to && body.thread ? { thread: true } : {}),
    ...(body.mentions?.length ? { mentions: body.mentions } : {}),
  };
  return api<MessagingOutboundResponse>(path, {
    method: "POST",
    json: payload,
    headers: reqHeaders,
  });
}

/** Whether the active sender switches away from the conversation's native default channel
 *  (requiring POST /api/v1/messaging/{source}/conversations/{id}/outbound and blocking native-only attachments). */
export function isAlternateMessagingSender(
  selection: { hasOptions: boolean; defaultKey: string; selected?: SenderOption; options?: readonly SenderOption[] },
  source: string,
): boolean {
  if (!selection.hasOptions || !selection.selected) return false;
  if (!selection.defaultKey) return true;
  if (selection.selected.key !== selection.defaultKey || selection.selected.connector !== source) return true;
  // If the same connector exposes multiple distinct identities (e.g. bot + user), native send has no selected_sender
  // field and must route through /outbound so the server enforces the explicit choice.
  const sameConnectorMultipleIdentities = Boolean(
    selection.options?.some((o) => o.connector === source && o.identity !== selection.selected?.identity),
  );
  return sameConnectorMultipleIdentities;
}

/** Maps composer mention picks (`{ user_id, name }`) into the structured `{ ref, name }` array accepted by
 *  server/internal/extmgr/messaging_outbound.go, dropping blank/conflicting entries. */
export function toMessagingOutboundMentions(
  mentions?: readonly { user_id: string; name: string }[],
): MessagingOutboundMention[] | undefined {
  if (!mentions?.length) return undefined;
  const out: MessagingOutboundMention[] = [];
  const seenRefs = new Set<string>();
  const seenNames = new Set<string>();
  for (const m of mentions) {
    const ref = m.user_id?.trim() ?? "";
    const name = m.name?.trim() ?? "";
    if (!ref || /\s/.test(ref) || !name || name.includes("@")) continue;
    const dedupeRef = ref.toLowerCase() === "all" ? "all" : ref;
    if (seenRefs.has(dedupeRef) || seenNames.has(name)) continue;
    seenRefs.add(dedupeRef);
    seenNames.add(name);
    out.push({ ref, name });
  }
  return out.length ? out : undefined;
}

export interface OutboundAttemptSpec {
  selectedSender: string;
  text: string;
  replyTo?: string;
  thread?: boolean;
  mentions?: readonly MessagingOutboundMention[];
}

/** Stable fingerprint for client_id reuse across ambiguous retries; any text, sender, reply, thread, or mention
 *  edit changes the fingerprint so a fresh client_id is minted. */
export function outboundAttemptFingerprint(spec: OutboundAttemptSpec): string {
  return JSON.stringify([
    spec.selectedSender,
    spec.text,
    spec.replyTo ?? "",
    Boolean(spec.replyTo && spec.thread),
    (spec.mentions ?? []).map((m) => [m.ref, m.name]),
  ]);
}

/** True when an outbound send error explicitly confirmed nothing was delivered (safe to mint a fresh client_id). */
export function isConfirmedUndeliveredError(e: unknown): boolean {
  if (!(e instanceof ApiError)) return false;
  if (e.body.delivered === "none") return true;
  return e.status >= 400 && e.status < 500 && e.body.delivered !== "unknown";
}

/** True when an outbound send error means cached /senders options should be invalidated and refreshed. */
export function shouldInvalidateMessagingSenders(e: unknown): boolean {
  if (!(e instanceof ApiError)) return false;
  return isSenderInvalidationCode(e.code)
    || e.code === "outbound_send_refused"
    || e.code === "outbound_send_unavailable"
    || e.body.delivered === "none";
}
