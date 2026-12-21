// Read-only client for the task outcomes contract v1 (usage-contract.md, issue #33440). The hub owns attribution and
// reconciliation; this module only decodes tolerant JSON and derives presentation facts. It never matches records
// itself and never invents missing evidence: absent served fields stay null and rates with a zero denominator stay
// null. Token fields follow the existing usage page's `in`/`out`/`cache_read`/`cache_write` shape; the contract's
// `input` spelling is accepted on the wire and folded to `in`.
import { api, ApiError } from "./api";
import type { ProjectTokens } from "./usage-projects";

export const TASK_OUTCOMES_PATH = "/usage/task-outcomes";
export const TASK_OUTCOMES_DETAIL_PATH = "/usage/task-outcomes/detail";
export const COVERAGE_GAPS_PATH = "/usage/coverage-gaps";

/** The ranges the existing usage page already offers (today / 3 / 7 days). The contract's 31-day range is not exposed. */
export const OUTCOME_RANGES = [1, 3, 7] as const;
export type OutcomeDays = (typeof OUTCOME_RANGES)[number];

export type TokenKind = "in" | "cache_read" | "cache_write" | "out";

/** Wire token tuple; the contract drafts `input`, the established page uses `in`. Both decode to ProjectTokens. */
export type WireTokens = Partial<Record<TokenKind | "input", number | null>>;

export interface Rate {
  value: number | null;
  numerator: number;
  denominator: number;
}

export type TaskType =
  | "architecture"
  | "complex_plan"
  | "plan"
  | "development"
  | "frontend"
  | "review"
  | "visual"
  | "diagnose"
  | "unknown";

export type TaskNature = "real" | "drill" | "unknown";
export type TaskStatus = "delivered" | "open" | string;
export type EvidenceKind = "header" | "usage_event" | "none" | "missing" | string;

export interface ModelEvidence {
  /** Model the source reported for the request (contract v1.2 `reported_model`). */
  reportedModel: string | null;
  requestedModel: string | null;
  requestedEffort: string | null;
  servedModel: string | null;
  servedEffort: string | null;
  evidence: EvidenceKind | null;
  requests: number;
  tokens: ProjectTokens;
}

export interface TaskOutcome {
  firstPass: boolean | null;
  qualityReworks: number | null;
  retries: number | null;
  upgrades: number | null;
  handoffs: number | null;
  // Contract #33504: per-handoff upgrade conclusions replace the old task-level
  // boolean upgrade_resolved. Missing evidence stays null (never coerced to 0).
  upgradeConcluded: number | null;
  upgradeFirstPassed: number | null;
  upgradeUnresolved: number | null;
  acceptanceState: string | null;
  acceptanceCount: number | null;
}

export interface MissingFields {
  servedModel: number | null;
  servedEffort: number | null;
  classification: number | null;
  acceptance: number | null;
  parentLink: number | null;
  cache: number | null;
  cost: number | null;
}

export interface OutcomeTask {
  todoId: string;
  title: string;
  projectKey: string | null;
  projectName: string | null;
  taskType: TaskType | string;
  complexity: string | null;
  nature: TaskNature | string;
  status: TaskStatus;
  firstDeliveredAt: string | null;
  dispatchedAt: string | null;
  durationSeconds: number | null;
  activeDurationSeconds: number | null;
  parentTodoId: string | null;
  childTodoIds: string[];
  attempts: number | null;
  requests: number | null;
  tokens: ProjectTokens;
  familyTokens: ProjectTokens | null;
  estimatedCost: number | null;
  costCurrency: string | null;
  models: ModelEvidence[];
  outcome: TaskOutcome | null;
  missingFields: MissingFields | null;
}

export interface ReconcileRow {
  tokenType: string;
  sourceTotal: number;
  attributed: number;
  unattributed: number;
  diff: number;
}

export interface UnattributedReason {
  reason: string;
  requests: number | null;
  tokens: ProjectTokens;
}

export interface Reconciliation {
  reconciled: boolean;
  byTokenType: ReconcileRow[];
  reasons: UnattributedReason[];
  duplicatesRemoved: number | null;
  duplicateSources: string[];
}

export interface OutcomeRates {
  firstPassRate: Rate | null;
  reworkRate: Rate | null;
  upgradeResolutionRate: Rate | null;
  routeFulfillmentRate: Rate | null;
  routeUnknownRequests: number | null;
  waitReliability: unknown;
}

