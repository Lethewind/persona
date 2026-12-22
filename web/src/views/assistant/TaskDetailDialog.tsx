// Task detail drill-down (#33451, usage-contract.md §4): one task's attempts/runs with requested vs served evidence,
// request samples and decision/rework events. It is a Dialog with the same 760px/phone-sheet behavior as
// ProjectDialog. Missing evidence stays null and is labelled unknown; this view never matches records itself.
import { useCallback, useEffect, useState } from "react";
import { t } from "../../i18n";
import { isAbort } from "../../lib/api";
import { BASE } from "../../lib/base";
import { formatTokens, USAGE_COLOR, type UsageKind } from "../../lib/tokens";
import {
  fetchTaskOutcomeDetail,
  type DispatchAdvice,
  type TaskAttempt,
  type TaskDetailResponse,
  type TaskEventDetail,
  type TaskOutcomeEvent,
  type TaskRequestEvidence,
  type OutcomeTask,
} from "../../lib/dispatch-usage";
import {
  cacheHitText,
  costText,
  dispatchEnumLabel,
  durationText,
  evidenceState,
  localStamp,
  shortModelName,
  taskTypeLabel,
} from "../../lib/dispatch-usage-view";
import { Button, cx, Dialog, Loading } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { EvidencePill } from "./TaskEvidencePill";

const KINDS: UsageKind[] = ["cache_read", "cache_write", "out", "in"];

// Legend order matches the four USAGE_COLOR swatches and the product's Chinese token names.
const LEGEND_KINDS: { kind: UsageKind; labelKey: string }[] = [
  { kind: "cache_read", labelKey: "dispatch.legend.cache_read" },
  { kind: "cache_write", labelKey: "dispatch.legend.cache_write" },
  { kind: "out", labelKey: "dispatch.legend.out" },
  { kind: "in", labelKey: "dispatch.legend.in" },
];

function TokenLegend() {
  return (
    <div className="mt-1 flex w-full flex-wrap items-center gap-x-2.5 gap-y-0.5" data-token-legend>
      {LEGEND_KINDS.map(({ kind, labelKey }) => (
        <span key={kind} className="inline-flex items-center gap-1 text-submeta text-ink-3">
          <span className="inline-block size-2 rounded-sm" style={{ background: USAGE_COLOR[kind] }} aria-hidden="true" />
          {t(labelKey)}
        </span>
      ))}
    </div>
  );
}

type TokenTuple = { in?: number; out?: number; cache_read?: number; cache_write?: number };

/** Net-new consumption: fresh input + cache write + output (cache reads are cheap reuse, not new spend). */
function netTokens(tokens: TokenTuple): number {
  return (tokens.in ?? 0) + (tokens.cache_write ?? 0) + (tokens.out ?? 0);
}

function cacheHitOf(tokens: TokenTuple): number | undefined {
  const prompt = (tokens.in ?? 0) + (tokens.cache_write ?? 0) + (tokens.cache_read ?? 0);
  return prompt > 0 ? (tokens.cache_read ?? 0) / prompt : undefined;
}

/**
 * Token bar with the net-new figure as the primary number and the four-kind total (cache reads included) plus the
 * cache-hit rate as the auxiliary hint. The bar keeps the four-kind composition; only the headline changed.
 */
function TokenStack({ tokens, labelled = false }: { tokens: TokenTuple; labelled?: boolean }) {
  const total = KINDS.reduce((s, k) => s + (tokens[k] ?? 0), 0);
  if (total <= 0) return <span className="text-label text-ink-3">{t("dispatch.detail.no_tokens")}</span>;
  const net = netTokens(tokens);
  const hit = cacheHitOf(tokens);
  const hitText = hit === undefined ? t("dispatch.tasks.unknown") : `${Math.round(hit * 100)}%`;
  const tip = t("dispatch.net.row_tip", { net: formatTokens(net), total: formatTokens(total), cacheRead: formatTokens(tokens.cache_read ?? 0) });
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1" title={tip} data-token-stack>
      <div className="flex h-1.5 min-w-[64px] flex-1 overflow-hidden rounded-full bg-inset">
        {KINDS.map((k) => {
          const v = tokens[k] ?? 0;
          if (!v) return null;
          return <span key={k} className="h-full" style={{ width: `${(v / total) * 100}%`, background: USAGE_COLOR[k] }} />;
        })}
      </div>
      <span className="shrink-0 text-label font-medium text-ink tabular-nums" data-net-tokens>
        {labelled && <span className="mr-1 font-normal text-ink-3">{t("dispatch.detail.net_label")}</span>}
        {formatTokens(net)}
      </span>
      <span className="shrink-0 text-submeta text-ink-3 tabular-nums" data-token-total-hint>
        {t("dispatch.detail.net_hint", { total: formatTokens(total), hit: hitText })}
      </span>
      {labelled && <TokenLegend />}
    </div>
  );
}

