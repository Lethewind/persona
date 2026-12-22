/**
 * Domain read planning for the /api/v1/todos → /api/v1/tasks + personal-todos split (#34745 H1).
 *
 * The legacy wide `/todos` collection is the server's merged ledger and still carries the rich
 * tray projection (`origin`, `ask`, `agents`, `plan_id`, `start_error`, board/view fields). The
 * Core `/tasks` list is intentionally sparse (`TaskSummary`: phase, scalars, ask_pending) and the
 * personal module serves owner reminders (`{items}`). This module owns the pure decision of which
 * domain reads a given surface needs and how their rows are normalized, so the model classes stay
 * thin and the Node host tests can exercise the rules directly.
 *
 * The transport still applies the strict pre-handler-only legacy fallback from TaskRouteCompat.
 */
import { Wire } from './Wire';
import {
  domainListRows,
  taskRowToWide
} from './TaskRouteCompat';

export type TodoDomain = 'tasks' | 'personal' | 'legacy';

export interface TodoDomainCapability {
  /** Target manager advertises the Core Task contracts. */
  readonly coreTasks: boolean;
  /** Target manager's roster/features advertise the personal-todos module. */
  readonly personalTodos: boolean;
}

/** Structural roster entry (subset of TasksKernelManagerEntry) so this module stays dependency-free. */
export interface TodoDomainManagerEntry {
  readonly id: string;
  readonly online?: boolean;
  readonly tasks_contracts_v1?: boolean;
  readonly module_features?: readonly string[];
}

const CAPABILITY_MODULE_PERSONAL_TODOS = 'module.personal-todos';
const CAPABILITY_MODULES = 'modules';

/**
 * Resolve the domain capabilities for one target manager from the roster, falling back to hub
 * features for the default manager. Mirrors `hasPersonalTodosModule`/`resolveTasksCapability` in
 * core/TasksKernel.ts but takes structural input so the feed model need not import the kernel
 * module (the Node test loader only maps `.ets` specifiers to `.ets` files).
 */
export function resolveTodoDomainCapabilities(input: {
  readonly features?: readonly string[];
  readonly roster?: readonly TodoDomainManagerEntry[];
  readonly defaultManager?: string;
  readonly targetManager?: string;
}): TodoDomainCapability {
  const features = input.features || [];
  const roster = input.roster || [];
  const target = (input.targetManager || '').trim();
  const defaultMgr = (input.defaultManager || '').trim();
  const lookupId = target || defaultMgr;
  const entry = roster.length > 0 && lookupId
    ? roster.find((m) => m.id === lookupId)
    : undefined;

  let coreTasks: boolean;
  if (entry) {
    coreTasks = entry.online !== false && entry.tasks_contracts_v1 === true;
  } else if (roster.length > 0) {
    const online = roster.filter((m) => m.online !== false);
    coreTasks = online.length > 0 && online.every((m) => m.tasks_contracts_v1 === true);
  } else {
    coreTasks = features.includes('tasks_contracts_v1');
  }

  let personalTodos = false;
  if (roster.length > 0) {
    if (entry?.module_features?.includes(CAPABILITY_MODULE_PERSONAL_TODOS)) personalTodos = true;
    else if (entry?.module_features?.includes(CAPABILITY_MODULES)) personalTodos = false;
  }
  if (!personalTodos) {
    const isDefault = !target || target === defaultMgr || (!defaultMgr && roster.length === 0);
    if (isDefault) personalTodos = features.includes(CAPABILITY_MODULE_PERSONAL_TODOS);
  }
  return { coreTasks, personalTodos };
}

/**
 * The assistant directory/tray needs the rich attribution and round projection that only the
 * wide list currently carries. When the Core domain is available we read `/tasks` for the task
 * domain and the personal module for owner items, then normalize both into the wide row shape
 * the tray projection consumes. A sparse `/tasks` row keeps its id/title/phase/scalars; rich
 * detail enrichment for a row happens through the existing on-demand detail reads (brief
 * reconciliation, recovery, verify drawer). When neither canonical domain is advertised the
 * caller keeps the wide `/todos` read for N-1 hubs.
 */
export function directoryDomains(caps: TodoDomainCapability): TodoDomain[] {
  if (!caps.coreTasks) return ['legacy'];
  return caps.personalTodos ? ['tasks', 'personal'] : ['tasks'];
}

