import { type SignOutDiagnostics, type SignOutReason, storedCredentials, storeCredentials, OP_HEADERS, compatibleEnvelope, requestForHub } from "./compatibility";
// REST client for the hub. The page is served by the hub itself (same origin), so every path is relative.

import { MANAGER_HEADER, defaultManager, managerHeaderFor, shownManager } from "./manager-choice";
import { BASE } from "./base";
import { edgeAuthStatus, hubAuthRejected, hubRequestId, intercepted, reloadForSignIn, responseContentType } from "./edge-auth";
import { requestCrumb } from "./error-hook";
import { currentLanguage, t } from "../i18n";
import { HubUnreachableError, isNetworkFailure, isProgramError } from "./network-failure";
import type { Item } from "./types";
import { clearFeedCache } from "./feed-cache";
import { credentialEpoch, renewCredentialEpoch } from "./credential-epoch";
import { clientInstance } from "./device-id";
import { CLIENT_FEATURES, CLIENT_HEADERS, READ_TIMEOUT_MS, setClientHeaders } from "./early-contract";
import { thumbEpoch } from "./thumb-epoch";

export { CLIENT_FEATURES, CLIENT_PLATFORM, CLIENT_PROTOCOL, CLIENT_VERSION, MIN_HUB_PROTOCOL, READ_TIMEOUT_MS } from "./early-contract";

export type ClientCompatCode = "app_too_old" | "hub_too_old";
export interface ClientCompatRefusal {
  code: ClientCompatCode;
  message: string;
}

let compatRefusal: ClientCompatRefusal | null = null;
let observedSelfToken: { owner: string; id: string } | null = null;
const compatListeners = new Set<(refusal: ClientCompatRefusal) => void>();

export function clientCompatRefusal(): ClientCompatRefusal | null {
  return compatRefusal;
}

/** True once the Hub has rejected this open tab with app_too_old; halts non-recovery requests and auto-retries. */
export function isAppTooOld(): boolean {
  return compatRefusal?.code === "app_too_old";
}

/** True once the Hub has rejected this open tab with app_too_old; halts new business writes and auto-retries. */
export function isWriteBlockedByCompat(): boolean {
  return isAppTooOld();
}

export function onClientCompatRefusal(listener: (refusal: ClientCompatRefusal) => void): () => void {
  compatListeners.add(listener);
  return () => { compatListeners.delete(listener); };
}

export function noteClientCompatRefusal(code: ClientCompatCode, message = ""): void {
  const trimmed = message.trim();
  if (compatRefusal?.code === "app_too_old" && code !== "app_too_old") return;
  if (compatRefusal && compatRefusal.code === code && (!trimmed || compatRefusal.message === trimmed)) return;
  compatRefusal = { code, message: trimmed || compatRefusal?.message || "" };
  compatListeners.forEach((l) => l(compatRefusal!));
}

/** Clears latched compatibility refusal (used on sign-out reset and in unit tests). */
export function resetClientCompatRefusal(): void {
  compatRefusal = null;
  observedSelfToken = null;
}

export function isCompatCode(v: unknown): v is ClientCompatCode {
  return v === "app_too_old" || v === "hub_too_old";
}

function noteCompat409(status: number, data: Record<string, unknown>): void {
  if (status === 409 && isCompatCode(data.code)) noteClientCompatRefusal(data.code, typeof data.error === "string" ? data.error : "");
}

const RECOVERY_GET_RE = /^\/(?:health(?:\/deep)?|ready|auth\/(?:tokens|password\/state)|admin\/state|app\/android\/(?:latest|apk)|hub\/(?:recovery|update(?:\/(?:history|backup-scope|backups(?:\/[^/]+\/entries)?))?))$/;
const RECOVERY_POST_RE = /^\/(?:auth\/(?:tokens|browser-login\/(?:start|poll|confirm|approve)|password\/(?:start|finish|exchange))|admin\/(?:setup-code|setup|login|logout|reload)|hub\/(?:recovery\/bundles\/[^/]+\/(?:inspect|verify)|update\/backups\/[^/]+\/apply))$/;
const RECOVERY_SELF_TOKEN_DELETE_RE = /^\/auth\/tokens\/([^/]+)$/;

