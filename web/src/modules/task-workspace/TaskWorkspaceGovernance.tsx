// Board-level Task Workspace governance & cockpit panels (#19908 P4-7).
// Progressive disclosure surfaces rendered inside the lazy `task-workspace` chunk:
// - Batch decision queue (GET /decisions/groups, POST /decisions/batch with strict ask fencing)
// - Bulk organize & auto-retitle preview/apply (POST /reorganize, POST /retitle)
// - Active write-scope conflicts (GET /write-conflicts)
// - Read-only merge train snapshot (GET /mergetrain)
import { useCallback, useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { credentialOwner, errorText } from "../../lib/api";
import { safeWebURL } from "../../lib/format";
import { Button, PageLoading, toast } from "../../ui/atoms";
import { Empty } from "../../ui/Empty";
import { CheckMark } from "../../ui/CheckMark";
import { Icon } from "../../ui/icons";
import { ListError } from "../../ui/ListError";
import { SearchField } from "../../ui/SearchField";
import { When } from "../../ui/When";
import { Segmented, Tag } from "../../views/assistant/parts";
import { settingsFieldClass } from "../../views/settings/SettingsParts";
import {
  fetchWorkspaceDecisionGroups,
  fetchWorkspaceMergeTrain,
  filterDecisionGroupsByTasks,
  filterMergeTrainByTasks,
  mergeTrainItemCount,
  reorganizeWorkspaceTasks,
  retitleWorkspaceTasks,
  submitWorkspaceDecisionBatch,
  WORKSPACE_DECISION_BATCH_LIMIT,
  type WorkspaceDecisionAnswer,
  type WorkspaceDecisionGroups,
  type WorkspaceDecisionReceipt,
  type WorkspaceFilterOption,
  type WorkspaceMergeTrainItem,
  type WorkspaceMergeTrainSnapshot,
  type WorkspacePendingDecision,
  type WorkspaceReorganizeResult,
  type WorkspaceRetitleResult,
  type WorkspaceWriteConflict,
} from "./api";
import { useTaskTitleHydration } from "./useTaskTitleHydration";

export interface WorkspaceTaskOption {
  id: string;
  title: string;
  directionLabel?: string;
  parentTitle?: string;
}

function safeExternalUrl(raw?: string): string | undefined {
  return safeWebURL(raw) ?? undefined;
}

function causeKindLabel(kind: string): string {
  switch (kind) {
    case "shared_blocker":
      return t("task-workspace.decision_cause_shared_blocker");
    case "shared_pr":
      return t("task-workspace.decision_cause_shared_pr");
    case "shared_parent":
      return t("task-workspace.decision_cause_shared_parent");
    case "shared_cause":
      return t("task-workspace.decision_cause_shared_cause");
    case "singleton":
      return t("task-workspace.decision_cause_singleton");
    default:
      return kind;
  }
}

function conflictLayerLabel(layer: string): string {
  switch (layer) {
    case "static":
      return t("task-workspace.conflict_layer_static");
    case "runtime":
      return t("task-workspace.conflict_layer_runtime");
    case "both":
      return t("task-workspace.conflict_layer_both");
    default:
      return layer;
  }
}

function conflictActionLabel(action: string): string {
  switch (action) {
    case "serialize":
      return t("task-workspace.conflict_action_serialize");
    case "warn_overridden":
      return t("task-workspace.conflict_action_warn_overridden");
    default:
      return action;
  }
}

function mergeTrainStateLabel(state: string): string {
  switch (state) {
    case "active":
      return t("task-workspace.mergetrain_state_active");
    case "queued":
      return t("task-workspace.mergetrain_state_queued");
    case "awaiting_approval":
      return t("task-workspace.mergetrain_state_awaiting_approval");
    default:
      return state;
  }
}

function mergeTrainStateTone(state: string): "green" | "orange" | "ai" | "muted" {
  switch (state) {
    case "active":
      return "green";
    case "awaiting_approval":
      return "orange";
    case "queued":
      return "ai";
    default:
      return "muted";
  }
}

function mergeTrainPolicyLabel(policy: string): string {
  switch (policy) {
    case "human_review_required":
      return t("task-workspace.mergetrain_policy_human_review");
    case "auto_merge":
      return t("task-workspace.mergetrain_policy_auto_merge");
    default:
      return policy;
  }
}

// ── 1. Batch Decision Queue Panel ────────────────────────────

// A batch has no place to review a per-task permission. Keep those decisions on their task cards.
function canBatchDecision(item: WorkspacePendingDecision): boolean {
  return !item.ask.options?.some((option) => option.execution_permission);
}

export function WorkspaceDecisionsPanel({
  manager,
  owner,
  canWrite,
  refreshTick,
  scopedTaskIds,
  resolveTitle,
  onSelectTask,
  onMutated,
  onCountChange,
}: {
  manager?: string;
  owner: string;
  canWrite: boolean;
  refreshTick: number;
  scopedTaskIds?: ReadonlySet<string> | null;
  resolveTitle: (id: string) => string;
  onSelectTask: (id: string, manager?: string) => void;
  onMutated: () => void;
  onCountChange?: (count: number) => void;
}) {
  const [data, setData] = useState<WorkspaceDecisionGroups | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const [reloadTick, setReloadTick] = useState(0);

  const [selectedIds, setSelectedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [batchOption, setBatchOption] = useState("");
  const [batchReply, setBatchReply] = useState("");
  const [submitting, setSubmitting] = useState(false);
  const [submitError, setSubmitError] = useState<string | null>(null);
  const [receipt, setReceipt] = useState<WorkspaceDecisionReceipt | null>(null);

  useEffect(() => {
    setSelectedIds(new Set());
    setBatchOption("");
    setBatchReply("");
    setSubmitError(null);
    setReceipt(null);
  }, [owner, manager]);

  useEffect(() => {
    const ac = new AbortController();
    setLoading((prev) => prev || !data);
    setError(null);
    fetchWorkspaceDecisionGroups({ manager, signal: ac.signal, owner })
      .then((next) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setData(next);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setError(err);
        setLoading(false);
      });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [owner, manager, refreshTick, reloadTick]);

  const scopedData = useMemo(
    () => (data ? filterDecisionGroupsByTasks(data, scopedTaskIds) : null),
    [data, scopedTaskIds],
  );

  useEffect(() => {
    if (!scopedData) return;
    onCountChange?.(scopedData.total_pending);
    const liveIds = new Set(scopedData.groups.flatMap((g) => g.items.filter(canBatchDecision).map((item) => item.task_id)));
    setSelectedIds((prev) => {
      const kept = new Set([...prev].filter((id) => liveIds.has(id)));
      return kept.size === prev.size ? prev : kept;
    });
  }, [scopedData, onCountChange]);

  const allItems = useMemo(() => {
    const map = new Map<string, WorkspacePendingDecision>();
    for (const g of scopedData?.groups ?? []) {
      for (const item of g.items) {
        if (!map.has(item.task_id)) map.set(item.task_id, item);
      }
    }
    return map;
  }, [scopedData]);

  const itemIds = useMemo(() => [...allItems.keys()], [allItems]);
  const { resolveTaskTitle } = useTaskTitleHydration({ taskIds: itemIds, manager, owner });

  const displayTitle = useCallback(
    (id: string) => {
      const fromParent = resolveTitle(id);
      if (fromParent && fromParent !== id) return fromParent;
      return resolveTaskTitle(id, id);
    },
    [resolveTitle, resolveTaskTitle],
  );

  const selectedItems = useMemo(
    () => [...selectedIds].map((id) => allItems.get(id)).filter((x): x is WorkspacePendingDecision => x !== undefined && canBatchDecision(x)),
    [selectedIds, allItems],
  );

  const sharedOptions = useMemo(() => {
    if (selectedItems.length === 0) return [];
    const first = selectedItems[0]?.ask.options?.map((o) => o.label).filter(Boolean) ?? [];
    if (first.length === 0) return [];
    return first.filter((label) =>
      selectedItems.every((item) => (item.ask.options ?? []).some((opt) => opt.label === label)),
    );
  }, [selectedItems]);

  const toggleItem = (taskId: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(taskId)) next.delete(taskId);
      else next.add(taskId);
      return next;
    });
    setSubmitError(null);
  };

  const toggleGroup = (ids: readonly string[]) => {
    setSelectedIds((prev) => {
      const allSelected = ids.every((id) => prev.has(id));
      const next = new Set(prev);
      for (const id of ids) {
        if (allSelected) next.delete(id);
        else next.add(id);
      }
      return next;
    });
    setSubmitError(null);
  };

  const submitAnswers = async (answers: WorkspaceDecisionAnswer[]) => {
    if (!canWrite || submitting || answers.length === 0) return;
    if (answers.length > WORKSPACE_DECISION_BATCH_LIMIT) {
      setSubmitError(t("task-workspace.decisions_batch_limit", { limit: WORKSPACE_DECISION_BATCH_LIMIT }));
      return;
    }
    setSubmitting(true);
    setSubmitError(null);
    try {
      const res = await submitWorkspaceDecisionBatch({ items: answers }, { manager, owner });
      if (credentialOwner() !== owner) return;
      setReceipt(res);
      setBatchOption("");
      setBatchReply("");
      if (res.failed === 0) {
        toast(t("task-workspace.decisions_batch_all_ok", { count: res.succeeded }), "ok");
      } else {
        toast(
          t("task-workspace.decisions_batch_partial", { succeeded: res.succeeded, failed: res.failed }),
          "error",
        );
      }
      setReloadTick((n) => n + 1);
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setSubmitError(errorText(err));
    } finally {
      setSubmitting(false);
    }
  };

  const handleSubmitBatch = () => {
    const trimmedReply = batchReply.trim();
    const chosenOption = batchOption.trim();
    if (!chosenOption && !trimmedReply) {
      setSubmitError(t("task-workspace.decisions_answer_required"));
      return;
    }
    const answers: WorkspaceDecisionAnswer[] = selectedItems.map((item) => ({
      task_id: item.task_id,
      expected_ask_id: item.ask_id,
      expected_asked_at: item.asked_at,
      ...(chosenOption ? { option: chosenOption } : {}),
      ...(trimmedReply ? { reply: trimmedReply } : {}),
    }));
    void submitAnswers(answers);
  };

  const handleQuickOption = (item: WorkspacePendingDecision, optionLabel: string) => {
    void submitAnswers([
      {
        task_id: item.task_id,
        expected_ask_id: item.ask_id,
        expected_asked_at: item.asked_at,
        option: optionLabel,
      },
    ]);
  };

  const handleRefresh = () => {
    setSubmitError(null);
    setReloadTick((n) => n + 1);
  };

  return (
    <div className="flex flex-col gap-3" data-testid="tw-decisions-panel">
      <div className="tw-panel-header">
        <div className="min-w-0">
          <h2 className="text-card-title font-semibold text-ink">{t("task-workspace.decisions_title")}</h2>
          <p className="text-submeta text-ink-3">{t("task-workspace.decisions_subtitle")}</p>
        </div>
        <Button tone="quiet" size="sm" icon="retry" testId="tw-decisions-refresh" onClick={handleRefresh}>
          {t("task-workspace.refresh")}
        </Button>
      </div>

      {receipt && (
        <section
          className="tw-receipt"
          data-tone={receipt.failed > 0 ? "attention" : "green"}
          data-testid="tw-decisions-receipt"
          aria-live="polite"
        >
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-meta font-semibold text-ink">
              {t("task-workspace.decisions_receipt_summary", {
                succeeded: receipt.succeeded,
                failed: receipt.failed,
              })}
            </span>
            <div className="flex items-center gap-1.5">
              {receipt.failed > 0 && (
                <Button tone="secondary" size="sm" icon="retry" testId="tw-decisions-recheck" onClick={handleRefresh}>
                  {t("task-workspace.decisions_recheck")}
                </Button>
              )}
              <Button tone="quiet" size="sm" onClick={() => setReceipt(null)}>
                {t("task-workspace.dismiss")}
              </Button>
            </div>
          </div>
          <ul className="mt-2 flex flex-col gap-1.5">
            {receipt.results.map((r, idx) => {
              const isStale = !r.ok && r.error?.code === "ask_stale";
              const isInDoubt = !r.ok && r.error?.code === "send_in_doubt";
              return (
                <li
                  key={`${r.task_id}-${idx}`}
                  className="tw-receipt-row"
                  data-testid="tw-decision-receipt-item"
                  data-task-id={r.task_id}
                  data-ok={r.ok ? "true" : "false"}
                  data-error-code={r.error?.code || ""}
                >
                  <div className="flex flex-wrap items-center gap-1.5">
                    <button
                      type="button"
                      className="tw-inline-link"
                      onClick={() => onSelectTask(r.task_id, manager)}
                    >
                      {displayTitle(r.task_id)}
                    </button>
                    {r.ok ? (
                      <span className="tw-chip" data-tone="green">
                        {t("task-workspace.decisions_result_ok")}
                      </span>
                    ) : isStale ? (
                      <span className="tw-chip" data-tone="attention">
                        {t("task-workspace.decisions_result_stale")}
                      </span>
                    ) : isInDoubt ? (
                      <span className="tw-chip" data-tone="orange">
                        {t("task-workspace.decisions_result_in_doubt")}
                      </span>
                    ) : (
                      <span className="tw-chip" data-tone="danger">
                        {t("task-workspace.decisions_result_failed")}
                      </span>
                    )}
                  </div>
                  {!r.ok && r.error?.message && (
                    <p className="text-submeta text-ink-2 [overflow-wrap:anywhere]">{r.error.message}</p>
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      )}

      {submitError && (
        <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-decisions-error">
          {submitError}
        </p>
      )}

      {canWrite && selectedItems.length > 0 && (
        <div className="tw-panel-card flex flex-col gap-2.5" data-testid="tw-decisions-batch-bar">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span className="text-meta font-medium text-ink tabular-nums">
              {t("task-workspace.decisions_selected_count", { count: selectedItems.length })}
            </span>
            <Button tone="quiet" size="sm" onClick={() => setSelectedIds(new Set())}>
              {t("task-workspace.clear_selection")}
            </Button>
          </div>

          {sharedOptions.length > 0 && (
            <div className="flex flex-wrap items-center gap-1.5">
              <span className="text-submeta text-ink-3">{t("task-workspace.decisions_shared_options")}</span>
              {sharedOptions.map((opt) => (
                <button
                  key={opt}
                  type="button"
                  aria-pressed={batchOption === opt}
                  data-testid="tw-batch-option-chip"
                  onClick={() => setBatchOption((cur) => (cur === opt ? "" : opt))}
                  className="tw-choice-pill"
                >
                  {opt}
                </button>
              ))}
            </div>
          )}

          <div className="flex flex-wrap items-center gap-2">
            <input
              type="text"
              value={batchReply}
              onChange={(e) => {
                setBatchReply(e.target.value);
                setSubmitError(null);
              }}
              placeholder={t("task-workspace.decisions_reply_placeholder")}
              aria-label={t("task-workspace.decisions_reply_placeholder")}
              data-testid="tw-decisions-batch-reply"
              className={`${settingsFieldClass} flex-1`}
            />
            <Button
              tone="primary"
              size="sm"
              busy={submitting}
              testId="tw-decisions-submit-batch"
              onClick={handleSubmitBatch}
            >
              {t("task-workspace.decisions_submit_batch", { count: selectedItems.length })}
            </Button>
          </div>
        </div>
      )}

      {loading && !data ? (
        <PageLoading className="h-32" />
      ) : error ? (
        <ListError text={t("task-workspace.decisions_load_error")} original={errorText(error)} onRetry={handleRefresh} />
      ) : !scopedData || scopedData.groups.length === 0 ? (
        <div className="tw-panel-card" data-testid="tw-decisions-empty">
          <Empty icon="check" title={t("task-workspace.decisions_empty_title")} detail={t("task-workspace.decisions_empty_body")} />
        </div>
      ) : (
        <div className="flex flex-col gap-2.5">
          {scopedData.groups.map((group) => {
            const groupIds = group.items.filter(canBatchDecision).map((item) => item.task_id);
            const allGroupSelected = groupIds.length > 0 && groupIds.every((id) => selectedIds.has(id));
            const safeUrl = safeExternalUrl(group.url);
            return (
              <section
                key={group.key}
                className="tw-bucket"
                data-tone="attention"
                data-testid="tw-decision-group"
                data-cause-kind={group.cause_kind}
              >
                <header className="flex flex-wrap items-center justify-between gap-2 px-3 py-2.5">
                  <div className="flex min-w-0 flex-1 flex-wrap items-center gap-1.5">
                    <span className="tw-chip" data-tone="attention">
                      {causeKindLabel(group.cause_kind)}
                    </span>
                    <span className="min-w-0 truncate text-meta font-semibold text-ink" title={group.label}>
                      {group.label}
                    </span>
                    <span className="text-submeta text-ink-3 tabular-nums">{group.count}</span>
                    {safeUrl && (
                      <a
                        href={safeUrl}
                        target="_blank"
                        rel="noopener noreferrer"
                        className="tw-inline-link text-submeta"
                      >
                        <Icon name="external" size={11} />
                        <span>{t("task-workspace.open_link")}</span>
                      </a>
                    )}
                  </div>
                  {canWrite && groupIds.length > 0 && (
                    <Button
                      tone="quiet"
                      size="sm"
                      testId={`tw-decision-select-group-${group.key}`}
                      onClick={() => toggleGroup(groupIds)}
                    >
                      {allGroupSelected
                        ? t("task-workspace.deselect_group")
                        : t("task-workspace.select_group")}
                    </Button>
                  )}
                </header>

                <div className="divide-y divide-line border-t border-line">
                  {group.items.map((item) => {
                    const checked = selectedIds.has(item.task_id);
                    const promptText =
                      item.ask.question?.trim() || item.ask.verdict?.trim() || item.ask.summary?.trim() || "";
                    const options = item.ask.options ?? [];
                    const batchable = canBatchDecision(item);
                    return (
                      <div
                        key={`${item.task_id}-${item.ask_id}`}
                        className="flex flex-col gap-2 px-3 py-2.5"
                        data-testid="tw-decision-item"
                        data-task-id={item.task_id}
                      >
                        <div className="flex items-start gap-2">
                          {canWrite && batchable && (
                            <label className="touch-hit mt-1 flex shrink-0 cursor-pointer">
                              <input
                                type="checkbox"
                                checked={checked}
                                onChange={() => toggleItem(item.task_id)}
                                aria-label={t("task-workspace.decisions_select_item", {
                                  title: displayTitle(item.task_id),
                                })}
                                data-testid={`tw-decision-check-${item.task_id}`}
                                className="tw-check-input sr-only"
                              />
                              <CheckMark on={checked} className="tw-check-mark" />
                            </label>
                          )}
                          <div className="flex min-w-0 flex-1 flex-col gap-1">
                            <div className="flex flex-wrap items-baseline justify-between gap-2">
                              <button
                                type="button"
                                className="tw-inline-link truncate text-left text-meta font-medium"
                                onClick={() => onSelectTask(item.task_id, manager)}
                              >
                                {displayTitle(item.task_id)}
                              </button>
                              {item.asked_at && <When at={item.asked_at} className="shrink-0 text-submeta text-ink-3" />}
                            </div>
                            {promptText && (
                              <p className="text-tree-row text-ink-2 [overflow-wrap:anywhere]">{promptText}</p>
                            )}
                            {item.ask.summary && item.ask.summary !== promptText && (
                              <p className="text-submeta text-ink-3 [overflow-wrap:anywhere]">{item.ask.summary}</p>
                            )}
                            {canWrite && !batchable && (
                              <Button tone="secondary" size="sm" className="self-start" onClick={() => onSelectTask(item.task_id, manager)}>
                                {t("assistant-decisionrow.execution_review")}
                              </Button>
                            )}
                            {canWrite && batchable && options.length > 0 && (
                              <div className="mt-0.5 flex flex-wrap gap-1.5">
                                {options.map((opt) => {
                                  const isRec = Boolean(item.ask.recommend && item.ask.recommend === opt.label);
                                  return (
                                    <Button
                                      key={opt.id || opt.label}
                                      tone={isRec ? "primary" : "secondary"}
                                      size="sm"
                                      disabled={submitting}
                                      testId={`tw-decision-quick-${item.task_id}-${opt.label}`}
                                      onClick={() => handleQuickOption(item, opt.label)}
                                    >
                                      {opt.label}
                                    </Button>
                                  );
                                })}
                              </div>
                            )}
                          </div>
                        </div>
                      </div>
                    );
                  })}
                </div>
              </section>
            );
          })}
        </div>
      )}
    </div>
  );
}

// ── 2. Bulk Reorganize & Retitle Panel ───────────────────────

type FieldMode = "keep" | "set" | "clear";

export function WorkspaceMaintenancePanel({
  manager,
  owner,
  canWrite,
  taskOptions,
  directionOptions,
  onSelectTask,
  onMutated,
}: {
  manager?: string;
  owner: string;
  canWrite: boolean;
  taskOptions: readonly WorkspaceTaskOption[];
  directionOptions: readonly WorkspaceFilterOption[];
  onSelectTask: (id: string, manager?: string) => void;
  onMutated: () => void;
}) {
  const [subTab, setSubTab] = useState<"reorganize" | "retitle">("reorganize");

  // Reorganize state
  const [search, setSearch] = useState("");
  const [selectedIds, setSelectedIds] = useState<ReadonlySet<string>>(() => new Set());
  const [parentMode, setParentMode] = useState<FieldMode>("keep");
  const [parentTarget, setParentTarget] = useState("");
  const [directionMode, setDirectionMode] = useState<FieldMode>("keep");
  const [directionTarget, setDirectionTarget] = useState("");
  const [includeChildren, setIncludeChildren] = useState(false);
  const [transferSupervision, setTransferSupervision] = useState(false);
  const [reorgBusy, setReorgBusy] = useState(false);
  const [reorgError, setReorgError] = useState<string | null>(null);
  const [reorgResult, setReorgResult] = useState<WorkspaceReorganizeResult | null>(null);

  // Retitle state
  const [retitleBusy, setRetitleBusy] = useState(false);
  const [retitleError, setRetitleError] = useState<string | null>(null);
  const [retitlePreview, setRetitlePreview] = useState<WorkspaceRetitleResult | null>(null);
  const [retitleApplied, setRetitleApplied] = useState<WorkspaceRetitleResult | null>(null);

  useEffect(() => {
    setSelectedIds(new Set());
    setParentMode("keep");
    setParentTarget("");
    setDirectionMode("keep");
    setDirectionTarget("");
    setReorgError(null);
    setReorgResult(null);
    setRetitleError(null);
    setRetitlePreview(null);
    setRetitleApplied(null);
  }, [owner, manager]);

  const filteredTasks = useMemo(() => {
    const q = search.trim().toLowerCase();
    if (!q) return taskOptions;
    return taskOptions.filter(
      (item) =>
        item.title.toLowerCase().includes(q) ||
        item.id.toLowerCase().includes(q) ||
        (item.directionLabel?.toLowerCase().includes(q) ?? false),
    );
  }, [taskOptions, search]);

  const parentCandidates = useMemo(
    () => taskOptions.filter((opt) => !selectedIds.has(opt.id)),
    [taskOptions, selectedIds],
  );

  const toggleTask = (id: string) => {
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (next.has(id)) next.delete(id);
      else next.add(id);
      return next;
    });
    setReorgError(null);
  };

  const canApplyReorg = useMemo(() => {
    if (!canWrite || selectedIds.size === 0) return false;
    const hasParentChange = parentMode === "clear" || (parentMode === "set" && Boolean(parentTarget.trim()));
    const hasDirChange = directionMode === "clear" || (directionMode === "set" && Boolean(directionTarget.trim()));
    return hasParentChange || hasDirChange;
  }, [canWrite, selectedIds.size, parentMode, parentTarget, directionMode, directionTarget]);

  const handleApplyReorganize = async () => {
    if (!canApplyReorg || reorgBusy) return;
    if (parentMode === "set" && selectedIds.has(parentTarget.trim())) {
      setReorgError(t("task-workspace.reorganize_self_parent_error"));
      return;
    }
    setReorgBusy(true);
    setReorgError(null);
    try {
      const res = await reorganizeWorkspaceTasks(
        {
          ids: [...selectedIds],
          ...(parentMode === "clear" ? { part_of: "" } : parentMode === "set" ? { part_of: parentTarget.trim() } : {}),
          ...(directionMode === "clear"
            ? { direction_id: "" }
            : directionMode === "set"
              ? { direction_id: directionTarget.trim() }
              : {}),
          include_children: includeChildren,
          transfer_supervision: transferSupervision,
        },
        { manager, owner },
      );
      if (credentialOwner() !== owner) return;
      setReorgResult(res);
      setSelectedIds(new Set());
      toast(t("task-workspace.reorganize_applied", { count: res.updated.length }), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setReorgError(errorText(err));
    } finally {
      setReorgBusy(false);
    }
  };

  const handlePreviewRetitle = async () => {
    if (!canWrite || retitleBusy) return;
    setRetitleBusy(true);
    setRetitleError(null);
    setRetitleApplied(null);
    try {
      const res = await retitleWorkspaceTasks(true, { manager, owner });
      if (credentialOwner() !== owner) return;
      setRetitlePreview(res);
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setRetitleError(errorText(err));
    } finally {
      setRetitleBusy(false);
    }
  };

  const handleApplyRetitle = async () => {
    if (!canWrite || retitleBusy) return;
    setRetitleBusy(true);
    setRetitleError(null);
    try {
      const res = await retitleWorkspaceTasks(false, { manager, owner });
      if (credentialOwner() !== owner) return;
      setRetitlePreview(null);
      setRetitleApplied(res);
      toast(t("task-workspace.retitle_applied", { count: res.todos.length }), "ok");
      onMutated();
    } catch (err) {
      if (credentialOwner() !== owner) return;
      setRetitleError(errorText(err));
    } finally {
      setRetitleBusy(false);
    }
  };

  return (
    <div className="flex flex-col gap-3" data-testid="tw-maintenance-panel">
      <div className="tw-panel-header">
        <div className="min-w-0">
          <h2 className="text-card-title font-semibold text-ink">{t("task-workspace.maintenance_title")}</h2>
          <p className="text-submeta text-ink-3">{t("task-workspace.maintenance_subtitle")}</p>
        </div>
        <Segmented
          compact
          label={t("task-workspace.maintenance_title")}
          value={subTab}
          onChange={setSubTab}
          options={[
            { v: "reorganize", label: t("task-workspace.reorganize_tab"), testId: "tw-maint-tab-reorganize" },
            { v: "retitle", label: t("task-workspace.retitle_tab"), testId: "tw-maint-tab-retitle" },
          ]}
        />
      </div>

      {subTab === "reorganize" ? (
        <div className="flex flex-col gap-3" data-testid="tw-reorganize-section">
          {reorgError && (
            <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-reorganize-error">
              {reorgError}
            </p>
          )}

          {reorgResult && (
            <section className="tw-receipt" data-tone="green" data-testid="tw-reorganize-receipt">
              <div className="flex items-center justify-between gap-2">
                <span className="text-meta font-semibold text-ink">
                  {t("task-workspace.reorganize_receipt_summary", { count: reorgResult.updated.length })}
                </span>
                <Button tone="quiet" size="sm" onClick={() => setReorgResult(null)}>
                  {t("task-workspace.dismiss")}
                </Button>
              </div>
              {reorgResult.transferred_ids && reorgResult.transferred_ids.length > 0 && (
                <p className="mt-1 text-submeta text-ink-2">
                  {t("task-workspace.reorganize_transferred", { count: reorgResult.transferred_ids.length })}
                </p>
              )}
              <div className="mt-2 flex flex-wrap gap-1.5">
                {reorgResult.updated.map((item) => (
                  <button
                    key={item.id}
                    type="button"
                    className="tw-context-link"
                    onClick={() => onSelectTask(item.id, manager)}
                  >
                    <span className="truncate tw-max-link-sm">{item.title || item.id}</span>
                  </button>
                ))}
              </div>
            </section>
          )}

          <div className="tw-panel-card flex flex-col gap-2">
            <div className="flex flex-wrap items-center justify-between gap-2">
              <span className="text-meta font-medium text-ink">
                {t("task-workspace.reorganize_pick_tasks", { count: selectedIds.size })}
              </span>
              <div className="flex items-center gap-1.5">
                <Button
                  tone="quiet"
                  size="sm"
                  onClick={() => setSelectedIds(new Set(filteredTasks.map((item) => item.id)))}
                >
                  {t("task-workspace.select_all")}
                </Button>
                {selectedIds.size > 0 && (
                  <Button tone="quiet" size="sm" onClick={() => setSelectedIds(new Set())}>
                    {t("task-workspace.clear_selection")}
                  </Button>
                )}
              </div>
            </div>

            <SearchField
              tone="inset"
              size="sm"
              value={search}
              onChange={setSearch}
              placeholder={t("task-workspace.reorganize_search_placeholder")}
            />

            <div className="tw-picker-list divide-y divide-line">
              {filteredTasks.length === 0 ? (
                <p className="px-3 py-4 text-center text-submeta text-ink-3">
                  {t("task-workspace.empty_filtered_title")}
                </p>
              ) : (
                filteredTasks.map((opt) => {
                  const checked = selectedIds.has(opt.id);
                  return (
                    <label
                      key={opt.id}
                      className="flex cursor-pointer items-center gap-2 px-2.5 py-2 text-tree-row hover:bg-hover"
                    >
                      <input
                        type="checkbox"
                        checked={checked}
                        onChange={() => toggleTask(opt.id)}
                        data-testid={`tw-reorg-check-${opt.id}`}
                        className="tw-check-input sr-only"
                      />
                      <CheckMark on={checked} className="tw-check-mark shrink-0" />
                      <span className="min-w-0 flex-1 truncate text-ink" title={opt.title}>
                        {opt.title}
                      </span>
                      {opt.directionLabel && (
                        <Tag className="tw-tag-fit">
                          <span className="truncate">{opt.directionLabel}</span>
                        </Tag>
                      )}
                    </label>
                  );
                })
              )}
            </div>
          </div>

          <div className="tw-panel-card flex flex-col gap-2.5">
            <div className="flex flex-col gap-1.5">
              <label className="text-submeta font-medium text-ink-2">
                {t("task-workspace.reorganize_parent_label")}
              </label>
              <div className="flex flex-wrap items-center gap-2">
                <select
                  aria-label={t("task-workspace.reorganize_parent_mode")}
                  data-testid="tw-reorg-parent-mode"
                  value={parentMode}
                  onChange={(e) => setParentMode(e.target.value as FieldMode)}
                  className={settingsFieldClass}
                >
                  <option value="keep">{t("task-workspace.field_keep")}</option>
                  <option value="set">{t("task-workspace.field_set")}</option>
                  <option value="clear">{t("task-workspace.field_clear")}</option>
                </select>
                {parentMode === "set" && (
                  <select
                    aria-label={t("task-workspace.reorganize_parent_target")}
                    data-testid="tw-reorg-parent-target"
                    value={parentTarget}
                    onChange={(e) => setParentTarget(e.target.value)}
                    className={`${settingsFieldClass} flex-1`}
                  >
                    <option value="">{t("task-workspace.choose_parent_placeholder")}</option>
                    {parentCandidates.map((opt) => (
                      <option key={opt.id} value={opt.id}>
                        {opt.title}
                      </option>
                    ))}
                  </select>
                )}
              </div>
            </div>

            <div className="flex flex-col gap-1.5">
              <label className="text-submeta font-medium text-ink-2">
                {t("task-workspace.reorganize_direction_label")}
              </label>
              <div className="flex flex-wrap items-center gap-2">
                <select
                  aria-label={t("task-workspace.reorganize_direction_mode")}
                  data-testid="tw-reorg-direction-mode"
                  value={directionMode}
                  onChange={(e) => setDirectionMode(e.target.value as FieldMode)}
                  className={settingsFieldClass}
                >
                  <option value="keep">{t("task-workspace.field_keep")}</option>
                  <option value="set">{t("task-workspace.field_set")}</option>
                  <option value="clear">{t("task-workspace.field_clear")}</option>
                </select>
                {directionMode === "set" && (
                  <select
                    aria-label={t("task-workspace.reorganize_direction_target")}
                    data-testid="tw-reorg-direction-target"
                    value={directionTarget}
                    onChange={(e) => setDirectionTarget(e.target.value)}
                    className={`${settingsFieldClass} flex-1`}
                  >
                    <option value="">{t("task-workspace.choose_direction_placeholder")}</option>
                    {directionOptions.map((opt) => (
                      <option key={opt.id} value={opt.id}>
                        {opt.label}
                      </option>
                    ))}
                  </select>
                )}
              </div>
            </div>

            <div className="flex flex-wrap items-center gap-4 pt-1 text-submeta text-ink-2">
              <label className="flex cursor-pointer items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={includeChildren}
                  onChange={(e) => setIncludeChildren(e.target.checked)}
                  data-testid="tw-reorg-include-children"
                  className="tw-check-input sr-only"
                />
                <CheckMark on={includeChildren} className="tw-check-mark" />
                <span>{t("task-workspace.reorganize_include_children")}</span>
              </label>
              <label className="flex cursor-pointer items-center gap-1.5">
                <input
                  type="checkbox"
                  checked={transferSupervision}
                  onChange={(e) => setTransferSupervision(e.target.checked)}
                  data-testid="tw-reorg-transfer-supervision"
                  className="tw-check-input sr-only"
                />
                <CheckMark on={transferSupervision} className="tw-check-mark" />
                <span>{t("task-workspace.reorganize_transfer_supervision")}</span>
              </label>
            </div>

            <div className="flex flex-wrap items-center justify-end gap-2 border-t border-line pt-2.5">
              <Button
                tone="primary"
                size="sm"
                disabled={!canApplyReorg}
                busy={reorgBusy}
                testId="tw-reorg-apply"
                onClick={handleApplyReorganize}
              >
                {t("task-workspace.reorganize_apply", { count: selectedIds.size })}
              </Button>
            </div>
          </div>
        </div>
      ) : (
        <div className="flex flex-col gap-3" data-testid="tw-retitle-section">
          <div className="tw-panel-card flex flex-col gap-2.5">
            <p className="text-tree-row text-ink-2">{t("task-workspace.retitle_description")}</p>
            <div className="flex flex-wrap items-center gap-2">
              <Button
                tone="secondary"
                size="sm"
                icon="sparkles"
                disabled={!canWrite}
                busy={retitleBusy && !retitlePreview}
                testId="tw-retitle-preview-btn"
                onClick={handlePreviewRetitle}
              >
                {t("task-workspace.retitle_preview")}
              </Button>
              {retitlePreview && retitlePreview.todos.length > 0 && (
                <>
                  <Button
                    tone="primary"
                    size="sm"
                    busy={retitleBusy}
                    testId="tw-retitle-apply-btn"
                    onClick={handleApplyRetitle}
                  >
                    {t("task-workspace.retitle_confirm_apply", { count: retitlePreview.todos.length })}
                  </Button>
                  <Button tone="quiet" size="sm" onClick={() => setRetitlePreview(null)}>
                    {t("task-workspace.cancel")}
                  </Button>
                </>
              )}
            </div>
          </div>

          {retitleError && (
            <p role="alert" className="tw-alert-banner" data-tone="danger" data-testid="tw-retitle-error">
              {retitleError}
            </p>
          )}

          {retitlePreview && (
            <section className="tw-panel-card flex flex-col gap-2" data-testid="tw-retitle-preview-list">
              <div className="flex items-center justify-between gap-2">
                <span className="text-meta font-semibold text-ink">
                  {t("task-workspace.retitle_preview_heading", { count: retitlePreview.todos.length })}
                </span>
                <span className="tw-chip" data-tone="ai">
                  {t("task-workspace.dry_run_badge")}
                </span>
              </div>
              {retitlePreview.todos.length === 0 ? (
                <p className="text-submeta text-ink-3">{t("task-workspace.retitle_nothing_to_change")}</p>
              ) : (
                <ul className="flex flex-col divide-y divide-line">
                  {retitlePreview.todos.map((item) => (
                    <li key={item.id} className="flex flex-col gap-1 py-2">
                      <span className="text-submeta text-ink-3 line-through [overflow-wrap:anywhere]">
                        {item.old_title}
                      </span>
                      <button
                        type="button"
                        className="tw-inline-link text-left text-meta font-medium [overflow-wrap:anywhere]"
                        onClick={() => onSelectTask(item.id, manager)}
                      >
                        {item.new_title}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </section>
          )}

          {retitleApplied && (
            <section className="tw-receipt" data-tone="green" data-testid="tw-retitle-receipt">
              <div className="flex items-center justify-between gap-2">
                <span className="text-meta font-semibold text-ink">
                  {t("task-workspace.retitle_applied", { count: retitleApplied.todos.length })}
                </span>
                <Button tone="quiet" size="sm" onClick={() => setRetitleApplied(null)}>
                  {t("task-workspace.dismiss")}
                </Button>
              </div>
              {retitleApplied.todos.length > 0 && (
                <ul className="mt-2 flex flex-col gap-1">
                  {retitleApplied.todos.map((item) => (
                    <li key={item.id} className="text-submeta text-ink-2">
                      <button
                        type="button"
                        className="tw-inline-link"
                        onClick={() => onSelectTask(item.id, manager)}
                      >
                        {item.new_title}
                      </button>
                    </li>
                  ))}
                </ul>
              )}
            </section>
          )}
        </div>
      )}
    </div>
  );
}

// ── 3. Write-Scope Conflicts Panel ───────────────────────────

export function WorkspaceConflictsPanel({
  manager,
  owner,
  conflicts,
  loading,
  error,
  resolveTitle,
  onSelectTask,
  onRefresh,
}: {
  manager?: string;
  owner: string;
  conflicts: readonly WorkspaceWriteConflict[];
  loading: boolean;
  error: unknown;
  resolveTitle: (id: string) => string;
  onSelectTask: (id: string, manager?: string) => void;
  onRefresh: () => void;
}) {
  const conflictTaskIds = useMemo(
    () => conflicts.flatMap((c) => [c.task_a, c.task_b]),
    [conflicts],
  );
  const { resolveTaskTitle } = useTaskTitleHydration({ taskIds: conflictTaskIds, manager, owner });

  const displayTitle = useCallback(
    (id: string) => {
      const fromParent = resolveTitle(id);
      if (fromParent && fromParent !== id) return fromParent;
      return resolveTaskTitle(id, id);
    },
    [resolveTitle, resolveTaskTitle],
  );

  return (
    <div className="flex flex-col gap-3" data-testid="tw-conflicts-panel">
      <div className="tw-panel-header">
        <div className="min-w-0">
          <h2 className="text-card-title font-semibold text-ink">{t("task-workspace.conflicts_title")}</h2>
          <p className="text-submeta text-ink-3">{t("task-workspace.conflicts_subtitle")}</p>
        </div>
        <Button tone="quiet" size="sm" icon="retry" testId="tw-conflicts-refresh" onClick={onRefresh}>
          {t("task-workspace.refresh")}
        </Button>
      </div>

      {loading && conflicts.length === 0 ? (
        <PageLoading className="h-32" />
      ) : error ? (
        <ListError text={t("task-workspace.conflicts_load_error")} original={errorText(error)} onRetry={onRefresh} />
      ) : conflicts.length === 0 ? (
        <div className="tw-panel-card" data-testid="tw-conflicts-empty">
          <Empty icon="shield" title={t("task-workspace.conflicts_empty_title")} detail={t("task-workspace.conflicts_empty_body")} />
        </div>
      ) : (
        <ul className="flex flex-col gap-2.5">
          {conflicts.map((conflict, idx) => (
            <li
              key={`${conflict.repo_key}:${conflict.task_a}:${conflict.task_b}:${idx}`}
              className="tw-panel-card flex flex-col gap-2"
              data-testid="tw-conflict-card"
              data-layer={conflict.layer}
              data-action={conflict.action}
            >
              <div className="flex flex-wrap items-center justify-between gap-1.5">
                <span className="flex min-w-0 items-center gap-1.5 text-submeta font-medium text-ink-2">
                  <Icon name="git" size={12} className="shrink-0 text-ink-3" />
                  <span className="truncate">{conflict.repo_key}</span>
                </span>
                <div className="flex flex-wrap items-center gap-1">
                  <span className="tw-chip" data-tone={conflict.layer === "runtime" || conflict.layer === "both" ? "attention" : "orange"}>
                    {conflictLayerLabel(conflict.layer)}
                  </span>
                  <span className="tw-chip" data-tone={conflict.action === "serialize" ? "danger" : "orange"}>
                    {conflictActionLabel(conflict.action)}
                  </span>
                </div>
              </div>

              <div className="flex flex-wrap items-center gap-1.5">
                <button
                  type="button"
                  className="tw-context-link tw-max-link-md"
                  data-testid={`tw-conflict-task-${conflict.task_a}`}
                  onClick={() => onSelectTask(conflict.task_a, manager)}
                >
                  <span className="truncate">{displayTitle(conflict.task_a)}</span>
                </button>
                <Icon name="arrowLeftRight" size={12} className="shrink-0 text-ink-3" />
                <button
                  type="button"
                  className="tw-context-link tw-max-link-md"
                  data-testid={`tw-conflict-task-${conflict.task_b}`}
                  onClick={() => onSelectTask(conflict.task_b, manager)}
                >
                  <span className="truncate">{displayTitle(conflict.task_b)}</span>
                </button>
              </div>

              {conflict.static_overlaps && conflict.static_overlaps.length > 0 && (
                <div className="flex flex-wrap items-center gap-1">
                  <span className="text-submeta text-ink-3">{t("task-workspace.conflict_static_paths")}</span>
                  {conflict.static_overlaps.map((path) => (
                    <code key={path} className="tw-path-chip">
                      {path}
                    </code>
                  ))}
                </div>
              )}

              {conflict.runtime_files && conflict.runtime_files.length > 0 && (
                <div className="flex flex-wrap items-center gap-1">
                  <span className="text-submeta text-ink-3">{t("task-workspace.conflict_runtime_files")}</span>
                  {conflict.runtime_files.map((file) => (
                    <code key={file} className="tw-path-chip" data-tone="attention">
                      {file}
                    </code>
                  ))}
                </div>
              )}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

// ── 4. Read-Only Merge Train Panel ───────────────────────────

export function WorkspaceMergeTrainPanel({
  manager,
  owner,
  refreshTick,
  scopedTaskIds,
  resolveTitle,
  onSelectTask,
  onCountChange,
}: {
  manager?: string;
  owner: string;
  refreshTick: number;
  scopedTaskIds?: ReadonlySet<string> | null;
  resolveTitle: (id: string) => string;
  onSelectTask: (id: string, manager?: string) => void;
  onCountChange?: (count: number) => void;
}) {
  const [snapshot, setSnapshot] = useState<WorkspaceMergeTrainSnapshot | null>(null);
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const [reloadTick, setReloadTick] = useState(0);

  useEffect(() => {
    const ac = new AbortController();
    setLoading((prev) => prev || !snapshot);
    setError(null);
    fetchWorkspaceMergeTrain({ manager, signal: ac.signal, owner })
      .then((next) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setSnapshot(next);
        setLoading(false);
      })
      .catch((err) => {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setError(err);
        setLoading(false);
      });
    return () => ac.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [owner, manager, refreshTick, reloadTick]);

  const scopedSnapshot = useMemo(
    () => (snapshot ? filterMergeTrainByTasks(snapshot, scopedTaskIds) : null),
    [snapshot, scopedTaskIds],
  );

  useEffect(() => {
    if (!scopedSnapshot) return;
    onCountChange?.(mergeTrainItemCount(scopedSnapshot));
  }, [scopedSnapshot, onCountChange]);

  const trainTaskIds = useMemo(() => {
    const ids: string[] = [];
    for (const repo of scopedSnapshot?.repos ?? []) {
      if (repo.head) ids.push(repo.head.todo_id);
      for (const item of repo.queue) ids.push(item.todo_id);
    }
    return ids;
  }, [scopedSnapshot]);
  const { resolveTaskTitle } = useTaskTitleHydration({ taskIds: trainTaskIds, manager, owner });

  const displayTitle = useCallback(
    (id: string) => {
      const fromParent = resolveTitle(id);
      if (fromParent && fromParent !== id) return fromParent;
      return resolveTaskTitle(id, id);
    },
    [resolveTitle, resolveTaskTitle],
  );

  const renderQueueItem = (item: WorkspaceMergeTrainItem, isHead: boolean) => {
    const safePrUrl = safeExternalUrl(item.pr_url);
    return (
      <li
        key={`${item.todo_id}-${item.position}-${isHead ? "head" : "q"}`}
        className="flex flex-col gap-1.5 px-3 py-2.5"
        data-testid="tw-mergetrain-item"
        data-head={isHead ? "true" : "false"}
        data-state={item.state}
      >
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex min-w-0 flex-1 items-center gap-1.5">
            <span className="tw-chip tabular-nums" data-tone={isHead ? "green" : "muted"}>
              {isHead ? t("task-workspace.mergetrain_head") : `#${item.position}`}
            </span>
            <button
              type="button"
              className="tw-inline-link truncate text-left text-meta font-medium"
              onClick={() => onSelectTask(item.todo_id, manager)}
            >
              {displayTitle(item.todo_id)}
            </button>
          </div>
          {safePrUrl ? (
            <a
              href={safePrUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="tw-context-link shrink-0"
              data-testid="tw-mergetrain-pr-link"
            >
              <Icon name="pullRequest" size={11} className="shrink-0 text-ink-3" />
              <span>{item.pr_number ? `PR #${item.pr_number}` : t("task-workspace.mergetrain_pr")}</span>
              <Icon name="external" size={10} className="shrink-0 text-ink-3" />
            </a>
          ) : item.pr_number ? (
            <Tag>PR #{item.pr_number}</Tag>
          ) : null}
        </div>

        <div className="flex flex-wrap items-center gap-1.5">
          <span className="tw-chip" data-tone={mergeTrainStateTone(item.state)}>
            {mergeTrainStateLabel(item.state)}
          </span>
          <span className="tw-chip" data-tone={item.approved ? "green" : "muted"}>
            {item.approved ? t("task-workspace.mergetrain_approved") : mergeTrainPolicyLabel(item.policy)}
          </span>
          {item.conflicts && (
            <span className="tw-chip" data-tone="danger">
              {t("task-workspace.mergetrain_conflicts")}
            </span>
          )}
          {item.head_oid && (
            <code className="tw-path-chip">{item.head_oid.slice(0, 7)}</code>
          )}
          {item.checked_at && <When at={item.checked_at} className="text-submeta text-ink-3" />}
        </div>
      </li>
    );
  };

  return (
    <div className="flex flex-col gap-3" data-testid="tw-mergetrain-panel">
      <div className="tw-panel-header">
        <div className="min-w-0">
          <div className="flex items-center gap-1.5">
            <h2 className="text-card-title font-semibold text-ink">{t("task-workspace.mergetrain_title")}</h2>
            <Tag>{t("task-workspace.read_only_badge")}</Tag>
          </div>
          <p className="text-submeta text-ink-3">{t("task-workspace.mergetrain_subtitle")}</p>
        </div>
        <Button
          tone="quiet"
          size="sm"
          icon="retry"
          testId="tw-mergetrain-refresh"
          onClick={() => setReloadTick((n) => n + 1)}
        >
          {t("task-workspace.refresh")}
        </Button>
      </div>

      {loading && !snapshot ? (
        <PageLoading className="h-32" />
      ) : error ? (
        <ListError text={t("task-workspace.mergetrain_load_error")} original={errorText(error)} onRetry={() => setReloadTick((n) => n + 1)} />
      ) : !scopedSnapshot || scopedSnapshot.repos.length === 0 ? (
        <div className="tw-panel-card" data-testid="tw-mergetrain-empty">
          <Empty icon="merge" title={t("task-workspace.mergetrain_empty_title")} detail={t("task-workspace.mergetrain_empty_body")} />
        </div>
      ) : (
        <div className="flex flex-col gap-2.5">
          {scopedSnapshot.repos.map((repo) => {
            const total = (repo.head ? 1 : 0) + repo.queue.length;
            return (
              <section key={repo.repo_key} className="tw-bucket" data-testid="tw-mergetrain-repo">
                <header className="flex items-center justify-between gap-2 px-3 py-2">
                  <span className="flex min-w-0 items-center gap-1.5 text-meta font-semibold text-ink">
                    <Icon name="git" size={13} className="shrink-0 text-ink-3" />
                    <span className="truncate">{repo.repo_key}</span>
                  </span>
                  <span className="text-submeta text-ink-3 tabular-nums">
                    {t("task-workspace.mergetrain_repo_count", { count: total })}
                  </span>
                </header>
                <ul className="divide-y divide-line border-t border-line">
                  {repo.head && renderQueueItem(repo.head, true)}
                  {repo.queue.map((item) => renderQueueItem(item, false))}
                </ul>
              </section>
            );
          })}
        </div>
      )}
    </div>
  );
}