/**
 * Merge canonical-domain pages into the wide-row directory. Rows are keyed by manager+id so a
 * personal item that is also projected as a Core schedule-only task never appears twice; the
 * richer record wins. The result is stable-ordered: tasks first (the supervised work the tray
 * centers on), then personal items.
 */
export function mergeDomainDirectoryPages(pages: ReadonlyArray<{ domain: TodoDomain; raw: Record<string, Object> }>, manager: string): Record<string, Object>[] {
  const byKey = new Map<string, Record<string, Object>>();
  const order: string[] = [];
  const put = (row: Record<string, Object>, domain: TodoDomain): void => {
    const id = Wire.text(row, 'id').trim();
    if (!id) return;
    const rowManager = Wire.text(row, 'manager', manager).trim() || manager;
    const key = rowManager + ':' + id;
    const normalized = domain === 'tasks' ? taskRowToWide(row) : domain === 'personal' ? personalItemToWide(row, rowManager) : row;
    if (!byKey.has(key)) {
      byKey.set(key, normalized);
      order.push(key);
      return;
    }
    const existing = byKey.get(key)!;
    byKey.set(key, mergeRichRow(existing, normalized));
  };
  // Tasks first so their richer Core fields win on collision; personal fills owner reminders.
  const ordered = pages.slice().sort((a, b) => domainRank(a.domain) - domainRank(b.domain));
  for (const page of ordered) {
    for (const row of domainListRows(page.raw)) put(row, page.domain);
  }
  return order.map((key) => byKey.get(key)!);
}

function domainRank(domain: TodoDomain): number {
  return domain === 'tasks' ? 0 : domain === 'personal' ? 1 : 2;
}

/**
 * Adapt a `modapi.PersonalTodo` item to the wide to-do vocabulary the tray/workspace models read.
 * The personal item already carries the scheduling scalars; stamp the owner manager and the
 * personal classification so split routing keeps it on the personal surface.
 */
export function personalItemToWide(item: Record<string, Object>, manager: string): Record<string, Object> {
  const out: Record<string, Object> = {};
  for (const key of Object.keys(item)) out[key] = item[key];
  if (!Wire.text(out, 'manager')) out['manager'] = manager;
  if (!Wire.text(out, 'item_type')) out['item_type'] = 'personal';
  if (!Wire.text(out, 'status')) out['status'] = Wire.bool(out, 'done_at') ? 'done' : 'open';
  return out;
}

/** Merge two records for the same identity; non-empty values from the richer row fill gaps. */
function mergeRichRow(base: Record<string, Object>, incoming: Record<string, Object>): Record<string, Object> {
  const out: Record<string, Object> = {};
  for (const key of Object.keys(base)) out[key] = base[key];
  for (const key of Object.keys(incoming)) {
    const value = incoming[key];
    if (value === undefined || value === null || value === '') continue;
    const current = out[key];
    if (current === undefined || current === null || current === '' || (Array.isArray(current) && current.length === 0)) {
      out[key] = value;
    }
  }
  return out;
}

/**
 * Whether a module 404 is the verifiable "module not loaded" answer (plain ServeMux text or the
 * generic apierr not_found signature). A JSON business refusal must not be treated as module-off.
 */
export function isModuleAbsentStatus(status: number, code: string, rawBody: string): boolean {
  if (status !== 404) return false;
  const body = (rawBody || '').trim();
  if (body === '404 page not found') return true;
  const c = (code || '').toLowerCase();
  if (c === 'route_not_found' || c === 'not_implemented') return true;
  if (body.startsWith('{')) {
    try {
      const parsed = JSON.parse(body) as Record<string, Object>;
      const parsedCode = Wire.text(parsed, 'code').toLowerCase();
      if (parsedCode === 'route_not_found' || parsedCode === 'not_implemented') return true;
      if (parsedCode === 'not_found') {
        const error = Wire.text(parsed, 'error');
        return ['Not Found', 'The requested resource was not found.', '找不到请求的内容。', '要求された内容が見つかりません。'].includes(error);
      }
    } catch (_) { /* non-JSON 404 body: fall through to plain-text rule */ }
  }
  return false;
}