function normalizedApiPath(requestPath: string): string {
  try {
    return new URL(requestPath, "http://persona.invalid").pathname;
  } catch {
    return requestPath.split(/[?#]/, 1)[0];
  }
}

function noteObservedSelfToken(method: string, requestPath: string, owner: string | undefined, data: Record<string, unknown>): void {
  if (method.toUpperCase() !== "GET" || normalizedApiPath(requestPath) !== "/auth/tokens") return;
  if (typeof data.current === "string" && data.current) {
    observedSelfToken = { owner: owner ?? credentialOwner(), id: data.current };
  }
}

function knownSelfTokenId(): string {
  const stored = storedCredentials().tokenId;
  if (stored) return stored;
  return observedSelfToken && observedSelfToken.owner === credentialOwner() ? observedSelfToken.id : "";
}

function isAllowedDuringAppTooOld(method: string, requestPath: string): boolean {
  const verb = method.toUpperCase();
  const pathname = normalizedApiPath(requestPath);
  if (verb === "GET" || verb === "HEAD") return RECOVERY_GET_RE.test(pathname);
  if (verb === "DELETE") {
    const match = RECOVERY_SELF_TOKEN_DELETE_RE.exec(pathname);
    if (!match) return false;
    const currentId = knownSelfTokenId();
    if (!currentId) return false;
    try {
      return decodeURIComponent(match[1]) === currentId;
    } catch {
      return match[1] === currentId;
    }
  }
  if (verb === "POST") return RECOVERY_POST_RE.test(pathname);
  return false;
}

function isRequestBlockedByCompat(method: string, requestPath: string): boolean {
  return isAppTooOld() && !isAllowedDuringAppTooOld(method, requestPath);
}

function compatBlockedError(requestPath: string): ApiError {
  return new ApiError(409, compatRefusal?.message ?? "", { code: "app_too_old" }, true, undefined, requestPath);
}

let ownerToken: string | undefined;
let ownerEpoch: string | undefined;
let ownerGeneration = 0;
const credentialListeners = new Set<(owner: string) => void>();
interface SharedGetResult {
  data: unknown;
  rawText: string;
  isJson: boolean;
  headers: Headers;
  status: number;
}
interface InFlightGet {
  path: string;
  fetcher: typeof fetch;
  controller: AbortController;
  waiters: number;
  delivered: number;
  promise: Promise<SharedGetResult>;
  /** Timers waiting for a queued background fetch to start. */
  startWaiters?: Set<() => void>;
}
const inFlightGets = new Map<string, InFlightGet>();
function publishCredentialOwner(): string {
  inFlightGets.clear();
  const owner = `credential-${++ownerGeneration}`;
  credentialListeners.forEach((listener) => listener(owner));
  return owner;
}
/** Opaque in-memory auth partition; never expose credentials in tree keys or persisted drafts. */
export function credentialOwner(): string {
  const token = getToken();
  const epoch = credentialEpoch();
  if (token !== ownerToken || epoch !== ownerEpoch) {
    ownerToken = token;
    ownerEpoch = epoch;
    return publishCredentialOwner();
  }
  return `credential-${ownerGeneration}`;
}

/** Retire work when pairing or sign-out replaces its credential, including a return to the same token. */
export function onCredentialChange(listener: (owner: string) => void): () => void {
  credentialListeners.add(listener);
  return () => { credentialListeners.delete(listener); };
}

/** React editors follow the shared credential subscription and other tabs' storage changes. */
export function subscribeCredentialOwner(listener: () => void): () => void {
  const stop = onCredentialChange(listener);
  const storage = () => { credentialOwner(); };
  window.addEventListener("storage", storage);
  return () => { stop(); window.removeEventListener("storage", storage); };
}

const VIEW_TOKEN_KEY = "persona.viewToken";
let memoryViewToken = "";

/** Short-lived read-only view links issued for owner DM cards use the `jv_` prefix and never persist to localStorage. */
export function isViewLinkToken(token: string): boolean {
  return token.trim().startsWith("jv_");
}

export function getTemporaryViewToken(): string {
  if (memoryViewToken) return memoryViewToken;
  try {
    const stored = typeof sessionStorage === "undefined" ? "" : (sessionStorage.getItem(VIEW_TOKEN_KEY) ?? "");
    if (stored && isViewLinkToken(stored)) {
      memoryViewToken = stored;
      return stored;
    }
  } catch {
    // blocked sessionStorage falls back to in-memory only
  }
  return "";
}

export function setTemporaryViewToken(token: string) {
  const next = token.trim();
  if (!next || !isViewLinkToken(next)) {
    clearTemporaryViewToken();
    return;
  }
  if (next !== getTemporaryViewToken()) clearFeedCache();
  memoryViewToken = next;
  try {
    if (typeof sessionStorage !== "undefined") sessionStorage.setItem(VIEW_TOKEN_KEY, next);
  } catch {
    // blocked sessionStorage keeps the token in memory for the current view only
  }
  credentialOwner();
}

export function clearTemporaryViewToken() {
  const had = Boolean(memoryViewToken);
  memoryViewToken = "";
  try {
    if (typeof sessionStorage !== "undefined") sessionStorage.removeItem(VIEW_TOKEN_KEY);
  } catch {
    // ignore blocked storage
  }
  if (had) {
    clearFeedCache();
    credentialOwner();
  }
}

/** A persisted sign-in still wins over a view link. The tab's view link is checked first, so a page without one reads no
 *  persisted credentials: the store asks this when it is imported, also where no localStorage exists (tests under Node). */
export function isTemporaryViewSession(): boolean {
  return Boolean(getTemporaryViewToken()) && !storedCredentials().token;
}

export function getToken(): string {
  return storedCredentials().token || getTemporaryViewToken();
}

export function setToken(token: string, tokenId?: string, reason?: SignOutReason, diagnostics?: SignOutDiagnostics) {
  if (token !== getToken() || !token) clearFeedCache();
  if (!token) clearTemporaryViewToken();
  storeCredentials(token, tokenId, undefined, reason, diagnostics);
  credentialOwner();
}

/** A successful sign-in is a new owner even if the hub returned the same token. */
export function setPairedToken(token: string, tokenId?: string) {
  credentialOwner();
  clearTemporaryViewToken();
  storeCredentials(token, tokenId);
  const shared = renewCredentialEpoch();
  clearFeedCache();
  if (shared) credentialOwner();
  else {
    ownerToken = getToken();
    ownerEpoch = credentialEpoch();
    publishCredentialOwner();
  }
}

export class ApiError extends Error {
  status: number;
  body: Record<string, unknown>;
  isJson: boolean;
  /** The hub logs a failed request under this id (X-Request-Id): for a report, not for the message itself. */
  requestId?: string;
  /** The seconds the answer's Retry-After asks to wait before asking again (a busy model, #20110); none without one. */
  retryAfter?: number;
  constructor(status: number, message: string, body: Record<string, unknown>, isJson = true, requestId?: string, readonly requestPath?: string, retryAfter?: number,
    /** The status arrived but reading the body failed; distinct from a successfully read empty body. */
    readonly bodyReadFailed = false) {
    super(message);
    this.status = status;
    this.body = body;
    this.isJson = isJson;
    this.requestId = requestId;
    this.retryAfter = retryAfter;
  }
  get code(): string | undefined {
    const code = typeof this.body.code === "string" ? this.body.code : undefined;
    const path = this.requestPath?.split("?")[0];
    // Older hubs lost this business code. Match only their exact refusal on knowledge/recording routes,
    // never a phrase in an arbitrary internal error. Keep the original body for diagnostics.
    const knowledge = path === "/kb" || path?.startsWith("/kb/") || path === "/kb-search"
      || path === "/recordings" || path?.startsWith("/recordings/");
    if (knowledge && this.status === 503 && code === "internal" && this.body.detail === "the knowledge base is off") return "kb_disabled";
    return code;
  }
}

/** The reasons of a computer's history not_found that the hub words in a plain sentence of its own, in the reader's
 *  language (server apierr notFoundKeys: proto.NotFoundNoTranscript, NotFoundUnknownSession, NotFoundSessionUnreadable). */
const HUB_WORDED_HISTORY_REASONS = new Set(["no_transcript", "unknown_session", "session_unreadable"]);

/** A computer's 404 not_found about a session's history (#11450): it carries the computer's `reason`, or its words in
 * `detail`. The hub's own 404 (an unknown computer, a missing route) carries neither, and may answer otherwise later. */
export function sessionHistoryNotFound(e: unknown): e is ApiError {
  return e instanceof ApiError && e.status === 404 && e.code === "not_found" &&
    (typeof e.body.reason === "string" || typeof e.body.detail === "string");
}

type UnauthorizedReason = "http_401" | "ws_4001";
type UnauthorizedHandler = (reason?: UnauthorizedReason) => void;
let onUnauthorized: UnauthorizedHandler = () => {};
let latestHTTP401: SignOutDiagnostics | undefined;

/** Details of the HTTP 401 currently being dispatched; App reads them in the synchronous unauthorized callback. */
export function latestHttp401Diagnostics(): SignOutDiagnostics | undefined {
  return latestHTTP401;
}

/** Facts persisted with an HTTP sign-out; the route is reduced to a pattern before it reaches storage. */
function http401Diagnostics(path: string, res: Response, isJson: boolean): SignOutDiagnostics {
  return { route: path, status: res.status, contentType: responseContentType(res.headers), isJson };
}

/** Only the Hub's own refusal may end the session. The header is authoritative; an older Hub is recognized by its
 *  JSON error body. A non-JSON proxy refusal was handled as edge sign-in interception before this point.
 *
 *  Keep the legacy JSON fallback for now: a cached web shell can still reach an older Hub, the transport has no
 *  trustworthy Hub version to gate on (development builds are not semver-ordered), and not every Hub in a rolling
 *  upgrade carries the marker yet. Remove the fallback only once the supported Hub floor emits the marker on all its
 *  own auth refusals; until then a manager-relayed JSON 401 without the marker is a known false-positive risk. */
function isHub401(res: Response, isJson: boolean, data: Record<string, unknown>): boolean {
  return res.status === 401 && (hubAuthRejected(res) || (isJson && typeof data.error === "string"));
}
/** What a 401 does from now on; returns what it did before, for a caller that sets it only for a while. */
export function handleUnauthorized(fn: UnauthorizedHandler): UnauthorizedHandler {
  const before = onUnauthorized;
  onUnauthorized = fn;
  return before;
}

/** Trigger the registered unauthorized handler (e.g., when a temporary read-only WebSocket closes with 4001). */
export function notifyUnauthorized(): void {
  onUnauthorized("ws_4001");
}

/**
 * The pong timeout (seconds) this page asks the hub for in client_hello. The hub's default of 15 s is tight on a
 * high-latency link: a ping or its pong lost during a brief interruption can close the socket
 * (pong_timeout). 45 s rides through a switch yet stays under the page's own 70 s quiet
 * limit, so a dead link is still dropped. Only the timeout is asked for: the 20 s interval stays the hub's.
 */
export const CLIENT_PONG_TIMEOUT = 45;

/** The `timeout` for a read the hub itself gives `hubMs` or longer (a node that starts a CLI, a gateway): a few seconds
 *  past the hub's own limit, so the hub's error (which computer, which launcher) or a late answer comes first (#5035). */
export const pastHub = (hubMs: number): number => hubMs + 5_000;

/** The waits before a read's second and third try: a dropped connection or a proxy's 502 usually clears within seconds.
 *  None under Vitest, whose stub hubs answer once and whose failures would otherwise all wait these out. */
const readRetryMs = () => (import.meta.env.MODE === "test" ? [] : [300, 1_000]);

/** The hub did not answer a read within its time (`api`'s `timeout`). */
export class HubTimeoutError extends Error {
  constructor() {
    super(t("lib-api.hub_no_response"));
    this.name = "HubTimeoutError";
  }
}

type ApiOptions = RequestInit & { json?: unknown; query?: Record<string, string>; token?: string; tokenOwner?: string; isAuthContextCurrent?: () => boolean; onResponse?: (headers: Headers, status: number) => void; readBlob?: (response: Response, signal?: AbortSignal | null) => Promise<Blob>; allowHtmlResponse?: boolean; allowNotModified?: boolean; dedupe?: boolean; skipManagerSelection?: boolean };
type CallOptions = ApiOptions & { timeout?: number; lane?: "background" };

/** Detach in-flight GET entries so subsequent reads issue a fresh request (writes, store mutations, resets). */
export function invalidateInFlightGets(prefix?: string): void {
  if (!prefix) {
    inFlightGets.clear();
    return;
  }
  for (const [key, entry] of inFlightGets) {
    if (entry.path === prefix || entry.path.startsWith(`${prefix}?`) || entry.path.startsWith(`${prefix}/`)) {
      inFlightGets.delete(key);
    }
  }
}

function abortError(reason: unknown): DOMException {
  return isAbort(reason) ? reason : new DOMException("aborted", "AbortError");
}

// Of six HTTP/1.1 connections, leave at least four for initial reads, catch-up, expansion, sends, images and code chunks.
const BACKGROUND_READ_LIMIT = 2;
let activeBackgroundReads = 0;
const pendingBackgroundReads = new Set<() => void>();

function queueBackgroundRead<T>(signal: AbortSignal | null | undefined, run: () => Promise<T>): Promise<T> {
  if (signal?.aborted) return Promise.reject(abortError(signal.reason));
  return new Promise<T>((resolve, reject) => {
    const onAbort = () => {
      pendingBackgroundReads.delete(start);
      reject(abortError(signal?.reason));
    };
    const start = async () => {
      pendingBackgroundReads.delete(start);
      signal?.removeEventListener("abort", onAbort);
      activeBackgroundReads++;
      try {
        resolve(await run());
      } catch (e) {
        reject(e);
      } finally {
        activeBackgroundReads--;
        pendingBackgroundReads.values().next().value?.();
      }
    };
    if (activeBackgroundReads < BACKGROUND_READ_LIMIT) void start();
    else {
      pendingBackgroundReads.add(start);
      signal?.addEventListener("abort", onAbort, { once: true });
    }
  });
}

function backgroundContext(path: string, init: ApiOptions) {
  const owner = credentialOwner();
  const shown = shownManager();
  const fallback = defaultManager();
  // Pin enqueue-time credentials and routing even if a later attempt rebuilds its request headers.
  if (init.token === undefined) {
    init.token = getToken();
    init.tokenOwner = owner;
  }
  init.headers = new Headers(init.headers);
  const implicit = !init.skipManagerSelection && !init.headers.has(MANAGER_HEADER);
  const route = implicit ? managerHeaderFor(path) : undefined;
  if (route) init.headers.set(MANAGER_HEADER, route);
  init.skipManagerSelection = true;
  return {
    managers: [shown, fallback],
    check() {
      // Fence both the ambient login and the effective route, including a changed conversation pin.
      if (owner !== credentialOwner() || shown !== shownManager() || fallback !== defaultManager()
        || (implicit && route !== managerHeaderFor(path)) || init.isAuthContextCurrent?.() === false
        || (init.tokenOwner !== undefined && (init.tokenOwner !== owner || init.token !== getToken()))) {
        throw abortError(undefined);
      }
    },
  };
}

function buildHeaders(path: string, init: ApiOptions): Headers {
  const headers = new Headers(init.headers);
  headers.set("Authorization", `Bearer ${init.token ?? getToken()}`);
  // the hub writes its error and status text in the interface language (docs/protocol/i18n.md "Protocol")
  if (!headers.has("Accept-Language")) headers.set("Accept-Language", currentLanguage());
  setClientHeaders(headers);
  // Match client_hello.instance so approval_mirrors cannot be borrowed from another tab.
  headers.set(CLIENT_HEADERS[0] + "-Instance", clientInstance);
  if (!headers.has("X-Persona-Features")) headers.set("X-Persona-Features", CLIENT_FEATURES.join(","));
  const op = OP_HEADERS.map(name => headers.get(name)).find(Boolean);
  if (op) OP_HEADERS.forEach(name => headers.set(name, op));
  // the manager the assistant page shows, on the assistant's requests (lib/manager-choice.ts); none for the default
  if (!init.skipManagerSelection && !headers.has(MANAGER_HEADER)) {
    const manager = managerHeaderFor(path);
    if (manager) headers.set(MANAGER_HEADER, manager);
  }
  return headers;
}

function dedupeKey(path: string, owner: string | undefined, init: ApiOptions, headers: Headers, backgroundManagers?: string[]): string {
  const entries = [...headers.entries()].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0));
  // Only background reads carry a manager scope, so a foreground read can always bypass a queued entry.
  // Requests with different fetch priority hints also need separate entries.
  return JSON.stringify([path, owner ?? "", init.token ?? "", init.allowHtmlResponse ? 1 : 0, init.allowNotModified ? 1 : 0, init.credentials ?? "", init.cache ?? "", init.priority ?? "", entries, backgroundManagers]);
}

