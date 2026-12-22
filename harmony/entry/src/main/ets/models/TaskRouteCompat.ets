/**
 * Wave 1 route compatibility for #34278: the `/api/v1/todos/*` → `/api/v1/tasks/*` migration.
 *
 * Wave 0 dual-registers the same handler at both prefixes (S1 #34342, S2 #34343); the pre-existing
 * Core Task write API already dual-registers the decision/ask/retry/seen/agent families. Harmony now
 * addresses the canonical `/tasks` twin. An N-1 Hub (MIN_HUB_PROTOCOL stays 1 in this batch) may not
 * register a given twin, so HubRepository retries the identical request once at the legacy `/todos`
 * pattern.
 *
 * The retry is deliberately narrow (ARK review on the sibling Android migration #34413, and the
 * negotiation rules in docs/protocol/rolling-upgrade-compatibility.md): a handler-level 404/405/501
 * is a real business refusal (unknown task, missing space, absent pipeline) and must never trigger a
 * second, potentially side-effecting request. Only a falsifiable pre-handler route absence qualifies:
 * the Hub's own JSON "no such route" answer or the Go mux's plain-text 404.
 *
 * Pure TypeScript with zero ArkUI dependencies so Node host tests import it directly.
 */

export const TODO_PREFIX: string = '/api/v1/todos';
export const TASK_PREFIX: string = '/api/v1/tasks';
/** Personal To-dos module collection (#34745): the owner-only reminder domain. */
export const PERSONAL_ITEMS_PREFIX: string = '/api/v1/modules/personal-todos/items';

/**
 * Route-level machine codes that mean no handler is registered at this pattern.
 * Note `method_not_allowed` is deliberately NOT unconditional here: a handler may answer 405 with a
 * custom domain body, and only the router-generated generic signature may trigger the legacy retry
 * (see {@link GENERIC_METHOD_NOT_ALLOWED_TEXT}).
 */
export const ROUTE_ABSENT_CODES: readonly string[] = [
  'route_not_found',
  'not_implemented',
];

/**
 * Deterministic pre-handler refusal that permits the legacy retry: the Hub's task relay or the
 * Manager's Task-Kernel wrapper answers `409 tasks_contracts_unavailable` before invoking the
 * business handler when the target Manager does not advertise the Core Task routes. The legacy
 * `/todos` routes remain ungated by that capability, so one identical retry is safe (nothing ran).
 */
export const PRE_HANDLER_FALLBACK_CODES: readonly string[] = [
  ...ROUTE_ABSENT_CODES,
  'tasks_contracts_unavailable',
];

/**
 * Canonical generic text of the Hub mux/apierr 404 fallback. `jsonRouteErrors` wraps net/http's
 * default 404 (`404 page not found`, text/plain) into apierr's generic
 * `{error:"Not Found",code:"not_found"}` using the request language. A registered handler's
 * business 404 carries a specific sentence ("todo not found", "space not found", …), so the generic
 * sentences below identify route absence. Keep in sync with
 * server/internal/i18n/locales/{en,zh-Hans,ja}/http-status.json and Go http.StatusText.
 */
const GENERIC_NOT_FOUND_TEXT: readonly string[] = [
  '404 page not found',
  'Not Found',
  'The requested resource was not found.',
  '找不到请求的内容。',
  '要求された内容が見つかりません。',
];

/**
 * Canonical generic text of a router-generated 405. Go's ServeMux writes
 * `Method Not Allowed\n` (text/plain); `jsonRouteErrors`/apierr renders the localized
 * `method_not_allowed` standard sentence. A handler's own 405 with a custom sentence must not
 * qualify as route absence.
 */
export const GENERIC_METHOD_NOT_ALLOWED_TEXT: readonly string[] = [
  'Method Not Allowed',
  'This operation is not supported.',
  '当前操作不受支持。',
  'この操作はサポートされていません。',
];

export interface RouteAbsenceEvidence {
  readonly status?: number;
  readonly code?: string;
  /** Raw error body when the transport retained it (HttpFailure.rawBody). */
  readonly rawBody?: string;
}

