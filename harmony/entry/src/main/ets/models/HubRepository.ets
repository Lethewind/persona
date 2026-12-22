import {
  interactionHasEditableText,
  interactionHasSenderOptions,
  interactionHasVoiceLintHardBlocks,
  interactionRawData,
  interactionResolution,
  SECRET_HANDOFF_REFUSED_CODE,
  SECRET_HANDOFF_TOOL,
  SECRET_RUN_ENV_REFUSED_CODE,
  SECRET_RUN_TOOL,
  secretResolveFeaturesHeader
} from './InteractionDecision';
import { util } from '@kit.ArkTS';
import { HubTransport, EndpointConfig, HttpFailure } from '../platform/HubTransport';
import { ResourceRow, Wire, ChatMessage, Decision, DecisionField, SessionLauncher, SessionModelCatalog } from './Wire';

import { LocalStore } from '../platform/LocalStore';
import { MutationStore, MutationRecord } from './MutationStore';
import type { PersonalTodoRequest } from '../core/PersonalTodos';
import type { CallFirstStartOptions } from '../core/StarterCallCoordinator';
import {
  domainDetailRow,
  domainListRows,
  legacyPathForTaskPath,
  mayRetryLegacyPrefix,
  taskRowToWide,
  type RouteAbsenceEvidence
} from './TaskRouteCompat';
import type { UIPlacementPatch } from './UIPlacementsWire';

const REPO_FEED_FULL_FEATURE: string = 'feed_full';
const HUB_SWITCH_SEND_WAIT_MS: number = 510000;
const SECOND_OPINION_TIMEOUT_MS: number = 120000;

export function segment(value: string): string { return encodeURIComponent(value); }

function publicPlacementPath(view: string): string {
  return '/api/v1/navigation/placements' + (view ? '?view=' + segment(view) : '');
}

function completeSessionRow(row: Record<string, Object>): boolean {
  if (!Wire.text(row, 'id') && !Wire.text(row, 'session_id')) return false;
  if (row['undelivered'] === undefined || row['undelivered'] === null) return true;
  return Array.isArray(row['undelivered']) && Wire.rows(row, 'undelivered').every((item: Record<string, Object>) => !!Wire.text(item, 'id'));
}

export interface HttpCallHeadersResponse {
  status: number;
  data: Record<string, Object>;
  headers: Record<string, string>;
}

interface InFlightGetEntry {
  readonly path: string;
  readonly promise: Promise<string>;
}

function getHeadersSignature(headers: Record<string, string> | undefined): string {
  if (!headers) return '';
  const keys = Object.keys(headers).sort();
  if (keys.length === 0) return '';
  const parts: string[] = [];
  for (let i = 0; i < keys.length; i++) {
    const k = keys[i];
    parts.push(k.toLowerCase() + ':' + (headers[k] || ''));
  }
  return parts.join('\n');
}

export class HubRepository {
  private activeTransport: HubTransport;
  get transport(): HubTransport { return this.activeTransport; }
  private owner: string;
  private defaultOwner: string;
  readonly mutations: MutationStore | undefined;
  private changed: () => void;
  private sessionRevision: string = '';
  private sessionSnapshot = new Map<string, ResourceRow>();
  private pagedRead?: Promise<ResourceRow[]>;
  private inFlightGets: Map<string, InFlightGetEntry> = new Map<string, InFlightGetEntry>();
  constructor(config: EndpointConfig, local?: LocalStore, changed: () => void = () => {}, defaultOwner: string = config.managerId,
    transport?: HubTransport) {
    this.activeTransport = transport || new HubTransport(config); this.owner = config.managerId; this.changed = changed; this.defaultOwner = defaultOwner;
    if (local) this.mutations = MutationStore.shared(local, JSON.stringify([config.hubId, config.managerId]));
  }
  /** Keep repository and transcript ownership when a verified socket for the same Hub takes over. */
  replaceTransport(transport: HubTransport): void {
    const previous = this.activeTransport;
    this.activeTransport = transport;
    this.invalidateInFlightGets('');
    previous.close();
  }

  /**
   * Detach matching in-flight GET dedupe entries so post-push refetches issue fresh reads
   * instead of coalescing onto pre-push requests (#34614). Existing waiters keep their own promise.
   */
  invalidateInFlightGets(prefix: string = ''): void {
    const clean = (prefix || '').trim();
    if (!clean) {
      this.inFlightGets.clear();
      return;
    }
    const drop: string[] = [];
    this.inFlightGets.forEach((entry: InFlightGetEntry, key: string) => {
      const p = entry.path;
      if (p === clean || p.startsWith(clean + '/') || p.startsWith(clean + '?')) {
        drop.push(key);
      }
    });
    for (let i = 0; i < drop.length; i++) {
      this.inFlightGets.delete(drop[i]);
    }
  }
  publicUIPlacements(view: string): Promise<Record<string, Object>> {
    return this.call(publicPlacementPath(view));
  }
  async patchPublicUIPlacements(patch: UIPlacementPatch, view: string): Promise<Record<string, Object>> {
    return this.patchUIPlacements(publicPlacementPath(view), patch);
  }
  privateUIPlacements(manager: string): Promise<Record<string, Object>> {
    return this.call('/api/v1/managers/' + segment(manager) + '/navigation/placements');
  }
  async patchPrivateUIPlacements(manager: string, patch: UIPlacementPatch): Promise<Record<string, Object>> {
    return this.patchUIPlacements('/api/v1/managers/' + segment(manager) + '/navigation/placements', patch);
  }
  private async patchUIPlacements(path: string, patch: UIPlacementPatch): Promise<Record<string, Object>> {
    // The layout revision is the write precondition. An uncertain reply is resolved by reading the layout.
    return Wire.parse(await this.transport.request(path, 'PATCH', JSON.stringify(patch)));
  }