function withQuery(path: string, query?: Record<string, string>): string {
  const q = new URLSearchParams(query);
  return q.size ? `${path}${path.includes("?") ? "&" : "?"}${q}` : path;
}

/** `tokenOwner`: explicit credentials opt into 401 recovery only while both the token and credential generation are current.
 *  `isAuthContextCurrent`: an optional additional lifetime fence for a request scoped to a view or manager.
 *  `skipManagerSelection`: omit the browser's implicit manager for an explicitly verified legacy request.
 *  `allowNotModified`: report a 304 through onResponse even on an unconditional GET so the caller can recover.
 *  `timeout`: ms before a read gives up with HubTimeoutError (default READ_TIMEOUT_MS for GET, none otherwise; 0: none).
 *  `lane: "background"`: queue a GET for a background slot before starting its timeout and default its fetch priority to low.
 *  `dedupe`: coalesce identical in-flight GET requests (default true; pass false for reads that must bypass an older in-flight GET). */
export function api<T>(path: string, init: CallOptions = {}): Promise<T> {
  return call<T>(path, init, false);
}

/** A hub route's bytes (an image it serves, such as a meeting photo's) with `api`'s credentials, headers, time limit and
 *  errors: for what an `<img>` can't fetch itself, since it sends no header (the bearer token, the manager's).
 *  `readBlob`: an optional bounded reader; omitted, existing binary callers keep their ordinary blob read. */