function asRecord(value: Object | undefined | null): Record<string, Object> | undefined {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return undefined;
  return value as Record<string, Object>;
}

function cleanText(value: Object | undefined | null): string {
  return typeof value === 'string' ? value.trim() : '';
}

function safeJsonParse(raw: string): Object | undefined {
  try {
    return JSON.parse(raw) as Object;
  } catch (_) {
    return undefined;
  }
}

interface ParsedErrorBody {
  readonly code: string;
  readonly error: string;
}

function parseErrorBody(raw: string): ParsedErrorBody | undefined {
  if (!raw || !raw.trimStart().startsWith('{')) return undefined;
  const parsed = asRecord(safeJsonParse(raw));
  if (!parsed) return undefined;
  return { code: cleanText(parsed['code']).toLowerCase(), error: cleanText(parsed['error']) };
}

/**
 * Whether an error is verifiably the pre-handler "this route/method does not exist" answer, as
 * opposed to a registered handler's domain 404/405.
 *
 * The strict rule is shared by reads and writes:
 * - explicit route/kernel codes (`route_not_found`, `not_implemented`,
 *   `tasks_contracts_unavailable`);
 * - 404 with the codeless ServeMux plain text or apierr's generic localized `not_found` sentence;
 * - 405 with the codeless ServeMux plain text or apierr's generic localized `method_not_allowed`
 *   sentence (this covers `POST /tasks/accept-verifications` matching the `/tasks/{id}` wildcard
 *   on an N-1 Hub).
 *
 * A bare `{code:"not_found"}`/`{code:"method_not_allowed"}` with a domain sentence, a domain code
 * (`task_not_found`, …), or a body that cannot be classified is a real handler refusal.
 */
export function isRouteAbsenceFailure(evidence: RouteAbsenceEvidence | undefined | null): boolean {
  if (!evidence) return false;
  const status = typeof evidence.status === 'number' ? evidence.status : 0;
  const code = cleanText(evidence.code).toLowerCase();
  if (code && PRE_HANDLER_FALLBACK_CODES.includes(code)) return true;

  const raw = typeof evidence.rawBody === 'string' ? evidence.rawBody : '';
  const body = parseErrorBody(raw);
  if (body) {
    if (body.code && PRE_HANDLER_FALLBACK_CODES.includes(body.code)) return true;
    if (status === 404 && body.code === '' && body.error === '') {
      const parsedObj = asRecord(safeJsonParse(raw));
      if (parsedObj && Object.keys(parsedObj).length === 0) return true;
    }
    if (status === 404 && (body.code === 'not_found' || body.code === '')) {
      return GENERIC_NOT_FOUND_TEXT.includes(body.error);
    }
    if (status === 405 && (body.code === 'method_not_allowed' || body.code === '')) {
      return GENERIC_METHOD_NOT_ALLOWED_TEXT.includes(body.error);
    }
    return false;
  }

  // The raw Go mux answer is text/plain; HttpFailure keeps the bytes in rawBody (and its errorCode
  // maps the non-JSON body to code 'http_error'). An explicit empty JSON object `{}` 404 is treated
  // as pre-handler route absence above (#34614); a bare 404 with no body fails closed because it
  // cannot be distinguished from a handler refusal without a retained response body.
  const trimmed = raw.trim();
  if (status === 404) return GENERIC_NOT_FOUND_TEXT.includes(trimmed);
  if (status === 405) return GENERIC_METHOD_NOT_ALLOWED_TEXT.includes(trimmed);
  return false;
}

/**
 * Whether a call may fall back to the legacy prefix after a failed `/tasks` attempt.
 *
 * The absence signature is already proof that no business handler ran, so the same strict
 * predicate is safe for reads and writes; there is no weaker status-only path.
 */
export function mayRetryLegacyPrefix(
  _method: string,
  evidence: RouteAbsenceEvidence | undefined | null
): boolean {
  return isRouteAbsenceFailure(evidence);
}

interface SplitPath {
  readonly pathname: string;
  readonly query: string;
}

