// Only known families may appear in the first slot. Match complete shapes:
// a literal on a short route can be an ID in the same slot on a longer one.
const API_FAMILIES = new Set<string>((
  'accounts agents assistant auth bots channels connectors conversations devices error-reports extensions files health hub ' +
  'inbox interactions kb kb-search lark launchers looks machines mail managers messages metrics model-config mutes ' +
  'personas pins projects recordings sessions settings skills task-plans tasks todos translate usage workspaces ws').split(' '));
const API_ROUTES = [
  'agents/:id/:id/messages', 'agents/:id/:id/items', 'agents/:id/:id/interrupt', 'agents/:id/:id/close',
  'machines/:id/sessions', 'machines/:id/sessions/:id', 'machines/:id/sessions/:id/messages',
  'machines/:id/sessions/:id/items', 'machines/:id/sessions/:id/items/:id', 'machines/:id/sessions/:id/items/:id/full',
  'machines/:id/files', 'machines/:id/files/:id', 'machines/:id/launchers', 'machines/:id/git/review',
  'sessions/:id/:id/items', 'sessions/:id/:id/items/:id', 'sessions/:id/:id/items/:id/full',
  'sessions/:id/:id/messages', 'sessions/:id/:id/fork', 'sessions/:id/:id/interrupt', 'sessions/:id/:id/close',
  'sessions/:id/:id/review', 'assistant/conversations/:id/feed', 'assistant/conversations/:id/pin',
  'assistant/conversations/:id/relays/deliver', 'assistant/conversations/:id/:id/branches/:id',
  'extensions/:id/info', 'inbox/:id/done', 'inbox/:id/reply', 'interactions/:id/resolve', 'interactions/:id/reanswer',
  'todos/:id/done', 'todos/:id/comments', 'projects/:id/tasks', 'recordings/:id/raw', 'files/:id/raw', 'files/:id/preview'
].map((route: string) => route.split('/'));

export const UNMEASURED_TELEMETRY_PATHS: readonly string[] = ['/api/v1/telemetry/', '/api/v1/error-reports'];