export function apiBlob(path: string, init: CallOptions = {}): Promise<Blob> {
  return call<Blob>(path, init, true);
}

async function call<T>(path: string, init: CallOptions, binary: boolean): Promise<T> {
  const { timeout, dedupe, lane, query, ...rest } = init;
  const requestPath = withQuery(path, query);
  const method = (init.method ?? "GET").toUpperCase();
  const read = method === "GET";
  if (isRequestBlockedByCompat(method, requestPath)) {
    return Promise.reject(compatBlockedError(requestPath));
  }
  if (!read) inFlightGets.clear();
  const limit = timeout ?? (read ? READ_TIMEOUT_MS : 0);
  const canDedupe = !binary && read && dedupe !== false && init.body === undefined && init.json === undefined && !init.isAuthContextCurrent;
  const context = read && lane === "background" ? backgroundContext(requestPath, rest) : undefined;
  if (context) rest.priority ??= "low";
  if (canDedupe) return callSharedGet<T>(requestPath, rest, limit, context);
  const run = () => runRequest<T>(requestPath, rest, binary, read, limit, context?.check);
  return context ? queueBackgroundRead(rest.signal, run) : run();
}

async function runRequest<T>(path: string, init: ApiOptions, binary: boolean, read: boolean, limit: number, checkContext?: () => void): Promise<T> {
  if (!limit) {
    try {
      checkContext?.();
      return await request<T>(path, init, binary);
    } finally {
      if (!read) inFlightGets.clear();
    }
  }
  // The caller's own signal still aborts as before (an AbortError); only the time running out becomes HubTimeoutError.
  const controller = new AbortController();
  const outer = init.signal;
  const forward = () => controller.abort(outer?.reason);
  if (outer?.aborted) forward();
  else outer?.addEventListener("abort", forward, { once: true });
  let late = false;
  const timer = setTimeout(() => {
    late = true;
    controller.abort();
  }, limit);
  try {
    for (let tries = 0; ; tries++) {
      try {
        checkContext?.();
        return await request<T>(path, { ...init, signal: controller.signal }, binary);
      } catch (e) {
        if (isAbort(e)) throw e;
        // asking again is safe for a read: a gap gets a couple more tries, all inside the read's own time limit
        if (!read || tries >= readRetryMs().length || !isTransient(e)) throw e;
        if (isRequestBlockedByCompat(init.method ?? "GET", path)) throw compatBlockedError(path);
        await pause(readRetryMs()[tries], controller.signal);
      }
    }
  } catch (e) {
    throw late && isAbort(e) ? new HubTimeoutError() : e;
  } finally {
    if (!read) inFlightGets.clear();
    clearTimeout(timer);
    outer?.removeEventListener("abort", forward);
  }
}

