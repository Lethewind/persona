// Collapsible Dynamic-Island-style live role-pipeline capsule and in-place expanded dock card for Assistant chats
// (main conversation and direction leaders). Lazy-loaded from Tasks.tsx only while collaboration_roles is enabled.
// Zero idle animation, plain-language collapsed surface (super rules 0 and 4), progressive disclosure when expanded.
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { openTask } from "../../lib/handoff";
import { sameManager } from "../../lib/manager-choice";
import { hotSwapRole, readCollaborationRoles, shortHead, type CollaborationRole } from "../../lib/role-pipeline";
import { navigate } from "../../lib/router";
import { refreshTodos, useStore } from "../../lib/store";
import type { RolePipelineState } from "../../lib/task-core-wire";
import type { Todo } from "../../lib/todos";
import { Button, cx, EASE, IconButton, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MOVE_MS, reducedMotion, SETTLE_MS } from "../../ui/motion";
import { MicroStageBar, stageKindLabel } from "./PipelineLaunchReceipt";
import RolePipelineMiniRail from "./RolePipelineMiniRail";
import { VerifySeatPills } from "./role-pipeline-seats";
import { useStoppedStages, type StoppedStage } from "./role-pipeline-status";

const LINGER_COMPLETED_MS = 3000;
const HANDOFF_FLASH_MS = 1500;

const ACTIVE_STATES: ReadonlySet<RolePipelineState> = new Set([
  "ready",
  "running",
  "rework",
  "pending_review",
  "needs_user",
]);

function isVisibleInConversation(todo: Todo, conversation: string, isMain: boolean, manager: string | undefined): boolean {
  if (!todo.role_pipeline) return false;
  if (manager && !sameManager(todo.manager, manager)) return false;
  if (isMain) return true;
  return (
    todo.effective_direction_id === conversation ||
    todo.direction_id === conversation ||
    todo.supervision?.supervisor === conversation ||
    todo.origin === conversation
  );
}

function urgencyRank(state: RolePipelineState, stopped: StoppedStage | undefined): number {
  if (stopped) return stopped.red ? 0 : 1;
  if (state === "needs_user") return 1;
  if (state === "rework") return 2;
  if (state === "running") return 3;
  if (state === "pending_review") return 4;
  if (state === "ready") return 5;
  return 6; // completed linger
}

function stateLabel(state: RolePipelineState, stopped?: StoppedStage): string {
  if (stopped) return stopped.label;
  switch (state) {
    case "ready": return t("role-pipeline.state_ready");
    case "running": return t("role-pipeline.state_running");
    case "rework": return t("role-pipeline.state_rework");
    case "pending_review": return t("role-pipeline.state_pending_review");
    case "needs_user": return t("role-pipeline.state_needs_user");
    case "completed": return t("role-pipeline.state_completed");
    case "cancelled": return t("role-pipeline.state_cancelled");
    default: return t("role-pipeline.stage_unknown");
  }
}

function stagePillTone(done: boolean, current: boolean, sentBack: boolean, rework: boolean, needsUser: boolean, stopped?: StoppedStage): string {
  if (current && stopped) {
    return stopped.red ? "border-red/35 bg-red-tint text-red" : "border-orange/45 bg-orange-tint text-orange";
  }
  if ((rework || needsUser) && sentBack) return "border-orange/45 bg-orange-tint text-orange";
  if (current) {
    if (rework || needsUser) return "border-orange/50 bg-orange-tint text-orange";
    return "border-accent/35 bg-accent-tint/50 text-ink";
  }
  if (done) return "border-green/35 bg-green-tint text-ink-2";
  return "border-line bg-inset text-ink-3";
}

function stateBadgeClass(state: RolePipelineState, stopped?: StoppedStage): string {
  if (stopped) return stopped.red ? "bg-red-tint text-red" : "bg-orange-tint text-orange";
  if (state === "rework" || state === "needs_user") return "bg-orange-tint text-orange";
  if (state === "pending_review" || state === "completed") return "bg-green-tint text-green";
  if (state === "running") return "bg-accent-tint text-accent-ink";
  return "bg-field text-ink-2";
}

interface MainPipelineDockProps {
  mode: "capsule" | "panel";
  conversation: string;
  isMain: boolean;
  manager?: string;
  open: boolean;
  panelId: string;
  onToggle: () => void;
  onClose: () => void;
  onHasItemsChange?: (has: boolean) => void;
  capsuleClassName: string;
}

