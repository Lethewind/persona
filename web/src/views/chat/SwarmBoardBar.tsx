// Lazy Live Swarm Board header/inline trigger (Persona assistant chats & Coding Agent sessions).
// Probes `?summary=1` after first messages settle; renders nothing (zero DOM) when no Swarm is present.
import "./SwarmBoard.css";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { isAbort } from "../../lib/api";
import { isMainFirstScreenPending, whenFirstMessages } from "../../lib/first-screen-gate";
import {
  fetchSwarmBoard,
  isSwarmUnavailableError,
  summarizeSwarmBoard,
  type SwarmBoardResponse,
  type SwarmBoardTarget,
} from "../../lib/swarm-board";
import { Icon } from "../../ui/icons";
import { lazyDialog } from "../LazyOverlay";

export const SWARM_ENTRY_ACTIVE_POLL_MS = 10_000;
export const SWARM_ENTRY_WORKING_PROBE_MS = 8_000;

const LazySwarmBoardDialog = lazyDialog(() =>
  import("./SwarmBoardDialog").then((m) => m.SwarmBoardDialog),
);

export interface SwarmBoardBarProps {
  mid: string;
  sid: string;
  assistant?: boolean;
  manager?: string;
  /** Whether the conversation is currently running a turn (triggers light re-probe if a Swarm starts mid-chat). */
  working?: boolean;
  /** Header icon+count button (default for all headers) or quiet right-aligned inline strip for bare embedded chats. */
  variant?: "header" | "inline";
  /** Compact 24px header trigger for tight 32px-36px pane headers such as SplitStage. */
  dense?: boolean;
  /** Optional custom handler for opening a worker's child session (passed down to the board dialog). */
  onOpenMemberSession?: (session: { mid: string; sid: string }) => void;
}