export interface OutcomeTotals {
  tasks: number | null;
  delivered: number | null;
  open: number | null;
  attributedTokens: ProjectTokens;
  estimatedCost: number | null;
  costCurrency: string | null;
}

export interface TaskOutcomesResponse {
  schemaVersion: number | null;
  window: { from: string | null; to: string | null; zone: string | null; days: number | null };
  cutoffAt: string | null;
  generatedAt: string | null;
  reconciliation: Reconciliation | null;
  totals: OutcomeTotals | null;
  rates: OutcomeRates | null;
  tasks: OutcomeTask[];
  openTasks: OutcomeTask[];
  nextCursor: string | null;
}

// ---- tolerant decoding ---------------------------------------------------------------

function obj(v: unknown): Record<string, unknown> | null {
  return v && typeof v === "object" && !Array.isArray(v) ? (v as Record<string, unknown>) : null;
}

function str(v: unknown): string | null {
  return typeof v === "string" && v !== "" ? v : null;
}

function num(v: unknown): number | null {
  return typeof v === "number" && Number.isFinite(v) ? v : null;
}

function int(v: unknown): number | null {
  const n = num(v);
  return n === null ? null : Math.trunc(n);
}

function bool(v: unknown): boolean | null {
  return typeof v === "boolean" ? v : null;
}

/** Decode a token tuple: the contract's `input` folds into the page's `in`; nulls stay absent. */
export function decodeTokens(v: unknown): ProjectTokens {
  const o = obj(v);
  if (!o) return {};
  const pick = (...keys: string[]): number | undefined => {
    for (const k of keys) {
      const n = num(o[k]);
      if (n !== null) return n;
    }
    return undefined;
  };
  const out: ProjectTokens = {};
  const input = pick("in", "input");
  if (input !== undefined) out.in = input;
  const cacheRead = pick("cache_read");
  if (cacheRead !== undefined) out.cache_read = cacheRead;
  const cacheWrite = pick("cache_write");
  if (cacheWrite !== undefined) out.cache_write = cacheWrite;
  const outTok = pick("out", "output");
  if (outTok !== undefined) out.out = outTok;
  return out;
}

function decodeRate(v: unknown): Rate | null {
  const o = obj(v);
  if (!o) return null;
  const numerator = int(o.numerator) ?? 0;
  const denominator = int(o.denominator) ?? 0;
  const value = num(o.value);
  // Trust the explicit null for denominator zero; never turn it into 0.
  return { value: denominator === 0 ? null : value, numerator, denominator };
}

function decodeMissing(v: unknown): MissingFields | null {
  const o = obj(v);
  if (!o) return null;
  return {
    servedModel: int(o.served_model),
    servedEffort: int(o.served_effort),
    classification: int(o.classification),
    acceptance: int(o.acceptance),
    parentLink: int(o.parent_link),
    cache: int(o.cache),
    cost: int(o.cost),
  };
}

function decodeOutcome(v: unknown): TaskOutcome | null {
  const o = obj(v);
  if (!o) return null;
  return {
    firstPass: bool(o.first_pass),
    qualityReworks: int(o.quality_reworks),
    retries: int(o.retries),
    upgrades: int(o.upgrades),
    handoffs: int(o.handoffs),
    // Per-handoff counters (#33504). int() preserves an explicit 0 and maps an
    // absent/non-finite wire value to null (missing evidence is never a zero count).
    upgradeConcluded: int(o.upgrade_concluded),
    upgradeFirstPassed: int(o.upgrade_first_passed),
    upgradeUnresolved: int(o.upgrade_unresolved),
    acceptanceState: str(o.acceptance_state),
    acceptanceCount: int(o.acceptance_count),
  };
}

function decodeModel(v: unknown): ModelEvidence | null {
  const o = obj(v);
  if (!o) return null;
  return {
    reportedModel: str(o.reported_model),
    requestedModel: str(o.requested_model),
    requestedEffort: str(o.requested_effort),
    servedModel: str(o.served_model),
    servedEffort: str(o.served_effort),
    evidence: (str(o.evidence) as EvidenceKind | null) ?? null,
    requests: int(o.requests) ?? 0,
    tokens: decodeTokens(o.tokens),
  };
}

