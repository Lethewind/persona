// Route-prefix negotiation for the /api/v1/todos -> /api/v1/tasks migration (#34278, Wave 1).
//
// Wave 0 server PRs (S1 #34342, S2 #34343, S3 #34344) mount the same handlers at both the legacy `/todos`
// patterns and the canonical `/tasks` (or module) twins. New Web calls try the canonical twin first. N-1 hubs and
// managers still know only the legacy prefix, so the call falls back to `/todos`.
//
// Safety rules (docs/protocol/rolling-upgrade-compatibility.md, the two P2 findings on Android #34413):
// - A side-effecting request is never replayed after a genuine handler refusal. Only a *pre-handler* route absence
//   permits the fallback, and that absence is identified by its exact wire shape below, never by status alone:
//   - a non-JSON 404/405/501 is the net/http ServeMux fallback (or a plain proxy), so no handler ran;
//   - a JSON 404 carrying the hub's standard HTTP-status text (localized by the hub to the request language) is the
//     hub's jsonRouteErrors replacement for an unmatched mux pattern;
//   - `tasks_contracts_unavailable` (409) is the Task Kernel / relay capability gate, which answers before dispatch.
//   A handler-level 404 carries a specific message or a business code (`task_not_found`, …) and never matches.
// - Every Core `/tasks` write names the task's owning manager through the same headers the legacy call used, so
//   taskWriteRelay cannot send a non-default manager's mutation to the default manager (docs/assistant/todos.md,
//   "Core Task write API"). Callers pass their existing `stampedHeaders(manager)`; this helper never guesses ownership.
import { api, apiBlob, ApiError } from "./api";
import { MANAGER_HEADER, managerHeaderFor } from "./manager-choice";

export type TaskTwinCallOptions = Parameters<typeof api>[1];

/**
 * Machine code that identifies a pre-handler routing/gate layer. Only the Kernel/relay capability gate is a code a
 * matched business handler never emits for these families. The generic `method_not_allowed` / `not_implemented`
 * apierr codes are deliberately NOT sufficient on their own: a registered handler can answer 405/501 with them.
 */
const KERNEL_GATE_CODE = "tasks_contracts_unavailable";

/**
 * The exact `error` strings the hub's route fallback writes for an unmatched route. `apierr` localizes the standard
 * status text with the request's Accept-Language; the server ships en, zh-Hans and ja catalogs, and no language or
 * an unknown one leaves the bare Go status text. Business handlers write their own sentences (for example
 * "todo not found" or "This to-do no longer exists"), so an exact match separates route absence from a handler 404.
 */
// These are protocol-matching data, not product copy: they must equal the hub's localized standard status text
// byte-for-byte so a pre-handler route 404 is distinguishable from a handler's business 404. They are intentionally
// not moved into the i18n catalog (the server owns the strings); i18n-ignore keeps the hard-coded-text baseline clean.
const STANDARD_ROUTE_NOT_FOUND_TEXTS = new Set([
  "Not Found",
  "The requested resource was not found.",
  "找不到请求的内容。", // i18n-ignore: exact server http-status.not_found (zh-Hans)
  "要求された内容が見つかりません。", // i18n-ignore: exact server http-status.not_found (ja)
]);

const STANDARD_METHOD_NOT_ALLOWED_TEXTS = new Set([
  "Method Not Allowed",
  "This operation is not supported.",
  "当前操作不受支持。", // i18n-ignore: exact server http-status.method_not_allowed (zh-Hans)
  "この操作はサポートされていません。", // i18n-ignore: exact server http-status.method_not_allowed (ja)
]);

function isStandardRouteText(error: unknown, texts: ReadonlySet<string>): boolean {
  return error instanceof ApiError && typeof error.message === "string" && texts.has(error.message);
}

/**
 * Whether `error` proves the request never reached a business handler at the twin path, i.e. the twin route is absent
 * on this hub/manager. Deliberately strict: a bare 404 status from a registered handler (unknown task, missing space,
 * inactive watch) is a real refusal and must not trigger a second, potentially side-effecting request.
 */
export function isPreHandlerRouteAbsent(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  // The Kernel setting gate and the hub task-relay capability gate answer before the shared handler runs.
  if (error.code === KERNEL_GATE_CODE) return true;
  switch (error.status) {
    case 404:
      // A matched handler always answers through apierr (JSON with error/code). A non-JSON 404 is the manager/proxy
      // ServeMux fallback. An empty JSON object body is likewise not an apierr response (the parser turns an empty
      // body into {}): a gateway/proxy route miss. Both are pre-handler absence.
      if (!error.isJson || Object.keys(error.body).length === 0) return true;
      // The hub's jsonRouteErrors body: code "not_found" plus the localized standard status sentence. The exact
      // sentence is the discriminator: a handler 404 keeps its own words (or a business code such as task_not_found).
      return error.code === "not_found" && isStandardRouteText(error, STANDARD_ROUTE_NOT_FOUND_TEXTS);
    case 405:
      // Same hub fallback shape; the generic method_not_allowed code alone is not enough (a handler may emit it).
      if (!error.isJson) return true;
      return isStandardRouteText(error, STANDARD_METHOD_NOT_ALLOWED_TEXTS);
    case 501:
      // ServeMux never emits a JSON 501 for a missing pattern; a JSON 501 is an explicit handler/proxy refusal.
      return !error.isJson;
    default:
      return false;
  }
}

/**
 * Call a Core `/tasks` twin first and, only when the twin is provably absent before its handler ran, repeat the
 * identical request once at the legacy `/todos` path for an N-1 hub. The init object (method, json/body, headers,
 * signal, fences) is reused unchanged; a failed call never mutates it. Every other error — including any handler 404 —
 * is rethrown without a second request.
 */
export async function apiTaskTwin<T>(
  taskPath: string,
  legacyPath: string,
  init: TaskTwinCallOptions = {},
): Promise<T> {
  try {
    return await api<T>(taskPath, init);
  } catch (error) {
    if (!isPreHandlerRouteAbsent(error)) throw error;
    return api<T>(legacyPath, init);
  }
}

/**
 * Blob (raw-bytes) counterpart of {@link apiTaskTwin} for artifact reads such as the card report Markdown. It applies
 * the identical strict pre-handler-absence rule: a genuine handler refusal or a transport error never replays.
 */
export async function apiTaskTwinBlob(
  taskPath: string,
  legacyPath: string,
  init: TaskTwinCallOptions = {},
): Promise<Blob> {
  try {
    return await apiBlob(taskPath, init);
  } catch (error) {
    if (!isPreHandlerRouteAbsent(error)) throw error;
    return apiBlob(legacyPath, init);
  }
}

/**
 * Owner selector for a Core `/tasks` item call. `/tasks` writes/reads relay by the request selector only, whereas the
 * legacy `/todos/{id}` route additionally resolves the owner from the hub's todo table. An explicit manager wins;
 * otherwise reuse the manager the list read stamped for the same legacy item path (`noteItemManager`). Pass the
 * encoded id segment. Returns undefined when nothing names an owner (the hub then uses its default).
 */
export function taskOwnerHeaders(encodedId: string, manager?: string): Record<string, string> | undefined {
  const owner = manager ?? managerHeaderFor(`/todos/${encodedId}`);
  return owner ? { [MANAGER_HEADER]: owner } : undefined;
}