  private propagateCallFailure(error: Object): Error {
    if (error instanceof HttpFailure) {
      if (error.status !== 409) return error;
      if (error.rawBody) {
        const parsed = Wire.parse(error.rawBody);
        const bodyMsg = Wire.text(parsed, 'user_message') || Wire.text(parsed, 'error') || Wire.text(parsed, 'message');
        if (!error.userMessage && bodyMsg) {
          return new HttpFailure(error.status, error.code, error.resultUnknown, error.resultPending, bodyMsg,
            error.requestId, error.todoId, error.todoTitle, error.todoUrl, error.rawBody);
        }
        return error;
      }
      const errRec = error as Object as Record<string, Object>;
      const flatKeys: string[] = [];
      const flatVals: Object[] = [];
      for (const k of ['code', 'reason', 'message', 'occupant', 'program', 'title', 'occupant_session_id', 'working', 'close_token']) {
        if (errRec[k] !== undefined) {
          flatKeys.push(k);
          flatVals.push(errRec[k]);
        }
      }
      if (flatKeys.length > 0) {
        const synthesizedBody = JSON.stringify(Wire.payload(flatKeys, flatVals));
        const msg = error.userMessage || Wire.text(errRec, 'message');
        return new HttpFailure(409, error.code, error.resultUnknown, error.resultPending, msg,
          error.requestId, error.todoId, error.todoTitle, error.todoUrl, synthesizedBody);
      }
      return error;
    }
    const rec = error as Record<string, Object>;
    if (rec && Wire.number(rec, 'status') === 409) {
      const code = Wire.text(rec, 'code', 'agent_busy');
      const rawBody = Wire.text(rec, 'rawBody');
      const msg = Wire.text(rec, 'userMessage', Wire.text(rec, 'user_message', Wire.text(rec, 'error', Wire.text(rec, 'message'))));
      if (rawBody) {
        return new HttpFailure(409, code, false, false, msg, '', '', '', '', rawBody);
      }
      const keys: string[] = ['code'];
      const vals: Object[] = [code];
      for (const k of ['reason', 'occupant', 'program', 'title', 'occupant_session_id', 'working', 'close_token']) {
        if (rec[k] !== undefined) {
          keys.push(k);
          vals.push(rec[k]);
        }
      }
      if (msg) {
        keys.push('message');
        vals.push(msg);
      }
      return new HttpFailure(409, code, false, false, msg, '', '', '', '', JSON.stringify(Wire.payload(keys, vals)));
    }
    return new HttpFailure(0, 'result_unknown', true);
  }

  /**
   * Wave 1 (#34278): send a `/tasks` twin first and, only on a verified pre-handler route absence
   * (an N-1 Hub that never registered the twin), retry the identical request once at its legacy
   * `/todos` path. Handler-level business 404/405/501 errors never replay a write.
   *
   * The fallback is applied at the transport boundary so both the journaled and non-journaled call
   * paths keep one mutation record for the request actually sent.
   */
  private async requestWithLegacyTwin(
    path: string,
    method: string,
    payload: string,
    op: string,
    messageRequestBytes: number | undefined,
    timeout: number | undefined,
    headers: Record<string, string> | undefined
  ): Promise<string> {
    const verb = (method || 'GET').toUpperCase();
    const isTaskFamily = (p: string): boolean =>
      p === '/api/v1/tasks' || p.startsWith('/api/v1/tasks/') || p.startsWith('/api/v1/tasks?') ||
      p === '/api/v1/todos' || p.startsWith('/api/v1/todos/') || p.startsWith('/api/v1/todos?') ||
      p === '/api/v1/modules/personal-todos/items' || p.startsWith('/api/v1/modules/personal-todos/items/') ||
      p.startsWith('/api/v1/modules/personal-todos/items?');
    const isDedupeGet = verb === 'GET' && isTaskFamily(path);
    const dedupeKey = isDedupeGet ? (verb + '\n' + path + '\n' + getHeadersSignature(headers)) : '';
    if (dedupeKey) {
      const existing = this.inFlightGets.get(dedupeKey);
      if (existing) return existing.promise;
    }
    const exec = async (): Promise<string> => {
      let responseText: string;
      try {
        responseText = await this.transport.request(path, method, payload, op, messageRequestBytes, timeout, headers);
      } catch (error) {
        const evidence = error instanceof HttpFailure ? error as Object as RouteAbsenceEvidence : undefined;
        const legacyPath = legacyPathForTaskPath(path, method);
        if (!evidence || !legacyPath || !mayRetryLegacyPrefix(method, evidence)) {
          if (error instanceof Error) {
            throw error;
          }
          throw HttpFailure.requestFailed(String(error));
        }
        responseText = await this.transport.request(legacyPath, method, payload, op, messageRequestBytes, timeout, headers);
      }
      if (verb !== 'GET' && verb !== 'HEAD' && isTaskFamily(path)) {
        this.invalidateInFlightGets('/api/v1/tasks');
        this.invalidateInFlightGets('/api/v1/todos');
        this.invalidateInFlightGets('/api/v1/modules/personal-todos/items');
      }
      return responseText;
    };
    if (!dedupeKey) return exec();
    const entry: InFlightGetEntry = { path, promise: exec() };
    this.inFlightGets.set(dedupeKey, entry);
    try {
      return await entry.promise;
    } finally {
      if (this.inFlightGets.get(dedupeKey) === entry) {
        this.inFlightGets.delete(dedupeKey);
      }
    }
  }