/** Split a path into pathname and query while preserving the query verbatim. */
function splitPath(path: string): SplitPath {
  const queryIndex = path.indexOf('?');
  if (queryIndex < 0) {
    const empty: SplitPath = { pathname: path, query: '' };
    return empty;
  }
  const split: SplitPath = { pathname: path.slice(0, queryIndex), query: path.slice(queryIndex) };
  return split;
}

/**
 * The legacy `/todos` path that backs a canonical `/tasks` twin, or undefined when the `/tasks`
 * path has no Wave 0/pre-existing legacy twin. The singular→plural handoff adaptation is reversed
 * with the verb in mind: POST `/tasks/{id}/handoffs` twins singular POST `/todos/{id}/handoff`,
 * while GET `/tasks/{id}/handoffs` twins plural GET `/todos/{id}/handoffs`. Query strings
 * (including `?manager=`) are preserved.
 */
export function legacyPathForTaskPath(taskPath: string, method: string = 'GET'): string | undefined {
  const verb = (method || 'GET').toUpperCase();
  const split = splitPath(taskPath);
  const pathname = split.pathname;
  const query = split.query;
  // Personal To-dos module writes/reads share the legacy wide item handler's identity for the
  // same ledger row; an N-1 Hub without the module route answers pre-handler absence, so the
  // identical request may retry once at the legacy collection. Business refusals never reach this.
  if (pathname === PERSONAL_ITEMS_PREFIX) {
    return TODO_PREFIX + query;
  }
  if (pathname.startsWith(PERSONAL_ITEMS_PREFIX + '/')) {
    const id = pathname.slice(PERSONAL_ITEMS_PREFIX.length + 1).split('/')[0];
    if (id) return TODO_PREFIX + '/' + id + query;
  }
  // task-workspace module aliases (Wave 0 S3) reverse to their legacy /todos twins.
  const workspaceLegacy = legacyTodoPathForWorkspaceModule(pathname, query);
  if (workspaceLegacy) return workspaceLegacy;
  if (!pathname.startsWith(TASK_PREFIX)) return undefined;
  const tail = pathname.slice(TASK_PREFIX.length);
  if (tail === '') {
    // H1 (#34745): the directory/list primary moved to the sparse /tasks collection. An N-1 Hub
    // without the Core list route answers pre-handler absence, so the identical GET may retry the
    // wide /todos ledger once. Only the read maps here; collection POST create keeps its own rules.
    return verb === 'GET' || verb === 'HEAD' ? TODO_PREFIX + query : undefined;
  }
  const segments = tail.split('/').filter((segment: string): boolean => segment.length > 0);
  if (segments.length === 0) return undefined;

  // Collection-level S1 twin.
  if (segments.length === 1 && segments[0] === 'accept-verifications') {
    return TODO_PREFIX + '/accept-verifications' + query;
  }

  if (segments.length < 2) {
    // Bare /tasks/{id} item route. The response envelope differs ({task} vs the wide {todo}), so
    // GET detail consumers must not silently fall back. Write-only callers that ignore the ack
    // (the desktop Widget toggle) share the identical edit handler and may fall back on N-1 Hubs.
    if (segments.length === 1 && (verb === 'PATCH' || verb === 'PUT' || verb === 'DELETE' || verb === 'POST')) {
      return TODO_PREFIX + '/' + segments[0] + query;
    }
    return undefined;
  }
  const rest = segments.slice(1);
  if (rest[0] === 'rounds' && rest.length === 1 && (verb === 'GET' || verb === 'HEAD')) {
    // GET /tasks/{id}/rounds is the canonical twin of legacy GET /todos/{id}/timeline (#34925, #35250).
    // Never map /tasks/{id}/timeline (Core lifecycle events) onto /todos/{id}/timeline (conversation rounds).
    return TODO_PREFIX + '/' + segments[0] + '/timeline' + query;
  }
  if (rest[0] === 'deliverables' && rest.length === 1 && (verb === 'GET' || verb === 'HEAD')) {
    return TODO_PREFIX + '/' + segments[0] + '/deliverables' + query;
  }
  if (rest[0] === 'thread' && rest.length === 1 && verb === 'DELETE') {
    return TODO_PREFIX + '/' + segments[0] + '/thread' + query;
  }
  if (!hasLegacyTwinTail(rest)) return undefined;

  let legacyTail = tail;
  if (rest[0] === 'handoffs' && rest.length === 1 && verb === 'POST') {
    // POST /tasks/{id}/handoffs is the plural twin of POST /todos/{id}/handoff.
    legacyTail = '/' + segments[0] + '/handoff';
  }
  return TODO_PREFIX + legacyTail + query;
}