function callSharedGet<T>(path: string, init: ApiOptions, limit: number, context?: ReturnType<typeof backgroundContext>): Promise<T> {
  const outer = init.signal;
  if (outer?.aborted) return Promise.reject(abortError(outer.reason));
  const owner = init.token === undefined ? credentialOwner() : init.tokenOwner;
  const headers = buildHeaders(path, init);
  const key = dedupeKey(path, owner, init, headers, context?.managers);
  const fetcher = fetch;
  let entry = inFlightGets.get(key);
  if (entry && entry.fetcher !== fetcher) {
    inFlightGets.delete(key);
    entry = undefined;
  }
  if (!entry) {
    const controller = new AbortController();
    const created: InFlightGet = { path, fetcher, controller, waiters: 0, delivered: 0, promise: null! };
    inFlightGets.set(key, created);
    const { onResponse: _onResponse, signal: _signal, ...sharedInit } = init;
    const run = () => {
      const waiters = created.startWaiters;
      created.startWaiters = undefined;
      waiters?.forEach((startTimer) => startTimer());
      return runSharedGet(key, created, path, { ...sharedInit, signal: controller.signal }, owner, headers, context?.check);
    };
    if (context) {
      created.startWaiters = new Set();
      created.promise = queueBackgroundRead(controller.signal, run);
    } else created.promise = run();
    // Prevent unhandled rejections if all waiters leave and cancel the shared controller.
    created.promise.catch(() => {});
    entry = created;
  }
  const active = entry;
  active.waiters++;
  return new Promise<T>((resolve, reject) => {
    let done = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const startTimer = () => {
      timer = setTimeout(() => {
        if (detach(true)) reject(new HubTimeoutError());
      }, limit);
    };
    const detach = (cancel: boolean): boolean => {
      if (done) return false;
      done = true;
      active.startWaiters?.delete(startTimer);
      clearTimeout(timer);
      outer?.removeEventListener("abort", onAbort);
      active.waiters--;
      if (cancel && active.waiters === 0) {
        if (inFlightGets.get(key) === active) inFlightGets.delete(key);
        active.controller.abort();
      }
      return true;
    };
    const onAbort = () => {
      if (detach(true)) reject(abortError(outer?.reason));
    };
    outer?.addEventListener("abort", onAbort, { once: true });
    if (limit > 0) {
      if (active.startWaiters) active.startWaiters.add(startTimer);
      else startTimer();
    }
    active.promise.then(
      (result) => {
        if (!detach(false)) return;
        init.onResponse?.(result.headers, result.status);
        const value = active.delivered++ > 0 && result.isJson && result.rawText
          ? compatibleEnvelope(JSON.parse(result.rawText))
          : result.data;
        resolve(value as T);
      },
      (err) => {
        if (!detach(false)) return;
        reject(err);
      },
    );
  });
}