function MetaItem({ label, value }: { label: string; value: React.ReactNode }) {
  return (
    <div className="min-w-0">
      <div className="text-submeta text-ink-3">{label}</div>
      <div className="mt-0.5 truncate text-meta text-ink">{value}</div>
    </div>
  );
}

/** Agent-reported models on the task (the backend's reported_model evidence), first-seen unique. */
function taskReportedModels(task: OutcomeTask | null): string[] {
  const seen: string[] = [];
  for (const m of task?.models ?? []) {
    const raw = m.reportedModel || m.requestedModel;
    if (raw && !seen.includes(raw)) seen.push(raw);
  }
  return seen;
}

function RequestedServed({ attempt, task }: { attempt: TaskAttempt; task: OutcomeTask | null }) {
  const req = attempt.requested?.model;
  const served = attempt.served?.model;
  // A missing requested model must not be presented as "unknown model" when the task already has an
  // agent-reported model: show that reported value separately and keep the server receipt honestly absent.
  const reported = taskReportedModels(task);
  const fallbackReported = !req ? reported[0] ?? null : null;
  const state = evidenceState({
    requestedModel: req ?? fallbackReported,
    requestedEffort: attempt.requested?.effort ?? null,
    servedModel: served ?? null,
    servedEffort: attempt.served?.effort ?? null,
    evidence: attempt.served?.evidence ?? null,
  });
  return (
    <div className="mt-2 grid gap-1.5 rounded-control bg-inset p-2.5 sm:grid-cols-[1fr_auto_1fr] sm:items-center">
      <div className="min-w-0">
        <div className="text-submeta text-ink-3">
          {fallbackReported ? t("dispatch.detail.reported") : t("dispatch.detail.requested")}
        </div>
        <div className="truncate font-mono text-label text-ink" title={req ?? fallbackReported ?? ""}>
          {req
            ? `${req}${attempt.requested?.effort ? ` · ${attempt.requested.effort}` : ""}`
            : fallbackReported
              ? `${shortModelName(fallbackReported)}`
              : t("dispatch.detail.unknown_model")}
        </div>
        {!req && fallbackReported && reported.length > 1 && (
          <div className="truncate text-submeta text-ink-3" title={reported.join("\n")}>{reported.map(shortModelName).join(" · ")}</div>
        )}
      </div>
      <Icon name="chevronRight" size={14} className="hidden text-ink-3 sm:block" />
      <div className="min-w-0">
        <div className="text-submeta text-ink-3">{t("dispatch.detail.served")}</div>
        <div className="flex items-center gap-1.5">
          <span className="truncate font-mono text-label text-ink" title={served ?? ""}>
            {served ? `${served}${attempt.served?.effort ? ` · ${attempt.served.effort}` : ""}` : t("dispatch.detail.no_receipt")}
          </span>
          <EvidencePill state={state} />
        </div>
      </div>
    </div>
  );
}