export function decodeTask(v: unknown): OutcomeTask | null {
  const o = obj(v);
  if (!o || !str(o.todo_id)) return null;
  return {
    todoId: str(o.todo_id) as string,
    title: str(o.title) ?? "",
    projectKey: str(o.project_key),
    projectName: str(o.project_name),
    taskType: str(o.task_type) ?? "unknown",
    complexity: str(o.complexity),
    nature: str(o.nature) ?? "unknown",
    status: str(o.status) ?? "open",
    firstDeliveredAt: str(o.first_delivered_at),
    dispatchedAt: str(o.dispatched_at),
    durationSeconds: num(o.duration_seconds),
    activeDurationSeconds: num(o.active_duration_seconds),
    parentTodoId: str(o.parent_todo_id),
    childTodoIds: Array.isArray(o.child_todo_ids) ? o.child_todo_ids.filter((x): x is string => typeof x === "string") : [],
    attempts: int(o.attempts),
    requests: int(o.requests),
    tokens: decodeTokens(o.tokens),
    familyTokens: o.family_tokens ? decodeTokens(o.family_tokens) : null,
    estimatedCost: num(o.estimated_cost),
    costCurrency: str(o.cost_currency),
    models: Array.isArray(o.models) ? o.models.map(decodeModel).filter((m): m is ModelEvidence => m !== null) : [],
    outcome: decodeOutcome(o.outcome),
    missingFields: decodeMissing(o.missing_fields),
  };
}

function decodeReconciliation(v: unknown): Reconciliation | null {
  const o = obj(v);
  if (!o) return null;
  const byTokenType = Array.isArray(o.by_token_type)
    ? o.by_token_type.flatMap((row) => {
        const r = obj(row);
        if (!r || !str(r.token_type)) return [];
        return [{
          tokenType: str(r.token_type) as string,
          sourceTotal: int(r.source_total) ?? 0,
          attributed: int(r.attributed) ?? 0,
          unattributed: int(r.unattributed) ?? 0,
          diff: int(r.diff) ?? 0,
        }];
      })
    : [];
  const reasons = Array.isArray(o.unattributed_reasons)
    ? o.unattributed_reasons.flatMap((row) => {
        const r = obj(row);
        if (!r || !str(r.reason)) return [];
        return [{ reason: str(r.reason) as string, requests: int(r.requests), tokens: decodeTokens(r.tokens) }];
      })
    : [];
  return {
    reconciled: bool(o.reconciled) ?? false,
    byTokenType,
    reasons,
    duplicatesRemoved: int(o.duplicates_removed),
    duplicateSources: Array.isArray(o.duplicate_sources) ? o.duplicate_sources.filter((x): x is string => typeof x === "string") : [],
  };
}

export function decodeOutcomes(raw: unknown): TaskOutcomesResponse {
  const o = obj(raw) ?? {};
  const window = obj(o.window) ?? {};
  const totals = obj(o.totals);
  const rates = obj(o.rates);
  return {
    schemaVersion: int(o.schema_version),
    window: { from: str(window.from), to: str(window.to), zone: str(window.zone), days: int(window.days) },
    cutoffAt: str(o.cutoff_at),
    generatedAt: str(o.generated_at),
    reconciliation: decodeReconciliation(o.reconciliation),
    totals: totals ? {
      tasks: int(totals.tasks),
      delivered: int(totals.delivered),
      open: int(totals.open),
      attributedTokens: decodeTokens(totals.attributed_tokens),
      estimatedCost: num(totals.estimated_cost),
      costCurrency: str(totals.cost_currency),
    } : null,
    rates: rates ? {
      firstPassRate: decodeRate(rates.first_pass_rate),
      reworkRate: decodeRate(rates.rework_rate),
      upgradeResolutionRate: decodeRate(rates.upgrade_resolution_rate),
      routeFulfillmentRate: decodeRate(rates.route_fulfillment_rate),
      routeUnknownRequests: int(rates.route_unknown_requests),
      waitReliability: rates.wait_reliability ?? null,
    } : null,
    tasks: Array.isArray(o.tasks) ? o.tasks.map(decodeTask).filter((t): t is OutcomeTask => t !== null) : [],
    openTasks: Array.isArray(o.open_tasks) ? o.open_tasks.map(decodeTask).filter((t): t is OutcomeTask => t !== null) : [],
    nextCursor: str(o.next_cursor),
  };
}

// ---- query and fetch -----------------------------------------------------------------

export interface OutcomeQuery {
  days?: OutcomeDays;
  from?: string;
  to?: string;
  zone?: string;
  machineId?: string;
  model?: string;
  agent?: string;
  projectKey?: string;
  taskId?: string;
  // The detail route (#33504) identifies the task with todo_id, unlike the list
  // filter which uses task_id. Kept separate so the two contracts never collide.
  todoId?: string;
  includeOpen?: boolean;
  limit?: number;
  cursor?: string;
  sort?: "tokens" | "duration" | "first_pass" | "updated";
  cutoffAt?: string;
  signal?: AbortSignal;
}