/** Tracks active pipelines plus a short 3s green completion linger for runs observed active on this mount. */
function useConversationPipelines(conversation: string, isMain: boolean, manager: string | undefined) {
  const on = useStore((s) => s.assistant?.collaboration_roles === true);
  const todos = useStore((s) => s.todos);
  const seenActiveRef = useRef<Set<string>>(new Set());
  const lingerTimersRef = useRef<Map<string, number>>(new Map());
  const [lingering, setLingering] = useState<ReadonlySet<string>>(() => new Set());

  const activeTodos = useMemo(() => {
    if (!on) return [];
    return todos.filter((todo) => {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) return false;
      const state = todo.role_pipeline!.state;
      if (todo.done_at) return false;
      return ACTIVE_STATES.has(state);
    });
  }, [on, todos, conversation, isMain, manager]);

  const completedLingeringTodos = useMemo(() => {
    if (!on || lingering.size === 0) return [];
    return todos.filter((todo) => {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) return false;
      return lingering.has(todo.id) && todo.role_pipeline!.state === "completed";
    });
  }, [on, todos, conversation, isMain, manager, lingering]);

  useEffect(() => {
    if (!on) return;
    const activeIds = new Set(activeTodos.map((x) => x.id));
    for (const id of activeIds) seenActiveRef.current.add(id);

    for (const todo of todos) {
      if (!isVisibleInConversation(todo, conversation, isMain, manager)) continue;
      if (todo.role_pipeline?.state === "completed" && seenActiveRef.current.has(todo.id) && !lingerTimersRef.current.has(todo.id)) {
        seenActiveRef.current.delete(todo.id);
        setLingering((prev) => {
          const next = new Set(prev);
          next.add(todo.id);
          return next;
        });
        const timer = window.setTimeout(() => {
          lingerTimersRef.current.delete(todo.id);
          setLingering((prev) => {
            if (!prev.has(todo.id)) return prev;
            const next = new Set(prev);
            next.delete(todo.id);
            return next;
          });
        }, LINGER_COMPLETED_MS);
        lingerTimersRef.current.set(todo.id, timer);
      }
    }
  }, [on, todos, activeTodos, conversation, isMain, manager]);

  useEffect(() => {
    const timers = lingerTimersRef.current;
    return () => {
      for (const id of timers.values()) window.clearTimeout(id);
      timers.clear();
    };
  }, []);

  const combined = useMemo(() => {
    const map = new Map<string, Todo>();
    for (const todo of activeTodos) map.set(todo.id, todo);
    for (const todo of completedLingeringTodos) map.set(todo.id, todo);
    return [...map.values()];
  }, [activeTodos, completedLingeringTodos]);

  const rawStops = useStoppedStages(combined);
  const sorted = useMemo(() => {
    return combined
      .map((todo, i) => ({ todo, stopped: rawStops[i] }))
      .sort((a, b) => {
        const rankDiff = urgencyRank(a.todo.role_pipeline!.state, a.stopped) - urgencyRank(b.todo.role_pipeline!.state, b.stopped);
        if (rankDiff !== 0) return rankDiff;
        return (b.todo.role_pipeline!.updated_at || "").localeCompare(a.todo.role_pipeline!.updated_at || "");
      });
  }, [combined, rawStops]);

  return { on, items: sorted };
}

/** One-shot brief handoff cue ("调查完成 → 实现") when a single pipeline advances stages. */
function useStageHandoff(todo: Todo | undefined): string | null {
  const prevRef = useRef<{ id: string; current: number; kind: string } | null>(null);
  const timerRef = useRef<number | null>(null);
  const [flash, setFlash] = useState<string | null>(null);

  useEffect(() => {
    if (!todo?.role_pipeline) {
      prevRef.current = null;
      setFlash(null);
      return;
    }
    const rp = todo.role_pipeline;
    const currentKind = rp.stages[rp.current]?.kind ?? "custom";
    const prev = prevRef.current;
    if (prev && prev.id === todo.id && rp.current > prev.current && rp.state === "running") {
      setFlash(t("role-pipeline.dock_handoff", { from: stageKindLabel(prev.kind), to: stageKindLabel(currentKind) }));
      if (timerRef.current !== null) window.clearTimeout(timerRef.current);
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        setFlash(null);
      }, HANDOFF_FLASH_MS);
    }
    prevRef.current = { id: todo.id, current: rp.current, kind: currentKind };
  }, [todo?.id, todo?.role_pipeline?.current, todo?.role_pipeline?.state, todo?.role_pipeline?.stages]);

  useEffect(() => () => {
    if (timerRef.current !== null) window.clearTimeout(timerRef.current);
  }, []);

  return flash;
}