  async call(path: string, method: string = 'GET', body: Record<string, Object> = {}, op: string = '', admit?: () => boolean, completedAsAck: boolean = false,
    acknowledged?: (result: Record<string, Object>) => boolean, emptyRequest: boolean = false,
    messageRequestBytes?: number, extraHeaders?: Record<string, string>, customTimeout?: number): Promise<Record<string, Object>> {
    const payload=method==='GET' || emptyRequest && !Object.keys(body).length ? '' : JSON.stringify(body);
    const catalogRead = method === 'GET' && /^\/api\/v1\/machines\/[^/]+\/launchers\/[^/]+\/models(?:\?|$)/.test(path);
    // An earlier transcript page can make the Hub read a long file from the computer; it is prefetched, so waiting is unseen.
    const historyRead = method === 'GET' && /^\/api\/v1\/sessions\/[^?]+\/items\?(?:[^#]*&)?before_seq=/.test(path);
    const timeout = customTimeout !== undefined ? customTimeout
      : catalogRead ? 75000 : historyRead ? 30000
      : method === 'POST' && (path === '/api/v1/sessions' || path.endsWith('/takeover')) ? 110000
      : method === 'POST' && path.endsWith('/fork') ? 100000 : undefined;
    if (method === 'GET' || !this.mutations) {
      if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);
      let result: Record<string, Object>;
      try {
        result = Wire.parse(await this.requestWithLegacyTwin(path, method, payload, op, messageRequestBytes, timeout, extraHeaders));
      } catch (error) {
        if (error instanceof HttpFailure && error.status !== 409) throw error;
        const normalized = this.propagateCallFailure(error as Object);
        if (normalized instanceof HttpFailure && normalized.code === 'result_unknown' && !(error instanceof HttpFailure)) {
          throw error as Error;
        }
        throw normalized;
      }
      if (method !== 'GET') {
        const state = Wire.text(result, 'state');
        if (state === 'pending' || state === 'unknown' || Wire.text(result, 'delivered') === 'unknown') {
          throw new HttpFailure(202, 'result_unknown', true, state === 'pending', '', '', '', '', '', JSON.stringify(result));
        }
      }
      if (acknowledged && !acknowledged(result)) throw new HttpFailure(0, 'result_unknown', true);
      return result;
    }
    const record = await this.mutations.begin(path, method, payload, op, extraHeaders?.['X-Persona-Manager'] || ''); this.changed();
    let pendingReceipt = false;
    try {
      if (admit && !admit()) { await this.mutations.finish(record, 'failed'); throw new HttpFailure(0, 'request_updated', false); }
      const result = Wire.parse(await this.requestWithLegacyTwin(path, method, payload, record.id, messageRequestBytes, timeout, extraHeaders));
      const state = Wire.text(result, 'state');
      if (state === 'pending' || state === 'unknown' || Wire.text(result, 'delivered') === 'unknown') {
        pendingReceipt = state === 'pending'; await this.mutations.finish(record, pendingReceipt ? 'pending' : 'unknown');
        throw new HttpFailure(202, 'result_unknown', true, pendingReceipt, '', '', '', '', '', JSON.stringify(result));
      }
      if (acknowledged && !acknowledged(result)) throw new HttpFailure(0, 'result_unknown', true);
      await this.mutations.finish(record, 'done'); return result;
    } catch (error) {
      if (completedAsAck && record.state === 'done') return Wire.payload(['state'], ['done']);
      if (record.state === 'pending' && !pendingReceipt) await this.mutations.finish(record, error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && !error.resultUnknown ? 'failed' : 'unknown');
      if (completedAsAck && record.state === 'done') return Wire.payload(['state'], ['done']);
      throw this.propagateCallFailure(error as Object);
    } finally { this.changed(); }
  }
  async callWithHeaders(
    path: string,
    method: string = 'GET',
    body: Record<string, Object> = {},
    op: string = '',
    extraHeaders?: Record<string, string>,
    allowNotModified: boolean = true
  ): Promise<HttpCallHeadersResponse> {
    const verb = method.toUpperCase();
    const payload = verb === 'GET' || !Object.keys(body).length ? '' : JSON.stringify(body);
    if (verb === 'GET' && typeof this.transport.requestWithResponse === 'function') {
      try {
        const res = await this.transport.requestWithResponse(path, verb, payload, op, allowNotModified, undefined, extraHeaders);
        return {
          status: res.status,
          data: res.status === 304 ? {} : Wire.parse(res.body),
          headers: res.headers
        };
      } catch (error) {
        const evidence = error instanceof HttpFailure ? error as Object as RouteAbsenceEvidence : undefined;
        const legacyPath = legacyPathForTaskPath(path, verb);
        if (!evidence || !legacyPath || !mayRetryLegacyPrefix(verb, evidence)) {
          if (error instanceof Error) {
            throw error;
          }
          throw HttpFailure.requestFailed(String(error));
        }
        const res = await this.transport.requestWithResponse(legacyPath, verb, payload, op, allowNotModified, undefined, extraHeaders);
        return {
          status: res.status,
          data: res.status === 304 ? {} : Wire.parse(res.body),
          headers: res.headers
        };
      }
    }
    const data = await this.call(path, verb, body, op, undefined, false, undefined, false, undefined, extraHeaders);
    return { status: 200, data, headers: {} };
  }

  callPersonalTodo(request: PersonalTodoRequest, admit?: () => boolean): Promise<Record<string, Object>> {
    const timeout = request.method === 'POST' && request.path.endsWith('/handoff') ? 110000 : undefined;
    return this.call(request.path, request.method, request.body || {}, '', admit, false, undefined,
      true, undefined, request.headers, timeout);
  }

  async requestDirect(
    path: string,
    method: string = 'POST',
    body: Record<string, Object> = {},
    timeout?: number,
    extraHeaders?: Record<string, string>
  ): Promise<Record<string, Object>> {
    const payload = method === 'GET' ? '' : JSON.stringify(body);
    return Wire.parse(await this.transport.request(path, method, payload, '', undefined, timeout, extraHeaders));
  }
  async upload(path: string, bytes: ArrayBuffer, admit?: () => boolean, requestLimit?: number): Promise<Record<string, Object>> {
    if (!this.mutations) throw new Error('storage_unavailable');
    const record = await this.mutations.begin(path, 'POST', ''); this.changed();
    try {
      if (admit && !admit()) { await this.mutations.finish(record, 'failed'); throw new HttpFailure(0, 'request_updated', false); }
      const result = await this.transport.requestBytes(path, 'POST', bytes, 'application/octet-stream', record.id, requestLimit);
      const receipt = Wire.parse(util.TextDecoder.create('utf-8', { fatal: true }).decodeToString(new Uint8Array(result.data)));
      if (!Wire.text(receipt, 'path') && !Wire.text(receipt, 'name')) throw new HttpFailure(0, 'result_unknown', true);
      await this.mutations.finish(record, 'done'); return receipt;
    } catch (error) {
      if (record.state === 'pending') await this.mutations.finish(record, error instanceof HttpFailure && error.resultPending ? 'pending' : error instanceof HttpFailure && !error.resultUnknown ? 'failed' : 'unknown');
      if (error instanceof HttpFailure) throw error;
      throw new HttpFailure(0, 'result_unknown', true);
    } finally { this.changed(); }
  }
  async uploadArtifactDraft(path: string, bytes: ArrayBuffer, contentType: string): Promise<Record<string, Object>> {
    const op = util.generateRandomUUID();
    const result = await this.transport.requestBytes(path, 'POST', bytes, contentType, op, 32 * 1024 * 1024);
    return Wire.parse(util.TextDecoder.create('utf-8', { fatal: false }).decodeToString(new Uint8Array(result.data)));
  }
  async list(path: string, envelope: string, kind: string, merged: boolean = false, observe?: (source: Record<string,Object>) => void): Promise<ResourceRow[]> {
    const result = await this.call(path), rows = Wire.rows(result, envelope);
    // Only a complete session list can establish that a manager-held operation has disappeared.
    if (path === '/api/v1/sessions' && (!Array.isArray(result[envelope]) || Wire.bool(result, 'has_more') ||
      !rows.every(completeSessionRow))) throw new Error('incomplete_sessions');
    if (observe) observe(result);
    return this.resourceRows(rows, kind, merged);
  }

  private resourceRows(rows: Record<string, Object>[], kind: string, merged: boolean): ResourceRow[] {
    return rows.map((item: Record<string, Object>) => this.resourceRow(item, kind, merged))
      .filter((row: ResourceRow) => !merged || row.manager === this.owner);
  }

  private resourceRow(item: Record<string, Object>, kind: string, merged: boolean): ResourceRow {
    const row = ResourceRow.from(item, kind);
    if (!Wire.has(item, 'manager')) row.manager = merged ? this.defaultOwner : this.owner;
    return row;
  }

  get sessionListRevision(): string { return this.sessionRevision; }

  hasSessionRevision(revision: string): boolean { return !!revision && this.sessionRevision === revision; }

  async sessions(paged: boolean = false): Promise<ResourceRow[]> {
    if (!paged) return this.list('/api/v1/sessions', 'sessions', 'session', true);
    if (this.pagedRead) return this.pagedRead;
    const read = this.readSessionPages(this.sessionRevision).catch((error: Error): Promise<ResourceRow[]> => {
      if (error instanceof HttpFailure && error.status === 409 && ['cursor_expired', 'revision_expired'].includes(error.code))
        return this.readSessionPages('');
      throw error;
    });
    this.pagedRead = read;
    try { return await read; } finally { if (this.pagedRead === read) this.pagedRead = undefined; }
  }

  private async readSessionPages(since: string): Promise<ResourceRow[]> {
    // The desktop and held-message views need complete rows, including agents hidden from the list UI.
    // Keep the previous revision intact until every page of this revision has arrived.
    let snapshot = since ? this.sessionSnapshot : new Map<string, ResourceRow>();
    const query = '/api/v1/sessions?summary=0&include_hidden=1&limit=50' + (since ? '&since=' + segment(since) : '');
    const cursors = new Set<string>();
    let cursor = '', revision = '', total = 0;
    do {
      const page = await this.call(query + (cursor ? '&cursor=' + segment(cursor) : ''));
      const nextRevision = Wire.text(page, 'revision');
      const rows = Wire.rows(page, 'sessions');
      const pageTotal = Wire.number(page, 'total', -1);
      if (!nextRevision || !Number.isSafeInteger(pageTotal) || pageTotal < 0 ||
        (revision && (revision !== nextRevision || total !== pageTotal)) || !Array.isArray(page['sessions']) ||
        !rows.every(completeSessionRow)) throw new Error('incomplete_sessions');
      revision = nextRevision;
      total = pageTotal;
      const removed = Wire.strings(page, 'remove');
      if (snapshot === this.sessionSnapshot && (rows.length || removed.length)) snapshot = new Map(snapshot);
      for (const key of removed) {
        const pair = JSON.parse(key) as string[];
        if (!Array.isArray(pair) || pair.length !== 2 || typeof pair[0] !== 'string' || typeof pair[1] !== 'string')
          throw new Error('incomplete_sessions');
        snapshot.delete(JSON.stringify(pair));
      }
      for (const row of rows) {
        const machine = Wire.text(row, 'machine_id'), id = Wire.text(row, 'session_id', Wire.text(row, 'id'));
        if (!machine || !id) throw new Error('incomplete_sessions');
        snapshot.set(JSON.stringify([machine, id]), this.resourceRow(row, 'session', true));
      }
      if (!Wire.bool(page, 'has_more')) break;
      cursor = Wire.text(page, 'next_cursor');
      if (!cursor || cursors.has(cursor)) throw new Error('incomplete_sessions');
      cursors.add(cursor);
    } while (cursor);
    if (snapshot.size !== total) throw new Error('incomplete_sessions');
    this.sessionSnapshot = snapshot;
    this.sessionRevision = revision;
    // Callers may overlay local held messages. The cached server rows stay authoritative.
    return Array.from(snapshot.values()).filter((row: ResourceRow) => row.manager === this.owner).map((row: ResourceRow) => row.copy());
  }
  async machines(): Promise<ResourceRow[]> { return this.list('/api/v1/machines', 'machines', 'machine', true); }
  isDefaultManager(): boolean { return !this.defaultOwner || this.owner === this.defaultOwner; }
  /**
   * Generic resource list for to-dos (#34745 H1): the canonical Core `/tasks` collection is the
   * primary read. The transport's strict route-absence fallback retries the wide `/todos` ledger
   * once on an N-1 Hub. Sparse TaskSummary rows are folded to the wide vocabulary so ResourceRow
   * consumers keep reading status/state consistently. Personal owner items are served by the
   * dedicated personal module surface (TodoWorkspace/AssistantFeed dual-domain reads).
   */
  async todos(): Promise<ResourceRow[]> {
    const result = await this.call('/api/v1/tasks');
    // The strict N-1 fallback may have answered the wide {todos} envelope; decode either shape.
    const rows = domainListRows(result).map((row: Record<string, Object>): Record<string, Object> =>
      Wire.has(result, 'tasks') ? taskRowToWide(row) : row);
    return this.resourceRows(rows, 'todo', false);
  }
  async inbox(): Promise<ResourceRow[]> { return this.list('/api/v1/inbox?sources=all', 'items', 'inbox', true); }
  async knowledge(kind: string = 'projects', query: string = ''): Promise<ResourceRow[]> {
    if (!['projects', 'chats', 'people', 'docs', 'meetings', 'events', 'recordings'].includes(kind)) throw new Error('unsupported');
    if (query) {
      const data = await this.call('/api/v1/kb-search?q=' + segment(query) + '&messages=0');
      return Wire.rows(data, 'hits').map((item: Record<string, Object>) => {
        const row = new ResourceRow(Wire.text(item, 'path'), Wire.text(item, 'line'), 'knowledge_hit'); row.detail = Wire.text(item, 'path'); row.manager = this.owner; return row;
      });
    }
    const rows = await this.list('/api/v1/kb/' + kind, 'items', 'knowledge');
    rows.forEach((row: ResourceRow) => row.path = kind); return rows;
  }
  async conversations(): Promise<ResourceRow[]> { return this.list('/api/v1/assistant', 'conversations', 'conversation'); }
  async newConversation(
    main: boolean,
    op: string,
    machineId: string = '',
    options?: CallFirstStartOptions
  ): Promise<ResourceRow> {
    const cleanMachine = (options?.machineId || machineId || '').trim();
    const body = Wire.payload(['main', 'prompt'], [main, '']);
    if (cleanMachine) body['machine_id'] = cleanMachine;
    const launcher = (options?.launcher || '').trim();
    if (launcher) body['launcher'] = launcher;
    const modelName = (options?.model || '').trim();
    if (modelName) body['model'] = modelName;
    const effort = (options?.effort || '').trim();
    if (effort) body['effort'] = effort;
    const tier = (options?.serviceTier || '').trim();
    if (tier) body['service_tier'] = tier;
    const defer = (options?.deferStartId || '').trim();
    const path = defer
      ? '/api/v1/assistant/conversations?defer_start=' + segment(defer)
      : '/api/v1/assistant/conversations';
    const data = await this.call(path, 'POST', body, op);
    const row = ResourceRow.from(Wire.object(data, 'session'), 'conversation');
    if (cleanMachine && !row.machine) row.machine = cleanMachine;
    row.session = row.id; row.manager = this.owner; return row;
  }
  async assistantLeaders(): Promise<Record<string, Object>> {
    return this.call('/api/v1/assistant/leaders');
  }
  async switchConversationsBatch(body: Record<string, Object>, op: string = ''): Promise<Record<string, Object>> {
    return this.call('/api/v1/assistant/conversation-switches', 'POST', body, op);
  }
  async prepareClaudeTakeover(machineId: string, sessionId: string, admit?: () => boolean): Promise<Record<string, Object>> {
    return this.call('/api/v1/machines/' + segment(machineId) + '/claude/' + segment(sessionId) + '/takeover', 'GET', {}, '', admit);
  }
  async commitClaudeTakeover(machineId: string, sessionId: string, token: string, confirmStop: boolean, admit?: () => boolean): Promise<Record<string, Object>> {
    const path = '/api/v1/machines/' + segment(machineId) + '/claude/' + segment(sessionId) + '/takeover';
    return this.call(path, 'POST', Wire.payload(['token', 'confirm_stop'], [token, confirmStop]), '', admit, false,
      (reply: Record<string, Object>): boolean => !!Wire.text(Wire.object(reply, 'session'), 'session_id') &&
        Wire.text(Wire.object(reply, 'session'), 'machine_id', machineId) === machineId);
  }
  async forkSession(machineId: string, sessionId: string, at: string = '', side: boolean = false, admit?: () => boolean, op: string = ''): Promise<Record<string, Object>> {
    const body: Record<string, Object> = {};
    if (at.trim()) body['at'] = at.trim();
    if (side) body['side'] = true;
    return this.call('/api/v1/sessions/' + segment(machineId) + '/' + segment(sessionId) + '/fork', 'POST', body, op, admit, false, undefined, false, undefined, undefined, 100000);
  }
  async resource(row: ResourceRow): Promise<ResourceRow> {
    if (row.kind === 'knowledge_hit') return row;
    if (row.kind === 'todo') {
      // H1 domain detail: canonical Core Task detail ({task} rich row); the strict transport
      // fallback answers the legacy wide {todo} on an N-1 Hub. Personal-source rows are addressed
      // through the personal module by their source marker.
      const managerQuery = row.manager ? '?manager=' + segment(row.manager) : '';
      const personal = Wire.text(row.data(), 'item_type') === 'personal' ||
        Wire.text(row.data(), 'source_domain') === 'personal';
      const path = personal
        ? '/api/v1/modules/personal-todos/items/' + segment(row.id) + managerQuery
        : '/api/v1/tasks/' + segment(row.id) + managerQuery;
      const result = await this.call(path);
      const data = domainDetailRow(result) || Wire.object(result, 'todo');
      const next = ResourceRow.from(Object.keys(data).length ? data : result, row.kind);
      next.path = row.path; next.manager = row.manager;
      if (next.id && next.id !== row.id) throw new Error('identity_changed');
      next.id = row.id; return next;
    }
    const root = row.kind === 'inbox' ? '/inbox/' : '/kb/' + segment(row.path) + '/';
    const result = await this.call('/api/v1' + root + segment(row.id) + '?manager=' + segment(row.manager));
    const data = Wire.object(result, row.kind === 'knowledge' ? 'detail' : 'item');
    const next = ResourceRow.from(Object.keys(data).length ? data : result, row.kind); next.path = row.path; next.manager = row.manager;
    if (next.id && next.id !== row.id) throw new Error('identity_changed');
    next.id = row.id; return next;
  }
  async save(row: ResourceRow, title: string, content: string, done?: boolean): Promise<void> {
    if (row.kind !== 'todo') throw new Error('unsupported');
    const body = Wire.payload(['title'], [title]);
    body[row.kind === 'todo' ? 'notes' : 'content'] = content;
    if (done !== undefined) body['done'] = done;
    const managerQuery = '?manager=' + segment(row.manager);
    if (row.id) {
      // Existing-item edit shares the identical handler at /tasks/{id} (Core write API); the
      // caller ignores the ack and re-reads the wide list. The ack envelope difference
      // ({task} vs {todo}) is harmless here; the repo retries /todos on an N-1 route absence.
      await this.call('/api/v1/tasks/' + segment(row.id) + managerQuery, 'PATCH', body);
      return;
    }
    // Creation stays on /todos: POST /tasks forces item_type=task, while ResourcePage can create
    // personal-classified to-dos whose classification the wide create preserves until PR-2.
    await this.call('/api/v1/todos' + managerQuery, 'POST', body);
  }
  async remove(row: ResourceRow): Promise<void> {
    if (row.kind !== 'todo') throw new Error('unsupported');
    // DELETE /tasks/{id} returns {"ok":true} like the legacy route; the caller re-reads the list.
    await this.call('/api/v1/tasks/' + segment(row.id) + '?manager=' + segment(row.manager), 'DELETE');
  }
  async feed(row: ResourceRow): Promise<Record<string, Object>> {
    return this.call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/items?lines=80&fold_work=1&lazy_images=1');
  }
  async cards(row: ResourceRow): Promise<Record<string, Object>> {
    return this.call(
      '/api/v1/assistant/conversations/' + segment(row.id) + '/feed',
      'GET',
      {},
      '',
      undefined,
      false,
      undefined,
      false,
      undefined,
      { 'X-Persona-Features': REPO_FEED_FULL_FEATURE }
    );
  }
  async branch(row: ResourceRow, branchId: string, admit?: () => boolean): Promise<Record<string, Object>> {
    const path = '/api/v1/assistant/conversations/' + segment(row.machine) + '/' + segment(row.session || row.id) +
      '/branches/' + segment(branchId) + '?fold_work=1&lazy_images=1';
    return this.call(path, 'GET', {}, '', admit);
  }
  async send(row: ResourceRow, text: string, op: string, context: string, images: Object[] = [], admit?: () => boolean, messageRequestBytes?: number,
    editGroupId: string = '', reuseImagesFromItemId: string = '', clearDraft: string = '', applySwitch: boolean = false, steer?: boolean): Promise<Record<string, Object>> {
    const sid = row.session || row.id;
    if (sid.includes('@') || Wire.bool(row.data(), 'is_subagent') || Wire.text(row.data(), 'source_kind') === 'subagent_transcript') {
      throw new HttpFailure(409, 'subagent_read_only');
    }
    const body = Wire.payload(['text', 'client_msg_id'], [text, op]);
    if (images.length) body['images'] = images;
    if (editGroupId) body['edit_group_id'] = editGroupId;
    if (reuseImagesFromItemId) body['reuse_images_from_item_id'] = reuseImagesFromItemId;
    if (clearDraft) body['clear_draft'] = clearDraft;
    if (applySwitch) body['apply_switch'] = true;
    if (typeof steer === 'boolean') body['steer'] = steer;
    return this.call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(sid) + '/messages', 'POST', body, op, admit, true, undefined, false, messageRequestBytes, undefined, applySwitch ? HUB_SWITCH_SEND_WAIT_MS : undefined);
  }
  async gitReview(machine: string, cwd: string, paths: readonly string[] = [], admit?: () => boolean): Promise<Record<string, Object>> {
    const query: string[] = ['cwd=' + segment(cwd)];
    for (const p of paths) {
      const clean = (p || '').trim();
      if (clean) query.push('path=' + segment(clean));
    }
    return this.call('/api/v1/machines/' + segment(machine) + '/git/review?' + query.join('&'), 'GET', {}, '', admit);
  }

