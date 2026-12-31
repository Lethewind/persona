// Direction OKR section embedded in Task Workspace › Direction › Overview (#39544).
// Read-only board: lead-authored key-result judgments and metric trends, fetched from
// GET /api/v1/modules/task-workspace/okr/directions/{id}. Write controls, proposals,
// collection actions, the custom presentation renderer and history disclosure were
// retired with PR A; this component only displays the current direction board.
// Silently degrades to null if OKR record storage is unavailable.
import { useEffect, useId, useMemo, useRef, useState } from "react";
import { t } from "../../../i18n";
import { Button, IconButton } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Tabs, TabPanel, type TabItem } from "../../../ui/Tabs";
import {
  fetchDirectionOkrBoard,
  isOkrUnavailableError,
  type OkrBoard,
  type OkrCyclePhase,
  type OkrCycleStatus,
} from "../api";
import { OkrKeyResultList } from "./OkrKeyResultList";
import { OkrMetricCard } from "./OkrMetricCard";
import type { OkrTimeWindow } from "./okr-model";

export interface DirectionOkrSectionProps {
  directionId: string;
  directionLabel?: string;
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  "data-ui-placement"?: string;
}

function phaseStatusLabel(phase: OkrCyclePhase, status: OkrCycleStatus): string {
  if (status === "paused") return t("task-workspace.okr_status_paused");
  if (status === "completed") return t("task-workspace.okr_status_completed");
  if (status === "archived") return t("task-workspace.okr_status_archived");
  if (status === "draft") return t("task-workspace.okr_status_draft");
  switch (phase) {
    case "planning":
      return t("task-workspace.okr_phase_planning");
    case "review":
      return t("task-workspace.okr_phase_review");
    case "closed":
      return t("task-workspace.okr_phase_closed");
    default:
      return t("task-workspace.okr_phase_tracking");
  }
}

export function DirectionOkrSection(props: DirectionOkrSectionProps) {
  // Every identity-scoped value (board and selected KR/series) belongs to this instance.
  // Remounting on identity change clears it synchronously and makes in-flight response
  // guards fail.
  const identityKey = `${props.directionId}\u0000${props.manager ?? ""}\u0000${props.owner}`;
  return <DirectionOkrSectionInner key={identityKey} {...props} />;
}