/** Default-exported dock widget rendered in capsule mode (in the capsule row) or panel mode (expanded card above). */
export default function MainPipelineDock(props: MainPipelineDockProps) {
  const { on, items } = useConversationPipelines(props.conversation, props.isMain, props.manager);
  const hasItems = on && items.length > 0;
  const { onHasItemsChange, open, onClose } = props;

  useEffect(() => {
    onHasItemsChange?.(hasItems);
  }, [hasItems, onHasItemsChange]);

  useEffect(() => {
    if (open && !hasItems) onClose();
  }, [open, hasItems, onClose]);

  useEffect(() => {
    if (!open || props.mode !== "panel") return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.stopPropagation();
        onClose();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, props.mode, onClose]);

  if (!hasItems) return null;
  if (props.mode === "capsule") {
    return (
      <PipelineCapsule
        items={items}
        open={props.open}
        panelId={props.panelId}
        onToggle={props.onToggle}
        className={props.capsuleClassName}
      />
    );
  }
  if (!props.open) return null;
  return (
    <PipelineExpandedPanel
      items={items}
      panelId={props.panelId}
      conversation={props.conversation}
      isMain={props.isMain}
      manager={props.manager}
      onClose={props.onClose}
    />
  );
}

function PipelineCapsule({
  items,
  open,
  panelId,
  onToggle,
  className,
}: {
  items: { todo: Todo; stopped?: StoppedStage }[];
  open: boolean;
  panelId: string;
  onToggle: () => void;
  className: string;
}) {
  const single = items.length === 1 ? items[0] : undefined;
  const handoffText = useStageHandoff(single?.todo);
  const hasFatal = items.some((x) => x.stopped?.red);
  const needsCount = items.filter((x) => x.stopped || x.todo.role_pipeline!.state === "needs_user").length;
  const reworkCount = items.filter((x) => x.todo.role_pipeline!.state === "rework").length;
  const allGreen = items.every((x) => x.todo.role_pipeline!.state === "completed" || x.todo.role_pipeline!.state === "pending_review");
  const isAlert = needsCount > 0 || reworkCount > 0;
  const reduce = reducedMotion();

  let labelText: string;
  if (single) {
    const rp = single.todo.role_pipeline!;
    const total = rp.total || rp.stages.length;
    const stepNum = Math.min(total, Math.max(1, rp.current + 1));
    const currentStage = rp.stages[rp.current];
    const kindWord = currentStage ? stageKindLabel(currentStage.kind) : stageKindLabel("custom");
    if (single.stopped) {
      labelText = `${single.stopped.label} · ${kindWord} ${stepNum}/${total}`;
    } else if (rp.state === "completed") {
      labelText = `${t("role-pipeline.state_completed")} · ${total}/${total}`;
    } else if (rp.state === "pending_review") {
      labelText = `${t("role-pipeline.state_pending_review")} · ${total}/${total}`;
    } else if (rp.state === "needs_user") {
      labelText = `${t("role-pipeline.state_needs_user")} · ${kindWord} ${stepNum}/${total}`;
    } else if (rp.state === "rework") {
      labelText = `${t("role-pipeline.state_rework")} · ${kindWord} ${stepNum}/${total}`;
    } else if (rp.state === "ready") {
      labelText = t("role-pipeline.dock_queued", { current: stepNum, total });
    } else if (handoffText) {
      labelText = handoffText;
    } else {
      labelText = t("role-pipeline.dock_single_stage", { stage: kindWord, current: stepNum, total });
    }
  } else {
    const suffix = needsCount > 0
      ? t("role-pipeline.dock_multi_needs", { count: needsCount })
      : reworkCount > 0
        ? t("role-pipeline.dock_multi_rework", { count: reworkCount })
        : "";
    labelText = `${t("role-pipeline.pulse", { count: items.length })}${suffix}`;
  }

  const toneClass = open
    ? "bg-surface text-ink shadow-btn border border-line"
    : hasFatal
      ? "bg-red-tint border border-red/35 text-red hover:opacity-95"
      : isAlert
        ? "bg-orange-tint border border-orange/35 text-orange hover:opacity-95"
        : allGreen
          ? "bg-green-tint border border-green/35 text-green hover:opacity-95"
          : "bg-surface border border-line/80 text-ink shadow-card hover:bg-hover";

  const ariaLabel = `${labelText} · ${t(open ? "role-pipeline.dock_collapse" : "role-pipeline.dock_expand")}`;

  return (
    <button
      type="button"
      data-pipeline-dock-capsule
      data-pipeline-dock-count={items.length}
      data-pipeline-dock-state={single ? single.todo.role_pipeline!.state : isAlert ? "attention" : "active"}
      aria-expanded={open}
      aria-controls={open ? panelId : undefined}
      aria-label={ariaLabel}
      onClick={onToggle}
      style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
      className={cx(
        className,
        "gap-2 font-medium transition-colors",
        toneClass,
      )}
    >
      {single ? (
        <MicroStageBar summary={single.todo.role_pipeline!} stopped={single.stopped} ignite={single.todo.role_pipeline!.state === "running" && single.todo.role_pipeline!.current === 0 && !single.todo.role_pipeline!.last_head} />
      ) : (
        <Icon name="workflow" size={13} className="shrink-0 opacity-85" />
      )}
      <span data-pipeline-dock-label className="whitespace-nowrap tabular-nums">
        {labelText}
      </span>
      {single && (
        <span className="hidden max-w-[140px] truncate text-label font-normal text-ink-3 sm:inline">
          {single.todo.title}
        </span>
      )}
      <Icon
        name="chevron"
        size={12}
        stroke={2.2}
        className={cx("shrink-0 opacity-70 transition-transform", !open && "rotate-180")}
        style={{ transitionDuration: `${MOVE_MS}ms`, transitionTimingFunction: EASE }}
      />
    </button>
  );
}

