// Lazy-loaded "Link to existing task" dialog for Inbox items (#22810 P4-20d).
// Clearly separates static message snapshots from continuous external-entity follow-up,
// applies server-provided `default_bind` smart defaults, and explains the tiered delivery route.
import { useEffect, useMemo, useRef, useState } from "react";
import { bindInboxEntityToTask, linkInboxItemsToTask, listTasks, rebindInboxItemTaskLink } from "../../features/tasks/api";
import { parseCoreTaskPhase, type TaskSummary } from "../../features/tasks/types";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { type InboxItem, type InboxLinkedTask } from "../../lib/inbox";
import { refreshInboxItem } from "../../lib/inbox-more";
import { useInboxWorkScope } from "../../lib/inbox-work";
import { Button, cx, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { InboxDialogSourceBar, InboxEntityBindingDetails } from "./InboxEntityFollowCard";
import {
  buildEntityBindingInput,
  defaultEntityFor,
  entityKey,
  hasOpenInboxItems,
  refreshAfterInboxTaskAction,
  undoInboxTaskFilingAction,
} from "./inbox-task-link";

type LinkMode = "static" | "entity";

function taskPhaseLabel(phase: string): string {
  const parsed = parseCoreTaskPhase(phase);
  return typeof parsed === "string" ? t(`tasks-core.phase_${parsed}`) : t("tasks-core.phase_unknown");
}

function taskPhaseDotClass(phase: string): string {
  const parsed = parseCoreTaskPhase(phase);
  if (parsed === "needs_you") return "bg-attention";
  if (parsed === "working" || parsed === "waiting") return "bg-orange";
  if (parsed === "pending_review") return "bg-ai";
  if (parsed === "done") return "bg-green";
  return "bg-ink-3";
}

export function InboxLinkTaskDialog({
  open,
  items,
  rebindFrom,
  managerOverride,
  onRefresh,
  onDone,
  onClose,
}: {
  open: boolean;
  items: InboxItem[];
  rebindFrom?: InboxLinkedTask;
  managerOverride?: string;
  onRefresh?: () => void | Promise<void>;
  onDone?: () => void;
  onClose: () => void;
}) {
  const isRebind = Boolean(rebindFrom) && items.length === 1;
  const primary = items.length === 1 ? items[0] : undefined;
  const entities = useMemo(() => primary?.external_entities ?? [], [primary]);
  const defaultEntity = useMemo(() => defaultEntityFor(primary), [primary]);
  const hasEntities = !isRebind && items.length === 1 && entities.length > 0;
  const scope = useInboxWorkScope()(managerOverride || items[0]?.manager);
  const manager = managerOverride || scope.manager || items[0]?.manager;
  const openItemsExist = hasOpenInboxItems(items);

  const [query, setQuery] = useState("");
  const [tasks, setTasks] = useState<TaskSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [loadError, setLoadError] = useState("");
  const [selectedTaskId, setSelectedTaskId] = useState<string>("");
  const [mode, setMode] = useState<LinkMode>(() => (defaultEntity?.default_bind ? "entity" : "static"));
  const [selectedEntityKey, setSelectedEntityKey] = useState<string>(() => (defaultEntity ? entityKey(defaultEntity) : ""));
  const [markDone, setMarkDone] = useState<boolean>(openItemsExist);
  const [forwardOnce, setForwardOnce] = useState<boolean>(false);
  const [busy, setBusy] = useState(false);
  const busyRef = useRef(false);
  const submitSessionRef = useRef(0);
  const [submitError, setSubmitError] = useState("");

  const selectionSignature = `${rebindFrom?.id ?? ""}|${manager ?? ""}|${items.map((it) => `${it.manager ?? ""}:${it.id}`).join("|")}`;

  // Reset form defaults and invalidate any stale in-flight submission whenever dialog session changes.
  useEffect(() => {
    submitSessionRef.current += 1;
    busyRef.current = false;
    setBusy(false);
    if (!open) return;
    const def = defaultEntityFor(items.length === 1 ? items[0] : undefined);
    setQuery("");
    setSelectedTaskId("");
    setMode(!isRebind && items.length === 1 && def?.default_bind ? "entity" : "static");
    setSelectedEntityKey(def ? entityKey(def) : "");
    setMarkDone(hasOpenInboxItems(items));
    setForwardOnce(false);
    setSubmitError("");
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, selectionSignature]);

  // Fetch active tasks for the owning manager when opened.
  useEffect(() => {
    if (!open || !items.length) return;
    const ac = new AbortController();
    setLoading(true);
    setLoadError("");
    setTasks([]);
    void listTasks({ manager, filter: "active", limit: 100, signal: ac.signal })
      .then((res) => {
        if (ac.signal.aborted) return;
        if (!res.notModified) setTasks(res.data.tasks);
      })
      .catch((e) => {
        if (ac.signal.aborted) return;
        setLoadError(errorText(e));
      })
      .finally(() => {
        if (!ac.signal.aborted) setLoading(false);
      });
    return () => ac.abort();
  }, [open, manager, items.length]);

  const linkedMap = useMemo(() => {
    const map = new Map<string, { following: boolean; confirmed: boolean; suggested: boolean }>();
    for (const it of items) {
      for (const link of it.linked_tasks ?? []) {
        const prev = map.get(link.id);
        const suggested = link.via !== "entity" && link.link_state === "suggested";
        map.set(link.id, {
          following: Boolean(prev?.following || link.following),
          confirmed: Boolean(prev?.confirmed || !suggested),
          suggested: Boolean(prev?.suggested || suggested),
        });
      }
    }
    return map;
  }, [items]);

  const filteredTasks = useMemo(() => {
    const q = query.trim().toLowerCase();
    if (!q) return tasks;
    return tasks.filter(
      (task) => task.title.toLowerCase().includes(q) || task.id.toLowerCase().includes(q),
    );
  }, [tasks, query]);

  const activeEntity = useMemo(
    () => entities.find((e) => entityKey(e) === selectedEntityKey) ?? defaultEntity,
    [entities, selectedEntityKey, defaultEntity],
  );

  const effectiveMode: LinkMode = hasEntities ? mode : "static";
  const hasOtherSelectableTask = !isRebind || filteredTasks.some((task) => task.id !== rebindFrom!.id);
  const selectedVisible = filteredTasks.some((task) => task.id === selectedTaskId);
  const canSubmit =
    !busy &&
    !loading &&
    Boolean(selectedTaskId) &&
    (!isRebind || (selectedTaskId !== rebindFrom!.id && selectedVisible)) &&
    (isRebind || effectiveMode === "static" || Boolean(activeEntity));

  const handleClose = () => {
    if (!busy && !busyRef.current) onClose();
  };

  const submit = async () => {
    if (busyRef.current || !canSubmit || !items.length) return;
    const session = submitSessionRef.current;
    const isCurrent = () => submitSessionRef.current === session;
    busyRef.current = true;
    setBusy(true);
    setSubmitError("");
    const chosenTask = tasks.find((row) => row.id === selectedTaskId);
    const taskTitle = chosenTask?.title || selectedTaskId;
    try {
      if (isRebind && primary && rebindFrom) {
        await rebindInboxItemTaskLink(rebindFrom.id, primary.id, { to_task_id: selectedTaskId }, manager);
        const refreshTarget = manager ? { ...primary, manager } : primary;
        try {
          if (onRefresh) await onRefresh();
          else await refreshInboxItem(refreshTarget);
        } catch (refreshErr) {
          toast(t("inbox-inboxdetail.refresh_links_failed", { error: errorText(refreshErr) }), "error");
          if (isCurrent()) {
            onDone?.();
            onClose();
          }
          return;
        }
        toast(t("inbox-task-link.rebound_toast", { title: taskTitle }), "ok");
        if (isCurrent()) {
          onDone?.();
          onClose();
        }
        return;
      }
      const selections = items.map((it) => ({ id: it.id, ...(it.version ? { version: it.version } : {}) }));
      if (effectiveMode === "entity" && activeEntity) {
        await bindInboxEntityToTask(
          selectedTaskId,
          buildEntityBindingInput(activeEntity),
          manager,
        );
        const linkReply = await linkInboxItemsToTask(
          selectedTaskId,
          { items: selections, mark_done: openItemsExist ? markDone : false, forward_once: false },
          manager,
        );
        await refreshAfterInboxTaskAction(items, openItemsExist && markDone);
        const undo = linkReply.undo;
        toast(
          t("inbox-task-link.followed_toast", { title: taskTitle }),
          "ok",
          undo?.items?.length
            ? { label: t("lib-inbox-actions.undo"), run: () => void undoInboxTaskFilingAction(selectedTaskId, undo, manager, items) }
            : undefined,
        );
      } else {
        const reply = await linkInboxItemsToTask(
          selectedTaskId,
          {
            items: selections,
            mark_done: openItemsExist ? markDone : false,
            forward_once: forwardOnce,
          },
          manager,
        );
        await refreshAfterInboxTaskAction(items, openItemsExist && markDone);
        const undo = reply.undo;
        toast(
          t("inbox-task-link.linked_toast", { count: items.length, title: taskTitle }),
          "ok",
          undo?.items?.length
            ? { label: t("lib-inbox-actions.undo"), run: () => void undoInboxTaskFilingAction(selectedTaskId, undo, manager, items) }
            : undefined,
        );
      }
      if (isCurrent()) {
        onDone?.();
        onClose();
      }
    } catch (e) {
      const message = errorText(e);
      if (isCurrent()) setSubmitError(message);
      if (isRebind) {
        toast(t("inbox-task-link.rebind_failed", { error: message }), "error");
      }
    } finally {
      if (isCurrent()) {
        busyRef.current = false;
        setBusy(false);
      }
    }
  };

  return (
    <Dialog
      open={open}
      onClose={handleClose}
      title={isRebind ? t("inbox-task-link.rebind_title") : t("inbox-task-link.link_title")}
      width={500}
      footer={
        <>
          <Button tone="quiet" disabled={busy} onClick={handleClose}>{t("common.cancel")}</Button>
          <Button
            tone="primary"
            icon={isRebind ? "arrowLeftRight" : "link"}
            busy={busy}
            disabled={!canSubmit}
            testId="inbox-link-task-submit"
            onClick={() => void submit()}
          >
            {isRebind
              ? t("inbox-task-link.submit_rebind")
              : effectiveMode === "entity"
                ? t("inbox-task-link.submit_follow")
                : t("inbox-task-link.submit_link")}
          </Button>
        </>
      }
    >
      <div className="flex flex-col gap-3.5" data-testid="inbox-link-task-dialog" data-dialog-mode={isRebind ? "rebind" : "link"}>
        {primary && (
          <InboxDialogSourceBar items={[primary]} testId="inbox-link-source-bar" />
        )}

        {isRebind && rebindFrom && (
          <div
            className="flex items-center gap-2 rounded-control border border-line bg-inset px-3 py-2 text-label text-ink-2"
            data-testid="inbox-rebind-source-notice"
          >
            <Icon name="arrowLeftRight" size={14} className="shrink-0 text-ink-3" />
            <span className="min-w-0 break-words">{t("inbox-task-link.rebind_from_notice", { title: rebindFrom.title })}</span>
          </div>
        )}

        {!isRebind && items.length > 1 && (
          <div
            className="flex items-center gap-2 rounded-control border border-line bg-inset px-3 py-2 text-label text-ink-2"
            data-testid="inbox-link-batch-notice"
          >
            <Icon name="inbox" size={14} className="shrink-0 text-ink-3" />
            <span>{t("inbox-task-link.batch_static_notice", { count: items.length })}</span>
          </div>
        )}

        {/* Search & active tasks candidate list */}
        <div className="flex flex-col gap-2">
          <div className="flex h-8 items-center gap-2 rounded-control bg-field px-3 shadow-inset-field focus-within:inset-ring focus-within:inset-ring-accent">
            <Icon name="search" size={14} className="shrink-0 text-ink-3" />
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder={t("inbox-task-link.search_placeholder")}
              aria-label={t("inbox-task-link.search_placeholder")}
              autoComplete="off"
              data-testid="inbox-link-task-search"
              className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
            />
          </div>

          <div
            role="radiogroup"
            aria-label={t("inbox-task-link.task_list_label")}
            data-testid="inbox-link-task-list"
            className="max-h-52 divide-y divide-line overflow-y-auto rounded-card border border-line bg-surface"
          >
            {loading ? (
              <div className="flex items-center justify-center py-6"><Loading /></div>
            ) : loadError ? (
              <p className="px-3 py-4 text-center text-label text-red" role="alert">{loadError}</p>
            ) : filteredTasks.length === 0 ? (
              <p className="px-3 py-5 text-center text-label text-ink-3">
                {query.trim() ? t("inbox-task-link.no_matching_tasks") : t("inbox-task-link.no_active_tasks")}
              </p>
            ) : (
              filteredTasks.map((task) => {
                const isCurrentSource = Boolean(isRebind && task.id === rebindFrom!.id);
                const picked = !isCurrentSource && selectedTaskId === task.id;
                const linked = linkedMap.get(task.id);
                const statusPill = isCurrentSource
                  ? rebindFrom!.via !== "entity" && rebindFrom!.link_state === "suggested"
                    ? <Pill tone="orange">{t("inbox-inboxdetail.suggested_task")}</Pill>
                    : <Pill>{t("inbox-task-link.rebind_current")}</Pill>
                  : linked
                    ? linked.following
                      ? <Pill>{t("inbox-inboxdetail.following_task")}</Pill>
                      : linked.confirmed
                        ? <Pill>{t("inbox-task-link.already_linked")}</Pill>
                        : linked.suggested
                          ? <Pill tone="orange">{t("inbox-inboxdetail.suggested_task")}</Pill>
                          : null
                    : null;
                return (
                  <button
                    key={task.id}
                    type="button"
                    role="radio"
                    aria-checked={picked}
                    aria-disabled={isCurrentSource || undefined}
                    disabled={busy || isCurrentSource}
                    data-testid="inbox-link-task-option"
                    data-task-id={task.id}
                    data-rebind-current={isCurrentSource ? "true" : undefined}
                    onClick={() => { if (!isCurrentSource) setSelectedTaskId(task.id); }}
                    className={cx(
                      "flex w-full items-center gap-2.5 px-3 py-2 text-left transition-colors",
                      isCurrentSource ? "cursor-not-allowed opacity-50" : picked ? "bg-accent-tint" : "hover:bg-hover",
                    )}
                  >
                    <span
                      aria-hidden="true"
                      className={cx(
                        "size-3.5 shrink-0 rounded-full",
                        picked
                          ? "bg-accent inset-ring-3 inset-ring-accent-tint"
                          : "inset-ring-2 inset-ring-line-strong",
                      )}
                    />
                    <span className="min-w-0 flex-1">
                      <span className="block truncate text-meta font-medium text-ink">{task.title}</span>
                      <span className="mt-0.5 flex items-center gap-1.5 text-submeta text-ink-3">
                        <span className={cx("size-1.5 shrink-0 rounded-full", taskPhaseDotClass(task.phase))} />
                        <span>{taskPhaseLabel(task.phase)}</span>
                      </span>
                    </span>
                    {statusPill}
                  </button>
                );
              })
            )}
          </div>
          {isRebind && !loading && !loadError && filteredTasks.length > 0 && !hasOtherSelectableTask && (
            <p className="text-submeta text-ink-3" data-testid="inbox-rebind-no-other-tasks">
              {query.trim() ? t("inbox-task-link.no_matching_tasks") : t("inbox-task-link.no_other_active_tasks")}
            </p>
          )}
        </div>

        {/* Static snapshot vs Continuous entity follow-up (single item with external_entities) */}
        {hasEntities && (
          <div className="flex flex-col gap-2" data-testid="inbox-link-mode-section">
            <span className="text-label font-medium text-ink-2">{t("inbox-task-link.mode_heading")}</span>
            <div role="radiogroup" aria-label={t("inbox-task-link.mode_heading")} className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              <button
                type="button"
                role="radio"
                aria-checked={effectiveMode === "static"}
                data-testid="inbox-link-mode-static"
                onClick={() => setMode("static")}
                className={cx(
                  "flex flex-col gap-1 rounded-control border p-2.5 text-left transition-colors",
                  effectiveMode === "static"
                    ? "border-accent bg-accent-tint/60"
                    : "border-line bg-surface hover:bg-hover",
                )}
              >
                <span className="flex items-center gap-1.5 text-meta font-medium text-ink">
                  <Icon name="inbox" size={13} className="shrink-0 text-ink-2" />
                  <span>{t("inbox-task-link.mode_static_title")}</span>
                </span>
                <span className="text-submeta leading-snug text-ink-3">{t("inbox-task-link.mode_static_desc")}</span>
              </button>

              <button
                type="button"
                role="radio"
                aria-checked={effectiveMode === "entity"}
                data-testid="inbox-link-mode-entity"
                onClick={() => {
                  setMode("entity");
                  setForwardOnce(false);
                }}
                className={cx(
                  "flex flex-col gap-1 rounded-control border p-2.5 text-left transition-colors",
                  effectiveMode === "entity"
                    ? "border-accent bg-accent-tint/60"
                    : "border-line bg-surface hover:bg-hover",
                )}
              >
                <span className="flex items-center gap-1.5 text-meta font-medium text-ink">
                  <Icon name="loop" size={13} className="shrink-0 text-accent-ink" />
                  <span>{t("inbox-task-link.mode_entity_title")}</span>
                </span>
                <span className="text-submeta leading-snug text-ink-3">{t("inbox-task-link.mode_entity_desc")}</span>
              </button>
            </div>

            {effectiveMode === "entity" && activeEntity && (
              <div className="flex flex-col gap-2 rounded-control border border-line bg-inset p-2.5" data-testid="inbox-link-entity-panel">
                <InboxEntityBindingDetails
                  entities={entities}
                  activeEntity={activeEntity}
                  disabled={busy}
                  testIdPrefix="inbox-link"
                  onSelectEntity={setSelectedEntityKey}
                />
              </div>
            )}
          </div>
        )}

        {/* Bottom toggles */}
        {!isRebind && (
          <div className="flex flex-col gap-2 border-t border-line pt-3">
            {openItemsExist && (
              <label className="flex cursor-pointer items-center gap-2 text-label text-ink">
                <input
                  type="checkbox"
                  checked={markDone}
                  disabled={busy}
                  data-testid="inbox-link-mark-done"
                  onChange={(e) => setMarkDone(e.target.checked)}
                  className="size-3.5 accent-[var(--accent)]"
                />
                <span>{t("inbox-task-link.mark_done_label")}</span>
              </label>
            )}
            {effectiveMode === "static" && (
              <label className="flex cursor-pointer items-center gap-2 text-label text-ink-2">
                <input
                  type="checkbox"
                  checked={forwardOnce}
                  disabled={busy}
                  data-testid="inbox-link-forward-once"
                  onChange={(e) => setForwardOnce(e.target.checked)}
                  className="size-3.5 accent-[var(--accent)]"
                />
                <span>{t("inbox-task-link.forward_once_label")}</span>
              </label>
            )}
          </div>
        )}

        {submitError && (
          <p className="text-label text-red" role="alert" data-testid="inbox-link-error">{submitError}</p>
        )}
      </div>
    </Dialog>
  );
}