function pause(ms: number, signal: AbortSignal): Promise<void> {
  if (signal.aborted) return Promise.reject(abortError(signal.reason));
  return new Promise((done, fail) => {
    const timer = setTimeout(done, ms);
    signal.addEventListener("abort", () => {
      clearTimeout(timer);
      fail(new DOMException("aborted", "AbortError"));
    }, { once: true });
  });
}

function authMatches(owner: string | undefined, token: string | undefined, allowUnowned: boolean, isAuthContextCurrent?: () => boolean): boolean {
  if (!(isAuthContextCurrent?.() ?? true)) return false;
  if (owner === undefined) return allowUnowned;
  return owner === credentialOwner() && (token === undefined || token === getToken());
}

function throwIntercepted(method: string, path: string, res: Response, owner: string | undefined, token: string | undefined, isAuthContextCurrent?: () => boolean): never {
  requestCrumb(method, path, res.status);
  if (authMatches(owner, token, true, isAuthContextCurrent)) reloadForSignIn();
  throw new ApiError(res.status || 401, t("lib-api.hub_no_response"), {}, false);
}

function parseResponseBody(text: string): { data: Record<string, unknown>; isJson: boolean } {
  try {
    const nonEmpty = text.trim() !== "";
    const data = nonEmpty ? JSON.parse(text) : {};
    return { data, isJson: nonEmpty && typeof data === "object" && data !== null && !Array.isArray(data) };
  } catch {
    // a proxy's HTML error page says nothing a person can use: the status stands in for it
    return { data: { error: /^\s*</.test(text) ? "" : text }, isJson: false };
  }
}

function throwHttpError(
  method: string,
  path: string,
  res: Response,
  data: Record<string, unknown>,
  isJson: boolean,
  readFailed: boolean,
  owner: string | undefined,
  token: string | undefined,
  isAuthContextCurrent?: () => boolean,
): never {
  requestCrumb(method, path, res.status);
  if (isHub401(res, isJson, data) && authMatches(owner, token, false, isAuthContextCurrent)) {
    latestHTTP401 = http401Diagnostics(path, res, isJson);
    onUnauthorized("http_401");
  }
  const msg = typeof data.error === "string" && data.error ? data.error : `HTTP ${res.status}`;
  noteCompat409(res.status, data);
  throw new ApiError(res.status, msg, data, isJson, hubRequestId(res), path, retryAfterOf(res.headers), readFailed);
}

async function runSharedGet(key: string, entry: InFlightGet, path: string, init: ApiOptions, owner: string | undefined, headers: Headers, checkContext?: () => void): Promise<SharedGetResult> {
  const { onResponse: _onResponse, isAuthContextCurrent: _fence, readBlob: _readBlob, allowHtmlResponse, allowNotModified, dedupe: _dedupe, skipManagerSelection: _skipManagerSelection, ...fetchOptions } = init;
  const method = init.method ?? "GET";
  try {
    for (let tries = 0; ; tries++) {
      checkContext?.();
      if (isRequestBlockedByCompat(method, path)) throw compatBlockedError(path);
      try {
        let res: Response;
        try {
          // Native browser fetch requires the global receiver, not the in-flight entry that stores it.
          res = await entry.fetcher.call(globalThis, `${BASE}/api/v1${path}`, { redirect: "manual", ...fetchOptions, headers });
        } catch (e) {
          if (!isAbort(e)) requestCrumb(method, path, 0);
          throw unreachable(e);
        }
        const notModified = res.status === 304 && (allowNotModified || headers.has("If-None-Match"));
        // Some test hubs (and a few proxies) omit Content-Type. Read that body once: a JSON Hub refusal still counts,
        // while an empty or plain body is an edge interception rather than a credential rejection.
        if (!notModified && !allowHtmlResponse && intercepted(res) && !edgeAuthStatus(res.status)) {
          throwIntercepted(method, path, res, owner, init.token);
        }
        const { text, readFailed } = await bodyText(res);
        const { data, isJson } = parseResponseBody(text);
        if (!notModified && !allowHtmlResponse && edgeAuthStatus(res.status) && !isJson && intercepted(res)) {
          throwIntercepted(method, path, res, owner, init.token);
        }
        if (!res.ok && !notModified) {
          throwHttpError(method, path, res, data, isJson, readFailed, owner, init.token);
        }
        noteObservedSelfToken(method, path, owner, data);
        return { data: compatibleEnvelope(data), rawText: text, isJson, headers: res.headers, status: res.status };
      } catch (e) {
        if (isAbort(e)) throw e;
        if (tries >= readRetryMs().length || !isTransient(e)) throw e;
        if (isRequestBlockedByCompat(method, path)) throw compatBlockedError(path);
        await pause(readRetryMs()[tries], entry.controller.signal);
      }
    }
  } finally {
    if (inFlightGets.get(key) === entry) inFlightGets.delete(key);
  }
}