const TASK_WORKSPACE_PREFIX: string = '/api/v1/modules/task-workspace';

/**
 * Reverse the Wave 0 S3 task-workspace module aliases onto their legacy `/todos` patterns for
 * the strict N-1 route-absence retry. Returns undefined for module routes with no legacy twin
 * (the board/reorganize module-native routes are not in the S3 alias table).
 */
function legacyTodoPathForWorkspaceModule(pathname: string, query: string): string | undefined {
  if (pathname === TASK_WORKSPACE_PREFIX + '/places') return TODO_PREFIX + '/places' + query;
  let m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/repositories$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/repositories' + query;
  m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/repositories\/([^/]+)\/links$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/repositories/' + m[2] + '/links' + query;
  m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/workspace-rules$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/workspace-rules' + query;
  m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/workspace-naming\/plans\/([^/]+)$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/workspace-naming/plans/' + m[2] + query;
  m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/workspace-naming\/plans$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/workspace-naming/plans' + query;
  m = pathname.match(/^\/api\/v1\/modules\/task-workspace\/tasks\/([^/]+)\/workspace-naming\/preview$/);
  if (m) return TODO_PREFIX + '/' + m[1] + '/workspace-naming/preview' + query;
  return undefined;
}

function hasLegacyTwinTail(rest: string[]): boolean {
  switch (rest[0]) {
    case 'pipeline':
      return rest.length === 1 || ['cancel', 'dispatch', 'hot-swap', 'receipt'].includes(rest[1]);
    case 'accept':
    case 'retry':
    case 'seen':
      return rest.length === 1;
    case 'decisions':
      // /decisions and /decisions/{did}; groups/batch have no /tasks twin.
      return rest.length === 1 || (rest.length === 2 && rest[1] !== 'groups' && rest[1] !== 'batch');
    case 'asks':
      return rest.length === 3 && rest[2] === 'answer';
    case 'start':
      return rest.length === 2 && rest[1] === 'answer';
    case 'agents':
      return rest.length === 3;
    case 'spaces':
      return rest.length >= 3;
    case 'handoff':
    case 'handoffs':
      return rest.length === 1;
    default:
      return false;
  }
}

/** Canonical `/tasks` twin for a legacy `/todos` path (forward mapping, used by path builders/tests). */
export function taskPathForTodoPath(legacyPath: string): string | undefined {
  const split = splitPath(legacyPath);
  const pathname = split.pathname;
  const query = split.query;
  if (!pathname.startsWith(TODO_PREFIX)) return undefined;
  const tail = pathname.slice(TODO_PREFIX.length);
  if (tail === '') return undefined;
  const segments = tail.split('/').filter((segment: string): boolean => segment.length > 0);
  if (segments.length === 1 && segments[0] === 'accept-verifications') {
    return TASK_PREFIX + '/accept-verifications' + query;
  }
  if (segments.length < 2) return undefined;
  const rest = segments.slice(1);
  if (!hasLegacyTwinTail(rest)) return undefined;
  let taskTail = tail;
  if (rest[0] === 'handoff' && rest.length === 1) {
    taskTail = '/' + segments[0] + '/handoffs';
  }
  return TASK_PREFIX + taskTail + query;
}