function AttemptCard({ attempt, task }: { attempt: TaskAttempt; task: OutcomeTask | null }) {
  // ordinal is 1-indexed from the hub; decodeAttempt already normalizes missing/0 to a positional label.
  const ordinalLabel = attempt.ordinal !== null && attempt.ordinal >= 1
    ? String(attempt.ordinal)
    : (attempt.attemptId.replace(/^#/, "") || "1");
  const machineLabel = attempt.machineName || attempt.machineId;
  const stamp = localStamp(attempt.startedAt);
  return (
    <article className="rounded-card border border-line p-3" data-attempt={attempt.attemptId}>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="text-meta font-medium text-ink">
          {t("dispatch.detail.attempt", { id: ordinalLabel })}
        </span>
        {attempt.phase && <span className="text-submeta text-ink-3">{dispatchEnumLabel(attempt.phase)}</span>}
        {machineLabel && (
          <span className="inline-flex items-center gap-1 text-submeta text-ink-3">
            <Icon name="machine" size={12} />
            {machineLabel}
          </span>
        )}
        {stamp && (
          <span className="ml-auto text-submeta text-ink-3 tabular-nums" title={attempt.startedAt ?? ""}>{stamp}</span>
        )}
      </div>
      <RequestedServed attempt={attempt} task={task} />
      <div className="mt-2"><TokenStack tokens={attempt.tokens} /></div>
      {attempt.upgradeFrom || attempt.upgradeTo ? (
        <div className="mt-1.5 text-label text-ink-2">
          {t("dispatch.detail.upgrade")}: <span className="font-mono">{attempt.upgradeFrom ?? "?"}</span>
          <Icon name="chevronRight" size={11} className="mx-1 inline text-ink-3" />
          <span className="font-mono">{attempt.upgradeTo ?? "?"}</span>
        </div>
      ) : null}
    </article>
  );
}

function RequestRow({ r }: { r: TaskRequestEvidence }) {
  const net = netTokens(r.tokens);
  const total = (r.tokens.in ?? 0) + (r.tokens.out ?? 0) + (r.tokens.cache_read ?? 0) + (r.tokens.cache_write ?? 0);
  const stamp = localStamp(r.startedAt);
  // Shards without a request id show time + source (never an empty string or the synthetic key).
  const isShard = r.requestId.startsWith("shard:");
  const idLabel = isShard
    ? `${stamp ?? "—"} · ${r.source ?? t("dispatch.detail.shard_source_unknown")}`
    : r.requestId;
  return (
    <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-line py-1.5 last:border-0" data-request={r.requestId} data-shard={isShard ? "1" : undefined}>
      <span className={cx("min-w-0 flex-1 truncate text-label text-ink-2", isShard ? "" : "font-mono")} title={isShard ? idLabel : r.requestId}>
        {idLabel}
      </span>
      {!isShard && <span className="text-submeta text-ink-3 tabular-nums" title={r.startedAt ?? ""}>{stamp ?? ""}</span>}
      <span className="text-label text-ink-2 tabular-nums" title={t("dispatch.net.row_tip", { net: formatTokens(net), total: formatTokens(total), cacheRead: formatTokens(r.tokens.cache_read ?? 0) })}>
        {formatTokens(net)}
        <span className="ml-1 text-submeta text-ink-3">/ {formatTokens(total)}</span>
      </span>
      {r.servedModel ? (
        <span className="max-w-[180px] truncate font-mono text-submeta text-ink-2" title={r.servedModel}>{shortModelName(r.servedModel)}</span>
      ) : r.reportedModel ? (
        <span className="max-w-[180px] truncate font-mono text-submeta text-ink-3" title={r.reportedModel}>
          {shortModelName(r.reportedModel)}
          <span className="ml-1">{t("dispatch.detail.reported_tag")}</span>
        </span>
      ) : (
        <span className="text-submeta text-ink-3">{t("dispatch.detail.no_receipt")}</span>
      )}
    </div>
  );
}

// Cap rendered shard rows so a 200+ slice dump cannot flood the dialog. This is a pure read-only
// preview; no "show more" control is added (Core UI Governance #36134).
const REQUEST_PREVIEW_LIMIT = 10;

const EVENT_LABEL: Record<string, string> = {
  quality_rework: "dispatch.event.quality_rework",
  retry: "dispatch.event.retry",
  upgrade: "dispatch.event.upgrade",
  handoff: "dispatch.event.handoff",
  acceptance: "dispatch.event.acceptance",
  decision: "dispatch.event.decision",
};

/** Build the compact reason line for one event from the safe read-only detail keys. Null/empty stays absent. */
function eventSummaryParts(d: TaskEventDetail): string[] {
  const parts: string[] = [];
  const headline = d.summary || d.reason || d.note;
  if (headline) parts.push(headline);
  if (d.round !== null && d.round !== undefined) parts.push(t("dispatch.detail.event_round", { round: d.round }));
  if (d.reworkKind) parts.push(d.reworkKind);
  if (d.verdict && d.verdict !== headline) parts.push(d.verdict);
  if (d.fromModel && d.toModel) {
    parts.push(`${shortModelName(d.fromModel)} → ${shortModelName(d.toModel)}`);
  } else if (d.toModel) {
    parts.push(shortModelName(d.toModel));
  }
  return parts;
}

function EventRow({ e }: { e: TaskOutcomeEvent }) {
  const labelKey = EVENT_LABEL[e.kind];
  const summary = eventSummaryParts(e.safeDetail);
  const stamp = localStamp(e.at);
  // Event detail may carry a raw status/phase enum; translate the known ones, keep unknown verbatim.
  const rawState = e.safeDetail.verdict ?? null;
  const stateLabel = rawState ? dispatchEnumLabel(rawState) : null;
  return (
    <li className="flex items-start gap-2 py-1 text-meta" data-event={e.kind}>
      <Icon name="clock" size={13} className="mt-0.5 shrink-0 text-ink-3" />
      <div className="min-w-0">
        <div>
          <span className="text-ink">{labelKey ? t(labelKey) : dispatchEnumLabel(e.kind)}</span>
          {stateLabel && stateLabel !== rawState && <span className="ml-1 text-submeta text-ink-3">· {stateLabel}</span>}
          {stamp && <span className="ml-2 text-submeta text-ink-3 tabular-nums" title={e.at ?? ""}>{stamp}</span>}
        </div>
        {summary.length > 0 && (
          <p className="mt-0.5 text-label text-ink-2" data-event-summary>
            {summary.join(" · ")}
          </p>
        )}
      </div>
    </li>
  );
}

const ADVICE_MODE_LABEL: Record<string, string> = {
  shadow: "dispatch.advice.mode_shadow",
  live: "dispatch.advice.mode_live",
  active: "dispatch.advice.mode_active",
};

function AdviceRow({ advice }: { advice: DispatchAdvice }) {
  const modeKey = advice.mode ? ADVICE_MODE_LABEL[advice.mode] : null;
  const modeLabel = modeKey && t(modeKey) !== modeKey ? t(modeKey) : advice.mode;
  const suggested = advice.suggestedModel ? shortModelName(advice.suggestedModel) : null;
  const actual = advice.actualModel ? shortModelName(advice.actualModel) : null;
  const matchState = advice.matched === null
    ? null
    : advice.matched
      ? t("dispatch.advice.matched")
      : t("dispatch.advice.mismatched");
  return (
    <article className="rounded-control bg-inset p-2" data-advice>
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        {modeLabel && <span className="rounded-full bg-accent-tint px-2 py-0.5 text-submeta font-medium text-accent-ink" data-advice-mode>{modeLabel}</span>}
        {advice.tier && <span className="text-submeta text-ink-3">{advice.tier}</span>}
        {matchState && <span className="text-submeta text-ink-3" data-advice-match>{matchState}</span>}
        {localStamp(advice.at) && <span className="ml-auto text-submeta text-ink-3 tabular-nums" title={advice.at ?? ""}>{localStamp(advice.at)}</span>}
      </div>
      <div className="mt-1 flex flex-wrap items-center gap-x-2 gap-y-0.5 text-label text-ink-2">
        <span className="text-ink-3">{t("dispatch.advice.suggested")}</span>
        <span className="font-mono" title={advice.suggestedModel ?? ""}>{suggested ?? t("dispatch.tasks.unknown")}</span>
        <Icon name="chevronRight" size={11} className="text-ink-3" />
        <span className="text-ink-3">{t("dispatch.advice.actual")}</span>
        <span className="font-mono" title={advice.actualModel ?? ""}>{actual ?? t("dispatch.detail.no_receipt")}</span>
      </div>
      {advice.reason && <p className="mt-1 text-label text-ink-2" data-advice-reason>{advice.reason}</p>}
    </article>
  );
}

function AdviceSection({ advice }: { advice: DispatchAdvice[] }) {
  // Old hubs omit advice: keep the original quiet unavailable note. New hubs with an explicit empty list render
  // the same note (there genuinely is no advice to show); only a non-empty list switches to real records.
  if (!advice.length) {
    return (
      <p className="mb-2 text-submeta text-ink-3" data-dispatch-advice-note>
        {t("dispatch.detail.advice_unavailable")}
      </p>
    );
  }
  return (
    <div className="mb-2 flex flex-col gap-1.5" data-advice-list>
      {advice.map((a, i) => <AdviceRow key={`${a.at ?? ""}-${i}`} advice={a} />)}
    </div>
  );
}

/**
 * Read-only path to the original task (`/todos/:id`, the router's legacy-stable address; /tasks/:id is the newer
 * kernel route). A clickable anchor here is a new governed control under Core UI Governance (#36134) and would need
 * its own hidden placement registration + Core catalog change; until that channel exists this stays selectable plain
 * text so the route is visible and copyable without adding an unregistered control.
 */
function OpenTaskPath({ todoId }: { todoId: string }) {
  const pathValue = `${BASE}/todos/${encodeURIComponent(todoId)}`;
  // Plain read-only path: the external glyph implied a clickable link, but no governed link control
  // is registered here. Keep the path visible and copyable without adding an interactive control.
  return (
    <span className="flex min-w-0 items-center gap-1.5 text-submeta text-ink-3" data-open-task-path={todoId}>
      <span className="shrink-0">{t("dispatch.detail.task_path")}</span>
      <code className="min-w-0 truncate font-mono text-label text-ink-2" title={pathValue}>{pathValue}</code>
    </span>
  );
}

export function TaskDetailBody({ todoId, days, cutoffAt, onResolvedTitle }: {
  todoId: string;
  days: number;
  cutoffAt?: string | null;
  onResolvedTitle?: (title: string) => void;
}) {
  const [detail, setDetail] = useState<TaskDetailResponse | null>(null);
  const [failed, setFailed] = useState(false);
  const [tick, setTick] = useState(0);
  useEffect(() => {
    const c = new AbortController();
    setFailed(false);
    setDetail(null);
    fetchTaskOutcomeDetail(todoId, { days: days as 1 | 3 | 7, cutoffAt: cutoffAt ?? undefined, signal: c.signal })
      .then((d) => { if (!c.signal.aborted) setDetail(d); })
      .catch((e) => { if (!isAbort(e)) setFailed(true); });
    return () => c.abort();
  }, [todoId, days, cutoffAt, tick]);
  // The backend detail title is the authoritative fallback when the list title is absent.
  useEffect(() => {
    const title = detail?.task?.title;
    if (title) onResolvedTitle?.(title);
  }, [detail, onResolvedTitle]);

  const retry = useCallback(() => setTick((n) => n + 1), []);
  if (failed) {
    return (
      <div className="flex flex-col items-center gap-2 py-8 text-ink-3">
        <span className="text-meta">{t("dispatch.detail.load_failed")}</span>
        <Button size="sm" tone="quiet" icon="retry" onClick={retry}>{t("tokencalendar.retry")}</Button>
      </div>
    );
  }
  if (!detail) return <div className="py-10"><Loading /></div>;
  const task: OutcomeTask | null = detail.task;
  const linkTodoId = detail.todoId || todoId;
  // Duration honesty: active duration is the waiting-excluded figure only when the hub supplies it.
  // Otherwise the number on hand is the wall-clock total and its label must say so.
  const activeDuration = task?.activeDurationSeconds ?? null;
  const durationLabel = activeDuration !== null
    ? t("dispatch.detail.duration")
    : t("dispatch.detail.duration_total");
  const durationValue = durationText(activeDuration !== null ? activeDuration : task?.durationSeconds ?? null);
  const unknownType = !task || !task.taskType || task.taskType === "unknown";
  const projectValue = task?.projectName ?? task?.projectKey ?? null;
  const visibleRequests = detail.requests.slice(0, REQUEST_PREVIEW_LIMIT);
  const shardCount = detail.requests.filter((r) => r.requestId.startsWith("shard:")).length;
  const requestCount = detail.requests.length - shardCount;
  return (
    <div className="px-4 pb-5" data-task-detail={todoId}>
      <div className="mb-2 flex justify-end">
        <OpenTaskPath todoId={linkTodoId} />
      </div>
      {task && (
        <div className="tu-dhead">
          <div className="flex flex-wrap gap-x-5 gap-y-2">
            <MetaItem
              label={t("dispatch.detail.task_type")}
              value={unknownType ? <span className="text-ink-3">—</span> : taskTypeLabel(task.taskType)}
            />
            <MetaItem
              label={t("dispatch.detail.project")}
              value={projectValue ?? <span className="text-ink-3">—</span>}
            />
            <MetaItem label={durationLabel} value={durationValue} />
            <MetaItem label={t("dispatch.detail.cache_hit")} value={cacheHitText(task)} />
            {task.estimatedCost !== null && task.estimatedCost !== undefined && (
              <MetaItem label={t("dispatch.detail.cost")} value={costText(task)} />
            )}
          </div>
          <div className="mt-2"><TokenStack tokens={task.tokens} labelled /></div>
        </div>
      )}

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.runs_title", { count: detail.attempts.length })}</h2>
        <AdviceSection advice={detail.advice} />
        {detail.attempts.length ? (
          <div className="flex flex-col gap-2">{detail.attempts.map((a) => <AttemptCard key={a.attemptId} attempt={a} task={task} />)}</div>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_attempts")}</p>
        )}
      </section>

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.requests_title", { count: detail.requests.length })}</h2>
        {detail.requests.length ? (
          <>
            <div data-request-list>{visibleRequests.map((r) => <RequestRow key={r.requestId} r={r} />)}</div>
            {detail.requests.length > REQUEST_PREVIEW_LIMIT && (
              <p className="mt-1 text-submeta text-ink-3" data-request-preview-note>
                {shardCount > 0
                  ? t("dispatch.detail.requests_preview_note", {
                    shards: shardCount,
                    requests: requestCount,
                    shown: REQUEST_PREVIEW_LIMIT,
                  })
                  : t("dispatch.detail.requests_preview_note_plain", {
                    total: detail.requests.length,
                    shown: REQUEST_PREVIEW_LIMIT,
                  })}
              </p>
            )}
          </>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_requests")}</p>
        )}
      </section>

      <section className="tu-dsec">
        <h2>{t("dispatch.detail.events_title", { count: detail.events.length })}</h2>
        {detail.events.length ? (
          <ul>{detail.events.map((e, i) => <EventRow key={`${e.at ?? ""}-${i}`} e={e} />)}</ul>
        ) : (
          <p className="text-meta text-ink-3">{t("dispatch.detail.no_events")}</p>
        )}
      </section>
    </div>
  );
}

export function TaskDetailDialog({
  taskId,
  title,
  days,
  cutoffAt,
  onClose,
}: {
  taskId: string | null;
  title?: string;
  days: number;
  cutoffAt?: string | null;
  onClose: () => void;
}) {
  // The list may pass the row title immediately; once the detail loads its authoritative
  // task.title fills any missing/empty title. Reset per task so a previous title never leaks.
  const [resolvedTitle, setResolvedTitle] = useState<string | null>(null);
  useEffect(() => { setResolvedTitle(null); }, [taskId]);
  const handleTitle = useCallback((next: string) => setResolvedTitle((prev) => prev ?? next), []);
  const dialogTitle = title || resolvedTitle || t("dispatch.detail.title");
  return (
    <Dialog open={!!taskId} onClose={onClose} width={760} closeOnBack title={dialogTitle}>
      {taskId && <TaskDetailBody todoId={taskId} days={days} cutoffAt={cutoffAt} onResolvedTitle={handleTitle} />}
    </Dialog>
  );
}