async function request<T>(path: string, init: ApiOptions, binary = false): Promise<T> {
  const { onResponse, isAuthContextCurrent, readBlob, allowHtmlResponse, allowNotModified, dedupe: _dedupe, skipManagerSelection: _skipManagerSelection, ...fetchOptions } = init;
  const owner = init.token === undefined ? credentialOwner() : init.tokenOwner;
  const headers = buildHeaders(path, init);
  let body = init.body;
  if (init.json !== undefined) {
    headers.set("Content-Type", "application/json");
    body = JSON.stringify(requestForHub(path, init.json));
  }
  const method = init.method ?? "GET";
  if (isRequestBlockedByCompat(method, path)) throw compatBlockedError(path);
  let res: Response;
  try {
    // manual: a redirect (the sign-in layer in front of the hub has expired) arrives as one instead of being followed
    // into a cross-origin page this script cannot read; the hub itself never redirects its API
    res = await fetch(`${BASE}/api/v1${path}`, { redirect: "manual", ...fetchOptions, headers, body });
  } catch (e) {
    // a breadcrumb for an error report: the method, the path's pattern (no ids, no query) and that it did not get there
    if (!isAbort(e)) requestCrumb(method, path, 0);
    throw unreachable(e);
  }
  // Hand a 304 to the caller that sent a validator or opted into handling a stray 304.
  const notModified = res.status === 304 && (allowNotModified || headers.has("If-None-Match"));
  // The session visualization route is the one /api route whose own answer is a text/html fragment (#10321): its
  // callers opt out of the sign-in-page guard, which otherwise assumes the hub only ever answers /api with JSON.
  if (!notModified && !allowHtmlResponse && intercepted(res) && !edgeAuthStatus(res.status)) {
    throwIntercepted(method, path, res, owner, init.token, isAuthContextCurrent);
  }
  if (binary && res.ok) {
    onResponse?.(res.headers, res.status);
    return (await (readBlob ? readBlob(res, init.signal) : res.blob().catch((e: unknown) => { throw isAbort(e) ? e : unreachable(e); }))) as T;
  }
  const { text, readFailed } = await bodyText(res);
  const { data, isJson } = parseResponseBody(text);
  if (!notModified && !allowHtmlResponse && edgeAuthStatus(res.status) && !isJson && intercepted(res)) {
    throwIntercepted(method, path, res, owner, init.token, isAuthContextCurrent);
  }
  if (!res.ok && !notModified) {
    throwHttpError(method, path, res, data, isJson, readFailed, owner, init.token, isAuthContextCurrent);
  }
  noteObservedSelfToken(method, path, owner, data);
  onResponse?.(res.headers, res.status);
  return compatibleEnvelope(data) as T;
}

/** Retry-After in whole seconds, as the hub writes it; an absent or other form (an HTTP date) is none. */
function retryAfterOf(headers: Headers | undefined): number | undefined {
  const value = headers?.get("Retry-After")?.trim();
  return value && /^\d+$/.test(value) ? Number(value) : undefined;
}

export const enc = encodeURIComponent;

export function sessionPath(mid: string, sid: string) {
  return `/sessions/${enc(mid)}/${enc(sid)}`;
}

export function attachSession(mid: string, sid: string): Promise<unknown> {
  return api(`${sessionPath(mid, sid)}/attach`, { method: "POST" });
}

// Tokenless session image URL: callers that fetch send Authorization headers; <img> elements sign via lib/url-sign.ts.
export function imageURL(mid: string, sid: string, itemID: string, options?: { preview: number; version?: string }) {
  const original = `${BASE}/api/v1${sessionPath(mid, sid)}/items/${enc(itemID)}/image`;
  if (!options) return original;
  const version = options.version ? `&v=${enc(options.version)}` : "";
  return `${original}?preview=${options.preview}${version}`;
}

/** An item whole, when the page carries it cut (Item.full_size): `GET …/items/{id}/full`. */
export function fullItem(mid: string, sid: string, itemID: string): Promise<Item> {
  return api<Item>(`${sessionPath(mid, sid)}/items/${enc(itemID)}/full`);
}

/** A Codex visualization item's self-contained HTML fragment: `GET …/items/{id}/visualization`, read as text.
 *  The route legitimately answers text/html, so the edge sign-in-page guard is explicitly opted out. */
export async function visualizationHTML(mid: string, sid: string, itemID: string): Promise<string> {
  const blob = await apiBlob(`${sessionPath(mid, sid)}/items/${enc(itemID)}/visualization`, { allowHtmlResponse: true });
  return blob.text();
}

/** Tokenless machine file download route (docs/protocol/protocol.md "File preview"): fetch callers send Authorization
 * headers, while browser links/media use short-lived single-file signed URLs (`lib/url-sign.ts`). */
export function fileDownloadURL(mid: string, path: string, cwd?: string, opts: { inline?: boolean } = {}) {
  return `${BASE}/api/v1/machines/${enc(mid)}/file/download?path=${enc(path)}&cwd=${enc(cwd ?? "")}${opts.inline ? "&inline=1" : ""}`;
}

/** Tokenless machine file thumbnail route, at most `size` px on its long side, or 404 `no_thumbnail`.
 * Media elements sign this URL via `lib/url-sign.ts` instead of embedding the long-lived device token. */
export function fileThumbURL(mid: string, path: string, cwd?: string, size = 256, opts?: { versioned?: boolean }) {
  return `${BASE}/api/v1/machines/${enc(mid)}/file/thumb?path=${enc(path)}&cwd=${enc(cwd ?? "")}&size=${size}&thumb=${enc(thumbEpoch(mid, !!opts?.versioned))}`;
}

export function isAbort(e: unknown): e is DOMException {
  return e instanceof DOMException && e.name === "AbortError";
}