function queryString(q: OutcomeQuery): string {
  const p = new URLSearchParams();
  if (q.from) p.set("from", q.from);
  if (q.to) p.set("to", q.to);
  if (q.days !== undefined) p.set("days", String(q.days));
  if (q.zone) p.set("zone", q.zone);
  if (q.machineId) p.set("machine_id", q.machineId);
  if (q.model) p.set("model", q.model);
  if (q.agent) p.set("agent", q.agent);
  if (q.projectKey) p.set("project_key", q.projectKey);
  if (q.taskId) p.set("task_id", q.taskId);
  if (q.todoId) p.set("todo_id", q.todoId);
  if (q.includeOpen !== undefined) p.set("include_open", q.includeOpen ? "true" : "false");
  if (q.limit !== undefined) p.set("limit", String(q.limit));
  if (q.cursor) p.set("cursor", q.cursor);
  if (q.sort) p.set("sort", q.sort);
  if (q.cutoffAt) p.set("cutoff_at", q.cutoffAt);
  const s = p.toString();
  return s ? `?${s}` : "";
}

/**
 * Fetch the outcomes list. A 404 means the hub lacks the route or the owner switch is off after authorization:
 * the caller hides the entry. A 403 is an authorization refusal and is rethrown so the caller shows the error path
 * instead of disguising it as "off" or rendering stale data.
 */