/**
 * Canonicalize a mutation journal path so an unresolved write recorded under the legacy
 * `/api/v1/todos/...` prefix before the upgrade matches the corresponding `/api/v1/tasks/...`
 * action after the upgrade (and vice versa). This prevents the same write from being admitted
 * twice across the prefix migration (rolling-upgrade replay rule).
 *
 * Covers every migrated action/sub-resource twin, the singular→plural POST handoff adaptation and
 * bare write `PATCH/PUT/DELETE/POST /todos/{id}`. Query strings (for example `?manager=`) are
 * preserved. Already-canonical `/tasks` paths and non-migrated paths (sessions, the wide `/todos`
 * collection create, unmapped sub-resources) are returned unchanged.
 *
 * `scopeManager` is the MutationStore's own manager scope (the store is keyed by
 * `[hubId, managerId]`). Within one scope a `?manager=<scopeManager>` query is redundant with the
 * transport's default `X-Persona-Manager` header and with a legacy record that had no query, so it
 * is folded away to close the old-no-query vs new-`?manager=` upgrade gap. An explicit query naming
 * a *different* manager is preserved so genuine cross-manager routing never collapses. When
 * `scopeManager` is empty the query is left untouched (pure-function/default behavior).
 */
export function canonicalMutationPath(path: string, method: string = '', scopeManager: string = ''): string {
  if (!path) return path;
  // Personal module writes are already canonical; only the scope-manager query fold applies.
  if (isPersonalItemsPath(path)) return normalizeScopeManagerQuery(path, scopeManager);
  const canonicalTwin = taskPathForTodoPath(path);
  if (canonicalTwin) return normalizeScopeManagerQuery(canonicalTwin, scopeManager);
  const split = splitPath(path);
  const verb = (method || '').toUpperCase();
  let canonicalPath = path;
  // Mutation journals only contain writes (GET bypasses the journal), so a bare /todos/{id}
  // record is always a PATCH/PUT/DELETE/POST even when the caller omits the method. An explicit
  // GET/HEAD must not be remapped.
  if (split.pathname.startsWith(TODO_PREFIX) && verb !== 'GET' && verb !== 'HEAD') {
    const tail = split.pathname.slice(TODO_PREFIX.length);
    const segments = tail.split('/').filter((segment: string): boolean => segment.length > 0);
    // Bare /todos/{id} write (no sub-resource): map to /tasks/{id}. The collection itself has an
    // empty segment list and stays on /todos because create classification is not migrated.
    // DELETE /todos/{id}/thread twins DELETE /tasks/{id}/thread without leaking GET /tasks/{id}/thread.
    if (segments.length === 1) {
      canonicalPath = TASK_PREFIX + '/' + segments[0] + split.query;
    } else if (segments.length === 2 && segments[1] === 'thread' && verb === 'DELETE') {
      canonicalPath = TASK_PREFIX + '/' + segments[0] + '/thread' + split.query;
    }
  }
  return normalizeScopeManagerQuery(canonicalPath, scopeManager);
}

/**
 * Domain-independent identity of one item-level write intent. The same ledger row is addressable
 * as `/api/v1/todos/{id}`, `/api/v1/tasks/{id}` and, for owner personal items,
 * `/api/v1/modules/personal-todos/items/{id}` (the personal module reuses the legacy todo id).
 * Sub-resource actions keep their tail (accept/retry/seen/…) so distinct intents on one item
 * never collapse. Collection creates have no item id and fall back to the full canonical path.
 */
export function mutationItemKey(path: string, scopeManager: string = ''): string {
  const canonical = canonicalMutationPath(path, '', scopeManager);
  const split = splitPath(canonical);
  const p = split.pathname;
  // Keep any non-scope query (for example ?manager=other) so genuine cross-manager writes stay
  // distinct; the scope-manager query was already folded away by canonicalMutationPath.
  const query = split.query || '';
  let id = '';
  let tail = '';
  let m = p.match(/^\/api\/v1\/(?:todos|tasks)\/([^/]+)(?:\/(.+))?$/);
  if (m) { id = m[1]; tail = m[2] || ''; }
  else {
    m = p.match(/^\/api\/v1\/modules\/personal-todos\/items\/([^/]+)(?:\/(.+))?$/);
    if (m) { id = m[1]; tail = m[2] || ''; }
    else return canonical;
  }
  // Canonicalize the one singular/plural handoff twin pair for intent comparison.
  if (tail === 'handoffs') tail = 'handoff';
  return id ? 'item:' + id + (tail ? '/' + tail : '') + query : canonical;
}

/**
 * Write-intent dedup key including the HTTP verb. Admission requires the same verb and item
 * identity so a PATCH and a DELETE on one item stay distinct while an old `/todos` journal
 * record and a new `/tasks` or personal-module request for the same write compare equal.
 */