function PipelineExpandedPanel({
  items,
  panelId,
  conversation,
  isMain,
  manager,
  onClose,
}: {
  items: { todo: Todo; stopped?: StoppedStage }[];
  panelId: string;
  conversation: string;
  isMain: boolean;
  manager?: string;
  onClose: () => void;
}) {
  const headingId = useId();
  const reduce = reducedMotion();

  if (items.length === 1) {
    return (
      <section
        id={panelId}
        aria-labelledby={headingId}
        data-pipeline-dock-panel="single"
        style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
        className="flex max-h-[48vh] min-h-0 flex-col overflow-y-auto overscroll-contain rounded-card border border-line bg-surface shadow-card"
      >
        <SinglePipelineCard entry={items[0]} headingId={headingId} onClose={onClose} />
      </section>
    );
  }

  const needsCount = items.filter((x) => x.stopped || x.todo.role_pipeline!.state === "needs_user").length;
  const reworkCount = items.filter((x) => x.todo.role_pipeline!.state === "rework").length;
  const titleSuffix = needsCount > 0
    ? t("role-pipeline.dock_multi_needs", { count: needsCount })
    : reworkCount > 0
      ? t("role-pipeline.dock_multi_rework", { count: reworkCount })
      : "";

  return (
    <section
      id={panelId}
      aria-labelledby={headingId}
      data-pipeline-dock-panel="multi"
      style={reduce ? undefined : { animation: `fade-up ${SETTLE_MS}ms ${EASE} both` }}
      className="flex max-h-[48vh] min-h-0 flex-col overflow-hidden rounded-card border border-line bg-surface shadow-card"
    >
      <div className="flex shrink-0 items-center gap-1 border-b border-line py-1.5 pr-1.5 pl-3">
        <Icon name="workflow" size={14} className="shrink-0 text-ink-3" />
        <h2 id={headingId} className="min-w-0 flex-1 truncate text-meta font-semibold text-ink">
          {t("role-pipeline.dock_title_multi", { count: items.length })}
          {titleSuffix && <span className={cx("font-normal", needsCount > 0 || reworkCount > 0 ? "text-orange" : "text-ink-3")}>{titleSuffix}</span>}
        </h2>
        <Button
          tone="quiet"
          size="sm"
          className="touch-hit pr-1 pl-2"
          onClick={() => {
            onClose();
            navigate({ name: "todos", view: "list", ...(isMain ? {} : { conversation, manager }) });
          }}
        >
          {t("role-pipeline.dock_all_tasks")}
          <Icon name="chevronRight" size={12} />
        </Button>
        <IconButton icon="x" label={t("role-pipeline.dock_collapse")} size={28} iconSize={14} onClick={onClose} />
      </div>
      <div className="flex min-h-0 flex-col divide-y divide-line overflow-y-auto overscroll-contain">
        {items.map(({ todo, stopped }) => {
          const rp = todo.role_pipeline!;
          return (
            <div key={todo.id} data-pipeline-dock-item={todo.id} className="flex min-w-0 flex-col gap-1 px-3 py-2 transition-colors hover:bg-hover/60">
              <div className="flex min-w-0 items-center gap-2">
                <button
                  type="button"
                  onClick={() => { onClose(); openTask(todo.id); }}
                  className="min-w-0 flex-1 truncate text-left text-meta font-medium text-ink hover:underline"
                >
                  {todo.title}
                </button>
                <span className={cx("shrink-0 rounded-full px-2 py-0.5 text-submeta font-medium whitespace-nowrap", stateBadgeClass(rp.state, stopped))}>
                  {stateLabel(rp.state, stopped)}
                </span>
                <button
                  type="button"
                  aria-label={t("role-pipeline.dock_view_details")}
                  onClick={() => { onClose(); openTask(todo.id); }}
                  className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-full text-ink-3 hover:bg-hover hover:text-ink"
                >
                  <Icon name="chevronRight" size={13} />
                </button>
              </div>
              <RolePipelineMiniRail todo={todo} className="mt-0" />
            </div>
          );
        })}
      </div>
    </section>
  );
}

