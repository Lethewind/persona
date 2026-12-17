// Native Live Swarm Board modal: loaded lazily on demand, outside first-screen & idle budgets.
import "./SwarmBoard.css";
import { useCallback, useEffect, useId, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { errorText, isAbort } from "../../lib/api";
import { useCloseOnBack } from "../../lib/back-close";
import { openPanel } from "../../lib/panel";
import {
  fetchSwarmBoard,
  filterSwarmMessages,
  formatSwarmMessageTime,
  isLongSwarmGoal,
  isLongSwarmMessage,
  isSwarmUnavailableError,
  mergeSwarmMessages,
  normalizeSwarmState,
  resolveMemberSessionTarget,
  summarizeSwarmBoard,
  threadMemberNames,
  type SwarmBoardResponse,
  type SwarmBoardTarget,
  type SwarmMember,
  type SwarmMemberState,
  type SwarmMessage,
  type SwarmPlanThread,
} from "../../lib/swarm-board";
import { Button, IconButton, Loading, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { MarkdownOnDemand } from "../../ui/MarkdownOnDemand";
import { useEscapeClose, useModalFocus } from "../../ui/overlay";

export const SWARM_POLL_ACTIVE_MS = 3_000;
const SWARM_POLL_CATCHUP_MS = 250;
const SWARM_PAGE_LIMIT = 100;

export interface SwarmBoardDialogProps {
  open: boolean;
  onClose: () => void;
  target: SwarmBoardTarget;
  /** Optional worker name to pre-filter when opened from a specific worker row. */
  initialMember?: string | null;
  /** Optional callback to sync fresh board snapshots back to an entry trigger. */
  onBoardUpdate?: (board: SwarmBoardResponse) => void;
  /** Optional custom handler for opening a worker's child session (defaults to pushing subagent side panel). */
  onOpenMemberSession?: (session: { mid: string; sid: string }) => void;
}

function memberStateLabel(state: string | undefined): string {
  switch (normalizeSwarmState(state)) {
    case "working":
      return t("chat-swarmboard.state_working");
    case "waiting":
      return t("chat-swarmboard.state_waiting");
    case "stopped":
      return t("chat-swarmboard.state_stopped");
    default:
      return t("chat-swarmboard.state_unknown");
  }
}

function threadKey(thread: SwarmPlanThread, index: number): string {
  return thread.id?.trim() || `${thread.title ?? "thread"}:${index}`;
}

function isNearBottom(el: HTMLElement | null): boolean {
  if (!el) return true;
  return el.scrollHeight - el.scrollTop - el.clientHeight <= 56;
}

export function SwarmBoardDialog({
  open,
  onClose,
  target,
  initialMember = null,
  onBoardUpdate,
  onOpenMemberSession,
}: SwarmBoardDialogProps) {
  const titleId = useId();
  const panelRef = useRef<HTMLDivElement>(null);
  const feedRef = useRef<HTMLDivElement>(null);

  const [board, setBoard] = useState<SwarmBoardResponse | null>(null);
  const [messages, setMessages] = useState<SwarmMessage[]>([]);
  const [loading, setLoading] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [error, setError] = useState<string>("");
  const [selectedMember, setSelectedMember] = useState<string | null>(initialMember);
  const [selectedThreadKey, setSelectedThreadKey] = useState<string | null>(null);
  const [onlyNew, setOnlyNew] = useState(false);
  const [baselineSeq, setBaselineSeq] = useState(0);
  const [unseenNewCount, setUnseenNewCount] = useState(0);
  const [expandedSeqs, setExpandedSeqs] = useState<Record<number, boolean>>({});
  const [goalExpanded, setGoalExpanded] = useState(false);

  const targetMid = target.mid;
  const targetSid = target.sid;
  const targetAssistant = target.assistant;
  const targetManager = target.manager;
  const targetKey = `${targetAssistant ? "a" : "s"}:${targetMid}:${targetSid}:${targetManager ?? ""}`;
  const latestSeqRef = useRef(0);
  const baselineReadyRef = useRef(false);
  const activeRef = useRef(false);
  const genRef = useRef(0);
  const onBoardUpdateRef = useRef(onBoardUpdate);
  onBoardUpdateRef.current = onBoardUpdate;

  useCloseOnBack(open, onClose, true);
  useEscapeClose(open, onClose);
  useModalFocus(panelRef, open);

  // Sync initial focus and transient UI state whenever the dialog opens for a target.
  useEffect(() => {
    if (!open) return;
    setSelectedMember(initialMember ?? null);
    setSelectedThreadKey(null);
    setOnlyNew(false);
    setUnseenNewCount(0);
    setGoalExpanded(false);
  }, [open, initialMember, targetKey]);

  const scrollToLatest = useCallback(() => {
    const el = feedRef.current;
    if (el) el.scrollTop = el.scrollHeight;
    setUnseenNewCount(0);
  }, []);

  const loadFullRef = useRef<(() => Promise<void>) | null>(null);

  useEffect(() => {
    if (!open) return;

    const gen = ++genRef.current;
    let controller: AbortController | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let disposed = false;

    setBoard(null);
    setMessages([]);
    setError("");
    setLoading(true);
    setRefreshing(false);
    setBaselineSeq(0);
    setUnseenNewCount(0);
    setExpandedSeqs({});
    latestSeqRef.current = 0;
    baselineReadyRef.current = false;
    activeRef.current = false;

    const clearTimer = () => {
      if (timer !== undefined) {
        clearTimeout(timer);
        timer = undefined;
      }
    };

    const scheduleNext = (delayMs: number) => {
      clearTimer();
      if (disposed || !activeRef.current) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      timer = setTimeout(() => {
        void runFetch("incremental");
      }, delayMs);
    };

    const runFetch = async (mode: "initial" | "manual" | "incremental") => {
      if (disposed || gen !== genRef.current) return;
      if (mode === "incremental" && typeof document !== "undefined" && document.visibilityState === "hidden") return;

      clearTimer();
      controller?.abort();
      const abort = new AbortController();
      controller = abort;

      if (mode === "initial") setLoading(true);
      else if (mode === "manual") setRefreshing(true);

      const sinceSeq = mode === "incremental" ? latestSeqRef.current : 0;
      const wasAtBottom = isNearBottom(feedRef.current);

      try {
        const res = await fetchSwarmBoard(
          { mid: targetMid, sid: targetSid, assistant: targetAssistant, manager: targetManager },
          {
            sinceSeq,
            limit: SWARM_PAGE_LIMIT,
            signal: abort.signal,
          },
        );
        if (disposed || abort.signal.aborted || gen !== genRef.current) return;

        const prevLatest = latestSeqRef.current;
        const nextLatest = Math.max(res.latest_seq, res.messages[res.messages.length - 1]?.seq ?? 0, prevLatest);
        latestSeqRef.current = mode === "incremental" ? nextLatest : Math.max(res.latest_seq, res.messages[res.messages.length - 1]?.seq ?? 0);

        if (!baselineReadyRef.current) {
          baselineReadyRef.current = true;
          setBaselineSeq(latestSeqRef.current);
        }

        const counts = summarizeSwarmBoard(res);
        activeRef.current = res.present && counts.active;

        setBoard(res);
        setError("");
        setLoading(false);
        setRefreshing(false);
        onBoardUpdateRef.current?.(res);

        if (mode === "incremental") {
          if (res.messages.length > 0) {
            setMessages((prev) => mergeSwarmMessages(prev, res.messages));
            if (wasAtBottom) {
              queueMicrotask(() => {
                if (feedRef.current) feedRef.current.scrollTop = feedRef.current.scrollHeight;
              });
            } else {
              const incomingNew = res.messages.filter((m) => m.seq > prevLatest).length;
              if (incomingNew > 0) setUnseenNewCount((c) => c + incomingNew);
            }
          }
        } else {
          setMessages(mergeSwarmMessages([], res.messages));
          setUnseenNewCount(0);
          queueMicrotask(() => {
            if (feedRef.current) feedRef.current.scrollTop = feedRef.current.scrollHeight;
          });
        }

        if (activeRef.current) {
          const catchUp = mode === "incremental" && res.has_more && nextLatest > prevLatest;
          scheduleNext(catchUp ? SWARM_POLL_CATCHUP_MS : SWARM_POLL_ACTIVE_MS);
        }
      } catch (e) {
        if (disposed || isAbort(e) || abort.signal.aborted || gen !== genRef.current) return;
        setLoading(false);
        setRefreshing(false);
        if (isSwarmUnavailableError(e)) {
          activeRef.current = false;
          setBoard({
            present: false,
            active: false,
            latest_seq: 0,
            has_more: false,
            truncated: false,
            members: [],
            messages: [],
          });
          setMessages([]);
          setError("");
          return;
        }
        setError(errorText(e));
        if (activeRef.current) scheduleNext(SWARM_POLL_ACTIVE_MS);
      }
    };

    loadFullRef.current = () => runFetch("manual");
    void runFetch("initial");

    const onVisibilityChange = () => {
      if (disposed || gen !== genRef.current) return;
      if (document.visibilityState === "hidden") {
        clearTimer();
        controller?.abort();
      } else if (activeRef.current) {
        void runFetch("incremental");
      }
    };
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibilityChange);
    }

    return () => {
      disposed = true;
      clearTimer();
      controller?.abort();
      loadFullRef.current = null;
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      }
    };
  }, [open, targetMid, targetSid, targetAssistant, targetManager]);

  const counts = useMemo(
    () => (board ? summarizeSwarmBoard(board) : { workerCount: 0, workingCount: 0, waitingCount: 0, stoppedCount: 0, memberCount: 0, active: false }),
    [board],
  );

  const threads = board?.plan?.threads ?? [];
  const activeThread = useMemo(() => {
    if (!selectedThreadKey) return null;
    return threads.find((th, idx) => threadKey(th, idx) === selectedThreadKey) ?? null;
  }, [threads, selectedThreadKey]);

  const activeThreadMembers = useMemo(
    () => new Set(threadMemberNames(activeThread ?? undefined)),
    [activeThread],
  );

  const coordinatorNames = useMemo(() => {
    const set = new Set<string>();
    for (const m of board?.members ?? []) {
      if (m.role === "coordinator") set.add(m.name);
    }
    return set;
  }, [board?.members]);

  const memberStateByName = useMemo(() => {
    const map = new Map<string, SwarmMemberState>();
    for (const m of board?.members ?? []) {
      map.set(m.name, normalizeSwarmState(m.state));
    }
    return map;
  }, [board?.members]);

  const selectedMemberObj = useMemo(() => {
    if (!selectedMember) return null;
    return (board?.members ?? []).find((m) => m.name === selectedMember) ?? null;
  }, [board?.members, selectedMember]);

  const newMessageCount = useMemo(
    () => messages.filter((m) => m.seq > baselineSeq).length,
    [messages, baselineSeq],
  );

  const visibleMessages = useMemo(
    () => filterSwarmMessages(messages, {
      member: selectedMember,
      thread: activeThread,
      newOnly: onlyNew,
      baselineSeq,
    }),
    [messages, selectedMember, activeThread, onlyNew, baselineSeq],
  );

  const hasFilter = Boolean(selectedMember || activeThread || onlyNew);

  const openMemberSession = useCallback((member: SwarmMember) => {
    const resolved = resolveMemberSessionTarget(member, board, target.mid);
    if (!resolved) return;
    if (onOpenMemberSession) {
      onOpenMemberSession(resolved);
      onClose();
      return;
    }
    onClose();
    // Push onto SidePanel's back stack without `from: "overview"` so SubagentPanel's Back button returns to the parent drawer.
    openPanel(
      {
        kind: "subagent",
        mid: resolved.mid,
        sid: resolved.sid,
        parentMid: board?.machine_id || target.mid,
        parentSid: board?.session_id || target.sid,
      },
      { push: true },
    );
  }, [board, target.mid, target.sid, onOpenMemberSession, onClose]);

  const clearFilters = useCallback(() => {
    setSelectedMember(null);
    setSelectedThreadKey(null);
    setOnlyNew(false);
  }, []);

  if (!open) return null;

  const boardTitle = board?.swarm?.title?.trim() || board?.plan?.goal?.title?.trim() || t("chat-swarmboard.title");
  const rawGoalTitle = board?.plan?.goal?.title?.trim() || "";
  const showGoalTitle = Boolean(rawGoalTitle && rawGoalTitle !== boardTitle);
  const goalLine = board?.plan?.goal?.line?.trim() || "";
  const goalIsLong = isLongSwarmGoal(goalLine);
  const hasGoal = Boolean(showGoalTitle || goalLine);
  const showPlanBand = Boolean(board?.present && (hasGoal || threads.length > 0));
  const currentSelfSid = board?.session_id || target.sid;
  const currentSelfMid = board?.machine_id || target.mid;
  const headerDotState = counts.active ? (counts.workingCount > 0 ? "working" : "waiting") : "stopped";
  const subtitleParts = board?.present
    ? [
        counts.workerCount > 0
          ? t("chat-swarmboard.worker_count", { count: counts.workerCount })
          : counts.memberCount > 0
            ? t("chat-swarmboard.member_count", { count: counts.memberCount })
            : "",
        counts.workingCount > 0 ? t("chat-swarmboard.working_count", { count: counts.workingCount }) : "",
        counts.active ? t("chat-swarmboard.live_polling") : t("chat-swarmboard.readonly_ended"),
      ].filter(Boolean)
    : [];

  const selectedMobileResolved = selectedMemberObj ? resolveMemberSessionTarget(selectedMemberObj, board, target.mid) : null;
  const selectedMobileCanOpen = Boolean(
    selectedMobileResolved && (selectedMobileResolved.sid !== currentSelfSid || selectedMobileResolved.mid !== currentSelfMid),
  );
  const selectedMobileTask = selectedMemberObj ? board?.plan?.tasks?.[selectedMemberObj.name] : undefined;
  const selectedMobileModel = selectedMemberObj ? (selectedMemberObj.applied_model || selectedMemberObj.model) : undefined;
  const selectedMobileState = selectedMemberObj ? normalizeSwarmState(selectedMemberObj.state) : "unknown";

  const dialog = (
    <div
      className="sb-backdrop"
      data-swarm-board-backdrop
      onMouseDown={(e) => {
        if (e.target !== e.currentTarget) return;
        e.preventDefault();
        onClose();
      }}
    >
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        data-swarm-board-dialog
        className="sb-dialog"
      >
        <header className="sb-header">
          <div className="sb-header-main">
            <span className="sb-header-icon" aria-hidden>
              <Icon name="users" size={15} />
            </span>
            <div className="sb-header-titles">
              <div className="sb-header-row">
                <h2 id={titleId} className="sb-title" title={boardTitle}>{boardTitle}</h2>
                {board?.present && (
                  <span className="sb-pill" data-tone={counts.active ? (counts.workingCount > 0 ? "active" : "waiting") : undefined}>
                    <span className="sb-dot" data-state={headerDotState} aria-hidden />
                    {counts.active ? t("chat-swarmboard.status_active") : t("chat-swarmboard.status_ended")}
                  </span>
                )}
                {board?.truncated && (
                  <span className="sb-pill" data-tone="warn" data-swarm-truncated>
                    <Icon name="warning" size={11} />
                    {t("chat-swarmboard.truncated_badge")}
                  </span>
                )}
              </div>
              {subtitleParts.length > 0 && (
                <div className="sb-subtitle" data-swarm-subtitle>
                  {subtitleParts.join(" · ")}
                </div>
              )}
            </div>
          </div>

          <div className="sb-header-actions">
            <Button
              tone="quiet"
              size="sm"
              icon={refreshing ? undefined : "retry"}
              disabled={loading || refreshing}
              onClick={() => void loadFullRef.current?.()}
              aria-label={t("chat-swarmboard.refresh")}
              testId="swarm-board-refresh"
            >
              {refreshing ? <><Spinner size={12} />{t("chat-swarmboard.refreshing")}</> : t("chat-swarmboard.refresh")}
            </Button>
            <IconButton icon="x" label={t("chat-swarmboard.close")} onClick={onClose} size={26} iconSize={14} testId="swarm-board-close" />
          </div>
        </header>

        {showPlanBand && (
          <section className="sb-plan-band" data-swarm-plan>
            {hasGoal && (
              <div className="sb-goal-card">
                <div className="sb-goal-head">
                  <span className="sb-goal-kicker">{t("chat-swarmboard.goal_heading")}</span>
                  {showGoalTitle && <span className="sb-goal-title" data-swarm-goal-title>{rawGoalTitle}</span>}
                </div>
                {goalLine && (
                  <div className="sb-goal-line-wrap">
                    <div className="sb-goal-line" data-clamped={(goalIsLong && !goalExpanded) || undefined}>
                      {goalLine}
                    </div>
                    {goalIsLong && (
                      <button
                        type="button"
                        className="sb-goal-toggle"
                        aria-expanded={goalExpanded}
                        data-swarm-toggle-goal
                        onClick={() => setGoalExpanded((v) => !v)}
                      >
                        {goalExpanded ? t("chat-swarmboard.collapse_goal") : t("chat-swarmboard.expand_goal")}
                      </button>
                    )}
                  </div>
                )}
              </div>
            )}

            {threads.length > 0 && (
              <div className="sb-threads-wrap" data-swarm-threads>
                <div className="sb-threads-row" role="group" aria-label={t("chat-swarmboard.threads_heading")}>
                  <button
                    type="button"
                    className="sb-thread-chip"
                    aria-pressed={selectedThreadKey === null}
                    onClick={() => setSelectedThreadKey(null)}
                    data-swarm-thread-all
                  >
                    <Icon name="layers" size={12} />
                    <span>{t("chat-swarmboard.all_threads")}</span>
                  </button>
                  {threads.map((thread, idx) => {
                    const key = threadKey(thread, idx);
                    const members = threadMemberNames(thread);
                    const selected = selectedThreadKey === key;
                    return (
                      <button
                        key={key}
                        type="button"
                        className="sb-thread-chip"
                        aria-pressed={selected}
                        title={thread.goal || thread.title}
                        data-swarm-thread={thread.id || key}
                        onClick={() => {
                          setSelectedThreadKey(selected ? null : key);
                          if (!selected) setSelectedMember(null);
                        }}
                      >
                        <span>{thread.title || thread.id || `#${idx + 1}`}</span>
                        {members.length > 0 && <span className="sb-thread-count">{members.length}</span>}
                      </button>
                    );
                  })}
                </div>

                {activeThread && (activeThread.goal || activeThreadMembers.size > 0) && (
                  <div className="sb-thread-detail" data-swarm-thread-detail>
                    {activeThread.goal && <span className="sb-thread-goal">{activeThread.goal}</span>}
                    {activeThreadMembers.size > 0 && (
                      <span className="sb-thread-workers">
                        {[...activeThreadMembers].map((name) => (
                          <span key={name} className="sb-mini-badge">{name}</span>
                        ))}
                      </span>
                    )}
                  </div>
                )}
              </div>
            )}
          </section>
        )}

        {loading && !board ? (
          <div className="sb-center-state" data-swarm-loading>
            <Loading />
          </div>
        ) : error && !board ? (
          <div className="sb-center-state" role="alert" data-swarm-error>
            <Icon name="warning" size={20} />
            <p>{t("chat-swarmboard.load_failed", { error })}</p>
            <Button tone="secondary" size="sm" icon="retry" onClick={() => void loadFullRef.current?.()} testId="swarm-board-retry">
              {t("chat-swarmboard.retry")}
            </Button>
          </div>
        ) : board && !board.present ? (
          <div className="sb-center-state" data-swarm-empty-board>
            <Icon name="users" size={22} />
            <p>{t("chat-swarmboard.empty_board")}</p>
          </div>
        ) : (
          <div className="sb-body">
            <aside className="sb-members" aria-label={t("chat-swarmboard.members_heading")} data-swarm-members>
              <div className="sb-members-head">
                <span>{t("chat-swarmboard.members_heading")}</span>
                <span className="sb-members-count">{board?.members.length ?? 0}</span>
              </div>
              <ul className="sb-members-list">
                <li className="sb-member-item sb-member-all-item">
                  <button
                    type="button"
                    className="sb-member-all"
                    aria-pressed={selectedMember === null && selectedThreadKey === null}
                    onClick={() => {
                      setSelectedMember(null);
                      setSelectedThreadKey(null);
                    }}
                    data-swarm-member-all
                  >
                    <span>{t("chat-swarmboard.all_members")}</span>
                    <span className="sb-thread-count">{messages.length}</span>
                  </button>
                </li>
                {(board?.members ?? []).map((member) => {
                  const st = normalizeSwarmState(member.state);
                  const isCoord = member.role === "coordinator";
                  const model = member.applied_model || member.model;
                  const taskSummary = board?.plan?.tasks?.[member.name];
                  const selected = selectedMember === member.name;
                  const inThread = activeThread ? activeThreadMembers.has(member.name) : false;
                  const dimmed = Boolean(activeThread && !inThread && !isCoord);
                  const resolved = resolveMemberSessionTarget(member, board, target.mid);
                  const canOpenChild = Boolean(resolved && (resolved.sid !== currentSelfSid || resolved.mid !== currentSelfMid));

                  return (
                    <li
                      key={member.name}
                      className="sb-member-item sb-member-card"
                      data-swarm-member={member.name}
                      data-selected={selected || undefined}
                      data-thread-highlight={inThread || undefined}
                      data-dimmed={dimmed || undefined}
                      data-coordinator={isCoord || undefined}
                    >
                      <div className="sb-member-row-shell">
                        <button
                          type="button"
                          className="sb-member-main-btn"
                          data-has-open={canOpenChild || undefined}
                          aria-pressed={selected}
                          aria-label={t("chat-swarmboard.focus_member", { name: member.name })}
                          onClick={() => setSelectedMember(selected ? null : member.name)}
                        >
                          <div className="sb-member-top">
                            <span className="sb-dot" data-state={st} aria-hidden />
                            <span className="sb-member-name" title={member.name}>{member.name}</span>
                            <span className="sb-member-state" data-state={st}>{memberStateLabel(member.state)}</span>
                          </div>

                          {(isCoord || model) && (
                            <div className="sb-member-badges">
                              {isCoord && <span className="sb-pill" data-tone="ai">{t("chat-swarmboard.role_coordinator")}</span>}
                              {model && <span className="sb-model-badge" title={model}>{model}</span>}
                            </div>
                          )}

                          {taskSummary && (
                            <p className="sb-member-task" title={taskSummary}>{taskSummary}</p>
                          )}

                          {((member.last_read_seq ?? 0) > 0 || (member.last_post_seq ?? 0) > 0) && (
                            <div className="sb-member-seq">
                              {(member.last_read_seq ?? 0) > 0 && <span>{t("chat-swarmboard.read_seq", { seq: member.last_read_seq! })}</span>}
                              {(member.last_post_seq ?? 0) > 0 && <span>{t("chat-swarmboard.post_seq", { seq: member.last_post_seq! })}</span>}
                            </div>
                          )}
                        </button>

                        {canOpenChild && (
                          <button
                            type="button"
                            className="sb-open-session-icon"
                            data-swarm-open-session={member.name}
                            aria-label={`${t("chat-swarmboard.open_subsession")} · ${member.name}`}
                            title={t("chat-swarmboard.open_subsession")}
                            onClick={(e) => {
                              e.stopPropagation();
                              openMemberSession(member);
                            }}
                          >
                            <Icon name="arrowUpRight" size={13} />
                          </button>
                        )}
                      </div>
                    </li>
                  );
                })}
              </ul>

              {selectedMemberObj && (
                <div className="sb-member-mobile-detail" data-swarm-member-detail={selectedMemberObj.name}>
                  <div className="sb-member-mobile-main">
                    <div className="sb-member-mobile-meta">
                      <span className="sb-dot" data-state={selectedMobileState} aria-hidden />
                      <span className="sb-member-name">{selectedMemberObj.name}</span>
                      <span className="sb-member-state" data-state={selectedMobileState}>{memberStateLabel(selectedMemberObj.state)}</span>
                      {selectedMobileModel && <span className="sb-model-badge" title={selectedMobileModel}>{selectedMobileModel}</span>}
                    </div>
                    {selectedMobileTask && <p className="sb-member-mobile-task">{selectedMobileTask}</p>}
                  </div>
                  {selectedMobileCanOpen && (
                    <button
                      type="button"
                      className="sb-open-session-btn"
                      data-swarm-mobile-open-session={selectedMemberObj.name}
                      onClick={() => openMemberSession(selectedMemberObj)}
                    >
                      <Icon name="arrowUpRight" size={12} />
                      <span>{t("chat-swarmboard.open_subsession")}</span>
                    </button>
                  )}
                </div>
              )}
            </aside>

            <section className="sb-feed-col" aria-label={t("chat-swarmboard.messages_heading")} data-swarm-feed>
              <div className="sb-feed-toolbar">
                <div className="sb-feed-toolbar-group">
                  <span className="sb-entry-meta">{t("chat-swarmboard.message_count", { count: visibleMessages.length })}</span>
                  {selectedMember && (
                    <span className="sb-filter-tag" data-swarm-filter-member>
                      {t("chat-swarmboard.filter_member_active", { name: selectedMember })}
                    </span>
                  )}
                  {activeThread && (
                    <span className="sb-filter-tag" data-swarm-filter-thread>
                      {t("chat-swarmboard.filter_thread_active", { title: activeThread.title || activeThread.id || "" })}
                    </span>
                  )}
                  {hasFilter && (
                    <button type="button" className="sb-toolbar-btn" onClick={clearFilters} data-swarm-clear-filter>
                      {t("chat-swarmboard.clear_filter")}
                    </button>
                  )}
                </div>

                <div className="sb-feed-toolbar-group">
                  <button
                    type="button"
                    className="sb-toolbar-btn"
                    aria-pressed={onlyNew}
                    onClick={() => setOnlyNew((v) => !v)}
                    data-swarm-only-new
                  >
                    <Icon name="filter" size={12} />
                    <span>
                      {newMessageCount > 0
                        ? t("chat-swarmboard.only_new_count", { count: newMessageCount })
                        : t("chat-swarmboard.only_new")}
                    </span>
                  </button>
                  <button
                    type="button"
                    className="sb-toolbar-btn"
                    data-highlight={unseenNewCount > 0 || undefined}
                    onClick={scrollToLatest}
                    data-swarm-jump-latest
                  >
                    <Icon name="arrowDown" size={12} />
                    <span>
                      {unseenNewCount > 0
                        ? t("chat-swarmboard.new_messages_jump", { count: unseenNewCount })
                        : t("chat-swarmboard.jump_latest")}
                    </span>
                  </button>
                </div>
              </div>

              <div
                ref={feedRef}
                className="sb-feed-scroll"
                onScroll={() => {
                  if (unseenNewCount > 0 && isNearBottom(feedRef.current)) setUnseenNewCount(0);
                }}
              >
                <div className="sb-feed-inner">
                  {error && (
                    <div className="sb-notice-bar" role="alert" data-tone="error" data-swarm-inline-error>
                      <span>{t("chat-swarmboard.load_failed", { error })}</span>
                      <Button tone="secondary" size="sm" onClick={() => void loadFullRef.current?.()}>
                        {t("chat-swarmboard.retry")}
                      </Button>
                    </div>
                  )}

                  {board?.has_more && !onlyNew && (
                    <div className="sb-notice-bar" data-swarm-has-more>
                      <span>{t("chat-swarmboard.earlier_omitted", { count: messages.length })}</span>
                    </div>
                  )}

                  {visibleMessages.length === 0 ? (
                    <div className="sb-center-state" data-swarm-empty-messages>
                      <Icon name="chat" size={20} />
                      <p>{hasFilter ? t("chat-swarmboard.empty_filtered") : t("chat-swarmboard.empty_messages")}</p>
                      {hasFilter && (
                        <Button tone="secondary" size="sm" onClick={clearFilters} data-swarm-show-all>
                          {t("chat-swarmboard.show_all_messages")}
                        </Button>
                      )}
                    </div>
                  ) : (
                    visibleMessages.map((msg) => {
                      const long = isLongSwarmMessage(msg.text);
                      const expanded = Boolean(expandedSeqs[msg.seq]);
                      const collapsed = long && !expanded;
                      const isNew = msg.seq > baselineSeq;
                      const isCoord = coordinatorNames.has(msg.agent) || msg.agent === "coordinator";
                      const agentState = memberStateByName.get(msg.agent);
                      const kindLabel = msg.kind === "brief" ? t("chat-swarmboard.kind_brief") : msg.kind;
                      const shortTime = formatSwarmMessageTime(msg.time);

                      return (
                        <article
                          key={msg.seq}
                          className="sb-msg-card"
                          data-swarm-message={msg.seq}
                          data-new={isNew || undefined}
                          data-coordinator={isCoord || undefined}
                        >
                          <div className="sb-msg-head">
                            <span className="sb-msg-seq">#{msg.seq}</span>
                            <button
                              type="button"
                              className="sb-msg-agent"
                              data-coordinator={isCoord || undefined}
                              title={t("chat-swarmboard.focus_member", { name: msg.agent })}
                              onClick={() => setSelectedMember(selectedMember === msg.agent ? null : msg.agent)}
                            >
                              {agentState && <span className="sb-dot sb-dot-sm" data-state={agentState} aria-hidden />}
                              <span>{msg.agent}</span>
                            </button>
                            {kindLabel && (
                              <span className="sb-pill" data-tone={msg.kind === "brief" ? "accent" : undefined}>
                                {kindLabel}
                              </span>
                            )}
                            {msg.time && (
                              <time className="sb-msg-time" dateTime={msg.time} title={msg.time}>
                                {shortTime}
                              </time>
                            )}
                          </div>

                          <div className="sb-msg-body-wrap" data-collapsed={collapsed || undefined}>
                            <MarkdownOnDemand
                              text={msg.text}
                              mid={board?.machine_id || target.mid}
                              small
                              compact
                            />
                          </div>

                          {long && (
                            <button
                              type="button"
                              className="sb-msg-toggle"
                              aria-expanded={expanded}
                              data-swarm-toggle-msg={msg.seq}
                              onClick={() => setExpandedSeqs((prev) => ({ ...prev, [msg.seq]: !prev[msg.seq] }))}
                            >
                              <Icon name="chevron" size={12} className="sb-msg-toggle-icon" />
                              <span>{expanded ? t("chat-swarmboard.collapse_message") : t("chat-swarmboard.expand_message")}</span>
                            </button>
                          )}
                        </article>
                      );
                    })
                  )}
                </div>
              </div>

              {unseenNewCount > 0 && (
                <button
                  type="button"
                  className="sb-floating-jump"
                  data-swarm-floating-jump
                  onClick={scrollToLatest}
                >
                  <Icon name="arrowDown" size={13} />
                  <span>{t("chat-swarmboard.new_messages_jump", { count: unseenNewCount })}</span>
                </button>
              )}
            </section>
          </div>
        )}
      </div>
    </div>
  );

  return createPortal(dialog, document.body);
}

export default SwarmBoardDialog;