export function mutationIntentKey(path: string, method: string = '', scopeManager: string = ''): string {
  return (method || '').toUpperCase() + ' ' + mutationItemKey(path, scopeManager);
}

/**
 * Remove a redundant `manager` query that names the store's own scope manager (or collapse it to
 * the empty query when there are no other parameters). Other query parameters and a manager that
 * differs from the scope are preserved.
 */
function normalizeScopeManagerQuery(path: string, scopeManager: string): string {
  const manager = (scopeManager || '').trim();
  if (!manager) return path;
  const split = splitPath(path);
  if (!split.query) return path;
  const params = split.query.slice(1).split('&');
  const kept: string[] = [];
  let droppedScopeManager = false;
  for (const param of params) {
    if (param.startsWith('manager=')) {
      const value = decodeURIComponent(param.slice('manager='.length));
      if (value === manager) {
        droppedScopeManager = true;
        continue;
      }
    }
    kept.push(param);
  }
  if (!droppedScopeManager) return path;
  return split.pathname + (kept.length > 0 ? '?' + kept.join('&') : '');
}

/**
 * Normalize a write acknowledgement that may arrive under either envelope key. The Core `/tasks`
 * write API answers `{"task": TaskWritten}` while the legacy `/todos` handler answers the wide
 * `{"todo": Todo}`. Callers that only need the committed row's identity/timestamps accept either.
 */
export function taskAckRow(result: Record<string, Object> | undefined | null): Record<string, Object> | undefined {
  if (!result || typeof result !== 'object') return undefined;
  const task = asRecord(result['task']);
  if (task) return task;
  return asRecord(result['todo']);
}

/**
 * Decode a collection page from the canonical Core `/tasks` list (`{tasks:[…]}`), the personal
 * module (`{items:[…]}`) or the legacy wide `/todos` list (`{todos:[…]}`). The order is the
 * canonical-domain first; a legacy fallback answer decodes identically so one reader can serve
 * both a canonical and a strict-absence fallback response.
 */
export function domainListRows(result: Record<string, Object> | undefined | null): Record<string, Object>[] {
  if (!result || typeof result !== 'object') return [];
  for (const key of ['tasks', 'items', 'todos']) {
    const rows = result[key];
    if (Array.isArray(rows)) return rows as Record<string, Object>[];
  }
  return [];
}

/**
 * Decode one detail row from `{task}` (Core), `{item}` (personal module) or `{todo}` (legacy).
 * Key presence is checked explicitly because {@link asRecord} of a missing key is undefined and
 * `Wire.object(missingKey)` is an empty object that is still truthy.
 */
export function domainDetailRow(result: Record<string, Object> | undefined | null): Record<string, Object> | undefined {
  if (!result || typeof result !== 'object') return undefined;
  for (const key of ['task', 'item', 'todo']) {
    const row = asRecord(result[key]);
    if (row) return row;
  }
  return undefined;
}

/**
 * Fold a sparse Core Task summary/detail row onto the wide to-do vocabulary the Harmony models
 * and trays historically read. The Core contract owns `phase` (closed set) while the wide row
 * carries free-form `status`; when `status` is absent the phase supplies the lifecycle state so
 * existing status buckets keep working. Rich fields already present (detail rows carry origin,
 * ask, agents, plan_id, start_error, …) pass through untouched.
 */
export function taskRowToWide(row: Record<string, Object>): Record<string, Object> {
  const out: Record<string, Object> = {};
  for (const key of Object.keys(row)) out[key] = row[key];
  if (!cleanText(out['status'])) {
    const phase = cleanText(out['phase']).toLowerCase();
    if (phase) out['status'] = phase;
  }
  if (!cleanText(out['item_type'])) out['item_type'] = 'task';
  return out;
}

/** Whether a path is the personal To-dos module collection or one of its item routes. */
export function isPersonalItemsPath(path: string): boolean {
  const split = splitPath(path);
  return split.pathname === PERSONAL_ITEMS_PREFIX || split.pathname.startsWith(PERSONAL_ITEMS_PREFIX + '/');
}