function DirectionOkrSectionInner({
  directionId,
  manager,
  owner,
  refreshTick,
  "data-ui-placement": dataUiPlacement,
}: DirectionOkrSectionProps) {
  const [board, setBoard] = useState<OkrBoard | null>(null);
  const [loading, setLoading] = useState(true);
  const [unavailable, setUnavailable] = useState(false);
  const [loadError, setLoadError] = useState<unknown>(null);
  const [reloadNonce, setReloadNonce] = useState(0);

  const krTabsId = useId();
  const [selectedMetricId, setSelectedMetricId] = useState<string>("");
  const [timeWindow, setTimeWindow] = useState<OkrTimeWindow>("30d");
  const [nowMs, setNowMs] = useState<number>(() => Date.now());

  const aliveRef = useRef(true);
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
    };
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    setLoading(true);
    setLoadError(null);
    setNowMs(Date.now());

    fetchDirectionOkrBoard(directionId, { manager, owner, signal: ac.signal })
      .then((snapshot) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        setUnavailable(false);
        setBoard(snapshot);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || !aliveRef.current) return;
        if (isOkrUnavailableError(err)) {
          setUnavailable(true);
          setBoard(null);
        } else {
          setLoadError(err);
        }
        setLoading(false);
      });

    return () => ac.abort();
  }, [directionId, manager, owner, refreshTick, reloadNonce]);

  const reload = () => setReloadNonce((n) => n + 1);

  const activeMetricBoard = useMemo(() => {
    if (!board?.metrics.length) return null;
    if (selectedMetricId) {
      const match = board.metrics.find((m) => m.metric.id === selectedMetricId);
      if (match) return match;
    }
    return board.metrics[0] ?? null;
  }, [board, selectedMetricId]);

  const keyResults = board?.cycle?.key_results ?? [];
  const hasKeyResults = keyResults.length > 0;

  // Silent graceful degradation when host does not support OKR records or routes.
  if (unavailable) return null;

  // Quiet inline placeholder while initial read resolves (never loud or bulky).
  if (loading && !board) return null;

  // Transient error: compact inline retry bar rather than loud modal/card.
  if (!board && loadError) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-error-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_load_error")}</span>
        </div>
        <Button tone="quiet" size="sm" icon="retry" onClick={reload} testId="tw-okr-retry">
          {t("task-workspace.retry")}
        </Button>
      </section>
    );
  }

  if (!board) return null;

  // Direction-level UI visibility switch is OFF: honor it with a quiet read-only line.
  if (!board.controls.ui_visible) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-hidden-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 items-center gap-2 text-submeta text-ink-3">
          <Icon name="eyeOff" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_hidden_for_direction")}</span>
        </div>
      </section>
    );
  }

  const hasCycle = Boolean(board.cycle);

  // Lightweight single-line empty state when no cycle exists yet.
  if (!hasCycle) {
    return (
      <section
        className="tw-okr-empty-bar"
        data-ui-placement={dataUiPlacement}
        data-testid="tw-okr-empty-bar"
        aria-label={t("task-workspace.okr_section_heading")}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3">
          <Icon name="target" size={14} className="shrink-0" />
          <span className="truncate">{t("task-workspace.okr_empty_guidance")}</span>
        </div>
      </section>
    );
  }

  const metricCard = activeMetricBoard && (
    <OkrMetricCard
      metricBoard={activeMetricBoard}
      timeWindow={timeWindow}
      onSelectWindow={setTimeWindow}
      onRefresh={reload}
      nowMs={nowMs}
    />
  );

  return (
    <section
      className="tw-okr-section"
      data-ui-placement={dataUiPlacement}
      data-testid="tw-okr-section"
      aria-label={t("task-workspace.okr_section_heading")}
    >
      {/* Calm flat section header */}
      <div className="tw-okr-header">
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <div className="flex flex-wrap items-center gap-2">
            <h3 className="tw-overview-heading">
              {t("task-workspace.okr_section_heading")}
            </h3>
            {board.cycle && (
              <span className="tw-okr-pill" data-tone={board.cycle.cycle.status === "active" ? "accent" : "muted"}>
                {phaseStatusLabel(board.cycle.cycle.phase, board.cycle.cycle.status)}
              </span>
            )}
            {board.cycle && !board.controls.target_accepted && (
              <span className="tw-okr-pill" data-tone="attention" data-testid="tw-okr-target-unaccepted-badge">
                {t("task-workspace.okr_target_pending_acceptance")}
              </span>
            )}
          </div>
          {board.cycle && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5">
              <span
                className={
                  hasKeyResults
                    ? "whitespace-pre-wrap break-words text-card-title font-semibold text-ink"
                    : "truncate text-card-title font-semibold text-ink"
                }
                data-testid="tw-okr-cycle-title"
              >
                {board.cycle.cycle.title}
              </span>
              {board.cycle.cycle.objective && (
                <span
                  className={
                    hasKeyResults
                      ? "whitespace-pre-wrap break-words text-submeta text-ink-2"
                      : "truncate text-submeta text-ink-2"
                  }
                  data-testid="tw-okr-cycle-objective"
                >
                  {board.cycle.cycle.objective}
                </span>
              )}
            </div>
          )}
        </div>

        <div className="flex shrink-0 items-center gap-1">
          <IconButton
            icon="retry"
            size={28}
            iconSize={13}
            label={t("task-workspace.refresh")}
            testId="tw-okr-refresh"
            onClick={reload}
          />
        </div>
      </div>

      {/* Judgment-first key results when the cycle carries them; otherwise the metric-first legacy board. */}
      {hasKeyResults ? (
        <OkrKeyResultList
          keyResults={keyResults}
          metricBoards={board.metrics}
          timeWindow={timeWindow}
          onSelectWindow={setTimeWindow}
          onRefresh={reload}
          nowMs={nowMs}
        />
      ) : board.metrics.length > 1 && activeMetricBoard ? (
        <>
          <Tabs
            idBase={krTabsId}
            label={t("task-workspace.okr_kr_list_label")}
            value={activeMetricBoard.metric.id}
            onChange={setSelectedMetricId}
            data-testid="tw-okr-kr-strip"
            items={board.metrics.map((mb): TabItem<string> => ({
              id: mb.metric.id,
              label: mb.metric.title,
              testId: `tw-okr-kr-tab-${mb.metric.id}`,
            }))}
          />
          <TabPanel idBase={krTabsId} id={activeMetricBoard.metric.id}>
            {metricCard}
          </TabPanel>
        </>
      ) : metricCard}
    </section>
  );
}