function SinglePipelineCard({
  entry,
  headingId,
  onClose,
}: {
  entry: { todo: Todo; stopped?: StoppedStage };
  headingId: string;
  onClose: () => void;
}) {
  const { todo, stopped } = entry;
  const rp = todo.role_pipeline!;
  const [roles, setRoles] = useState<CollaborationRole[] | null>(null);
  const [busy, setBusy] = useState(false);
  const menu = useMenu();

  const rework = rp.state === "rework";
  const needsUser = rp.state === "needs_user";
  const active = rp.state === "running" || rp.state === "rework";
  const currentStage = rp.stages[rp.current];
  const parallelCurrent = (currentStage?.verify_seats?.length ?? 0) > 1;
  const hasParallelSeats = (currentStage?.verify_seats?.length ?? 0) > 0;
  const total = rp.total || rp.stages.length;
  const stepNum = Math.min(total, Math.max(1, rp.current + 1));

  const openSwap = useCallback((e: React.MouseEvent<HTMLElement>) => {
    if (menu.anchor) { menu.close(); return; }
    const anchor = e.currentTarget;
    if (roles) { menu.openAt(anchor); return; }
    setBusy(true);
    void readCollaborationRoles(todo.manager).then((list) => {
      setRoles(list);
      menu.openAt(anchor);
    }).catch((err) => toast(errorText(err), "error")).finally(() => setBusy(false));
  }, [menu, roles, todo.manager]);

  const swapTo = useCallback((role: string) => {
    menu.close();
    setBusy(true);
    void hotSwapRole(todo.id, todo.manager, role, t("role-pipeline.hot_swap_reason")).then(async () => {
      await refreshTodos();
      toast(t("role-pipeline.hot_swapped", { role }), "ok");
    }).catch((err) => toast(errorText(err), "error")).finally(() => setBusy(false));
  }, [menu, todo.id, todo.manager]);

  const pulseText = stopped
    ? stopped.label
    : (rework || needsUser) && rp.last_finding
      ? rp.last_finding
      : rp.last_swap
        ? t("role-pipeline.hot_swap_receipt", { from: rp.last_swap.from_role, to: rp.last_swap.to_role })
        : rp.state === "ready"
          ? t("role-pipeline.dock_pulse_queued")
          : rp.state === "pending_review"
            ? t("role-pipeline.dock_pulse_review")
            : rp.state === "completed"
              ? t("role-pipeline.dock_pulse_completed")
              : t("role-pipeline.dock_pulse_waiting");

  return (
    <div className="flex flex-col gap-2.5 p-3">
      <div className="flex min-w-0 items-center gap-2">
        <Icon name="workflow" size={14} className="shrink-0 text-ink-3" />
        <button
          type="button"
          id={headingId}
          onClick={() => { onClose(); openTask(todo.id); }}
          className="min-w-0 flex-1 truncate text-left text-meta font-semibold text-ink hover:underline"
        >
          {todo.title}
        </button>
        <span className={cx("shrink-0 rounded-full px-2 py-0.5 text-submeta font-medium whitespace-nowrap", stateBadgeClass(rp.state, stopped))}>
          {stateLabel(rp.state, stopped)}
        </span>
        {rework && rp.max_rework_rounds > 0 && (
          <span className="shrink-0 rounded-full border border-orange/45 bg-orange-tint px-1.5 py-px text-submeta font-medium text-orange tabular-nums">
            {t("role-pipeline.rework_count", { count: rp.rework_rounds, max: rp.max_rework_rounds })}
          </span>
        )}
        <IconButton icon="x" label={t("role-pipeline.dock_collapse")} size={28} iconSize={14} onClick={onClose} />
      </div>

      <div className="flex flex-col gap-1.5">
        <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-label">
          {rp.stages.map((stage, i) => {
            const isCurrent = !!stage.current || i === rp.current;
            const isDone = rp.state === "completed" || (!!stage.done && !isCurrent && !(rework && stage.sent_back));
            const halted = isCurrent ? stopped : undefined;
            const glyph = ((rework || needsUser) && stage.sent_back) || halted ? "!" : isDone ? "✓" : isCurrent ? "●" : "○";
            return (
              <span key={`${stage.id}-${i}`} className="inline-flex items-center gap-1.5">
                <span
                  data-dock-stage={i}
                  className={cx(
                    "inline-flex items-center gap-1 whitespace-nowrap rounded-full border px-2 py-0.5 transition-colors",
                    stagePillTone(isDone, isCurrent, !!stage.sent_back, rework, needsUser, halted),
                  )}
                  style={{ transitionDuration: `${MOVE_MS}ms`, transitionTimingFunction: EASE }}
                >
                  <span aria-hidden className="text-xs">{glyph}</span>
                  <span className="font-medium">{stageKindLabel(stage.kind)}</span>
                  <span className="font-normal opacity-75">{stage.role}</span>
                </span>
                {i < rp.stages.length - 1 && <span aria-hidden className="text-ink-3/70">→</span>}
              </span>
            );
          })}
        </div>
        {parallelCurrent && currentStage?.verify_seats && (
          <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-label">
            <span className="shrink-0 text-ink-3">{t("role-pipeline.parallel_label")}</span>
            <VerifySeatPills seats={currentStage.verify_seats} />
          </div>
        )}
      </div>

      <div className="flex min-w-0 items-center gap-2 rounded-control bg-inset px-2.5 py-1.5 text-label">
        <span className="shrink-0 font-medium text-ink-3 tabular-nums">
          {t("role-pipeline.dock_stage_label", { current: stepNum, total })}
        </span>
        {rp.last_head && <span className="shrink-0 font-mono text-ink-3">{shortHead(rp.last_head)}</span>}
        <span
          data-pipeline-dock-pulse
          className={cx("min-w-0 flex-1 truncate", (rework || needsUser || stopped) ? (stopped?.red ? "text-red" : "text-orange") : "text-ink-2")}
        >
          {pulseText}
        </span>
      </div>

      <div className="flex items-center justify-end gap-2">
        {active && (
          <Button
            tone="secondary"
            size="sm"
            icon="arrowLeftRight"
            disabled={busy || hasParallelSeats}
            onClick={openSwap}
            testId="pipeline-dock-swap"
          >
            {t("role-pipeline.hot_swap")}
          </Button>
        )}
        <Button
          tone="primary"
          size="sm"
          onClick={() => { onClose(); openTask(todo.id); }}
          testId="pipeline-dock-details"
        >
          {t("role-pipeline.dock_view_details")}
          <Icon name="chevronRight" size={12} />
        </Button>
      </div>

      {menu.anchor && (
        <Menu
          anchor={menu.anchor}
          onClose={menu.close}
          width={250}
          items={(roles ?? []).map((role) => ({
            key: role.role,
            label: `${role.role} · ${role.name}`,
            detail: [role.capability, role.readonly ? t("role-pipeline.readonly") : role.worktree ? t("role-pipeline.worktree") : ""].filter(Boolean).join(" · "),
            checked: currentStage?.role === role.role,
            onSelect: () => swapTo(role.role),
          }))}
        />
      )}
    </div>
  );
}