export function SwarmBoardBar({
  mid,
  sid,
  assistant = false,
  manager,
  working = false,
  variant = "header",
  dense = false,
  onOpenMemberSession,
}: SwarmBoardBarProps) {
  const [summary, setSummary] = useState<SwarmBoardResponse | null>(null);
  const [unsupported, setUnsupported] = useState(false);
  const [boardOpen, setBoardOpen] = useState(false);

  const boardOpenRef = useRef(boardOpen);
  boardOpenRef.current = boardOpen;
  const workingRef = useRef(working);
  workingRef.current = working;
  const unsupportedRef = useRef(unsupported);
  unsupportedRef.current = unsupported;

  const target = useMemo<SwarmBoardTarget>(
    () => ({ mid, sid, assistant, manager }),
    [mid, sid, assistant, manager],
  );

  // Reset when conversation identity changes.
  useEffect(() => {
    setSummary(null);
    setUnsupported(false);
    setBoardOpen(false);
  }, [mid, sid, assistant, manager]);

  useEffect(() => {
    if (!sid || (!assistant && !mid) || unsupportedRef.current) return;

    let disposed = false;
    let controller: AbortController | null = null;
    let timer: ReturnType<typeof setTimeout> | undefined;

    const clearTimer = () => {
      if (timer !== undefined) {
        clearTimeout(timer);
        timer = undefined;
      }
    };

    const schedule = (delayMs: number) => {
      clearTimer();
      if (disposed || boardOpenRef.current || unsupportedRef.current) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      timer = setTimeout(() => {
        void probe();
      }, delayMs);
    };

    const probe = async () => {
      if (disposed || boardOpenRef.current || unsupportedRef.current) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;

      clearTimer();
      controller?.abort();
      const abort = new AbortController();
      controller = abort;

      try {
        const res = await fetchSwarmBoard(
          { mid, sid, assistant, manager },
          { summary: true, signal: abort.signal, lane: "background" },
        );
        if (disposed || abort.signal.aborted) return;

        setSummary(res);
        const counts = summarizeSwarmBoard(res);
        if (res.present && counts.active) {
          schedule(SWARM_ENTRY_ACTIVE_POLL_MS);
        } else if (!res.present && workingRef.current) {
          schedule(SWARM_ENTRY_WORKING_PROBE_MS);
        }
      } catch (e) {
        if (disposed || isAbort(e) || abort.signal.aborted) return;
        if (isSwarmUnavailableError(e)) {
          unsupportedRef.current = true;
          setUnsupported(true);
          setSummary(null);
          return;
        }
        // Keep last known summary across transient errors; retry only while active or running.
        if (workingRef.current) schedule(SWARM_ENTRY_ACTIVE_POLL_MS);
      }
    };

    const cancelGate = whenFirstMessages(() => {
      if (!disposed && !boardOpenRef.current) void probe();
    });

    const onVisibilityChange = () => {
      if (disposed) return;
      if (document.visibilityState === "hidden") {
        clearTimer();
        controller?.abort();
      } else if (!isMainFirstScreenPending() && !boardOpenRef.current && !unsupportedRef.current) {
        void probe();
      }
    };
    if (typeof document !== "undefined") {
      document.addEventListener("visibilitychange", onVisibilityChange);
    }

    return () => {
      disposed = true;
      cancelGate();
      clearTimer();
      controller?.abort();
      if (typeof document !== "undefined") {
        document.removeEventListener("visibilitychange", onVisibilityChange);
      }
    };
  }, [mid, sid, assistant, manager, working, boardOpen]);

  const handleBoardUpdate = useCallback((next: SwarmBoardResponse) => {
    setSummary(next);
  }, []);

  if (unsupported || !summary?.present) return null;

  const counts = summarizeSwarmBoard(summary);
  const title = summary.swarm?.title?.trim() || t("chat-swarmboard.entry_label");
  const dotState = counts.active ? (counts.workingCount > 0 ? "working" : "waiting") : "stopped";

  const statusDetail = counts.active
    ? [
        t("chat-swarmboard.status_active"),
        counts.workerCount > 0 ? t("chat-swarmboard.worker_count", { count: counts.workerCount }) : "",
        counts.workingCount > 0 ? t("chat-swarmboard.working_count", { count: counts.workingCount }) : "",
      ].filter(Boolean).join(" · ")
    : [
        t("chat-swarmboard.status_ended"),
        counts.workerCount > 0 ? t("chat-swarmboard.worker_count", { count: counts.workerCount }) : "",
        t("chat-swarmboard.readonly_short"),
      ].filter(Boolean).join(" · ");

  const ariaLabel = [t("chat-swarmboard.open_board"), title, statusDetail].filter(Boolean).join(" · ");
  const preload = () => void LazySwarmBoardDialog.preload().catch(() => {});

  const trigger = variant === "inline" ? (
    <div className="sb-inline-strip" data-swarm-entry-bar>
      <span className="sb-trigger-wrap" data-variant="inline">
        <button
          type="button"
          className="sb-inline-trigger"
          data-swarm-entry-trigger
          data-variant="inline"
          data-active={String(counts.active)}
          data-state={dotState}
          onClick={() => setBoardOpen(true)}
          onMouseEnter={preload}
          onFocus={preload}
          aria-label={ariaLabel}
          aria-haspopup="dialog"
          aria-expanded={boardOpen}
        >
          <span className="sb-dot" data-swarm-entry-dot data-state={dotState} aria-hidden />
          <Icon name="users" size={13} />
          <span className="sb-inline-title">{title}</span>
          {counts.workerCount > 0 && (
            <span className="sb-trigger-count" data-swarm-entry-count>{counts.workerCount}</span>
          )}
          <Icon name="chevronRight" size={12} />
        </button>
        <span className="sb-tooltip" role="tooltip" data-swarm-entry-tooltip aria-hidden>
          <span className="sb-tooltip-title">{title}</span>
          <span className="sb-tooltip-meta">{statusDetail}</span>
        </span>
      </span>
    </div>
  ) : (
    <span className="sb-trigger-wrap" data-variant="header">
      <button
        type="button"
        className="sb-header-trigger"
        data-swarm-entry-trigger
        data-variant="header"
        data-dense={dense || undefined}
        data-has-count={counts.workerCount > 0 || undefined}
        data-active={String(counts.active)}
        data-state={dotState}
        onClick={() => setBoardOpen(true)}
        onMouseEnter={preload}
        onFocus={preload}
        aria-label={ariaLabel}
        aria-haspopup="dialog"
        aria-expanded={boardOpen}
      >
        <Icon name="users" size={dense ? 13 : 15} />
        {counts.workerCount > 0 && (
          <span className="sb-trigger-count" data-swarm-entry-count>{counts.workerCount}</span>
        )}
        <span className="sb-trigger-dot" data-swarm-entry-dot data-state={dotState} aria-hidden />
      </button>
      <span className="sb-tooltip" role="tooltip" data-swarm-entry-tooltip aria-hidden>
        <span className="sb-tooltip-title">{title}</span>
        <span className="sb-tooltip-meta">{statusDetail}</span>
      </span>
    </span>
  );

  return (
    <>
      {trigger}
      <LazySwarmBoardDialog
        open={boardOpen}
        onClose={() => setBoardOpen(false)}
        target={target}
        onBoardUpdate={handleBoardUpdate}
        onOpenMemberSession={onOpenMemberSession}
      />
    </>
  );
}