export async function fetchTaskOutcomes(q: OutcomeQuery = {}): Promise<TaskOutcomesResponse | null> {
  try {
    const res = await api<{ usage?: unknown }>(`${TASK_OUTCOMES_PATH}${queryString(q)}`, { signal: q.signal });
    return decodeOutcomes(res.usage);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

/**
 * One dispatch-policy advice record from the parallel backend contract (#33504 follow-up). Every field is tolerant:
 * an older hub omits `advice` entirely and the UI keeps the unavailable note, never synthesising a recommendation.
 */
export interface DispatchAdvice {
  at: string | null;
  mode: string | null; // "shadow" | "live" | "active" (unknown wire values pass through verbatim)
  tier: string | null;
  suggestedModel: string | null;
  actualModel: string | null;
  reason: string | null;
  matched: boolean | null;
}

export interface TaskDetailResponse {
  schemaVersion: number | null;
  todoId: string;
  cutoffAt: string | null;
  task: OutcomeTask | null;
  attempts: TaskAttempt[];
  requests: TaskRequestEvidence[];
  events: TaskOutcomeEvent[];
  advice: DispatchAdvice[];
  missingFields: MissingFields | null;
  nextCursor: string | null;
}

export interface TaskAttempt {
  /** Stable row key: the contract's attempt_id, or the backend v1.1 ordinal. */
  attemptId: string;
  ordinal: number | null;
  actionKey: string | null;
  phase: string | null;
  startedAt: string | null;
  endedAt: string | null;
  machineId: string | null;
  machineName: string | null;
  sessionId: string | null;
  runEpoch: number | null;
  requests: number | null;
  tokens: ProjectTokens;
  requested: { model: string | null; effort: string | null } | null;
  served: { model: string | null; effort: string | null; evidence: string | null } | null;
  result: string | null;
  upgradeFrom: string | null;
  upgradeTo: string | null;
}

export interface TaskRequestEvidence {
  requestId: string;
  source: string | null;
  machineId: string | null;
  sessionId: string | null;
  attemptId: string | null;
  attemptOrdinal: number | null;
  actionKey: string | null;
  startedAt: string | null;
  endedAt: string | null;
  tokens: ProjectTokens;
  cache: { readTokens: number | null; writeTokens: number | null; cachedInputTokens: number | null; denominatorKnown: boolean } | null;
  reportedModel: string | null;
  requestedModel: string | null;
  requestedEffort: string | null;
  servedModel: string | null;
  servedEffort: string | null;
  evidence: string | null;
  attribution: string | null;
}

/**
 * The small set of read-only detail fields the timeline renders as a compact reason line. Everything else in the
 * wire `detail` stays in {@link TaskOutcomeEvent.detail} untouched; only these safe keys are typed here so the UI
 * never reaches into an arbitrary record.
 */
export interface TaskEventDetail {
  summary: string | null;
  reason: string | null;
  note: string | null;
  verdict: string | null;
  round: number | null;
  reworkKind: string | null;
  fromModel: string | null;
  toModel: string | null;
}

export interface TaskOutcomeEvent {
  at: string | null;
  kind: string;
  detail: Record<string, unknown>;
  safeDetail: TaskEventDetail;
}

function decodeAttempt(v: unknown, index: number): TaskAttempt | null {
  const o = obj(v);
  if (!o) return null;
  const ordinal = int(o.ordinal);
  // The hub ordinal is 1-indexed (1, 2, ...). Only a missing/zero ordinal falls back to the
  // positional 1-based label; the wire value itself is never shifted again by the view.
  const displayOrdinal = ordinal !== null && ordinal >= 1 ? ordinal : index + 1;
  const attemptId = str(o.attempt_id) ?? `#${displayOrdinal}`;
  const req = obj(o.requested);
  const served = obj(o.served);
  const machine = obj(o.machine);
  return {
    attemptId,
    ordinal,
    actionKey: str(o.action_key),
    phase: str(o.phase),
    startedAt: str(o.started_at),
    endedAt: str(o.ended_at),
    machineId: str(o.machine_id) ?? (machine ? str(machine.id) : null),
    machineName: machine ? str(machine.name) : null,
    sessionId: str(o.session_id),
    runEpoch: int(o.run_epoch),
    requests: int(o.requests),
    tokens: decodeTokens(o.tokens),
    requested: req ? { model: str(req.model), effort: str(req.effort) } : null,
    served: served ? { model: str(served.model), effort: str(served.effort), evidence: str(served.evidence) } : null,
    result: str(o.result),
    upgradeFrom: str(o.upgrade_from),
    upgradeTo: str(o.upgrade_to),
  };
}

function decodeRequest(v: unknown, index: number): TaskRequestEvidence | null {
  const o = obj(v);
  if (!o) return null;
  const cache = obj(o.cache);
  const machine = obj(o.machine);
  const ordinal = int(o.attempt_ordinal);
  const source = str(o.source);
  const startedAt = str(o.started_at);
  // Attribution shards (usage_session_shard) legitimately carry an empty request_id. Dropping
  // them here discarded hundreds of real attributed slices. Give each such read-only row a stable
  // non-empty key derived from its source/time/position; a real request_id always wins.
  const requestId = str(o.request_id) ?? `shard:${source ?? "unknown"}:${startedAt ?? "unknown"}:${index}`;
  return {
    requestId,
    source,
    machineId: str(o.machine_id) ?? (machine ? str(machine.id) : null),
    sessionId: str(o.session_id),
    attemptId: str(o.attempt_id),
    attemptOrdinal: ordinal,
    actionKey: str(o.action_key),
    startedAt,
    endedAt: str(o.ended_at),
    tokens: decodeTokens(o.tokens),
    cache: cache ? {
      readTokens: num(cache.read_tokens),
      writeTokens: num(cache.write_tokens),
      cachedInputTokens: num(cache.cached_input_tokens),
      denominatorKnown: bool(cache.denominator_known) ?? false,
    } : null,
    reportedModel: str(o.reported_model),
    requestedModel: str(o.requested_model),
    requestedEffort: str(o.requested_effort),
    servedModel: str(o.served_model),
    servedEffort: str(o.served_effort),
    evidence: str(o.evidence),
    attribution: str(o.attribution),
  };
}

function decodeEventDetail(v: unknown): TaskEventDetail {
  const o = obj(v) ?? {};
  return {
    summary: str(o.summary),
    reason: str(o.reason),
    note: str(o.note),
    verdict: str(o.verdict),
    round: int(o.round),
    reworkKind: str(o.rework_kind),
    fromModel: str(o.from_model),
    toModel: str(o.to_model),
  };
}

function decodeEvent(v: unknown): TaskOutcomeEvent | null {
  const o = obj(v);
  if (!o || !str(o.kind)) return null;
  const detail = obj(o.detail) ?? {};
  return { at: str(o.at), kind: str(o.kind) as string, detail, safeDetail: decodeEventDetail(detail) };
}

function decodeAdvice(v: unknown): DispatchAdvice | null {
  const o = obj(v);
  if (!o) return null;
  return {
    at: str(o.at),
    mode: str(o.mode),
    tier: str(o.tier),
    suggestedModel: str(o.suggested_model),
    actualModel: str(o.actual_model),
    reason: str(o.reason),
    matched: bool(o.matched),
  };
}

export function decodeDetail(raw: unknown): TaskDetailResponse {
  const o = obj(raw) ?? {};
  const page = obj(o.page);
  return {
    schemaVersion: int(o.schema_version),
    todoId: str(o.todo_id) ?? "",
    cutoffAt: str(o.cutoff_at),
    task: decodeTask(o.task),
    attempts: Array.isArray(o.attempts) ? o.attempts.map((v, i) => decodeAttempt(v, i)).filter((x): x is TaskAttempt => x !== null) : [],
    requests: Array.isArray(o.requests) ? o.requests.map((v, i) => decodeRequest(v, i)).filter((x): x is TaskRequestEvidence => x !== null) : [],
    events: Array.isArray(o.events) ? o.events.map(decodeEvent).filter((x): x is TaskOutcomeEvent => x !== null) : [],
    advice: Array.isArray(o.advice) ? o.advice.map(decodeAdvice).filter((x): x is DispatchAdvice => x !== null) : [],
    missingFields: decodeMissing(o.missing_fields),
    nextCursor: page ? str(page.next_cursor) : null,
  };
}

export async function fetchTaskOutcomeDetail(
  todoId: string,
  q: Pick<OutcomeQuery, "days" | "from" | "to" | "zone" | "cutoffAt" | "signal"> = {},
): Promise<TaskDetailResponse | null> {
  // The detail handler (#33504) reads todo_id; do not send the list route's task_id.
  const params: OutcomeQuery = { ...q, todoId };
  try {
    const res = await api<{ usage?: unknown }>(`${TASK_OUTCOMES_DETAIL_PATH}${queryString(params)}`, { signal: q.signal });
    return decodeDetail(res.usage);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}

export interface CoverageGap {
  source: string;
  kind: string;
  machineId: string | null;
  sessionId: string | null;
  observedRequests: number | null;
  estimatedRequests: number | null;
  estimateBasis: string | null;
  tokensObserved: ProjectTokens | null;
  tokensEstimated: ProjectTokens | null;
  status: "known_missing" | "unknown" | string;
  samples: { requestRef: string | null; startedAt: string | null; note: string | null }[];
}

export interface FieldMissingRate {
  field: string;
  expected: number;
  missing: number;
  rate: number | null;
}

export interface CoverageGapsResponse {
  cutoffAt: string | null;
  gaps: CoverageGap[];
  fieldMissingRates: FieldMissingRate[];
}

export function decodeCoverage(raw: unknown): CoverageGapsResponse {
  const o = obj(raw) ?? {};
  const gaps = Array.isArray(o.gaps) ? o.gaps.flatMap((v) => {
    const g = obj(v);
    if (!g || !str(g.source) || !str(g.kind)) return [];
    return [{
      source: str(g.source) as string,
      kind: str(g.kind) as string,
      machineId: str(g.machine_id) ?? (obj(g.machine) ? str((obj(g.machine) as Record<string, unknown>).id) : null),
      sessionId: str(g.session_id),
      observedRequests: int(g.observed_requests),
      estimatedRequests: int(g.estimated_requests),
      estimateBasis: str(g.estimate_basis),
      tokensObserved: g.tokens_observed ? decodeTokens(g.tokens_observed) : null,
      tokensEstimated: g.tokens_estimated ? decodeTokens(g.tokens_estimated) : null,
      status: str(g.status) ?? "unknown",
      samples: Array.isArray(g.samples)
        ? g.samples.flatMap((s) => {
            const so = obj(s);
            if (!so) return [];
            return [{ requestRef: str(so.request_ref), startedAt: str(so.started_at), note: str(so.note) }];
          })
        : [],
    }];
  }) : [];
  const fieldMissingRates = Array.isArray(o.field_missing_rates)
    ? o.field_missing_rates.flatMap((v) => {
        const f = obj(v);
        if (!f || !str(f.field)) return [];
        return [{ field: str(f.field) as string, expected: int(f.expected) ?? 0, missing: int(f.missing) ?? 0, rate: num(f.rate) }];
      })
    : [];
  return { cutoffAt: str(o.cutoff_at), gaps, fieldMissingRates };
}

export async function fetchCoverageGaps(q: OutcomeQuery = {}): Promise<CoverageGapsResponse | null> {
  try {
    const res = await api<{ usage?: unknown }>(`${COVERAGE_GAPS_PATH}${queryString(q)}`, { signal: q.signal });
    return decodeCoverage(res.usage);
  } catch (e) {
    if (e instanceof ApiError && e.status === 404) return null;
    throw e;
  }
}