/** Whether the request may not have reached a running hub: fetch failed, or something in front of it answered 502/503/504. */
export function isTransient(e: unknown): boolean {
  if (isNetworkFailure(e)) return true; // fetch: the connection failed (an abort is a DOMException); a page bug is no gap
  // the hub's own errors carry a code or say what was delivered (a machine offline, a node timing out): those are
  // answers, not gaps
  return e instanceof ApiError && [502, 503, 504].includes(e.status) && (!e.isJson || (!e.code && e.body.delivered === undefined));
}

/** A coded business refusal is an answer, not evidence of a hub outage. `delivered: none` marks a plainly offline
 * computer where nothing went out. Original fields stay on ApiError for diagnostics, never interpolated here. */
function businessFailureText(e: ApiError): string | undefined {
  if (e.code === "kb_disabled") return t("lib-api.knowledge_disabled");
  if (e.code === "kb_unavailable") return t("lib-api.knowledge_unavailable");
  if (e.code === "kb_read_only") return t("lib-api.knowledge_read_only");
  if (e.code === "assistant_offline") return t("lib-api.manager_offline");
  if (e.code === "node_unreachable") return t(e.body.delivered === "none" ? "lib-api.computer_offline" : "lib-api.computer_dropped");
  if (e.code === "timeout") return t("lib-api.computer_timeout");
  // a stopped Agent takes no messages (#4754): Resume on its terminal page runs it again
  if (e.code === "agent_stopped") return t("lib-api.agent_stopped");
  // a dialog has the Agent's terminal (#7343): the same refusal comes back until it is closed there, so say that rather
  // than "try again later"
  if (e.code === "dialog_open") return t("lib-api.dialog_open");
  // nothing the hub can call directly is set up for the request (an Inbox draft): where to set one up
  if (e.code === "model_unavailable") return t("lib-api.model_unavailable");
  if (e.code === "app_too_old") return t("app.hub_updated_refresh");
  if (e.code === "hub_too_old") return e.message || t("app.hub_too_old");
  return undefined;
}

export { HubUnreachableError, isNetworkFailure } from "./network-failure";

/** fetch's own rejection as HubUnreachableError (an abort stays an AbortError): only a request that never got its answer
 *  may later read "Can't reach the hub" (errorText). */
function unreachable(e: unknown): unknown {
  return e instanceof TypeError && !(e instanceof HubUnreachableError) ? new HubUnreachableError(e) : e;
}

/** Keep a received 4xx status even if its body was lost, without mistaking it for an empty reply. */
async function bodyText(res: Response): Promise<{ text: string; readFailed: boolean }> {
  try {
    return { text: await res.text(), readFailed: false };
  } catch (e) {
    if (res.status >= 400 && res.status < 500 && !isAbort(e)) return { text: "", readFailed: true };
    throw isAbort(e) ? e : unreachable(e);
  }
}

/** The hub itself answered with a sentence for the reader: a to-do write's refusal (it says what reached the Agent,
 *  `delivered`) with its own error and a business code. Other coded 5xx bodies keep the generic line. */
function hubWorded(e: ApiError): boolean {
  return e.isJson && typeof e.body.error === "string" && e.body.error.trim() !== "" && !!e.code && e.code !== "internal"
    && typeof e.body.delivered === "string";
}

export function errorText(e: unknown): string {
  if (e instanceof ApiError) {
    // Prefer the hub's localized, computer-named explanation when provided (5xx computer calls & mode refusals),
    // keeping HTTP status and X-Request-Id as secondary detail on 5xx.
    const um = typeof e.body.user_message === "string" ? e.body.user_message.trim() : "";
    if (um) return e.status >= 500 && e.status < 600 ? `${um} (HTTP ${e.status}${e.requestId ? `, ${e.requestId}` : ""})` : um;
    const business = businessFailureText(e);
    if (business) return business;
    // Keep both the status and the original reason for diagnostics and existing error-specific explanations.
    const status = `HTTP ${e.status}`;
    const detail = e.code === "internal" && e.status >= 500 ? status
      : e.message && e.message !== status ? `${status}: ${e.message}` : status;
    // A computer that can't find a session's history says why, worded by the hub in the reader's language (#11388): that
    // sentence, not "it may be missing or unsupported here, refresh or update" (#28383). Only for the reasons the hub
    // has its own plain sentence for (apierr notFoundKeys); any other reason keeps the line below.
    if (sessionHistoryNotFound(e) && HUB_WORDED_HISTORY_REASONS.has(String(e.body.reason)) && e.message.trim()) return e.message.trim();
    if (e.status === 404 || e.code === "not_found" || /^not[ _]found$/i.test(e.message.trim())) {
      return t("lib-api.not_found", { detail });
    }
    // The hub's own answer says why in the reader's language (an accept its Agent did not take, #17431): that, not
    // "the service couldn't complete this request". The generic line is for what stands in front of the hub (an empty
    // or non-JSON gateway page) and for an internal error, whose words are not for the reader.
    if (e.status === 502 || e.status === 503 || e.status === 504) {
      if (hubWorded(e)) {
        const source = e.code?.startsWith("inbox_") ? e.body.source_error : undefined;
        const subtype = source && typeof source === "object" && "subtype" in source && typeof source.subtype === "string" ? source.subtype : "";
        return subtype && !e.message.includes(subtype) ? `${e.message} [${subtype}]` : e.message;
      }
      return t("lib-api.hub_unavailable", { detail });
    }
    if (e.status >= 500 && e.status < 600) return t("lib-api.server_error", { detail });
    return e.message;
  }
  if (isNetworkFailure(e)) return t("lib-api.cant_reach_hub");
  // a TypeError from this page's own code (a row it did not expect) is not a network gap: say what broke
  if (isProgramError(e)) return t("lib-api.page_error", { detail: e.message });
  return e instanceof Error ? e.message : String(e);
}