function pathOnly(raw: string): string {
  return raw.trim().split(/[?#]/, 1)[0].replace(/^(?:[a-z][a-z0-9+.-]*:)?\/\/[^/]*/i, '');
}

export function isMeasuredRequest(raw: string): boolean {
  let path = pathOnly(raw);
  try { path = decodeURIComponent(path).replace(/\/+/g, '/'); } catch (_) { return false; }
  return !UNMEASURED_TELEMETRY_PATHS.some((prefix: string) => path.includes(prefix));
}

export function urlTemplate(raw: string): string {
  const path = pathOnly(raw).replace(/\/+/g, '/');
  const api = path.search(/\/api\/v1(?:\/|$)/);
  const route = api < 0 ? path : path.slice(api + '/api/v1'.length);
  const words = route.split('/').filter((word: string) => word.length > 0);
  const prefix = api < 0 ? '' : '/api/v1';
  if (!words.length) return prefix || '/';
  const family = words[0];
  if (api < 0 && family === 'sessions' && words.length === 3 && words[2] === 'items') return '/sessions/:id/items';
  // The third slot on these Inbox routes is an ID even when it reads "done" or "reply".
  const inboxCollection = family === 'inbox' && (words[1] === 'mutes' || words[1] === 'policies');
  if (api >= 0 && !inboxCollection) {
    for (const shape of API_ROUTES) {
      if (shape.length === words.length && shape.every((part: string, i: number) => part === ':id' || part === words[i])) {
        return prefix + '/' + shape.join('/');
      }
    }
  }
  const masked = words.map(() => ':id');
  if (api >= 0 && API_FAMILIES.has(family)) masked[0] = family;
  if (api >= 0 && family === 'assistant' && words[1] === 'conversations') masked[1] = 'conversations';
  return prefix + '/' + masked.join('/');
}

export interface ProtocolParts { name: string; version?: string; }

export function protocolParts(alpn: string): ProtocolParts {
  const p = alpn.toLowerCase();
  if (p === 'h2' || p === 'h3') return { name: 'http', version: p.slice(1) };
  if (/^http\/(1\.[01]|2|3)$/.test(p)) return { name: 'http', version: p.slice(5) };
  return { name: p === 'http' ? 'http' : 'other' };
}

export interface RequestTimings {
  fetchStart?: number;
  domainLookupStart?: number;
  domainLookupEnd?: number;
  connectStart?: number;
  secureConnectionStart?: number;
  connectionEnd?: number;
  requestStart?: number;
  responseStart?: number;
  responseEnd?: number;
}

export interface HttpRequestTelemetryInput {
  path: string;
  method: string;
  startMs: number;
  endMs: number;
  status: number;
  errorCode?: number;
  errorKind?: 'cancelled' | 'transport';
  tries?: number;
  redirects?: number;
  timings?: RequestTimings;
  requestBytes?: number;
  bodyBytes?: number;
  decodedBytes?: number;
  responseBytes?: number;
  alpn?: string;
  reused?: boolean;
  cellular?: boolean;
  expensive?: boolean;
  constrained?: boolean;
  multipath?: boolean;
  delivery?: 'network' | 'cache' | 'push';
}

type Attributes = Record<string, string | number | boolean>;
export interface HttpRequestSpan {
  name: string;
  op: 'http.client';
  startMs: number;
  endMs: number;
  failed: boolean;
  attributes: Attributes;
}

const METHODS = ['GET', 'POST', 'PUT', 'DELETE', 'PATCH', 'HEAD', 'OPTIONS', 'OTHER'];
const SIZES = ['http.request.body.size', 'http.response.body.size', 'http.response.body.decoded_size', 'http.response.size'];
const FLAGS = ['reused', 'cellular', 'expensive', 'constrained', 'multipath'];
const PHASES = ['fetch_start', 'domain_lookup_start', 'domain_lookup_end', 'connect_start', 'secure_connection_start',
  'connection_end', 'request_start', 'response_start', 'response_end'];

function bounded(value: number, max: number): number {
  return Number.isFinite(value) ? Math.min(max, Math.max(0, Math.round(value))) : 0;
}

export function httpRequestSpan(input: HttpRequestTelemetryInput): HttpRequestSpan | undefined {
  if (!isMeasuredRequest(input.path) || !Number.isFinite(input.startMs) || !Number.isFinite(input.endMs) ||
    input.endMs < input.startMs) return undefined;
  const route = urlTemplate(input.path);
  const verb = input.method.toUpperCase();
  const method = METHODS.includes(verb) ? verb : 'OTHER';
  const data: Attributes = {};
  data['http.request.method'] = method;
  data['url.path'] = route;
  data['http.response.status_code'] = bounded(input.status, 999);
  data['http.request.tries'] = Math.max(1, bounded(input.tries ?? 1, 1000));
  data['http.request.redirect_count'] = bounded(input.redirects ?? 0, 1000);
  data['http.response_delivery_type'] = input.delivery === 'cache' || input.delivery === 'push' ? input.delivery : 'network';
  if (input.errorCode !== undefined && Number.isInteger(input.errorCode)) data['http.error_code'] = input.errorCode;
  const t = input.timings;
  // Inputs are epoch milliseconds. The shared HTTP attributes use epoch seconds.
  const dates = [t?.fetchStart ?? input.startMs, t?.domainLookupStart, t?.domainLookupEnd, t?.connectStart, t?.secureConnectionStart,
    t?.connectionEnd, t?.requestStart, t?.responseStart, t?.responseEnd ?? input.endMs];
  dates.forEach((date: number | undefined, index: number) => {
    if (date !== undefined && Number.isFinite(date)) data['http.request.' + PHASES[index]] = date / 1000;
  });
  const sizes = [input.requestBytes, input.bodyBytes, input.decodedBytes, input.responseBytes];
  sizes.forEach((size: number | undefined, index: number) => {
    if (size !== undefined && Number.isSafeInteger(size) && size >= 0) data[SIZES[index]] = size;
  });
  const flags = [input.reused, input.cellular, input.expensive, input.constrained, input.multipath];
  flags.forEach((flag: boolean | undefined, index: number) => {
    if (typeof flag === 'boolean') data['network.connection.' + FLAGS[index]] = flag;
  });
  if (input.alpn) {
    const parts = protocolParts(input.alpn);
    data['network.protocol.name'] = parts.name;
    if (parts.version) data['network.protocol.version'] = parts.version;
  }
  return { name: method + ' ' + route, op: 'http.client', startMs: input.startMs, endMs: input.endMs,
    failed: !input.status || input.status >= 500 || input.errorKind === 'cancelled' || input.errorKind === 'transport',
    attributes: data };
}

export type FlushReason = 'timer' | 'count' | 'background' | 'manual';
export interface HttpRequestBatch {
  name: 'http.requests';
  op: 'http.batch';
  startMs: number;
  endMs: number;
  reason: FlushReason;
  requests: number;
  spans: HttpRequestSpan[];
}

export class HttpRequestBatcher {
  readonly flushAfterMs: number = 20000;
  readonly batchMost: number = 40;
  readonly maxPending: number = 200;
  private pending: HttpRequestSpan[] = [];
  private timer: number | undefined;
  private stopped: boolean = false;
  private dropped: number = 0;
  private readonly emit: (batch: HttpRequestBatch) => void;

  constructor(emit: (batch: HttpRequestBatch) => void) { this.emit = emit; }
  get pendingCount(): number { return this.pending.length; }
  get droppedCount(): number { return this.dropped; }

  add(span: HttpRequestSpan): void {
    if (this.stopped) return;
    if (this.pending.length === this.maxPending) { this.pending.shift(); this.dropped++; }
    this.pending.push(span);
    if (this.pending.length === this.batchMost) this.flush('count');
    else this.arm();
  }

  private arm(): void {
    if (this.timer === undefined && this.pending.length && !this.stopped) {
      this.timer = setTimeout(() => this.flush('timer'), this.flushAfterMs);
    }
  }

  private cancel(): void {
    if (this.timer !== undefined) clearTimeout(this.timer);
    this.timer = undefined;
  }

  flush(reason: FlushReason = 'manual'): void {
    this.cancel();
    while (this.pending.length > 0) {
      const spans = this.pending.slice(0, this.batchMost);
      let start = spans[0].startMs, end = spans[0].endMs;
      for (const span of spans) { start = Math.min(start, span.startMs); end = Math.max(end, span.endMs); }
      try {
        this.emit({ name: 'http.requests', op: 'http.batch', startMs: start, endMs: end, reason: reason,
          requests: spans.length, spans: spans });
      } catch (_) {
        // A temporarily unavailable sink must not interrupt transport or spin on every request.
        if (reason !== 'background') this.arm();
        return;
      }
      this.pending.splice(0, spans.length);
    }
  }

  dispose(): void {
    this.stopped = true;
    this.cancel();
    this.pending = [];
  }
}

export type NetworkInterface = 'wifi' | 'cellular' | 'ethernet' | 'other' | 'none';
export interface LinkState {
  online: boolean;
  bearer: NetworkInterface;
  expensive: boolean;
  constrained?: boolean;
}
export interface NetworkBreadcrumb { category: 'persona.network'; atMs: number; attributes: Attributes; }
export interface LinkTransaction {
  name: 'net.offline' | 'ws.drop' | 'ws.switch';
  op: 'network.offline' | 'network.reconnect' | 'network.reroute';
  startMs: number;
  endMs: number;
  attributes: Attributes;
}
export type SocketLifecycle = 'attempt' | 'drop' | 'switch' | 'ready' | 'hello' | 'closed';
export type LinkSwitchReason = 'route' | 'stalled' | 'config';
export type SocketAppState = 'foreground' | 'background' | 'suspended';
export interface SocketEnd {
  reason?: LinkSwitchReason;
  peerClosed?: boolean;
  closeCode?: number;
  errorCode?: number;
  appState?: SocketAppState;
}
interface LinkRecovery extends SocketEnd { startMs: number; restart: boolean; attempts: number; offlineMs: number; }

export function isSocketCloseCode(code: number): boolean {
  return Number.isInteger(code) && ((code >= 1000 && code <= 1014 && code !== 1004 && code !== 1005 && code !== 1006) ||
    (code >= 3000 && code <= 4999));
}

export class NetworkLinkTelemetryTracker {
  private current?: LinkState;
  private offlineSince?: number;
  private readonly recoveries: Map<number, LinkRecovery> = new Map();
  private readonly emit: (transaction: LinkTransaction) => void;
  readonly breadcrumbs: NetworkBreadcrumb[] = [];

  constructor(emit: (transaction: LinkTransaction) => void) { this.emit = emit; }

  get state(): LinkState | undefined { return this.current; }

  pathChanged(next: LinkState, now: number = Date.now()): void {
    const previous = this.current;
    const bearer = next.online ? next.bearer : 'none';
    if (!next.online && this.offlineSince === undefined) this.offlineSince = now;
    if (previous && next.online === previous.online && previous.bearer === bearer &&
      previous.expensive === next.expensive && previous.constrained === next.constrained) return;
    this.current = { online: next.online, bearer: bearer, expensive: next.expensive, constrained: next.constrained };
    const tags: Attributes = {};
    tags['net.state'] = next.online ? 'online' : 'offline';
    tags['net.interface'] = bearer;
    tags['net.expensive'] = next.expensive;
    if (next.constrained !== undefined) tags['net.constrained'] = next.constrained;
    this.breadcrumbs.push({ category: 'persona.network', atMs: now, attributes: tags });
    if (this.breadcrumbs.length > 20) this.breadcrumbs.shift();
    if (next.online && this.offlineSince !== undefined) {
      const start = this.offlineSince;
      this.recoveries.forEach((drop: LinkRecovery) => { drop.offlineMs += this.overlap(drop, now); });
      this.offlineSince = undefined;
      const data: Attributes = {};
      data['down_ms'] = Math.max(0, now - start);
      this.emit({ name: 'net.offline', op: 'network.offline', startMs: start, endMs: Math.max(now, start), attributes: data });
    }
  }

  // Suspension is not evidence of an outage. Start a new interval only on
  // another path observation, even if the last observed path was also down.
  onBackground(): void {
    this.offlineSince = undefined;
    this.recoveries.clear();
  }

  private overlap(drop: LinkRecovery, now: number): number {
    return this.offlineSince === undefined ? 0 : Math.max(0, now - Math.max(drop.startMs, this.offlineSince));
  }

  socket(connectionKey: number, event: SocketLifecycle, restart: boolean = false, now: number = Date.now(), end?: SocketEnd): void {
    if (event === 'closed') { this.recoveries.delete(connectionKey); return; }
    const pending = this.recoveries.get(connectionKey);
    if (event === 'drop' || event === 'switch') {
      // A failed retry is not another loss of a live socket. Keep the first cause and timestamps.
      if (pending) return;
      if (event === 'switch' && end?.reason !== 'route' && end?.reason !== 'stalled' && end?.reason !== 'config') return;
      if (this.recoveries.size >= 16) this.recoveries.delete(this.recoveries.keys().next().value as number);
      this.recoveries.set(connectionKey, { startMs: now, attempts: 0, offlineMs: 0,
        restart: restart || end?.closeCode === 1001 || end?.closeCode === 1012,
        reason: event === 'switch' ? end?.reason : undefined, closeCode: end?.closeCode,
        errorCode: end?.errorCode, appState: end?.appState });
      return;
    }
    if (!pending) return;
    if (event === 'attempt') { pending.attempts++; return; }
    if (event !== 'hello' && (pending.reason || event !== 'ready')) return;
    this.recoveries.delete(connectionKey);
    const duration = Math.max(0, now - pending.startMs);
    const offline = Math.min(duration, pending.offlineMs + this.overlap(pending, now));
    const data: Attributes = {};
    data['down_ms'] = duration;
    data['offline_ms'] = offline;
    if (pending.reason) {
      data['reason'] = pending.reason;
      this.emit({ name: 'ws.switch', op: 'network.reroute', startMs: pending.startMs,
        endMs: pending.startMs + duration, attributes: data });
      return;
    }
    data['attempts'] = pending.attempts;
    data['cause'] = pending.restart ? 'restart' : offline > 0 ? 'offline' : 'other';
    if (pending.appState) data['app_state'] = pending.appState;
    if (pending.closeCode !== undefined && isSocketCloseCode(pending.closeCode)) data['close_code'] = pending.closeCode;
    if (pending.errorCode !== undefined && Number.isSafeInteger(pending.errorCode)) data['error_code'] = pending.errorCode;
    this.emit({ name: 'ws.drop', op: 'network.reconnect', startMs: pending.startMs,
      endMs: pending.startMs + duration, attributes: data });
  }
}

export interface LayoutProbeInput {
  visible: boolean;
  busy: boolean;
  layout_us: number;
  style_us: number;
  composer_us: number;
  active_nodes: number;
  inbox: number;
  since_route_s: number;
  age_s: number;
}
export interface LayoutSpan { name: 'layout'; op: 'probe'; atMs: number; attributes: Record<string, number>; }

// The caller supplies an idle sample; no polling timer should wake a hidden Ability.
export class LayoutProbeTracker {
  readonly intervalMs: number = 60000;
  private lastMs: number;
  constructor(startMs: number = Date.now()) { this.lastMs = startMs; }

  record(input: LayoutProbeInput, now: number = Date.now()): LayoutSpan | undefined {
    if (input.visible !== true || input.busy !== false || !Number.isFinite(now) || now - this.lastMs < this.intervalMs) return undefined;
    this.lastMs = now;
    const data: Record<string, number> = {};
    data['layout_us'] = bounded(input.layout_us, 60000000);
    data['style_us'] = bounded(input.style_us, 60000000);
    data['composer_us'] = bounded(input.composer_us, 60000000);
    data['active_nodes'] = bounded(input.active_nodes, 1000000);
    data['inbox'] = input.inbox === 1 ? 1 : 0;
    data['since_route_s'] = bounded(input.since_route_s, 31536000);
    data['age_s'] = bounded(input.age_s, 31536000);
    return { name: 'layout', op: 'probe', atMs: now, attributes: data };
  }
}

// Rebuild from the diagnostic schema, never copy unknown fields or arbitrary
// strings. This also excludes user, server_name, contexts.culture and all headers.
const NUMBERS = new Set<string>(['startMs', 'endMs', 'atMs', 'requests', 'droppedCount', 'pendingCount',
  'down_ms', 'offline_ms', 'attempts', 'layout_us', 'style_us', 'composer_us', 'active_nodes', 'inbox', 'since_route_s', 'age_s',
  'http.response.status_code', 'http.error_code', 'http.request.tries', 'http.request.redirect_count']
  .concat(SIZES, PHASES.map((key: string) => 'http.request.' + key)));
const BOOLEANS = new Set<string>(['failed', 'net.expensive', 'net.constrained']
  .concat(FLAGS.map((key: string) => 'network.connection.' + key)));
const WORDS: Map<string, string[]> = new Map();
WORDS.set('name', ['layout', 'http.requests', 'net.offline', 'ws.drop', 'ws.switch']);
WORDS.set('op', ['probe', 'http.client', 'http.batch', 'network.offline', 'network.reconnect', 'network.reroute']);
WORDS.set('category', ['persona.network']);
WORDS.set('reason', ['timer', 'count', 'background', 'manual', 'route', 'stalled', 'config']);
WORDS.set('app_state', ['foreground', 'background', 'suspended']);
WORDS.set('cause', ['offline', 'restart', 'other']);
WORDS.set('net.state', ['online', 'offline']);
WORDS.set('net.interface', ['none', 'wifi', 'cellular', 'ethernet', 'other']);
WORDS.set('network.protocol.name', ['http', 'other']);
WORDS.set('network.protocol.version', ['1.0', '1.1', '2', '3']);
WORDS.set('http.request.method', METHODS);
WORDS.set('http.response_delivery_type', ['network', 'cache', 'push']);

export function scrubTelemetryPayload(payload: Object, depth: number = 0): Record<string, Object> {
  const out: Record<string, Object> = {};
  if (!payload || typeof payload !== 'object' || depth > 5) return out;
  const source = payload as Record<string, Object>;
  for (const key of Object.keys(source)) {
    const value = source[key];
    if (typeof value === 'number' && Number.isFinite(value) && NUMBERS.has(key)) out[key] = value;
    else if (typeof value === 'number' && ((key === 'close_code' && isSocketCloseCode(value)) ||
      (key === 'error_code' && Number.isSafeInteger(value)))) out[key] = value;
    else if (typeof value === 'boolean' && BOOLEANS.has(key)) out[key] = value;
    else if (typeof value === 'string') {
      if (key === 'url.path' || key === 'url') out[key] = urlTemplate(value);
      else if (WORDS.get(key)?.includes(value)) out[key] = value;
    } else if (value && typeof value === 'object') {
      if (['attributes', 'data', 'request', 'tags', 'contexts'].includes(key)) out[key] = scrubTelemetryPayload(value, depth + 1);
      else if (['transactions', 'spans', 'breadcrumbs', 'batches', 'probes'].includes(key) && Array.isArray(value)) {
        out[key] = (value as Object[]).slice(-200).map((item: Object) => scrubTelemetryPayload(item, depth + 1));
      }
    }
  }
  if (out['op'] === 'http.client' && out['attributes']) {
    const data = out['attributes'] as Record<string, Object>;
    if (data['http.request.method'] && data['url.path']) out['name'] = String(data['http.request.method']) + ' ' + String(data['url.path']);
  }
  return out;
}

export function exportSanitizedNetworkDiagnostics(payload: Object): Record<string, Object> {
  return scrubTelemetryPayload(payload);
}
