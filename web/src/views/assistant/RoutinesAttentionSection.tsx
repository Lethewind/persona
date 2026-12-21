// Attention-first summary at the top of Scheduled tasks (/routines) when assistant.main_background_to_notifications is on.
// Imported only inside the lazy Routines chunk so FIRST_SCREEN_BUDGET adds 0 B.
import { useMemo, useState } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, enc, errorText } from "../../lib/api";
import { conversationPage } from "../../lib/conversation-page";
import { otherManager } from "../../lib/manager-choice";
import { LINK_TEXT_MAX } from "../../lib/link-text";
import type { AssistantNotification, BackgroundSeen } from "../../lib/notifications-timeline";
import { navigate } from "../../lib/router";
import { runPhase, type Run } from "../../lib/routines";
import { acceptBackgroundSeen, compareISO } from "../../lib/background-seen";
import { getState, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { SectionTitle } from "./parts";
import {
  projectRoutinesAttention,
  SCHEDULES_ATTENTION_DISCUSS_MAIN,
  SCHEDULES_ATTENTION_MARK_HANDLED,
  SCHEDULES_ATTENTION_MARK_SEEN,
  SCHEDULES_ATTENTION_OPEN_CHAT,
} from "./routines-attention-placements";

function runEffectiveTime(run: Run): string {
  return run.completed_at && compareISO(run.completed_at, run.at) > 0 ? run.completed_at : run.at;
}

function buildDiscussDraft(title: string, summary?: string): string {
  const cleanTitle = title.trim();
  const cleanSummary = (summary ?? "").replace(/\s+/g, " ").trim();
  const raw = cleanSummary
    ? t("assistant-routines.discuss_draft_with_summary", { title: cleanTitle, summary: cleanSummary })
    : t("assistant-routines.discuss_draft", { title: cleanTitle });
  return [...raw].length > LINK_TEXT_MAX ? [...raw].slice(0, LINK_TEXT_MAX - 1).join("") + "…" : raw;
}

function openDiscussInMainChat(title: string, summary?: string) {
  const draft = buildDiscussDraft(title, summary);
  navigate(`/persona?text=${encodeURIComponent(draft)}`);
}

interface AttentionItem {
  id: string;
  runId?: string;
  title: string;
  summary?: string;
  sessionId?: string;
  machineId?: string;
  canAck: boolean;
}

function AttentionRow({
  title,
  summary,
  sessionId,
  machineId,
  manager,
  urgent,
  dataAttr,
  busy,
  readOnly,
  onMarkHandled,
}: {
  title: string;
  summary?: string;
  sessionId?: string;
  machineId?: string;
  manager?: string;
  urgent?: boolean;
  dataAttr: Record<string, string>;
  busy?: boolean;
  readOnly: boolean;
  onMarkHandled?: () => void;
}) {
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const placement = useMemo(
    () => projectRoutinesAttention(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const hasActions =
    Boolean(sessionId && placement.showOpenChat) ||
    placement.showDiscussMain ||
    Boolean(onMarkHandled && !readOnly && placement.showMarkHandled);

  return (
    <div className="flex flex-col gap-2 px-4 py-3" {...dataAttr}>
      <div className="flex items-start gap-2.5">
        {urgent && <span className="mt-1.5 h-2 w-2 shrink-0 rounded-full bg-red" aria-hidden />}
        <div className="min-w-0 flex-1">
          <div className={urgent ? "truncate text-sm font-medium text-ink" : "truncate text-label font-medium text-ink"}>{title}</div>
          {summary && <p className="mt-0.5 line-clamp-2 text-meta leading-relaxed text-ink-2">{summary}</p>}
        </div>
      </div>
      {hasActions && (
        <div className={urgent ? "flex flex-wrap items-center gap-2 pl-4" : "flex flex-wrap items-center gap-2"}>
          {sessionId && placement.showOpenChat && (
            <Button
              tone={urgent ? "secondary" : "quiet"}
              size="sm"
              data-ui-placement={SCHEDULES_ATTENTION_OPEN_CHAT}
              onClick={() => {
                const assistantMachine = getState().assistant?.machine_id;
                const nameMachine = Boolean((machineId && machineId !== assistantMachine) || otherManager(manager));
                navigate(conversationPage(sessionId, machineId, manager, undefined, nameMachine));
              }}
            >
              {t("assistant-routines.attention_open_chat")}
            </Button>
          )}
          {placement.showDiscussMain && (
            <Button
              tone="quiet"
              size="sm"
              data-ui-placement={SCHEDULES_ATTENTION_DISCUSS_MAIN}
              onClick={() => openDiscussInMainChat(title, summary)}
            >
              {t("assistant-routines.attention_discuss_main")}
            </Button>
          )}
          {onMarkHandled && !readOnly && placement.showMarkHandled && (
            <Button
              tone="quiet"
              size="sm"
              disabled={busy}
              data-ui-placement={SCHEDULES_ATTENTION_MARK_HANDLED}
              onClick={onMarkHandled}
              className="ml-auto"
            >
              {t("assistant-routines.attention_mark_handled")}
            </Button>
          )}
        </div>
      )}
    </div>
  );
}

export function RoutinesAttentionSection({
  notifications,
  notificationsState = notifications === null ? "loading" : "ok",
  notificationsFresh = true,
  unhandledRoutineCount,
  scheduleIncomplete = false,
  handledRunIds,
  pageTaskIds,
  tasksLoaded = true,
  runs,
  runsError = false,
  routinesSeenAt,
  manager,
  authoritativeManager,
  originOwner,
  isCurrent,
  readOptions,
  onSeen,
  onHandledRun,
  onChanged,
}: {
  notifications: readonly AssistantNotification[] | null;
  notificationsState?: "loading" | "ok" | "unavailable";
  notificationsFresh?: boolean;
  unhandledRoutineCount?: number;
  scheduleIncomplete?: boolean;
  handledRunIds?: readonly string[];
  pageTaskIds?: ReadonlySet<string>;
  tasksLoaded?: boolean;
  runs: readonly Run[] | null;
  runsError?: boolean;
  routinesSeenAt?: string;
  manager?: string;
  authoritativeManager?: string;
  originOwner?: string;
  isCurrent?: () => boolean;
  readOptions: NonNullable<Parameters<typeof api>[1]>;
  onSeen?: (seen: BackgroundSeen) => void;
  onHandledRun?: (runId: string) => void;
  onChanged: () => void;
}) {
  const readOnlySession = useStore((s) => s.readOnlySession);
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const attentionPlacement = useMemo(
    () => projectRoutinesAttention(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const [busyId, setBusyId] = useState<string>("");
  const [markingSeen, setMarkingSeen] = useState(false);

  // Authoritative zero unhandled routine notifications (explicit server count, complete schedule read, current refresh generation).
  const hasAuthoritativeRoutineZero =
    notificationsState === "ok" && !scheduleIncomplete && unhandledRoutineCount === 0 && notificationsFresh;

  // Tier 1: Unhandled routine/task notifications, reconciled against loaded failed runs whenever notifications are
  // unavailable, incomplete, stale for the latest runs generation, truncated, or from an older hub without
  // unhandled_routine_count. When the hub authoritatively reports unhandled_routine_count === 0 for the current
  // generation, older already-handled failures are never resurrected.
  const { needsAttention, attentionRunIds } = useMemo(() => {
    const out: AttentionItem[] = [];
    const attnRuns = new Set<string>();
    const coveredRunIds = new Set<string>(handledRunIds ?? []);
    for (const n of notifications ?? []) {
      const isFailureNotice =
        n.kind === "routine_push" &&
        n.run_status === "failed" &&
        (!n.source || n.source === "schedule_failed" || n.source === "schedule_streak" || n.source === "schedule_run" || n.source === "brief_fallback");
      const conveysRunOutcome =
        isFailureNotice ||
        (n.kind === "routine_push" &&
          (!n.source || n.source === "schedule_run" || n.source === "schedule_brief" || n.source === "routine_done"));
      if (n.run_id && isFailureNotice) coveredRunIds.add(n.run_id);
      if ((n.kind === "routine_push" || Boolean(n.task_id) || Boolean(n.run_id)) && n.ack?.state !== "handled") {
        // Only suppress a run's Recent updates summary when this unhandled notice actually conveys that run's
        // failure/conclusion; an unrelated mid-run notify_user alert must never hide an unseen summary (R9-10).
        if (n.run_id && conveysRunOutcome) attnRuns.add(n.run_id);
        out.push({
          id: n.id,
          runId: n.run_id,
          title: n.task_title || n.title,
          summary: n.body,
          sessionId: n.session_id,
          machineId: n.machine_id,
          canAck: notificationsState === "ok",
        });
      }
    }
    const canSynthesizeUncoveredWithHandled =
      notificationsState === "ok" && !scheduleIncomplete && handledRunIds !== undefined && tasksLoaded;
    const needsFallbackSynthesis =
      notificationsState !== "loading" &&
      (canSynthesizeUncoveredWithHandled ||
        (!hasAuthoritativeRoutineZero &&
          (notificationsState === "unavailable" ||
            scheduleIncomplete ||
            !notificationsFresh ||
            unhandledRoutineCount === undefined ||
            unhandledRoutineCount > out.length)));
    if (needsFallbackSynthesis && runs) {
      for (const r of runs) {
        if (
          runPhase(r) !== "failed" ||
          r.owner_skipped ||
          r.condition_skipped ||
          r.ended ||
          r.status === "skipped" ||
          pageTaskIds?.has(r.ref_id) ||
          coveredRunIds.has(r.id)
        ) continue;
        attnRuns.add(r.id);
        out.push({
          id: `run:${r.id}`,
          runId: r.id,
          title: r.title,
          summary: r.error || r.summary,
          sessionId: r.session_id,
          machineId: r.machine_id,
          canAck: notificationsState === "ok",
        });
      }
    }
    return { needsAttention: out, attentionRunIds: attnRuns };
  }, [handledRunIds, hasAuthoritativeRoutineZero, notifications, notificationsFresh, notificationsState, pageTaskIds, runs, scheduleIncomplete, tasksLoaded, unhandledRoutineCount]);

  // Tier 2: Only confirmed successful non-quiet runs settled after routines_seen_at, newest first.
  // In-flight (accepted/running), failed, and legacy rows without completion evidence are excluded.
  const recentUpdates = useMemo(() => {
    if (!runs) return [];
    const list = runs.filter((r) => {
      const phase = runPhase(r);
      const confirmedSuccess =
        phase === "succeeded" ||
        (phase === "legacy" && r.status === "ok" && Boolean(r.completed_at || r.summary?.trim()));
      if (!confirmedSuccess || r.quiet || r.owner_skipped) return false;
      if (attentionRunIds.has(r.id)) return false;
      const ts = runEffectiveTime(r);
      return Boolean(ts) && compareISO(ts, routinesSeenAt) > 0;
    });
    list.sort((a, b) => compareISO(runEffectiveTime(b), runEffectiveTime(a)) || b.id.localeCompare(a.id));
    return list;
  }, [runs, attentionRunIds, routinesSeenAt]);

  const quietCount = useMemo(
    () => (runs ?? []).filter((r) => Boolean(r.quiet || r.owner_skipped)).length,
    [runs],
  );

  const latestUpdateTs = useMemo(() => {
    let best: string | undefined;
    for (const r of recentUpdates) {
      const ts = runEffectiveTime(r);
      if (ts && (!best || compareISO(ts, best) > 0)) best = ts;
    }
    return best;
  }, [recentUpdates]);

  const currentCheck = () => (isCurrent ? isCurrent() : true);

  const markHandled = async (item: AttentionItem) => {
    setBusyId(item.id);
    try {
      await api(`/assistant/notifications/${enc(item.id)}/ack`, {
        ...readOptions,
        method: "POST",
        json: { state: "handled" },
      });
      if (!currentCheck()) return;
      if (item.runId) onHandledRun?.(item.runId);
      onChanged();
    } catch (e) {
      if (currentCheck()) toast(errorText(e), "error");
    } finally {
      if (currentCheck()) setBusyId("");
    }
  };

  const markUpdatesSeen = async () => {
    if (!latestUpdateTs) return;
    const observedAt = latestUpdateTs;
    const owner = originOwner ?? credentialOwner();
    const seenManager = authoritativeManager !== undefined ? authoritativeManager : (manager ?? "");
    setMarkingSeen(true);
    try {
      const reply = await api<{ background_seen?: BackgroundSeen }>("/assistant/notifications/seen", {
        ...readOptions,
        method: "POST",
        json: { surface: "routines", observed_at: observedAt },
      });
      if (credentialOwner() !== owner) return;
      if (reply?.background_seen) {
        if (seenManager) acceptBackgroundSeen(seenManager, reply.background_seen);
        if (currentCheck()) onSeen?.(reply.background_seen);
      }
      if (!currentCheck()) return;
      onChanged();
    } catch (e) {
      if (currentCheck()) toast(errorText(e), "error");
    } finally {
      if (currentCheck()) setMarkingSeen(false);
    }
  };

  if (notifications === null && runs === null) return null;

  const canClaimAllClear =
    needsAttention.length === 0 &&
    runs !== null &&
    !runsError &&
    hasAuthoritativeRoutineZero;

  if (needsAttention.length === 0 && !canClaimAllClear && recentUpdates.length === 0) return null;

  return (
    <section className="mb-6 flex flex-col gap-4" data-routines-attention>
      {needsAttention.length > 0 ? (
        <div>
          <SectionTitle right={<span className="text-submeta font-semibold text-red tabular-nums">{needsAttention.length}</span>}>
            {t("assistant-routines.attention_needs")}
          </SectionTitle>
          <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
            {needsAttention.map((item) => (
              <AttentionRow
                key={item.id}
                title={item.title}
                summary={item.summary}
                sessionId={item.sessionId}
                machineId={item.machineId}
                manager={manager}
                urgent
                dataAttr={{ "data-attention-row": item.id }}
                busy={busyId === item.id}
                readOnly={readOnlySession}
                onMarkHandled={item.canAck ? () => void markHandled(item) : undefined}
              />
            ))}
          </div>
        </div>
      ) : canClaimAllClear ? (
        <div
          data-routines-all-clear
          className="flex flex-wrap items-center gap-2 rounded-card bg-surface px-4 py-2.5 text-meta text-ink-2 shadow-card"
        >
          <Icon name="check" size={14} stroke={2.3} className="shrink-0 text-green" />
          <span className="font-medium text-ink">{t("assistant-routines.attention_all_clear")}</span>
          {quietCount > 0 && (
            <span className="text-ink-3">· {t("assistant-routines.attention_quiet_summary", { count: quietCount })}</span>
          )}
        </div>
      ) : null}

      {recentUpdates.length > 0 && (
        <div data-routines-updates>
          <SectionTitle
            right={
              !readOnlySession && attentionPlacement.showMarkSeen ? (
                <Button
                  tone="quiet"
                  size="sm"
                  disabled={markingSeen}
                  data-ui-placement={SCHEDULES_ATTENTION_MARK_SEEN}
                  onClick={() => void markUpdatesSeen()}
                  testId="routines-mark-updates-seen"
                >
                  {t("assistant-routines.attention_mark_updates_seen")}
                </Button>
              ) : undefined
            }
          >
            {t("assistant-routines.attention_recent_updates", { count: recentUpdates.length })}
          </SectionTitle>
          <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
            {recentUpdates.map((run) => (
              <AttentionRow
                key={run.id}
                title={run.title}
                summary={run.summary}
                sessionId={run.session_id}
                machineId={run.machine_id}
                manager={manager}
                dataAttr={{ "data-update-run": run.id }}
                readOnly={readOnlySession}
              />
            ))}
          </div>
        </div>
      )}
    </section>
  );
}