  // Mirrors core/CrossModelReview.secondOpinionManagerHeaders (without adding a .ts runtime import to HubRepository.ets).
  private secondOpinionHeaders(manager: string = ''): Record<string, string> | undefined {
    const clean = (manager || '').trim();
    if (!clean) {
      return undefined;
    }
    const defaultMgr = (this.defaultOwner || '').trim();
    const headers: Record<string, string> = {};
    if (defaultMgr && clean === defaultMgr) {
      headers['X-Persona-Manager'] = '';
      return headers;
    }
    headers['X-Persona-Manager'] = clean;
    return headers;
  }

  async getSessionReviewState(machine: string, session: string, admit?: () => boolean): Promise<Record<string, Object>> {
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/review';
    return this.call(path, 'GET', {}, '', admit);
  }

  async startSessionReview(
    machine: string,
    session: string,
    req: Record<string, Object> = {},
    admit?: () => boolean
  ): Promise<Record<string, Object>> {
    if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);
    const body: Record<string, Object> = {};
    for (const key of ['provider', 'launcher', 'model', 'effort']) {
      const value = Wire.text(req, key).trim();
      if (value) body[key] = value;
    }
    const path = '/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/review';
    try {
      return await this.requestDirect(path, 'POST', body, SECOND_OPINION_TIMEOUT_MS);
    } catch (error) {
      if (error instanceof HttpFailure && error.status === 409) {
        const parsed = error.rawBody ? Wire.parse(error.rawBody) : Wire.payload([], []);
        const parsedCode = Wire.text(parsed, 'code').trim();
        const parsedMsg = error.userMessage || Wire.text(parsed, 'user_message') || Wire.text(parsed, 'error') || Wire.text(parsed, 'message');
        if (parsedCode === 'read_only_unsupported' || error.code === 'read_only_unsupported') {
          throw new HttpFailure(
            409,
            'read_only_unsupported',
            error.resultUnknown,
            error.resultPending,
            parsedMsg,
            error.requestId,
            error.todoId,
            error.todoTitle,
            error.todoUrl,
            error.rawBody
          );
        }
      }
      if (error instanceof HttpFailure && error.status !== 409) throw error;
      const normalized = this.propagateCallFailure(error as Object);
      if (normalized instanceof HttpFailure && normalized.code === 'result_unknown' && !(error instanceof HttpFailure)) {
        throw error as Error;
      }
      throw normalized;
    }
  }

  async getSecondOpinionStatus(manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    return this.call(
      '/api/v1/modules/second-opinion/status',
      'GET',
      {},
      '',
      admit,
      false,
      undefined,
      false,
      undefined,
      this.secondOpinionHeaders(manager)
    );
  }

  async requestSecondOpinion(
    req: Record<string, Object>,
    manager: string = '',
    admit?: () => boolean
  ): Promise<Record<string, Object>> {
    if (admit && !admit()) throw new HttpFailure(0, 'request_updated', false);
    return this.requestDirect(
      '/api/v1/modules/second-opinion/review',
      'POST',
      req,
      SECOND_OPINION_TIMEOUT_MS,
      this.secondOpinionHeaders(manager)
    );
  }

  async stop(row: ResourceRow, admit?: () => boolean): Promise<void> { await this.call('/api/v1/sessions/' + segment(row.machine) + '/' + segment(row.session || row.id) + '/interrupt', 'POST', {}, '', admit); }
  async closeSession(
    machineId: string,
    sessionId: string,
    terminalToken: string = '',
    admit?: () => boolean
  ): Promise<Record<string, Object>> {
    const cleanToken = (terminalToken || '').trim();
    const body = cleanToken ? Wire.payload(['terminal_token'], [cleanToken]) : Wire.payload([], []);
    return this.call('/api/v1/sessions/' + segment(machineId) + '/' + segment(sessionId) + '/close', 'POST', body, '', admit);
  }
  async decisions(): Promise<Record<string, Object>[]> {
    const result = await this.call('/api/v1/interactions'); return Wire.rows(result, 'interactions');
  }
  async resolve(request: Decision, option: string, values: Record<string, Object>, op: string, admit?: () => boolean,
    fromCard: boolean = false): Promise<Record<string, Object>> {
    const raw = interactionRawData(request);
    const tool = Wire.text(raw, 'tool_name');
    const toolInput = Wire.object(raw, 'tool_input');
    const body = interactionResolution(request, option, values);
    const allow = body['allow'] === true;
    if (allow && !fromCard && tool === SECRET_HANDOFF_TOOL) {
      throw new HttpFailure(403, SECRET_HANDOFF_REFUSED_CODE);
    }
    if (allow && !fromCard && tool === SECRET_RUN_TOOL) {
      throw new HttpFailure(403, Wire.text(toolInput, 'delivery') === 'env' ? SECRET_RUN_ENV_REFUSED_CODE : 'secret_run_card_only');
    }
    if (allow && !fromCard && request.kind === 'permission' && (interactionHasSenderOptions(request) || interactionHasEditableText(request) || interactionHasVoiceLintHardBlocks(request))) {
      throw new HttpFailure(403, 'outbound_card_only');
    }
    const feature = secretResolveFeaturesHeader(request.kind, tool, toolInput, allow, fromCard);
    let extraHeaders: Record<string, string> | undefined = undefined;
    if (feature) {
      extraHeaders = { 'X-Persona-Features': feature };
    }
    return this.call('/api/v1/interactions/' + segment(request.id) + '/resolve', 'POST', body, op, admit,
      false, undefined, false, undefined, extraHeaders);
  }
  async reanswer(id: string, answers: Record<string, string>, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanManager = manager.trim();
    const path = '/api/v1/interactions/' + segment(id) + '/reanswer' + (cleanManager ? '?manager=' + segment(cleanManager) : '');
    let extraHeaders: Record<string, string> | undefined = undefined;
    if (cleanManager) {
      extraHeaders = { 'X-Persona-Manager': cleanManager };
    }
    return this.call(path, 'POST', Wire.payload(['answers'], [answers]), '', admit, false, undefined, false, undefined, extraHeaders);
  }
  async replyOwnerApproval(machine: string, session: string, body: Record<string, Object>, op: string,
    admit?: () => boolean): Promise<Record<string, Object>> {
    return this.call('/api/v1/sessions/' + segment(machine) + '/' + segment(session) + '/messages', 'POST', body, op, admit, true);
  }
  async saveKnowledge(row: ResourceRow, tags: string[], importance: string): Promise<void> {
    if (row.kind !== 'knowledge' || !row.id || !['projects','chats','people','docs','meetings','events','recordings'].includes(row.path)) throw new Error('unsupported');
    const body = Wire.payload(['tags'], [tags]); if (importance) body['importance'] = importance;
    await this.call('/api/v1/kb/' + segment(row.path) + '/' + segment(row.id) + '?manager=' + segment(row.manager), 'PUT', body);
  }
  async reply(row: ResourceRow, text: string, op: string): Promise<ResourceRow> {
    const target = Wire.object(row.data(), 'reply_target');
    const body = Wire.payload(['text', 'client_id'], [text, op]);
    if (Object.keys(target).length || Wire.has(row.data(), 'mail')) {
      const uid = Wire.number(target, 'uid'), version = Wire.text(target, 'version');
      if (!Number.isInteger(uid) || uid <= 0 || uid > 4294967295 || !version) throw new Error('request_updated');
      body['expected_uid'] = uid; body['expected_version'] = version;
    }
    const result = await this.call('/api/v1/inbox/' + segment(row.id) + '/reply?manager=' + segment(row.manager), 'POST', body, op);
    const item = Wire.object(result, 'item'); const next = ResourceRow.from(Object.keys(item).length ? item : result, 'inbox'); next.manager = row.manager; return next;
  }
  async processInbox(row: ResourceRow): Promise<ResourceRow> {
    const result = await this.call('/api/v1/inbox/' + segment(row.id) + '/done?manager=' + segment(row.manager), 'POST', Wire.payload(['done'], [!row.isDone()]));
    const item = Wire.object(result, 'item'); const next = ResourceRow.from(Object.keys(item).length ? item : result, 'inbox'); next.manager = row.manager; return next;
  }
  private taskInboxHeaders(manager: string = '', defaultOwner: string = this.defaultOwner): Record<string, string> | undefined {
    const clean = (manager || '').trim();
    if (!clean) {
      return undefined;
    }
    const defaultMgr = (defaultOwner || '').trim();
    const headers: Record<string, string> = {};
    if (defaultMgr && clean === defaultMgr) {
      headers['X-Persona-Manager'] = '';
      return headers;
    }
    headers['X-Persona-Manager'] = clean;
    return headers;
  }
  async confirmInboxTaskLink(
    taskId: string,
    inboxId: string,
    manager: string = '',
    admit?: () => boolean,
    defaultOwner: string = this.defaultOwner
  ): Promise<Record<string, Object>> {
    const cleanTask = (taskId || '').trim();
    const cleanInbox = (inboxId || '').trim();
    if (!cleanTask || !cleanInbox) throw new Error('invalid_path');
    const path = '/api/v1/tasks/' + segment(cleanTask) + '/inbox-items/' + segment(cleanInbox) + '/confirm';
    return this.call(path, 'POST', {}, '', admit, false, undefined, true, undefined, this.taskInboxHeaders(manager, defaultOwner));
  }
  async unlinkInboxTaskLink(
    taskId: string,
    inboxId: string,
    manager: string = '',
    admit?: () => boolean,
    defaultOwner: string = this.defaultOwner
  ): Promise<Record<string, Object>> {
    const cleanTask = (taskId || '').trim();
    const cleanInbox = (inboxId || '').trim();
    if (!cleanTask || !cleanInbox) throw new Error('invalid_path');
    const path = '/api/v1/tasks/' + segment(cleanTask) + '/inbox-items/' + segment(cleanInbox);
    return this.call(path, 'DELETE', {}, '', admit, false, undefined, true, undefined, this.taskInboxHeaders(manager, defaultOwner));
  }
  async rebindInboxTaskLink(
    taskId: string,
    inboxId: string,
    toTaskId: string,
    manager: string = '',
    admit?: () => boolean,
    defaultOwner: string = this.defaultOwner
  ): Promise<Record<string, Object>> {
    const cleanTask = (taskId || '').trim();
    const cleanInbox = (inboxId || '').trim();
    const cleanTarget = (toTaskId || '').trim();
    if (!cleanTask || !cleanInbox || !cleanTarget) throw new Error('invalid_path');
    const path = '/api/v1/tasks/' + segment(cleanTask) + '/inbox-items/' + segment(cleanInbox) + '/rebind';
    return this.call(path, 'POST', Wire.payload(['to_task_id'], [cleanTarget]), '', admit, false, undefined, false, undefined, this.taskInboxHeaders(manager, defaultOwner));
  }
  async deleteExternalBinding(
    bindingId: string,
    manager: string = '',
    admit?: () => boolean,
    defaultOwner: string = this.defaultOwner
  ): Promise<Record<string, Object>> {
    const cleanId = (bindingId || '').trim();
    if (!cleanId) throw new Error('invalid_path');
    const path = '/api/v1/assistant/external-source-bindings/' + segment(cleanId);
    return this.call(path, 'DELETE', {}, '', admit, false, undefined, true, undefined, this.taskInboxHeaders(manager, defaultOwner));
  }
  async sessionLaunchers(machine: string): Promise<SessionLauncher[]> {
    const result = await this.call('/api/v1/machines/' + segment(machine) + '/launchers');
    return SessionLauncher.choices(Wire.rows(result, 'launchers'));
  }
  async sessionModels(machine: string, launcher: string, refresh: boolean): Promise<SessionModelCatalog> {
    const path = '/api/v1/machines/' + segment(machine) + '/launchers/' + segment(launcher) + '/models';
    return new SessionModelCatalog(await this.call(path + (refresh ? '?refresh=1' : '')));
  }
  async createAgent(prompt: string, machine: ResourceRow, cwd: string, launcher: string, op: string, todoId: string = '', admit?: () => boolean, workspaceId: string = '', host: string = '', model: string = '', effort: string = '', tabName: string = '', agent: string = '', permissionMode: string = ''): Promise<ResourceRow> {
    if (!machine.id || machine.manager && machine.manager !== this.owner || Wire.text(machine.data(), 'trust') === 'pending' ||
      !Wire.bool(machine.data(), 'online', true) || Wire.bool(machine.data(), 'pending_confirm') || Wire.bool(machine.data(), 'pending')) throw new Error('permission_denied');
    const body = Wire.payload(['machine_id', 'cwd', 'launcher', 'prompt'], [machine.id, cwd, launcher, prompt]);
    if (launcher && agent) body['agent_type'] = agent;
    if (model) body['model'] = model;
    if (effort) body['effort'] = effort;
    const perm = permissionMode.trim();
    if (perm) body['permission_mode'] = perm;
    const name = tabName.trim();
    if (name) body['tab_name'] = name;
    if (workspaceId && host) { body['workspace_id'] = workspaceId; body['host'] = host; }
    if (todoId) body['todo_id'] = todoId;
    const result = await this.call('/api/v1/sessions', 'POST', body, op, admit, false, (reply: Record<string,Object>): boolean => {
      const session = Wire.object(reply,'session');
      return !!Wire.text(session,'session_id',Wire.text(session,'id')) && Wire.text(session,'machine_id',machine.id) === machine.id;
    });
    const row = ResourceRow.from(Wire.object(result, 'session'), 'session'); row.manager = this.owner; row.machine = row.machine || machine.id; row.session = row.session || row.id; return row;
  }
  async deleteMachine(machineId: string): Promise<Record<string, Object>> {
    const cleanId = machineId.trim();
    if (!cleanId) throw new Error('invalid_machine');
    const result = await this.call('/api/v1/machines/' + segment(cleanId), 'DELETE', {}, util.generateRandomUUID());
    const deleted = Wire.bool(result, 'ok') || Wire.bool(result, 'deleted');
    if (!deleted) throw new Error('unconfirmed');
    const restartObj = Wire.object(result, 'restart');
    const restartRequired = Wire.bool(restartObj, 'required') || Wire.bool(result, 'restart_required');
    const offline = Wire.bool(result, 'offline');
    const hub = Wire.bool(result, 'hub');
    return Wire.payload(
      ['ok', 'deleted', 'restart_required', 'restart', 'offline', 'hub'],
      [deleted, deleted, restartRequired, Wire.payload(['required'], [restartRequired]), offline, hub]
    );
  }
  private readonly deliveringRelays = new Set<string>();

  // The Hub atomically moves the currently kept rows and publishes its queue. Never replay
  // this action from a journal: another message could have arrived since the owner's tap.
  async deliverKeptRelays(session: string): Promise<number> {
    if (!session.trim() || session === '.' || session === '..' || this.deliveringRelays.has(session)) {
      throw new Error('request_updated');
    }
    this.deliveringRelays.add(session);
    try {
      const path = '/api/v1/assistant/conversations/' + segment(session) + '/relays/deliver';
      const reply = await this.transport.requestWithResponse(path, 'POST');
      const result = Wire.parse(reply.body);
      const count = result['queued_count'];
      if (reply.status !== 200 || typeof count !== 'number' || !Number.isSafeInteger(count) || count < 0 ||
        ['pending', 'unknown'].includes(Wire.text(result, 'state')) || Wire.text(result, 'delivered') === 'unknown') {
        throw new HttpFailure(reply.status, 'result_unknown', true);
      }
      return count;
    } finally {
      this.deliveringRelays.delete(session);
    }
  }

  private assistantManagerHeaders(manager: string = ''): Record<string, string> | undefined {
    const clean = (manager || this.owner || '').trim();
    if (!clean) return undefined;
    const headers: Record<string, string> = {};
    headers['X-Persona-Manager'] = clean;
    return headers;
  }

  async pinConversation(conversationId: string, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanId = (conversationId || '').trim();
    if (!cleanId) throw new Error('invalid_conversation');
    const path = '/api/v1/assistant/conversations/' + segment(cleanId) + '/pin';
    return this.call(path, 'POST', {}, '', admit, false, undefined, true, undefined, this.assistantManagerHeaders(manager));
  }

  async unpinConversation(conversationId: string, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanId = (conversationId || '').trim();
    if (!cleanId) throw new Error('invalid_conversation');
    const path = '/api/v1/assistant/conversations/' + segment(cleanId) + '/pin';
    return this.call(path, 'DELETE', {}, '', admit, false, undefined, true, undefined, this.assistantManagerHeaders(manager));
  }

  async makeDirection(conversationId: string, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanId = (conversationId || '').trim();
    if (!cleanId) throw new Error('invalid_conversation');
    const path = '/api/v1/assistant/directions/' + segment(cleanId) + '/make';
    return this.call(path, 'POST', {}, '', admit, false, undefined, true, undefined, this.assistantManagerHeaders(manager));
  }

  async endDirection(conversationId: string, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanId = (conversationId || '').trim();
    if (!cleanId) throw new Error('invalid_conversation');
    const path = '/api/v1/assistant/directions/' + segment(cleanId) + '/end';
    return this.call(path, 'POST', {}, '', admit, false, undefined, true, undefined, this.assistantManagerHeaders(manager));
  }

  // Never falls back to /end: an older hub or manager must reject this path rather than ending the direction unpinned.
  async endDirectionAndPin(conversationId: string, manager: string = '', admit?: () => boolean): Promise<Record<string, Object>> {
    const cleanId = (conversationId || '').trim();
    if (!cleanId) throw new Error('invalid_conversation');
    const path = '/api/v1/assistant/directions/' + segment(cleanId) + '/end-and-pin';
    return this.call(path, 'POST', {}, '', admit, false, undefined, true, undefined, this.assistantManagerHeaders(manager));
  }

  async deleteAssistantConversation(conversationId: string, machineId: string = '', manager: string = ''): Promise<Record<string, Object>> {
    const cleanId = conversationId.trim();
    const cleanMachine = machineId.trim();
    if (!cleanId || !cleanMachine) throw new Error('invalid_conversation');
    const deletePath = '/api/v1/assistant/conversations/' + segment(cleanId);
    const body = Wire.payload(['machine_id'], [cleanMachine]);
    const cleanManager = manager.trim();
    let headers: Record<string, string> | undefined = undefined;
    if (cleanManager) {
      headers = {};
      headers['X-Persona-Manager'] = cleanManager;
    }
    try {
      const result = await this.call(deletePath, 'DELETE', body, util.generateRandomUUID(), undefined, false, undefined, false, undefined, headers);
      const code = Wire.text(result, 'code');
      const alreadyDeleted = Wire.bool(result, 'already_deleted') || code === 'conversation_deleted';
      const deleted = Wire.bool(result, 'deleted') || Wire.bool(result, 'ok') || alreadyDeleted;
      if (!deleted) throw new Error('unconfirmed');
      return Wire.payload(['deleted', 'already_deleted', 'code'], [deleted, alreadyDeleted, code]);
    } catch (error) {
      if (error instanceof HttpFailure && error.code === 'conversation_deleted') {
        return Wire.payload(['deleted', 'already_deleted', 'code'], [true, true, 'conversation_deleted']);
      }
      if (error instanceof HttpFailure && error.rawBody) {
        const parsedBody = Wire.parse(error.rawBody);
        if (Wire.text(parsedBody, 'code') === 'conversation_deleted') {
          return Wire.payload(['deleted', 'already_deleted', 'code'], [true, true, 'conversation_deleted']);
        }
      }
      throw error as Error;
    }
  }
  close(): void { this.transport.close(); }
}
