// Independent cold-read Core Task detail view (#19908, P2-9 / P4-14b todos_v2 alignment).
// Fetches GET /api/v1/tasks/{id} and GET /api/v1/tasks/{id}/timeline by (manager, id),
// even when the flat list does not contain the task. Only strict `404 task_not_found`
// reports a deleted task; offline / transient / 409 errors preserve the URL and offer Retry.
// Aligned with todos_v2: sticky top bar with breadcrumb + streamlined primary CTA & overflow menu,
// deprecated "mark seen" removed, single-assistant name hidden, reading-first title/notes, and
// progressive disclosure for empty secondary sections.

import { Suspense, lazy, useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { useTasksSlotSurface } from "../../core/tasks-slot-surface";
import { formatDate, t } from "../../i18n";
import { ApiError, credentialOwner, errorText, getToken, subscribeCredentialOwner } from "../../lib/api";
import { answerTaken, blockedChoice, recordedRefusal } from "../../lib/answer-taken";
import { ago, safeWebURL } from "../../lib/format";
import { plannedTaskForTodo, useFeed } from "../../lib/feed";
import { openFromPage } from "../../lib/handoff";
import { lazyPage } from "../../lib/lazy-page";
import { TaskDetailSections, type DetailTab } from "./TaskDetailSections";
import { useUILab } from "../../lib/ui-lab-preferences";
import { announceRolePipelineChange, startRolePipeline, type RolePipelineStage } from "../../lib/role-pipeline";
import { defaultManager, sameManager } from "../../lib/manager-choice";
import { multiManager, useRoster } from "../../lib/managers";
import {
  deleteExternalBinding,
  listExternalBindings,
  saveExternalBinding,
  type ExternalBinding,
} from "../../features/external-sources/api";
import { itemRoute } from "../../lib/inbox";
import { href, navigate, onLinkClick } from "../../lib/router";
import { useComposition } from "../../lib/ime";
import { composing } from "../../lib/send-history";
import { todoStageIndex } from "../../lib/todo-stage";
import type { TodoDecisionOption } from "../../lib/todo-board-wire";
import { hubHas, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { ONE_PANE, useMedia } from "../../lib/viewport";
import { onTodoReadsChanged } from "../../lib/todo-read-changes";
import { useTodoLookup } from "../../lib/todo-owner-needs";
import { reviewState } from "../../lib/supervision";
import { askOptions, laterRound, openAsk, type AskResponse, type Todo, type TodoAgent, type TodoAsk, type TodoImage } from "../../lib/todos";
import { askTake } from "../../lib/todos-ask";
import {
  deliveryGateSettingsHref,
  findPRAuthReadFailure,
  githubAuthSettingsHref,
} from "../../lib/delivery-verification";
import { stateName } from "../../lib/state-labels";
import type { AgentState } from "../../lib/types";
import { HandoverDialog } from "../../features/tasks/lazy-task-dialog";
import { ownerDeliveryApproval } from "../../lib/todo-triage";
import { leadPlanSteps } from "../../lib/assistant-overview";
import { taskDecisionCue } from "./task-decision-cue";
import { coreTaskGlance } from "../../features/tasks/glance";
import { useReachableTask } from "../../features/tasks/todo-reads";
import { agentName } from "../../lib/agent-kind";
import { CriterionLine } from "../assistant/CriterionLine";
import { acceptanceRecheckText } from "../assistant/acceptance-recheck";
import { TaskGlanceCard } from "../assistant/TaskGlance";
import RolePipelineUpgradeDialog from "../assistant/RolePipelineUpgradeDialog";
import { FindingDropScope } from "../assistant/FindingDropScope";
import { PlanStepRows } from "../assistant/PlanStepRows";
import { EvidenceLinks } from "../assistant/EvidenceLink";
import { TaskStoryDiagramScene, TaskStoryJourney, TaskStoryJourneyProvider, TaskStoryServedCriteria, TaskStorySummary, taskDetailStoryTodo } from "../assistant/TaskStory";
import { taskStory } from "../../lib/task-story";
import { evidenceAuthorLabel } from "../../lib/evidence-author";
import { ExecutionPermission, primaryExecutionOption, useExecutionChoice } from "../assistant/ExecutionPermission";
import { DecisionLaterNotice, useDecisionLater } from "../../features/tasks/DecisionLater";
import { Button, cx, Dialog, IconButton, Loading, Menu, Pill, toast, useMenu, useNow } from "../../ui/atoms";
import { sayStillRunning } from "../../lib/still-running";
import { AttachmentTray } from "../../ui/AttachmentTray";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { Icon, type IconName } from "../../ui/icons";
import { Markdown } from "../../ui/Markdown";
import type { MenuItem } from "../../ui/menu-model";
import { RepositoryMark } from "../../ui/RepositoryMark";
import { TodoStageBar } from "../TodoStageBar";
import "./task-detail.css";
import { cancelFollowUp } from "../../lib/owner-cancel";
import { AgentCommunicationScopes } from "../settings/AgentCommunicationScopes";
import {
  acceptTask,
  addTaskGate,
  addTaskLink,
  answerTaskAsk,
  applyTaskWrittenToCache,
  clearTaskExternalRun,
  deleteTask,
  dismissTaskDecision,
  doneCheckTask,
  editTask,
  getCachedTaskDetail,
  isTaskManagerOfflineError,
  isTaskNotFoundError,
  isTasksContractsUnavailableError,
  isTerminalTaskPhase,
  parseCoreTaskPhase,
  parseTaskExternalRunStatus,
  putTaskExternalRun,
  readTaskDetail,
  readTaskImageBlob,
  readTaskTimeline,
  recordTaskDecision,
  removeTaskFromCache,
  removeTaskGate,
  removeTaskLink,
  retryTaskStart,
  satisfyTaskGate,
  setCachedTaskDetail,
  setCachedTaskTimeline,
  setTaskQuiet,
  TASK_EXTERNAL_RUN_STATUSES,
  TASK_LINK_ROLES,
  taskExternalRunID,
  taskExternalRunSource,
  taskImagePath,
  taskPhaseTone,
  taskWaitKey,
  taskWaitWords,
  unbindTaskAgent,
  undoDismissTaskDecision,
  unlinkInboxItemFromTask,
  type TaskDetailRow,
  type TaskDetailsResponse,
  type TaskExternalRunStatus,
  type TaskGateInput,
  type TaskLinkRole,
  type TaskTimeline,
  taskCompositeKey,
} from "../../features/tasks";
import {
  TaskDetailHeaderContext,
  taskDetailHeaderTools,
  type TaskDetailBoundRepository,
  type TaskDetailBreadcrumbData,
  type TaskDetailHeaderBridge,
} from "./TaskDetailHeaderContext";
import { BlockerTarget, handoffBlocker, TaskBlockedBySection, TaskBlocksSection, TaskTitleLink, type TaskBlocker } from "./TaskBlockers";
import { TaskStartFailureCard } from "./TaskStartFailureCard";
import { TaskPipelineUpgradeItem } from "./tasks-detail-toolbar-actions";
import { TasksRailToggle, TasksSessionToggle } from "./TasksRailToggle";
import { agentRefOf, paneAgentOf, paneDotState, primaryActiveAgent as primaryOf, splitLinkedAgents } from "./task-linked-agents";
import { TaskPanes, TaskSessionPane } from "./TaskSessionPane";
import { onTaskPaneUserAction, setTaskSessionFolded, showTaskAgent, useShownTaskAgentRef, withTaskDetailPreferred, type TaskPaneLayout } from "./tasks-session-layout";
import {
  DEFAULT_VISIBLE_DECISION_GROUPS,
  groupTaskDecisions,
  tokenizeDecisionText,
} from "./task-decisions";
import {
  deriveTaskReviewRounds,
  formatReviewRoundMeta,
  taskExpectedMinutes,
} from "./task-review-rounds";
import {
  isRedundantBriefGoal,
  parseExternalSourceUrl,
  parseQuickRepoItemUrl,
  partitionExternalSources,
  type CodeItemKind,
  type OtherSourceKind,
  type RepoSourceItem,
} from "./task-external-links";
import {
  projectTasksDetailToolbar,
  TASKS_AGENT_STEPS,
  TASKS_DELETE,
  TASKS_DONE_CHECK,
  TASKS_HANDOFF,
  TASKS_QUIET,
  TASKS_REFRESH,
  TASKS_ROLE_PIPELINE,
  type TasksDetailHeaderActionID,
} from "./tasks-detail-toolbar-placements";

const TaskImageViewer = lazyPage(() => import("../chat/ImageViewer").then((m) => m.ImageViewer));
const TodoProgressTimeline = lazyPage(() => import("../todos/TodoTimelineLazy").then((m) => m.TodoTimeline), { listed: false });
const GoalReturn = lazyPage(() => import("../assistant/TaskGoal").then((m) => m.GoalReturn), { listed: false });

/** The pill tone of a linked session's state: Needs you asks for the user, Working and Unread have something on,
 *  Seen and the rest are quiet. */
type LinkedAgentTone = "green" | "attention" | "muted";
function linkedAgentTone(state: AgentState): LinkedAgentTone {
  if (state === "needs_you") return "attention";
  return state === "working" || state === "unread" ? "green" : "muted";
}
const RolePipelineRail = lazy(() => import("../assistant/RolePipelineRail"));

export interface TaskDetailViewProps {
  taskId: string;
  manager?: string;
  /** Whether the owning manager supports write routes (`tasks_write_routes_v1`). */
  canWrite?: boolean;
  /** Narrow screen back button handler; omitted on wide split pane. */
  onBack?: () => void;
  /** Called after mutations so the flat list can revalidate counts/order. */
  onMutated?: () => void;
  /** Called after deletion so the parent can clear selection. */
  onDeleted?: () => void;
  /** Optional override for navigating to a related task (e.g. inside a quick-peek drawer). */
  onOpenTask?: (taskId: string, manager?: string) => void;
  /** Optional mobile sidebar trigger when opened directly on narrow screens. */
  onToggleSidebar?: () => void;
  /** Whether the desktop left task rail is collapsed (passed only by the split-pane Tasks page). */
  railCollapsed?: boolean;
  /** Desktop left task rail collapse/expand handler (omitted on narrow screens and standalone drawers). */
  onToggleRail?: () => void;
  /** The Tasks page's detail and session panes (#30043): the layout worked out for the room beside the tree. Omitted
   *  (or not `available`) on phones, narrow windows and drawers, where the detail stands alone as before. */
  panes?: TaskPaneLayout;
  /** Hint from the list/workspace selection that this task needs owner verification or an ask answer before cold detail loads. */
  preferDetailWhileLoading?: boolean;
  /** Monotonic selection tick bumped when a task row is explicitly clicked, re-revealing the detail pane if yielded. */
  detailRevealTick?: number;
}

function taskDecisionReviewAt(task: TaskDetailRow | undefined): string {
  if (!task) return "";
  const latest = task.supervision?.reviews?.at(-1);
  if (latest?.at) return latest.at;
  return task.decision_review?.review_at || task.ask?.asked_at || "";
}

function sameInstant(a: string, b: string): boolean {
  if (a === b) return true;
  const ta = Date.parse(a);
  const tb = Date.parse(b);
  return !Number.isNaN(ta) && !Number.isNaN(tb) && ta === tb;
}

function externalRunStatusLabel(status: string): string {
  const parsed = parseTaskExternalRunStatus(status);
  if (typeof parsed === "string") return t(`tasks-core.external_run_status_${parsed}`);
  return t("tasks-core.external_run_status_unknown");
}

function externalRunTone(status: string): "green" | "orange" | "danger" | "muted" {
  const parsed = parseTaskExternalRunStatus(status);
  if (parsed === "running" || parsed === "done") return "green";
  if (parsed === "waiting") return "orange";
  if (parsed === "failed") return "danger";
  return "muted";
}

/** The card's states that already say what the task waits for. */
const WAIT_SAID: ReadonlySet<string> = new Set(["prerequisite", "waiting", "usage_limit"]);

function criterionMark(state: string): "met" | "missing" | "dropped" | "open" {
  if (state === "met" || state === "dropped") return state;
  return state === "not_met" ? "missing" : "open";
}

function criterionStateLabel(state: string): string {
  if (state === "met") return t("tasks-core.criterion_met");
  if (state === "not_met") return t("tasks-core.criterion_not_met");
  if (state === "dropped") return t("tasks-core.criterion_dropped");
  return t("tasks-core.criterion_unchecked");
}

function gateStateTone(state: string): "orange" | "green" | "muted" {
  if (state === "active") return "orange";
  if (state === "satisfied") return "green";
  return "muted";
}

function gateStateLabel(state: string): string {
  if (state === "active") return t("tasks-core.gate_state_active");
  if (state === "satisfied") return t("tasks-core.gate_state_satisfied");
  return t("tasks-core.gate_state_cancelled");
}

function linkRoleTone(role: string): "green" | "ai" | "muted" {
  if (role === "delivery") return "green";
  if (role === "context") return "ai";
  return "muted";
}

function linkRoleLabel(role: string): string {
  if (role === "delivery") return t("tasks-core.link_role_delivery");
  if (role === "context") return t("tasks-core.link_role_context");
  return t("tasks-core.link_role_reference");
}

function codeItemIcon(kind: CodeItemKind): IconName {
  if (kind === "issue") return "target";
  if (kind === "mr") return "merge";
  return "pullRequest";
}

function codeItemKindLabel(kind: CodeItemKind): string {
  if (kind === "issue") return t("tasks-core.link_kind_issue");
  if (kind === "mr") return t("tasks-core.link_kind_mr");
  return t("tasks-core.link_kind_pr");
}

function repoItemStateLabel(item: RepoSourceItem): string | undefined {
  if (item.stateKey === "open") return t("tasks-core.link_state_open");
  if (item.stateKey === "merged") return t("tasks-core.link_state_merged");
  if (item.stateKey === "closed") return t("tasks-core.link_state_closed");
  if (item.stateKey === "draft") return t("tasks-core.link_state_draft");
  return item.rawState;
}

function otherSourceIcon(sourceKind: OtherSourceKind): IconName {
  if (sourceKind === "inbox_item") return "inbox";
  if (sourceKind === "lark_chat") return "chat";
  if (sourceKind === "mail") return "mail";
  if (sourceKind === "lark_doc" || sourceKind === "doc") return "file";
  if (sourceKind === "kb_project") return "book";
  if (sourceKind === "web") return "web";
  return "link";
}

function otherSourceBadgeLabel(sourceKind: OtherSourceKind, rawKind: string, host?: string): string {
  if (sourceKind === "inbox_item") return t("tasks-core.link_kind_inbox_item");
  if (sourceKind === "lark_doc") return t("tasks-core.link_kind_lark_doc");
  if (sourceKind === "lark_chat") return t("tasks-core.link_kind_lark_chat");
  if (sourceKind === "mail") return t("tasks-core.link_kind_mail");
  if (sourceKind === "kb_project") return t("tasks-core.link_kind_kb_project");
  if (sourceKind === "doc") return t("tasks-core.link_kind_doc");
  if (sourceKind === "web") return host || t("tasks-core.link_kind_web");
  return rawKind;
}

function detectedUrlLabel(kind: string): string {
  const normalized = kind.trim().toLowerCase();
  if (normalized === "github_pr" || normalized === "pr" || normalized === "pull_request") return t("tasks-core.link_kind_pr");
  if (normalized === "gitlab_mr") return t("tasks-core.link_kind_mr");
  if (normalized === "github_issue" || normalized === "gitlab_issue" || normalized === "issue") return t("tasks-core.link_kind_issue");
  if (normalized === "lark_doc") return t("tasks-core.link_kind_lark_doc");
  if (normalized === "lark_chat") return t("tasks-core.link_kind_lark_chat");
  if (normalized === "doc" || normalized === "document") return t("tasks-core.link_kind_doc");
  if (normalized === "url" || normalized === "web") return t("tasks-core.link_kind_web");
  return kind;
}

/** Threshold (~6 lines) above which Markdown notes fold by default with a smooth bottom fade. */

function isLongNotesFallback(text: string): boolean {
  const lines = text.split(/\r?\n/);
  return lines.length > 6 || text.length > 360;
}

function eventLabel(kind: string): string {
  switch (kind) {
    case "created":
      return t("tasks-core.event_created");
    case "started":
      return t("tasks-core.event_started");
    case "delivered":
      return t("tasks-core.event_delivered");
    case "reopened":
      return t("tasks-core.event_reopened");
    case "closed":
      return t("tasks-core.event_closed");
    case "cancelled":
      return t("tasks-core.event_cancelled");
    default:
      return kind;
  }
}

function causeLabel(kind: string): string {
  switch (kind) {
    case "task":
      return t("tasks-core.cause_task");
    case "decision":
      return t("tasks-core.cause_decision");
    case "gate":
      return t("tasks-core.cause_gate");
    case "external_run":
      return t("tasks-core.cause_external_run");
    default:
      return kind;
  }
}

// A linked session is a typed source reference. Untrusted receipt text still goes through
// the task's web-only URL tokenizer and can never manufacture an internal navigation target.
function DecisionRichText({ text, session }: { text: string; session?: never } | { text?: never; session: TodoAgent }) {
  const segments = useMemo(() => session
    ? [{ kind: "link" as const, session, href: href({ name: "session", mid: session.machine_id, sid: session.session_id }) }]
    : tokenizeDecisionText(text), [text, session]);
  return (
    <>
      {segments.map((seg, idx) => {
        if (seg.kind !== "link") return <span key={idx}>{seg.text}</span>;
        // Keep the trailing character paired with its icon.
        const label = "session" in seg ? t("tasks-core.agent_open") : seg.label;
        const head = label.slice(0, -1);
        const tail = label.slice(-1);
        return (
          <a
            key={`${idx}-${seg.href}`}
            href={seg.href}
            target={session ? undefined : "_blank"}
            rel="noopener noreferrer"
            title={session ? session.title : seg.href}
            className="tasks-core-decision-link"
          >
            {head}
            <span className="whitespace-nowrap">
              {tail}
              <Icon name={session ? "chat" : "external"} size={11} stroke={2} className="tasks-core-decision-link-icon" />
            </span>
          </a>
        );
      })}
    </>
  );
}

function TaskImagesStrip({
  taskId,
  manager,
  images,
  owner,
}: {
  taskId: string;
  manager: string;
  images: readonly TodoImage[];
  owner: string;
}) {
  const valid = useMemo(
    () => images.filter((img) => Boolean(taskImagePath(taskId, img.id, img.url))),
    [taskId, images],
  );
  const [entries, setEntries] = useState<Record<string, { state: "loading" | "ready" | "failed"; url?: string }>>({});
  const [openId, setOpenId] = useState<string>();
  const urlsRef = useRef<Map<string, string>>(new Map());
  const inFlightRef = useRef<Map<string, AbortController>>(new Map());
  const scope = `${owner}/${manager}/${taskId}`;

  const loadOne = useCallback(
    (img: TodoImage) => {
      inFlightRef.current.get(img.id)?.abort();
      const ac = new AbortController();
      inFlightRef.current.set(img.id, ac);
      setEntries((prev) => ({ ...prev, [img.id]: { state: "loading" } }));
      void readTaskImageBlob(taskId, img.id, { manager, rawUrl: img.url, signal: ac.signal, owner })
        .then((blob) => {
          if (inFlightRef.current.get(img.id) === ac) inFlightRef.current.delete(img.id);
          if (ac.signal.aborted || credentialOwner() !== owner) return;
          const prevUrl = urlsRef.current.get(img.id);
          if (prevUrl) URL.revokeObjectURL(prevUrl);
          const url = URL.createObjectURL(blob);
          urlsRef.current.set(img.id, url);
          setEntries((prev) => ({ ...prev, [img.id]: { state: "ready", url } }));
        })
        .catch(() => {
          if (inFlightRef.current.get(img.id) === ac) inFlightRef.current.delete(img.id);
          if (ac.signal.aborted || credentialOwner() !== owner) return;
          setEntries((prev) => ({ ...prev, [img.id]: { state: "failed" } }));
        });
    },
    [taskId, manager, owner],
  );

  useEffect(() => {
    const urls = urlsRef.current;
    const inFlight = inFlightRef.current;
    setEntries({});
    setOpenId(undefined);
    return () => {
      inFlight.forEach((ac) => ac.abort());
      inFlight.clear();
      urls.forEach((u) => URL.revokeObjectURL(u));
      urls.clear();
    };
  }, [scope]);

  useEffect(() => {
    const tokenSnapshot = getToken();
    void tokenSnapshot;
    const urls = urlsRef.current;
    const inFlight = inFlightRef.current;
    const validIds = new Set(valid.map((img) => img.id));
    const removed: string[] = [];

    for (const [id, ac] of inFlight) {
      if (!validIds.has(id)) {
        ac.abort();
        inFlight.delete(id);
        removed.push(id);
      }
    }
    for (const [id, url] of urls) {
      if (!validIds.has(id)) {
        URL.revokeObjectURL(url);
        urls.delete(id);
        removed.push(id);
      }
    }
    if (removed.length > 0) {
      const removedSet = new Set(removed);
      setEntries((prev) => {
        let changed = false;
        const next: typeof prev = {};
        for (const [k, v] of Object.entries(prev)) {
          if (removedSet.has(k)) {
            changed = true;
          } else {
            next[k] = v;
          }
        }
        return changed ? next : prev;
      });
      setOpenId((cur) => (cur && removedSet.has(cur) ? undefined : cur));
    }

    for (const img of valid) {
      if (!urls.has(img.id) && !inFlight.has(img.id)) {
        loadOne(img);
      }
    }
  }, [scope, valid, loadOne]);

  if (!valid.length) return null;

  const shown = valid.map((img, i) => ({
    img,
    entry: entries[img.id],
    name: img.name?.trim() || t("tasks-core.image_fallback", { n: i + 1 }),
  }));
  const ready = shown.flatMap(({ img, entry, name }) => (entry?.url ? [{ id: img.id, name, url: entry.url, mime: img.mime }] : []));
  const failed = shown.filter(({ entry }) => entry?.state === "failed");
  const openAt = ready.findIndex((item) => item.id === openId);

  return (
    <section className="tasks-core-section" aria-label={t("tasks-core.section_images", { count: valid.length })}>
      <div className="tasks-core-section-heading">
        <span>{t("tasks-core.section_images", { count: valid.length })}</span>
      </div>
      {ready.length > 0 && (
        <AttachmentTray
          attachments={ready}
          onOpen={setOpenId}
          openLabel={(name) => t("tasks-core.image_open", { name })}
        />
      )}
      {ready.length === 0 && failed.length === 0 && (
        <p className="text-tree-row text-ink-3">{t("tasks-core.images_loading")}</p>
      )}
      {failed.length > 0 && (
        <div className="mt-2 flex flex-wrap gap-2">
          {failed.map(({ img, name }) => (
            // retries reading an attachment thumbnail inside core/tasks.detail-content
            <Button
              key={img.id}
              tone="quiet"
              icon="retry"
              onClick={() => loadOne(img)}
            >
              {t("tasks-core.image_retry", { name })}
            </Button>
          ))}
        </div>
      )}
      {openAt >= 0 && (
        <Suspense fallback={null}>
          <TaskImageViewer
            images={ready.map((item) => ({ id: item.id, src: item.url, mime: item.mime, label: item.name, name: item.name }))}
            start={openAt}
            onClose={() => setOpenId(undefined)}
          />
        </Suspense>
      )}
    </section>
  );
}

export function TaskDetailView({
  taskId,
  manager: requestedManager,
  canWrite = true,
  onBack,
  onMutated,
  onDeleted,
  onOpenTask,
  onToggleSidebar,
  railCollapsed = false,
  onToggleRail,
  panes: layoutPanes,
  preferDetailWhileLoading = false,
  detailRevealTick = 0,
}: TaskDetailViewProps) {
  const { TaskDetailSlot } = useTasksSlotSurface();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const roster = useRoster();
  const agentLookup = useTodoLookup();
  const effectiveManager = requestedManager?.trim() || defaultManager();
  const tabbed = useUILab("task_detail_tabs", effectiveManager);
  const [detailTab, setDetailTab] = useState<DetailTab>("overview");
  const [progress, setProgress] = useState<{ count: number; latest: string }>();
  const cached = getCachedTaskDetail(effectiveManager, taskId);
  const menu = useMenu();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(ONE_PANE);
  const detailPlacement = useMemo(
    () => projectTasksDetailToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );

  const [detail, setDetail] = useState<TaskDetailsResponse | null>(() => cached?.detail ?? null);
  const [timeline, setTimeline] = useState<TaskTimeline | null>(() => cached?.timeline ?? null);
  const [loading, setLoading] = useState(!cached);
  const [error, setError] = useState<unknown>(null);
  const [reloadTick, setReloadTick] = useState(0);
  const [breadcrumb, setBreadcrumb] = useState<TaskDetailBreadcrumbData | null>(null);
  const [boundRepositories, setBoundRepositories] = useState<readonly TaskDetailBoundRepository[]>([]);
  const [externalBindings, setExternalBindings] = useState<ExternalBinding[]>([]);

  // Reading-first click-to-edit / blur-to-save state (Loop 1)
  const [titleDraft, setTitleDraft] = useState(cached?.detail.task.title ?? "");
  const [notesDraft, setNotesDraft] = useState(cached?.detail.task.notes ?? "");
  const [editingTitle, setEditingTitle] = useState(false);
  const [editingNotes, setEditingNotes] = useState(false);
  const [savingTitle, setSavingTitle] = useState(false);
  const [savingNotes, setSavingNotes] = useState(false);
  const [titleSaved, setTitleSaved] = useState(false);
  const [notesSaved, setNotesSaved] = useState(false);
  const [titleError, setTitleError] = useState<string | null>(null);
  const [notesError, setNotesError] = useState<string | null>(null);
  const [notesExpanded, setNotesExpanded] = useState(false);
  const [notesOverflow, setNotesOverflow] = useState(false);
  const titleInputRef = useRef<HTMLTextAreaElement>(null);
  const notesInputRef = useRef<HTMLTextAreaElement>(null);
  const notesContentRef = useRef<HTMLDivElement>(null);
  const notesContentId = useId();
  const editingTitleRef = useRef(false);
  const editingNotesRef = useRef(false);
  const titleSkipBlurRef = useRef(false);
  const notesSkipBlurRef = useRef(false);
  const titleSavedTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const notesSavedTimerRef = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const [busyAction, setBusyAction] = useState<string | null>(null);
  const [deleteDialogOpen, setDeleteDialogOpen] = useState(false);
  const [pipelineDialog, setPipelineDialog] = useState(false);
  const [pipelineBusy, setPipelineBusy] = useState(false);
  const [pipelineError, setPipelineError] = useState("");
  const [pipelineStarted, setPipelineStarted] = useState(false);
  useEffect(() => {
    setPipelineDialog(false);
    setPipelineError("");
    setPipelineStarted(false);
  }, [taskId]);

  editingTitleRef.current = editingTitle;
  editingNotesRef.current = editingNotes;

  // Loop 3: Ask reply & manual decision recording
  const [askReplyText, setAskReplyText] = useState("");
  const [returnBusy, setReturnBusy] = useState(false);
  const [userYieldedDetail, setUserYieldedDetail] = useState(false);
  useEffect(() => onTaskPaneUserAction((action) => {
    if (action === "open-session" || action === "fold-detail") {
      setUserYieldedDetail(true);
    }
  }), []);
  const askIme = useComposition();
  const [dismissReceipt, setDismissReceipt] = useState<{ dismissalId: string; reviewAt: string } | null>(null);
  const [decisionFormOpen, setDecisionFormOpen] = useState(false);
  const [decisionQuestion, setDecisionQuestion] = useState("");
  const [decisionChoice, setDecisionChoice] = useState("");
  const [decisionReason, setDecisionReason] = useState("");
  const [decisionsExpanded, setDecisionsExpanded] = useState(false);
  const decisionsListId = useId();

  // Loop 4: Gates & Links add forms
  const [gateFormOpen, setGateFormOpen] = useState(false);

  const [linkFormOpen, setLinkFormOpen] = useState(false);
  const [linkRole, setLinkRole] = useState<TaskLinkRole>("reference");
  const [linkRoleTouched, setLinkRoleTouched] = useState(false);
  const [linkKind, setLinkKind] = useState("");
  const [linkRef, setLinkRef] = useState("");
  const [linkLabel, setLinkLabel] = useState("");
  const [linkUrl, setLinkUrl] = useState("");
  const [quickPasteUrl, setQuickPasteUrl] = useState("");
  const [quickPasteError, setQuickPasteError] = useState("");
  // Past sessions start open, so no linked session takes a click to find.
  const [historyAgentsExpanded, setHistoryAgentsExpanded] = useState(true);

  // Loop 5: External run editor
  const [extRunFormOpen, setExtRunFormOpen] = useState(false);
  const [extSource, setExtSource] = useState("");
  const [extRunId, setExtRunId] = useState("");
  const [extStatus, setExtStatus] = useState<TaskExternalRunStatus>("running");
  const [extSummary, setExtSummary] = useState("");
  const [extUrl, setExtUrl] = useState("");

  const [tools, setTools] = useState(() => taskDetailHeaderTools([]));
  const headerBridge = useMemo<TaskDetailHeaderBridge>(
    () => ({
      setTools: tabbed ? items => setTools(taskDetailHeaderTools(items)) : undefined,
      setBreadcrumb: (next) => {
        setBreadcrumb((prev) => {
          if (prev === next) return prev;
          if (
            prev &&
            next &&
            prev.direction?.id === next.direction?.id &&
            prev.direction?.label === next.direction?.label &&
            Boolean(prev.direction?.onOpen) === Boolean(next.direction?.onOpen) &&
            prev.parent?.id === next.parent?.id &&
            prev.parent?.title === next.parent?.title &&
            prev.childProgress?.done === next.childProgress?.done &&
            prev.childProgress?.total === next.childProgress?.total &&
            prev.childProgress?.needsYou === next.childProgress?.needsYou
          ) {
            return prev;
          }
          return next;
        });
      },
      setRepositories: (next) => {
        setBoundRepositories((prev) => {
          if (
            prev.length === next.length &&
            prev.every(
              (item, idx) =>
                item.id === next[idx]?.id &&
                item.label === next[idx]?.label &&
                item.providerName === next[idx]?.providerName &&
                item.url === next[idx]?.url,
            )
          ) {
            return prev;
          }
          return [...next];
        });
      },
    }),
    [tabbed],
  );

  // Reset per-task transient state when switching to a different (owner, manager, taskId).
  useEffect(() => {
    setDismissReceipt(null);
    setAskReplyText("");
    setReturnBusy(false);
    setUserYieldedDetail(false);
    setDetailTab("overview");
    setProgress(undefined);
    setBreadcrumb(null);
    setBoundRepositories([]);
    setExternalBindings([]);
    setEditingTitle(false);
    setEditingNotes(false);
    setNotesExpanded(false);
    setNotesOverflow(false);
    setTitleError(null);
    setNotesError(null);
    setTitleSaved(false);
    setNotesSaved(false);
    clearTimeout(titleSavedTimerRef.current);
    clearTimeout(notesSavedTimerRef.current);
    setDecisionFormOpen(false);
    setDecisionsExpanded(false);
    setGateFormOpen(false);
    setLinkFormOpen(false);
    setLinkRole("reference");
    setLinkRoleTouched(false);
    setLinkKind("");
    setLinkRef("");
    setLinkLabel("");
    setLinkUrl("");
    setQuickPasteUrl("");
    setQuickPasteError("");
    setHistoryAgentsExpanded(true);
    setExtRunFormOpen(false);
  }, [taskId, effectiveManager, owner]);

  useEffect(() => {
    if (detailRevealTick > 0) {
      setUserYieldedDetail(false);
      setDetailTab("overview");
    }
  }, [detailRevealTick]);

  useEffect(() => () => {
    clearTimeout(titleSavedTimerRef.current);
    clearTimeout(notesSavedTimerRef.current);
  }, []);

  // Reset drafts & load fresh cold-read detail + timeline whenever (owner, effectiveManager, taskId, reloadTick) changes.
  useEffect(() => {
    const ac = new AbortController();
    const existing = getCachedTaskDetail(effectiveManager, taskId);
    setDetail(existing?.detail ?? null);
    setTimeline(existing?.timeline ?? null);
    if (!editingTitleRef.current) setTitleDraft(existing?.detail.task.title ?? "");
    if (!editingNotesRef.current) setNotesDraft(existing?.detail.task.notes ?? "");
    setError(null);
    setLoading(!existing);

    const dedupe = reloadTick === 0;
    const initialManager = requestedManager || effectiveManager || undefined;

    const load = async () => {
      let detailDone = false;
      let resolvedManager = initialManager;
      let earlyTimeline: TaskTimeline | undefined;

      const fetchTimeline = (manager: string | undefined) => {
        readTaskTimeline(taskId, {
          manager,
          signal: ac.signal,
          owner,
          dedupe,
        })
          .then((tl) => {
            if (ac.signal.aborted || credentialOwner() !== owner) return;
            if (detailDone && manager !== resolvedManager) return;
            earlyTimeline = tl;
            setTimeline(tl);
            if (detailDone) setCachedTaskTimeline(resolvedManager, taskId, tl);
          })
          .catch(() => {
            // Keep detail visible even if timeline fails transiently.
          });
      };

      const fetchBindings = (manager: string | undefined) => {
        if (!manager) return;
        listExternalBindings(manager, { target_kind: "todo", target_id: taskId }, ac.signal)
          .then((res) => {
            if (ac.signal.aborted || credentialOwner() !== owner) return;
            if (detailDone && manager !== resolvedManager) return;
            setExternalBindings(Array.isArray(res?.bindings) ? res.bindings : []);
          })
          .catch(() => {
            // Older hubs or managers without external-source-bindings degrade silently.
            if (!ac.signal.aborted && credentialOwner() === owner && (!detailDone || manager === resolvedManager)) {
              setExternalBindings([]);
            }
          });
      };

      // Launch detail and timeline in parallel so the main task view avoids a sequential RTT waterfall,
      // while keeping optional external bindings gated on detail succeeding (avoids wasted calls on 404/offline).
      const detailPromise = readTaskDetail(taskId, {
        manager: requestedManager || undefined,
        signal: ac.signal,
        owner,
        dedupe,
      });
      fetchTimeline(initialManager);

      try {
        const fetched = await detailPromise;
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        detailDone = true;
        resolvedManager = fetched.task.manager || requestedManager || effectiveManager || undefined;
        setDetail(fetched);
        if (!editingTitleRef.current) setTitleDraft(fetched.task.title);
        if (!editingNotesRef.current) setNotesDraft(fetched.task.notes ?? "");
        const fetchedReviewAt = taskDecisionReviewAt(fetched.task);
        setDismissReceipt((prev) => {
          if (!prev) return null;
          if (isTerminalTaskPhase(fetched.task.phase)) return null;
          if (fetchedReviewAt && !sameInstant(fetchedReviewAt, prev.reviewAt)) return null;
          if (fetched.task.decision_review && !fetched.task.decision_review.dismissal_id) return null;
          return prev;
        });
        const managerChanged = resolvedManager !== initialManager;
        setCachedTaskDetail(resolvedManager, taskId, fetched, managerChanged ? undefined : earlyTimeline);
        setLoading(false);
        if (managerChanged) fetchTimeline(resolvedManager);
        fetchBindings(resolvedManager);
      } catch (err) {
        if (ac.signal.aborted || credentialOwner() !== owner) return;
        setError(err);
        setLoading(false);
      }
    };
    void load();
    return () => ac.abort();
  }, [taskId, requestedManager, effectiveManager, owner, reloadTick]);

  const reload = useCallback(() => {
    setReloadTick((n) => n + 1);
  }, []);

  useEffect(() => onTodoReadsChanged((change) => {
    if (typeof change === "object" && change.id === taskId && (!change.manager || change.manager === effectiveManager)) reload();
  }), [taskId, effectiveManager, reload]);

  const task = detail?.task;
  const rolesOn = useStore((s) => s.assistant?.collaboration_roles === true);
  const targetManager = task?.manager || requestedManager || undefined;
  const assistantDeliveryGate = useStore((s) =>
    s.assistant && sameManager(s.assistant.manager, targetManager) ? s.assistant.delivery_gate : undefined);
  // Hand to an Agent (D4, #24893): the To-dos page's own dialog, on the to-do with the task's id (one ledger, one id)
  const [handingOver, setHandingOver] = useState(false);
  // its chunk once there is a button to press, off the first screen
  const offersHandOver = Boolean(canWrite && detail?.task && !isTerminalTaskPhase(detail.task.phase) && !detail.task.agents.some((a) => !a.released_at && !a.dismissed_at));
  useEffect(() => {
    if (offersHandOver) void HandoverDialog.preload();
  }, [offersHandOver]);
  const machines = useStore((s) => s.machines);
  const plans = useFeed((s) => s.plans);
  const machineName = (id: string) => machines.find((m) => m.id === id)?.name ?? id;
  const now = useNow(60_000);
  // its supervisor waits for another task's result: that task by its name, a link once it was read (it may be gone)
  const parkedOn = task && !isTerminalTaskPhase(task.phase) && task.supervision?.state === "parked" ? task.supervision.parked?.handoff : undefined;
  const parkedTask = useReachableTask(parkedOn?.todo_id, targetManager);
  const handoverTodo = useMemo<Todo | undefined>(
    () =>
      task && {
        id: task.id,
        title: task.title,
        notes: task.notes,
        created_at: task.created_at,
        updated_at: task.updated_at,
        done_at: task.done_at,
        start_error: task.start_error,
        agents: task.agents,
        item_type: "task",
        ...(task.manager ? { manager: task.manager } : {}),
      },
    [task],
  );
  const notesBody = task?.notes?.trim() ?? "";

  useLayoutEffect(() => {
    const el = notesContentRef.current;
    if (!el || !notesBody || editingNotes) {
      setNotesOverflow(false);
      return;
    }
    const measure = () => {
      const sh = el.scrollHeight;
      if (sh > 0) {
        setNotesOverflow(sh > 2 * parseFloat(getComputedStyle(el.querySelector(".prose-j") ?? el).lineHeight) + 4);
      } else {
        setNotesOverflow(isLongNotesFallback(notesBody));
      }
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const obs = new ResizeObserver(measure);
    obs.observe(el);
    return () => obs.disconnect();
  }, [notesBody, editingNotes, notesExpanded, taskId]);
  const isMultiAssistant = multiManager(roster);
  const managerDisplayName = useMemo(() => {
    if (!isMultiAssistant) return undefined;
    const id = task?.manager || requestedManager;
    if (!id) return undefined;
    return roster?.managers.find((m) => m.id === id)?.name ?? id;
  }, [isMultiAssistant, roster, task?.manager, requestedManager]);

  const startEditTitle = () => {
    if (!task || !canWrite) return;
    titleSkipBlurRef.current = false;
    setTitleDraft(titleError ? titleDraft : task.title);
    setTitleError(null);
    setEditingTitle(true);
    requestAnimationFrame(() => {
      const el = titleInputRef.current;
      if (!el) return;
      el.focus();
      const len = el.value.length;
      el.setSelectionRange(len, len);
    });
  };

  const cancelEditTitle = () => {
    if (!task) return;
    titleSkipBlurRef.current = true;
    setTitleDraft(task.title);
    setTitleError(null);
    setEditingTitle(false);
  };

  const commitTitleEdit = async () => {
    if (!task || !canWrite || savingTitle) return;
    const trimmed = titleDraft.trim();
    if (!trimmed) {
      setTitleDraft(task.title);
      setTitleError(null);
      setEditingTitle(false);
      return;
    }
    if (trimmed === task.title) {
      setTitleDraft(task.title);
      setTitleError(null);
      setEditingTitle(false);
      return;
    }
    setSavingTitle(true);
    setTitleError(null);
    try {
      const reply = await editTask(task.id, { title: trimmed }, targetManager);
      applyTaskWrittenToCache(reply.task);
      setDetail((cur) => (cur && cur.task.id === task.id ? { ...cur, task: { ...cur.task, title: reply.task.title, updated_at: reply.task.updated_at } } : cur));
      setTitleDraft(reply.task.title);
      setEditingTitle(false);
      setTitleSaved(true);
      clearTimeout(titleSavedTimerRef.current);
      titleSavedTimerRef.current = setTimeout(() => setTitleSaved(false), 2000);
      onMutated?.();
      reload();
    } catch (err) {
      const msg = t("tasks-core.save_failed", { error: errorText(err) });
      setTitleError(msg);
      toast(msg, "error");
    } finally {
      setSavingTitle(false);
    }
  };

  const startEditNotes = () => {
    if (!task || !canWrite) return;
    notesSkipBlurRef.current = false;
    setNotesDraft(notesError ? notesDraft : (task.notes ?? ""));
    setNotesError(null);
    setEditingNotes(true);
    requestAnimationFrame(() => {
      const el = notesInputRef.current;
      if (!el) return;
      el.focus();
      const len = el.value.length;
      el.setSelectionRange(len, len);
    });
  };

  const cancelEditNotes = () => {
    if (!task) return;
    notesSkipBlurRef.current = true;
    setNotesDraft(task.notes ?? "");
    setNotesError(null);
    setEditingNotes(false);
  };

  const commitNotesEdit = async () => {
    if (!task || !canWrite || savingNotes) return;
    const serverNotes = task.notes ?? "";
    if (notesDraft === serverNotes) {
      setNotesError(null);
      setEditingNotes(false);
      return;
    }
    setSavingNotes(true);
    setNotesError(null);
    try {
      const reply = await editTask(task.id, { notes: notesDraft }, targetManager);
      applyTaskWrittenToCache(reply.task);
      setDetail((cur) => (cur && cur.task.id === task.id ? { ...cur, task: { ...cur.task, notes: reply.task.notes, updated_at: reply.task.updated_at } } : cur));
      setNotesDraft(reply.task.notes ?? "");
      setEditingNotes(false);
      setNotesSaved(true);
      clearTimeout(notesSavedTimerRef.current);
      notesSavedTimerRef.current = setTimeout(() => setNotesSaved(false), 2000);
      onMutated?.();
      reload();
    } catch (err) {
      const msg = t("tasks-core.save_failed", { error: errorText(err) });
      setNotesError(msg);
      toast(msg, "error");
    } finally {
      setSavingNotes(false);
    }
  };

  const runAction = useCallback(
    async (key: string, fn: () => Promise<void>) => {
      if (busyAction) return;
      setBusyAction(key);
      try {
        await fn();
      } catch (err) {
        if (err instanceof ApiError && err.code === "execution_permission_changed") {
          toast(t("assistant-decisionrow.execution_changed"), "error");
          reload();
        } else if (err instanceof ApiError && err.code === "todo_accept_delivery_changed") {
          reload();
          onMutated?.();
        } else if (err instanceof ApiError && err.status === 409 && err.code === "ask_stale") {
          toast(t("tasks-core.ask_stale"), "ok");
          reload();
          onMutated?.();
        } else if (recordedRefusal(err)) { // kept, refused before anything was typed: answering again sends it (#25289)
          toast(t("assistant-brief.recorded_refused"));
          reload();
        } else {
          toast(t("tasks-core.action_failed", { error: errorText(err) }), "error");
        }
      } finally {
        setBusyAction(null);
      }
    },
    [busyAction, onMutated, reload],
  );

  const toggleDone = useCallback(() => {
    if (!task || !canWrite) return;
    const nextDone = !isTerminalTaskPhase(task.phase);
    void runAction("done", async () => {
      if (nextDone && task.close_guard?.code === "investigation_handoff_open") {
        if (await cancelFollowUp(task, "POST", targetManager)) {
          toast(t("task-story.event_cancelled"), "ok");
          onMutated?.();
          reload();
        }
        return;
      }
      const reply = await editTask(task.id, { done: nextDone }, targetManager);
      applyTaskWrittenToCache(reply.task);
      // closed while its Agent still runs something (#25811): say what, with View and Undo
      const undo = () => void editTask(task.id, { done: false }, targetManager).then((r) => { applyTaskWrittenToCache(r.task); reload(); }, () => {});
      if (!nextDone || !sayStillRunning(reply.still_running, task.title, false, undo)) toast(t(nextDone ? "tasks-core.marked_done" : "tasks-core.reopened"), "ok");
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const toggleQuiet = useCallback(() => {
    if (!task || !canWrite) return;
    const nextQuiet = !task.quiet;
    void runAction("quiet", async () => {
      const reply = await setTaskQuiet(task.id, nextQuiet, targetManager);
      applyTaskWrittenToCache(reply.task);
      toast(t(nextQuiet ? "tasks-core.quiet_enabled" : "tasks-core.quiet_disabled"), "ok");
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const runDoneCheck = useCallback(() => {
    if (!task || !canWrite) return;
    void runAction("done-check", async () => {
      const res = await doneCheckTask(task.id, true, targetManager);
      const verdict = res.verdict || "ok";
      toast(
        res.applied
          ? t("tasks-core.done_check_applied", { verdict })
          : t("tasks-core.done_check_result", { verdict }),
        "ok",
      );
      onMutated?.();
      reload();
    });
  }, [task, canWrite, runAction, targetManager, onMutated, reload]);

  const confirmDelete = () => {
    if (!task || !canWrite) return;
    void runAction("delete", async () => {
      if (task.close_guard?.code === "investigation_handoff_open") {
        if (!await cancelFollowUp(task, "DELETE", targetManager)) return;
      } else await deleteTask(task.id, targetManager);
      removeTaskFromCache(targetManager, task.id);
      setDeleteDialogOpen(false);
      toast(t("tasks-core.deleted"), "ok");
      onDeleted?.();
      onMutated?.();
    });
  };

  // Loop 3: Ask & Decision interactions
  const ask = task ? openAsk({ ask: task.ask ?? undefined }) : undefined;
  const currentReviewAt = taskDecisionReviewAt(task);
  const serverDismissal =
    task?.decision_review?.dismissal_id &&
    (!currentReviewAt || sameInstant(task.decision_review.review_at, currentReviewAt))
      ? { dismissalId: task.decision_review.dismissal_id, reviewAt: task.decision_review.review_at }
      : null;
  const localDismissal =
    dismissReceipt && (!currentReviewAt || sameInstant(dismissReceipt.reviewAt, currentReviewAt))
      ? dismissReceipt
      : null;
  const activeDismissal = serverDismissal ?? localDismissal;
  const decisionIsDismissed = Boolean(activeDismissal && ask?.outcome === "decide");
  const round = task && laterRound({ ask: task.ask ?? undefined, decision_review: task.decision_review ?? undefined });
  const later = task?.decision_later?.round_at === round ? task?.decision_later : undefined;
  const showProgressTimeline = useStore((s) => hubHas(s.features, "todo_timeline"));
  const canWriteLater = canWrite && roster?.managers.some((m) =>
    m.id === (targetManager ?? effectiveManager) && m.online && m.tasks_decision_later_v1 === true) === true;
  const laterAction = useDecisionLater({
    id: task?.id, manager: targetManager, round, core: { canWrite: canWriteLater },
    onSaved: (value) => {
      const cached = getCachedTaskDetail(targetManager, taskId)?.detail;
      if (cached && laterRound({
        ask: cached.task.ask ?? undefined, decision_review: cached.task.decision_review ?? undefined,
      }) === round) {
        setCachedTaskDetail(targetManager, taskId, { ...cached, task: { ...cached.task, decision_later: value } });
      }
      onMutated?.();
      reload();
    },
  });
  const taskTodo = useMemo<Todo | undefined>(() => {
    if (!task) return undefined;
    const mapped = taskDetailStoryTodo(task);
    return targetManager ? { ...mapped, manager: targetManager } : mapped;
  }, [task, targetManager]);
  const isUserCheck = Boolean(
    task &&
    taskTodo &&
    !isTerminalTaskPhase(task.phase) &&
    !task.done_at &&
    reviewState(taskTodo) === "user_check",
  );
  const acceptanceRecheck = task?.supervision?.acceptance_recheck;
  const userCheckFallbackAsk: TodoAsk | undefined =
    isUserCheck && !ask && !activeDismissal && task
      ? {
          verdict: task.supervision?.reviews?.at(-1)?.note?.trim() || t("assistant-tasks.review_user_check"),
          asked_at: "",
        }
      : undefined;
  const visibleAsk = decisionIsDismissed || later ? undefined : (ask ?? userCheckFallbackAsk);
  const expiredQuestions = visibleAsk?.questions;
  const isExpiredQuestionAsk = Boolean(expiredQuestions?.length);
  const rawOptions = visibleAsk ? askOptions(visibleAsk) : [];
  const options: TodoDecisionOption[] = rawOptions.length > 0
    ? rawOptions
    : isExpiredQuestionAsk && expiredQuestions?.length === 1 && !expiredQuestions[0].multi_select && expiredQuestions[0].options?.length
      ? expiredQuestions[0].options
          .filter((o) => o && typeof o.label === "string" && o.label.trim())
          .map((o) => ({ label: o.label, leads_to: o.description ?? "" }))
      : [];
  const execution = useExecutionChoice(taskId, options, visibleAsk?.asked_at, targetManager);
  const recommendation = visibleAsk?.recommend;
  const recommendedOption = recommendation ? options.find((opt) => opt.label === recommendation) ?? options.find((opt) => opt.id === recommendation) : undefined;
  const primaryExecution = primaryExecutionOption(options, recommendedOption);
  const takeKind = visibleAsk ? askTake(visibleAsk) : undefined;
  const decisionAskId = visibleAsk?.asked_at ? `todo:decision@${visibleAsk.asked_at}` : undefined;
  // a blocked round (#25490) takes only its recorded answer again; Don't handle hands it to the supervisor (#25534)
  const kept = blockedChoice(visibleAsk);
  const showGoalReturn = Boolean(
    visibleAsk &&
    taskTodo &&
    !kept &&
    options.length === 0 &&
    takeKind &&
    (isUserCheck || takeKind === "accept") &&
    (!visibleAsk.outcome || (isUserCheck && visibleAsk.outcome === "done")),
  );
  useEffect(() => {
    if (showGoalReturn) void GoalReturn.preload();
  }, [showGoalReturn]);

  // What an answer the hub took says (#25289): on its way while recorded and not yet with the Agent, recorded for the
  // supervisor when no Agent could take it, answered once the Agent has it.
  const answeredToast = (delivered: string | undefined) => {
    const taken = answerTaken(delivered);
    if (taken === "pending") toast(t("assistant-brief.recorded_pending_delivery"));
    else toast(t(taken === "recorded" ? "assistant-brief.recorded_not_delivered" : "tasks-core.ask_answered"), "ok");
  };

  const answerAskOption = (answer: { option: string; execution_mode?: string; execution_revision?: string }) => {
    if (!task || !ask || !canWrite) return;
    void runAction(`opt:${answer.option}`, async () => {
      const res = decisionAskId && ask.outcome === "decide"
        ? await answerTaskAsk(task.id, decisionAskId, answer, targetManager)
        : await acceptTask(task.id, { asked_at: ask.asked_at, ...answer }, targetManager);
      answeredToast(res?.delivered);
      onMutated?.();
      reload();
    });
  };

  const answerAskResponse = (response: AskResponse) => {
    if (!task || !ask || !canWrite) return;
    void runAction(`resp:${response}`, async () => {
      const res = decisionAskId && ask.outcome === "decide"
        ? await answerTaskAsk(task.id, decisionAskId, { response }, targetManager)
        : await acceptTask(task.id, { asked_at: ask.asked_at, response }, targetManager);
      answeredToast(res?.delivered);
      onMutated?.();
      reload();
    });
  };

  const answerAskText = () => {
    if (!task || !decisionAskId || !canWrite) return;
    const text = askReplyText.trim();
    if (!text) return;
    void runAction("ask-text", async () => {
      const res = await answerTaskAsk(task.id, decisionAskId, { text }, targetManager);
      setAskReplyText("");
      answeredToast(res?.delivered);
      onMutated?.();
      reload();
    });
  };

  const acceptCurrentAsk = () => {
    if (!task || !visibleAsk || !canWrite || returnBusy || acceptanceRecheck) return;
    void runAction("accept", async () => {
      let stillRunning;
      if (ask) {
        const reply = await acceptTask(task.id, { asked_at: ask.asked_at }, targetManager);
        stillRunning = reply?.still_running;
      } else {
        const reply = await editTask(task.id, { done: true }, targetManager);
        applyTaskWrittenToCache(reply.task);
        stillRunning = reply.still_running;
      }
      const undo = () => void editTask(task.id, { done: false }, targetManager).then((r) => { applyTaskWrittenToCache(r.task); reload(); }, () => {});
      if (!sayStillRunning(stillRunning, task.title, true, undo)) toast(t("tasks-core.ask_answered"), "ok");
      onMutated?.();
      reload();
    });
  };

  const handleAskReturned = useCallback(() => {
    onMutated?.();
    reload();
  }, [onMutated, reload]);

  const handleDismissAsk = () => {
    if (!task || !ask || !canWrite) return;
    const reviewAt = taskDecisionReviewAt(task) || ask.asked_at;
    if (!reviewAt) return;
    const dismissedTaskId = task.id;
    const dismissedManager = targetManager;
    const dismissedOwner = owner;
    void runAction("dismiss", async () => {
      const res = await dismissTaskDecision(dismissedTaskId, reviewAt, dismissedManager);
      const receipt = res.dismissal_id
        ? { dismissalId: res.dismissal_id, reviewAt: res.review_at || reviewAt }
        : null;
      if (receipt) {
        setDismissReceipt(receipt);
        setDetail((cur) =>
          cur && cur.task.id === dismissedTaskId
            ? {
                ...cur,
                task: {
                  ...cur.task,
                  decision_review: { review_at: receipt.reviewAt, dismissal_id: receipt.dismissalId },
                },
              }
            : cur,
        );
      }
      toast(
        t("tasks-core.ask_answered"),
        "ok",
        receipt
          ? {
              label: t("tasks-core.ask_undo_dismiss"),
              run: async () => {
                if (credentialOwner() !== dismissedOwner) return;
                try {
                  const restored = await undoDismissTaskDecision(
                    dismissedTaskId,
                    receipt.reviewAt,
                    receipt.dismissalId,
                    dismissedManager,
                  );
                  setDismissReceipt((cur) => (cur?.dismissalId === receipt.dismissalId ? null : cur));
                  setDetail((cur) =>
                    cur && cur.task.id === dismissedTaskId
                      ? {
                          ...cur,
                          task: {
                            ...cur.task,
                            decision_review: { review_at: restored.review_at || receipt.reviewAt },
                          },
                        }
                      : cur,
                  );
                  onMutated?.();
                  reload();
                } catch (err) {
                  if (credentialOwner() === dismissedOwner) {
                    toast(t("tasks-core.action_failed", { error: errorText(err) }), "error");
                  }
                }
              },
            }
          : undefined,
      );
      onMutated?.();
      reload();
    });
  };

  const handleUndoDismiss = () => {
    if (!task || !activeDismissal || !canWrite) return;
    const receipt = activeDismissal;
    const undoneTaskId = task.id;
    void runAction("undo-dismiss", async () => {
      const restored = await undoDismissTaskDecision(undoneTaskId, receipt.reviewAt, receipt.dismissalId, targetManager);
      setDismissReceipt((cur) => (cur?.dismissalId === receipt.dismissalId ? null : cur));
      setDetail((cur) =>
        cur && cur.task.id === undoneTaskId
          ? {
              ...cur,
              task: {
                ...cur.task,
                decision_review: { review_at: restored.review_at || receipt.reviewAt },
              },
            }
          : cur,
      );
      onMutated?.();
      reload();
    });
  };

  const handBlockedAnswer = () => {
    if (!task || !decisionAskId || !canWrite) return;
    void runAction("dismiss", async () => {
      const res = await answerTaskAsk(task.id, decisionAskId, { outcome: "decline" }, targetManager);
      answeredToast(res?.delivered);
      onMutated?.();
      reload();
    });
  };

  // Retry, or "Use … instead" on another launcher of its computer when `launcher` is given (#10365, #24265)
  const handleRetryStart = (launcher?: string) => {
    if (!task || !canWrite) return;
    void runAction(launcher ? "retry-launcher" : "retry", async () => {
      await retryTaskStart(task.id, launcher ? { launcher } : undefined, targetManager);
      toast(t("tasks-core.retried"), "ok");
      onMutated?.();
      reload();
    });
  };

  const submitDecision = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const question = decisionQuestion.trim();
    const choice = decisionChoice.trim();
    if (!question || !choice) return;
    void runAction("record-decision", async () => {
      await recordTaskDecision(
        task.id,
        { question, choice, ...(decisionReason.trim() ? { reason: decisionReason.trim() } : {}) },
        targetManager,
      );
      setDecisionQuestion("");
      setDecisionChoice("");
      setDecisionReason("");
      setDecisionFormOpen(false);
      setDecisionsExpanded(true);
      toast(t("tasks-core.decision_saved"), "ok");
      reload();
    });
  };

  // Loop 4: Gates & Links. What the task waits for (TaskBlockers.tsx, #26743).
  const addGate = (input: TaskGateInput) => {
    if (!task || !canWrite) return;
    void runAction("add-gate", async () => {
      await addTaskGate(task.id, input, targetManager);
      setGateFormOpen(false);
      toast(t("tasks-core.gate_added"), "ok");
      onMutated?.();
      reload();
    });
  };
  const finishGate = (gateId: string, done: boolean) => {
    if (!task) return;
    void runAction(`${done ? "sat" : "rmg"}:${gateId}`, async () => {
      await (done ? satisfyTaskGate : removeTaskGate)(task.id, gateId, targetManager);
      toast(t(done ? "tasks-core.gate_satisfied" : "tasks-core.gate_removed"), "ok");
      onMutated?.();
      reload();
    });
  };

  const detectedLinkUrl = useMemo(() => parseExternalSourceUrl(linkUrl), [linkUrl]);

  const submitLink = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const parsed = parseExternalSourceUrl(linkUrl);
    const kind = linkKind.trim() || parsed?.kind || "";
    const external_ref = linkRef.trim() || parsed?.external_ref || "";
    const resolvedUrl = parsed?.url || linkUrl.trim();
    if (!kind || !external_ref) return;
    void runAction("add-link", async () => {
      await addTaskLink(
        task.id,
        {
          kind,
          external_ref,
          role: linkRole,
          ...(linkLabel.trim() ? { label: linkLabel.trim() } : {}),
          ...(resolvedUrl ? { url: resolvedUrl } : {}),
        },
        targetManager,
      );
      setLinkKind("");
      setLinkRef("");
      setLinkLabel("");
      setLinkUrl("");
      setLinkRole("reference");
      setLinkRoleTouched(false);
      setLinkFormOpen(false);
      toast(t("tasks-core.link_added"), "ok");
      onMutated?.();
      reload();
    });
  };

  const submitQuickRepoLink = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const raw = quickPasteUrl.trim();
    if (!raw) return;
    const parsed = parseQuickRepoItemUrl(raw);
    if (!parsed) {
      setQuickPasteError(t("tasks-core.link_quick_paste_invalid"));
      return;
    }
    setQuickPasteError("");
    void runAction("quick-link", async () => {
      await addTaskLink(
        task.id,
        {
          kind: parsed.kind,
          external_ref: parsed.external_ref,
          role: parsed.role,
          url: parsed.url,
        },
        targetManager,
      );
      setQuickPasteUrl("");
      toast(t("tasks-core.link_added"), "ok");
      onMutated?.();
      reload();
    });
  };

  // Loop 5: External run & agent open/unbind
  const openExternalRunEditor = () => {
    const current = task?.external_run;
    setExtSource(current?.source ?? "");
    setExtRunId(current?.run_id ?? "");
    const parsedStatus = current ? parseTaskExternalRunStatus(current.status) : "running";
    setExtStatus(typeof parsedStatus === "string" ? parsedStatus : "running");
    setExtSummary(current?.summary ?? "");
    setExtUrl(current?.url ?? "");
    setExtRunFormOpen(true);
  };

  const submitExternalRun = (e: React.FormEvent) => {
    e.preventDefault();
    if (!task || !canWrite) return;
    const source = extSource.trim();
    const runId = extRunId.trim();
    if (!source || !runId) return;
    void runAction("put-external-run", async () => {
      const reply = await putTaskExternalRun(
        task.id,
        {
          source: taskExternalRunSource(source),
          run_id: taskExternalRunID(runId),
          status: extStatus,
          updated_at: new Date().toISOString(),
          ...(extSummary.trim() ? { summary: extSummary.trim() } : {}),
          ...(extUrl.trim() ? { url: extUrl.trim() } : {}),
        },
        targetManager,
      );
      applyTaskWrittenToCache(reply.task);
      setExtRunFormOpen(false);
      toast(t("tasks-core.external_run_saved"), "ok");
      onMutated?.();
      reload();
    });
  };

  const handleSlotOpenTask = useCallback(
    (nextId: string, nextManager?: string) => {
      const resolvedManager = nextManager || targetManager;
      if (onOpenTask) {
        onOpenTask(nextId, resolvedManager);
        return;
      }
      navigate({
        name: "tasks",
        id: nextId,
        ...(resolvedManager ? { manager: resolvedManager } : {}),
      });
    },
    [onOpenTask, targetManager],
  );

  const handleSlotMutated = useCallback(() => {
    onMutated?.();
    reload();
  }, [onMutated, reload]);

  const openAgentSession = (agent: TodoAgent) => {
    openFromPage({ name: "session", mid: agent.machine_id, sid: agent.session_id });
  };

  // A linked session stays in the active list while it is still there, in link order (task-linked-agents.ts).
  const linkedAgents = useMemo(
    () => splitLinkedAgents(task?.agents, task?.done_at, agentLookup),
    [task?.agents, task?.done_at, agentLookup],
  );
  const { activeAgents, historyAgents } = linkedAgents;
  // The header's Open goes to the session that most needs a look, not just the first one linked.
  const primaryActiveAgent = useMemo(() => primaryOf(activeAgents), [activeAgents]);
  // The session pane beside the detail (#30043): the Agent picked with Show here while still linked, else the primary
  // one, else the latest past one. When the task needs owner verification or an ask answer in the detail view (#41235),
  // keep the detail pane visible until the owner explicitly switches to the Agent session for this task.
  const taskNeedsDetailReview = Boolean(
    !later && (
      isUserCheck ||
      Boolean(visibleAsk) ||
      (loading && !task && preferDetailWhileLoading)
    ),
  );
  const panes = layoutPanes && taskNeedsDetailReview && !userYieldedDetail
    ? withTaskDetailPreferred(layoutPanes)
    : layoutPanes;
  const paneOn = Boolean(panes?.available);
  const paneTaskKey = taskCompositeKey(task?.manager || effectiveManager, taskId);
  const pickedAgent = useShownTaskAgentRef(paneTaskKey);
  const paneAgent = useMemo(() => (paneOn ? paneAgentOf(linkedAgents, pickedAgent) : undefined), [paneOn, linkedAgents, pickedAgent]);
  const paneAgentRef = paneAgent ? agentRefOf(paneAgent) : undefined;
  const paneDot = paneDotState(activeAgents.find((a) => agentRefOf(a.agent) === paneAgentRef)?.state);
  const showAgentHere = (ag: TodoAgent) => {
    showTaskAgent(paneTaskKey, agentRefOf(ag));
    setUserYieldedDetail(true);
    if (panes && !panes.session) setTaskSessionFolded(false);
  };
  const taskTerminal = Boolean(task && isTerminalTaskPhase(task.phase));
  const canHandOffInHeader = Boolean(canWrite && task && !taskTerminal && !primaryActiveAgent);
  const canStartPipeline = Boolean(rolesOn && canWrite && task && !taskTerminal && !task.done_at && !task.cancelled_at && !task.role_pipeline && !pipelineStarted);
  const startPipeline = async (stages: RolePipelineStage[]) => {
    if (!task) return;
    setPipelineBusy(true);
    setPipelineError("");
    try {
      await startRolePipeline(task.id, task.manager, stages, 2);
      announceRolePipelineChange(task.id);
      setPipelineStarted(true);
      setPipelineDialog(false);
      toast(t("role-pipeline.started"), "ok");
      reload();
    } catch (e) {
      setPipelineError(errorText(e));
    } finally {
      setPipelineBusy(false);
    }
  };

  const tabActions = useMemo(() => {
    const items = new Map(tabbed ? tools : undefined);
    if (tabbed && canWrite && task) {
      if (!taskTerminal) items.set("core/tasks.add-gate", {
        key: "add-gate", label: t("tasks-core.add_prerequisite"), icon: "link",
        onSelect: () => { setDetailTab("overview"); setGateFormOpen(true); },
      });
      if (!detail?.decisions?.length) items.set("core/tasks.add-decision", {
        key: "add-decision", label: t("tasks-core.decision_add"), icon: "plus",
        onSelect: () => { setDetailTab("overview"); setDecisionFormOpen(true); },
      });
      if (!task.external_run) items.set("core/tasks.external-run", {
        key: "external-run", label: t("tasks-core.external_run_edit"), icon: "external",
        onSelect: () => { setDetailTab("overview"); openExternalRunEditor(); },
      });
    }
    return items;
  }, [tabbed, tools, taskTerminal, detail?.decisions, canWrite, task]);

  // The shared registered core/tasks.role-pipeline action renders through the projected overflow or pinned loop.
  const rolePipelineUpgrade = canStartPipeline ? new TaskPipelineUpgradeItem(() => { setPipelineError(""); setPipelineDialog(true); }) : undefined;
  const actionable = (entryId: TasksDetailHeaderActionID) => entryId === TASKS_ROLE_PIPELINE ? rolePipelineUpgrade : tabActions.get(entryId);
  const moreMenuItems: MenuItem[] = [];
  for (const entryId of detailPlacement.moreHeader) {
    const tabAction = actionable(entryId);
    if (tabAction) {
      moreMenuItems.push(tabAction);
    } else if (entryId === TASKS_DONE_CHECK && canWrite && task) {
      moreMenuItems.push(
        // projected overflow entry for core/tasks.done-check
        {
          key: "done-check",
          label: t("tasks-core.action_done_check"),
          icon: "check",
          disabled: busyAction === "done-check",
          onSelect: runDoneCheck,
        },
      );
    } else if (entryId === TASKS_QUIET && canWrite && task) {
      moreMenuItems.push(
        // projected overflow entry for core/tasks.quiet
        {
          key: "quiet",
          label: task.quiet ? t("tasks-core.action_quiet_off") : t("tasks-core.action_quiet_on"),
          icon: task.quiet ? "bell" : "bellOff",
          disabled: busyAction === "quiet",
          onSelect: toggleQuiet,
        },
      );
    } else if (entryId === TASKS_HANDOFF && canHandOffInHeader) {
      moreMenuItems.push(
        // projected overflow entry for core/tasks.handoff
        {
          key: "hand-over",
          label: t("tasks-core.action_hand_over"),
          icon: "hand",
          onSelect: () => setHandingOver(true),
        },
      );
    } else if (entryId === TASKS_REFRESH) {
      moreMenuItems.push(
        // projected overflow entry for core/tasks.refresh
        {
          key: "refresh",
          label: t("tasks-core.refresh"),
          icon: "retry",
          divider: moreMenuItems.length > 0,
          onSelect: reload,
        },
      );
    } else if (entryId === TASKS_DELETE && canWrite && task) {
      moreMenuItems.push(
        // projected overflow entry for core/tasks.delete
        {
          key: "delete",
          label: t("tasks-core.action_delete"),
          icon: "trash",
          danger: true,
          divider: moreMenuItems.length > 0,
          disabled: busyAction === "delete",
          onSelect: () => setDeleteDialogOpen(true),
        },
      );
    }
  }

  const [unlinkRef, setUnlinkRef] = useState<string>();
  useEffect(() => setUnlinkRef(undefined), [paneTaskKey, tabbed]);
  const unlinkAgent = canWrite && tabbed && unlinkRef ? task?.agents?.find(a => agentRefOf(a) === unlinkRef) : undefined;
  const unlink = (ag: TodoAgent) => runAction(`ub:${agentRefOf(ag)}`, async () => {
    await unbindTaskAgent(task!.id, ag.machine_id, ag.session_id, targetManager);
    setUnlinkRef(undefined);
    toast(t("tasks-core.agent_unlinked"), "ok");
    onMutated?.();
    reload();
  });

  const renderLinkedAgentRow = (
    ag: TodoAgent,
    { active, pillTone, pillLabel }: { active: boolean; pillTone: LinkedAgentTone; pillLabel: string },
  ) => (
    <li
      key={`${ag.machine_id}/${ag.session_id}`}
      className="task-detail-agent-row"
      data-testid="task-agent-row"
      data-agent-active={active ? "true" : "false"}
      data-shown={paneOn && panes?.session && paneAgentRef === agentRefOf(ag) ? "true" : undefined}
    >
      {tabbed ? (
        // same linked session navigation as the two controls below
        <button className="task-agent-open" type="button"
          data-testid={paneOn ? "task-agent-show-here" : "task-agent-open"}
          title={t(paneOn ? "tasks-core.agent_show_here" : "tasks-core.agent_open")}
          onClick={() => paneOn ? showAgentHere(ag) : openAgentSession(ag)}>
          <Icon name={active ? "clock" : "check"} size={16} className={active ? "text-accent-ink" : "text-green"} />
          <span>
            {ag.title?.trim() || agentLookup(ag.machine_id, ag.session_id)?.title || t("todo-timeline.agent")}
            <span className="block text-meta text-ink-2">{[pillLabel, machineName(ag.machine_id)].filter(Boolean).join(" · ")}</span>
          </span>
          <Icon name="chevronRight" size={15} className="text-ink-3" />
        </button>
      ) : (
      <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-2 gap-y-0.5">
        <Icon name="agent" size={14} className={cx("shrink-0", active ? "text-ink-2" : "text-ink-3")} />
        <span className={cx("truncate text-meta font-medium", active ? "text-ink" : "text-ink-2")}>
          {ag.title?.trim() || ag.session_id}
        </span>
        <span className="tasks-core-pill" data-tone={pillTone}>
          {pillLabel}
        </span>
        <span className="truncate text-submeta text-ink-3">
          {[machineName(ag.machine_id), ag.agent && agentName(ag.agent), ago(ag.linked_at)].filter(Boolean).join(" · ")}
        </span>
      </div>
      )}
      <div className="flex shrink-0 items-center gap-1.5">
        {!tabbed && (paneOn ? (
          // shows a linked Agent session in the Tasks page's session pane (#30043)
          <Button
            tone={active ? "secondary" : "quiet"}
            size="sm"
            icon="chat"
            testId="task-agent-show-here"
            onClick={() => showAgentHere(ag)}
            className="whitespace-nowrap"
          >
            {t("tasks-core.agent_show_here")}
          </Button>
        ) : (
          // opens a linked Agent session from core/tasks.detail-content
          <Button
            tone={active ? "secondary" : "quiet"}
            size="sm"
            icon="arrowUpRight"
            onClick={() => openAgentSession(ag)}
          >
            {t("tasks-core.agent_open")}
          </Button>
        ))}
        {canWrite && (
          // unlinks an Agent session inside core/tasks.detail-content
          <Button
            tone="quiet"
            size="sm"
            title={tabbed ? t("tasks-core.agent_unbind") : undefined}
            busy={busyAction === `ub:${ag.machine_id}/${ag.session_id}`}
            onClick={() => tabbed ? setUnlinkRef(agentRefOf(ag)) : void unlink(ag)}
          >
            {tabbed ? <><Icon name="x" size={13} /><span className="sr-only">{t("tasks-core.agent_unbind")}</span></> : t("tasks-core.agent_unbind")}
          </Button>
        )}
      </div>
    </li>
  );

  const externalSources = useMemo(
    () => partitionExternalSources(detail?.links ?? [], boundRepositories, externalBindings),
    [detail?.links, boundRepositories, externalBindings],
  );
  const totalExternalSourceCount = useMemo(
    () => externalSources.repoGroups.reduce((sum, g) => sum + g.items.length, 0) + externalSources.otherItems.length,
    [externalSources],
  );

  const decisionGroups = useMemo(
    () => groupTaskDecisions(detail?.decisions ?? []),
    [detail?.decisions],
  );
  const hasMoreDecisions = decisionGroups.length > DEFAULT_VISIBLE_DECISION_GROUPS;
  const visibleDecisionGroups =
    hasMoreDecisions && !decisionsExpanded
      ? decisionGroups.slice(0, DEFAULT_VISIBLE_DECISION_GROUPS)
      : decisionGroups;
  const hiddenDecisionCount = useMemo(
    () =>
      hasMoreDecisions
        ? decisionGroups
            .slice(DEFAULT_VISIBLE_DECISION_GROUPS)
            .reduce((sum, group) => sum + group.entries.length, 0)
        : 0,
    [decisionGroups, hasMoreDecisions],
  );

  // ── Error & Loading states (strict 404 vs preserved URL + Retry) ──────────

  const showRailToggle = Boolean(!onBack && onToggleRail);
  const showMobileSidebarToggle = Boolean(onToggleSidebar && !onBack && !showRailToggle);

  const fallbackHeaderBar = (onBack || showRailToggle || showMobileSidebarToggle) && (
    <header
      className={cx("tasks-core-detail-bar", !onBack && !showRailToggle && "lg:hidden")}
      data-testid="task-detail-fallback-bar"
    >
      <div className="flex min-w-0 items-center gap-2">
        {showRailToggle && onToggleRail && (
          <TasksRailToggle
            collapsed={railCollapsed}
            onToggle={onToggleRail}
            testId="tasks-toggle-rail"
          />
        )}
        {showMobileSidebarToggle && onToggleSidebar && (
          // keeps the sidebar reachable on narrow task detail screens
          <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        )}
        {onBack && (
          // returns from task detail to the task list on narrow screens
          <Button tone="quiet" size="sm" icon="arrowLeft" onClick={onBack} className="whitespace-nowrap">
            {t("tasks-core.back_to_list")}
          </Button>
        )}
      </div>
      {/* reloads the task detail from the loading/error fallback bar */}
      <IconButton icon="retry" label={t("tasks-core.refresh")} onClick={reload} />
    </header>
  );

  // Beside the session pane (#30043): the detail and the selected task's session, with the page's pane toggles. A task
  // still loading keeps the panes where they were, so selecting another task does not make them jump.
  const detailPaneId = `task-detail-pane-${taskId}`;
  const sessionPaneId = `task-session-pane-${taskId}`;
  const withPanes = (detailNode: ReactNode) => {
    if (!panes?.available) return detailNode;
    return (
      <TaskPanes
        panes={panes}
        detailId={detailPaneId}
        sessionId={sessionPaneId}
        detail={detailNode}
        session={
          <TaskSessionPane
            tabbed={tabbed}
            panes={panes}
            task={task ? { id: task.id, title: task.title, manager: task.manager || targetManager } : undefined}
            agent={paneAgent}
            detailId={detailPaneId}
            railCollapsed={railCollapsed}
            onToggleRail={onToggleRail}
            onHandOver={offersHandOver ? () => setHandingOver(true) : undefined}
            onOpenTask={handleSlotOpenTask}
          />
        }
      />
    );
  };

  if (loading && !task) {
    return withPanes(
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-loading"
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {fallbackHeaderBar}
        <div className="flex flex-1 items-center justify-center p-6">
          <Loading />
        </div>
      </div>,
    );
  }

  if (error && !task) {
    if (isTaskNotFoundError(error)) {
      return (
        <div
          className="tasks-core-detail-pane @container"
          data-testid="task-detail-deleted"
          data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
        >
          {fallbackHeaderBar}
          <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
            <Icon name="info" size={24} className="text-ink-3" />
            <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.detail_deleted_title")}</h2>
            <p className="max-w-sm text-meta text-ink-2">{t("tasks-core.detail_deleted_body")}</p>
            {/* returns to the tasks list when the task was deleted */}
            <Button tone="secondary" onClick={() => navigate({ name: "tasks" })}>
              {t("tasks-core.return_to_tasks")}
            </Button>
          </div>
        </div>
      );
    }

    if (isTasksContractsUnavailableError(error)) {
      return (
        <div
          className="tasks-core-detail-pane @container"
          data-testid="task-detail-unavailable"
          data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
        >
          {fallbackHeaderBar}
          <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center">
            <Icon name="target" size={24} className="text-ink-3" />
            <h2 className="text-card-title font-semibold text-ink">{t("tasks-core.kernel_off_title")}</h2>
            <p className="max-w-sm text-meta text-ink-2">{t("tasks-core.kernel_off_body")}</p>
            <div className="flex flex-wrap items-center justify-center gap-2">
              {/* opens settings when the tasks kernel is off */}
              <Button tone="primary" onClick={() => navigate("/settings?tab=hub")}>
                {t("tasks-core.open_labs")}
              </Button>
              {/* retries loading the task detail */}
              <Button tone="secondary" icon="retry" onClick={reload}>
                {t("tasks-core.retry")}
              </Button>
            </div>
          </div>
        </div>
      );
    }

    const offline = isTaskManagerOfflineError(error);
    return (
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-error"
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {fallbackHeaderBar}
        <div className="flex flex-1 flex-col items-center justify-center gap-3 p-6 text-center" role="alert">
          <Icon name="alertCircle" size={24} className="text-orange" />
          <h2 className="text-card-title font-semibold text-ink">
            {offline ? t("tasks-core.offline_title") : t("tasks-core.detail_error_title")}
          </h2>
          <p className="max-w-sm text-meta text-ink-2">
            {offline ? t("tasks-core.offline_body") : errorText(error)}
          </p>
          {/* retries reading the task detail after an error */}
          <Button tone="secondary" icon="retry" onClick={reload}>
            {t("tasks-core.retry")}
          </Button>
        </div>
      </div>
    );
  }

  if (!task || !detail) return null;

  const terminal = isTerminalTaskPhase(task.phase);
  const parsedPhase = parseCoreTaskPhase(task.phase);
  const decision = taskDecisionCue(task);
  // The question's source check does not resolve a separate delivery hold.
  const cue = taskTodo && ownerDeliveryApproval(taskTodo) ? undefined : decision;
  const tone = cue?.muted ? "muted" : taskPhaseTone(task.phase);
  const prAuthFailure = findPRAuthReadFailure(task, assistantDeliveryGate);
  const settingsManager = isMultiAssistant ? targetManager : undefined;
  const automationSettingsUrl = deliveryGateSettingsHref(settingsManager);
  const githubAuthSettingsUrl = githubAuthSettingsHref(settingsManager);
  const openSettings = (url: string) => navigate(url);
  const waitKey = taskWaitKey(task.wait);
  const waitReasonText = taskWaitWords(task.wait);
  const showStageBar = task.stage_kind !== "general" && todoStageIndex(task.stage) >= 0;
  const gates = detail.gates ?? [];
  const recordedGates = gates.filter((g) => g.state === "active");
  const activeGates: TaskBlocker[] = parkedOn?.todo_id && !recordedGates.some((g) => g.target === parkedOn.todo_id)
    ? [handoffBlocker(parkedOn, parkedTask), ...recordedGates] : recordedGates;
  const historicalGates = gates.filter((g) => g.state !== "active");
  const links = detail.links ?? [];
  const hasExternalSources =
    externalSources.repoGroups.length > 0 || externalSources.otherItems.length > 0 || linkFormOpen;
  const decisions = detail.decisions ?? [];
  const criteria = detail.criteria ?? [];
  const expectedMinutes = taskExpectedMinutes(task);
  const reviewRounds = deriveTaskReviewRounds(task, detail.rounds);
  const events = timeline?.events ?? [];
  const showBriefGoal = Boolean(task.brief?.goal && !isRedundantBriefGoal(task.brief.goal, task.title));
  const outOfBounds = task.brief?.out_of_bounds ?? [];
  const hasBriefSection = Boolean(
    showBriefGoal ||
      outOfBounds.length > 0 ||
      criteria.length > 0 ||
      reviewRounds.length > 0 ||
      expectedMinutes > 0,
  );
  const expectedTimeMeta = expectedMinutes > 0 ? (
    <span className="text-label font-normal text-ink-3 tabular-nums" data-testid="task-brief-expect">
      {t("tasks-core.brief_expect")}: {t("tasks-core.brief_expect_minutes", { minutes: expectedMinutes })}
    </span>
  ) : null;
  const lead = primaryActiveAgent && agentLookup(primaryActiveAgent.machine_id, primaryActiveAgent.session_id);
  const planned = plannedTaskForTodo(plans, task.id, task.plan_id);
  const glance = coreTaskGlance(task, criteria, { now, machines, session: agentLookup, lead, planned });
  if (cue?.muted && glance.state === "needs_you") {
    glance.status = { ...glance.status, tone: "idle", icon: "clock", text: cue.recheck ? t("tasks-core.recheck") : glance.status.text };
  }
  const storyTodo = taskDetailStoryTodo(task);
  const legacyStory = taskStory({ todo: storyTodo, glance, now });
  const agentSteps = detailPlacement.showAgentSteps ? leadPlanSteps(storyTodo, primaryActiveAgent, lead, agentLookup) : undefined;
  const saidWait = WAIT_SAID.has(glance.state) || (tabbed && showProgressTimeline && progress?.latest.trim() === waitReasonText);

  const briefWords = <>
    {showBriefGoal && task.brief?.goal && (
      <div className="flex flex-col gap-0.5" data-testid="task-brief-goal">
        <div className={tabbed ? "tasks-core-section-heading" : "text-submeta font-medium text-ink-3"}>
          <span>{t("tasks-core.brief_goal")}</span>
          {tabbed && criteria.length === 0 && expectedTimeMeta}
        </div>
        <p className="text-meta text-ink whitespace-pre-wrap [overflow-wrap:anywhere]">{task.brief.goal}</p>
      </div>
    )}
    {outOfBounds.length > 0 && (
      <div className={cx("flex flex-col gap-0.5", tabbed && "order-1 text-ink-2")}>
        <span className="text-submeta font-medium text-ink-3">{t("tasks-core.brief_out_of_bounds")}</span>
        <ul className="list-disc pl-4 text-tree-row text-ink-2">
          {outOfBounds.map((item, idx) => (
            <li key={idx} className="[overflow-wrap:anywhere]">{item}</li>
          ))}
        </ul>
      </div>
    )}
  </>;

  const notesToggle = notesOverflow && !editingNotes && (
    <button type="button" data-testid="task-notes-toggle" aria-expanded={notesExpanded}
      aria-controls={notesContentId} onClick={() => setNotesExpanded((v) => !v)} className="task-detail-notes-toggle">
      <Icon name="chevron" size={12} stroke={2.2} className={cx("task-detail-notes-chevron", notesExpanded && "rotate-180")} />
      <span>{notesExpanded ? t("tasks-core.notes_collapse") : t("tasks-core.expand_full")}</span>
    </button>
  );
  const stageBar = showStageBar && (
    <div className="task-detail-stage-wrap" data-testid="task-detail-stage-bar">
      <TodoStageBar
        stage={task.stage}
        stageKind={task.stage_kind}
        done={terminal || task.stage_done}
      />
    </div>
  );
  const hasQuickAddRow =
    canWrite &&
    ((decisions.length === 0 && !decisionFormOpen) ||
      (activeGates.length === 0 && !gateFormOpen && !terminal) ||
      (totalExternalSourceCount === 0 && boundRepositories.length === 0 && !linkFormOpen) ||
      (!task.external_run && !extRunFormOpen));

  const headerActions = (
    <div data-testid="task-detail-sticky-actions" className="ml-auto flex shrink-0 items-center gap-1.5">
      {!terminal && primaryActiveAgent ? (
        <>
          {/* beside the session pane its toggle stands for this (#30043) */}
          {(!paneOn || (tabbed && !panes?.session)) && (
            // host-protected primary action opening the task's active Agent
            <Button
              tone="primary"
              size="sm"
              icon="terminal"
              testId="task-open-active-agent"
              onClick={() => paneOn ? showAgentHere(primaryActiveAgent) : openAgentSession(primaryActiveAgent)}
              className="whitespace-nowrap"
            >
              {t("tasks-core.agent_open")}
            </Button>
          )}
          {canWrite && (
            // host-protected primary task completion action
            <Button
              tone="secondary"
              size="sm"
              icon="check"
              busy={busyAction === "done"}
              testId="task-toggle-done"
              onClick={toggleDone}
              className="whitespace-nowrap"
            >
              {t(task.close_guard?.code === "investigation_handoff_open" ? "tasks-core.cancel_follow_up" : "tasks-core.action_complete")}
            </Button>
          )}
        </>
      ) : canWrite && !terminal ? (
        <>
          {/* nobody works on it: hand it to an Agent first, as the To-dos page does; Complete steps back */}
          {detailPlacement.pinnedHeader.includes(TASKS_HANDOFF) && (
            <span data-ui-placement={TASKS_HANDOFF} className="inline-flex">
              {/* renders projected core/tasks.handoff button */}
              <Button
                tone="primary"
                size="sm"
                icon="hand"
                testId="task-hand-over"
                onClick={() => setHandingOver(true)}
                className="whitespace-nowrap"
              >
                {t("tasks-core.action_hand_over")}
              </Button>
            </span>
          )}
          {/* host-protected primary task completion action */}
          <Button
            tone="secondary"
            size="sm"
            icon="check"
            busy={busyAction === "done"}
            testId="task-toggle-done"
            onClick={toggleDone}
            className="whitespace-nowrap"
          >
            {t(task.close_guard?.code === "investigation_handoff_open" ? "tasks-core.cancel_follow_up" : "tasks-core.action_complete")}
          </Button>
        </>
      ) : canWrite ? (
        // host-protected primary task reopen action
        <Button
          tone="primary"
          size="sm"
          icon="undo"
          busy={busyAction === "done"}
          testId="task-toggle-done"
          onClick={toggleDone}
          className="whitespace-nowrap"
        >
          {t("tasks-core.action_reopen")}
        </Button>
      ) : null}
      {detailPlacement.pinnedHeader.map((entryId) => {
        const tabAction = actionable(entryId);
        if (tabAction?.icon) {
          return (
            <span key={entryId} data-ui-placement={entryId} className="inline-flex">
              <IconButton icon={tabAction.icon} label={tabAction.label} onClick={tabAction.onSelect} />
            </span>
          );
        }
        if (entryId === TASKS_DONE_CHECK && canWrite && task) {
          return (
            <span key={entryId} data-ui-placement={TASKS_DONE_CHECK} className="inline-flex">
              {/* renders projected core/tasks.done-check button */}
              <Button tone="quiet" size="sm" icon="check" testId="task-done-check-btn" disabled={busyAction === "done-check"} onClick={runDoneCheck} className="whitespace-nowrap">
                {t("tasks-core.action_done_check")}
              </Button>
            </span>
          );
        }
        if (entryId === TASKS_QUIET && canWrite && task) {
          return (
            <span key={entryId} data-ui-placement={TASKS_QUIET} className="inline-flex">
              {/* renders projected core/tasks.quiet button */}
              <Button tone="quiet" size="sm" icon={task.quiet ? "bell" : "bellOff"} testId="task-quiet-btn" disabled={busyAction === "quiet"} onClick={toggleQuiet} className="whitespace-nowrap">
                {task.quiet ? t("tasks-core.action_quiet_off") : t("tasks-core.action_quiet_on")}
              </Button>
            </span>
          );
        }
        if (entryId === TASKS_REFRESH) {
          return (
            <span key={entryId} data-ui-placement={TASKS_REFRESH} className="inline-flex">
              {/* renders projected core/tasks.refresh button */}
              <IconButton icon="retry" label={t("tasks-core.refresh")} testId="task-refresh-btn" onClick={reload} />
            </span>
          );
        }
        if (entryId === TASKS_DELETE && canWrite && task) {
          return (
            <span key={entryId} data-ui-placement={TASKS_DELETE} className="inline-flex">
              {/* renders projected core/tasks.delete button */}
              <Button tone="danger" size="sm" icon="trash" testId="task-delete-btn" disabled={busyAction === "delete"} onClick={() => setDeleteDialogOpen(true)} className="whitespace-nowrap">
                {t("tasks-core.action_delete")}
              </Button>
            </span>
          );
        }
        return null;
      })}
      {handoverTodo && handingOver && (
        <HandoverDialog
          key={handoverTodo.id}
          open={handingOver}
          todo={handoverTodo}
          kind="task"
          machines={machines}
          onClose={() => {
            setHandingOver(false);
            reload();
          }}
        />
      )}

      {moreMenuItems.length > 0 && (
        <>
          <span data-testid="task-detail-more-menu" data-ui-protected="true" className="inline-flex">
            {/* overflow menu trigger holding tucked core/tasks.detail-toolbar actions */}
            <IconButton
              icon="more"
              label={t("tasks-core.more_options")}
              onClick={menu.open}
              active={Boolean(menu.anchor)}
            />
          </span>
          {menu.anchor && (
            // overflow menu rendering projected core/tasks.detail-toolbar actions
            <Menu
              anchor={menu.anchor}
              onClose={menu.close}
              align="right"
              items={moreMenuItems}
            />
          )}
        </>
      )}
      {paneOn && panes && (
        <TasksSessionToggle
          folded={!panes.session}
          onToggle={() => setTaskSessionFolded(panes.session)}
          dot={paneDot}
          controls={sessionPaneId}
        />
      )}
    </div>
  );

  const detailNode = (
    <TaskDetailHeaderContext.Provider value={headerBridge}>
      <div
        className="tasks-core-detail-pane @container"
        data-testid="task-detail-view"
        data-task-id={task.id}
        data-task-manager={task.manager}
        data-rail-collapsed={showRailToggle ? (railCollapsed ? "true" : "false") : undefined}
      >
        {/* Sticky v2-aligned top action bar: rail toggle + clean breadcrumb on left, primary CTA + ⋯ menu on right */}
        <header className={cx("tasks-core-detail-bar", tabbed && "task-tabbed-bar")} data-testid="task-detail-sticky-bar">
          <div className="flex min-w-0 flex-1 items-center gap-x-2 overflow-hidden text-label text-ink-2">
            {showRailToggle && onToggleRail && (
              <TasksRailToggle
                collapsed={railCollapsed}
                onToggle={onToggleRail}
                testId="tasks-toggle-rail"
              />
            )}
            {showMobileSidebarToggle && onToggleSidebar && (
              // keeps the sidebar reachable on narrow task detail screens
              <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
            )}
            {onBack && (
              // returns from task detail to the task list on narrow screens
              <Button tone="quiet" size="sm" icon="arrowLeft" onClick={onBack} className="whitespace-nowrap">
                {t("tasks-core.back_to_list")}
              </Button>
            )}

            {breadcrumb && (breadcrumb.direction || breadcrumb.parent || (!tabbed && breadcrumb.childProgress)) && (
              <nav
                aria-label={t("tasks-core.detail_breadcrumb_label")}
                data-testid="task-detail-breadcrumb"
                className="tasks-core-breadcrumb"
              >
                {breadcrumb.direction && (
                  breadcrumb.direction.onOpen ? (
                    // navigates to the parent direction breadcrumb
                    <button
                      type="button"
                      data-testid="task-detail-direction"
                      title={breadcrumb.direction.label}
                      onClick={breadcrumb.direction.onOpen}
                      className="touch-hit tasks-core-breadcrumb-item text-ink-2 transition-colors hover:text-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
                    >
                      <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
                      <span className="truncate">{breadcrumb.direction.label}</span>
                    </button>
                  ) : (
                    <span
                      data-testid="task-detail-direction"
                      title={breadcrumb.direction.label}
                      className="tasks-core-breadcrumb-item text-ink-2"
                    >
                      <Icon name="target" size={12} stroke={2} className="shrink-0 text-ink-3" />
                      <span className="truncate">{breadcrumb.direction.label}</span>
                    </span>
                  )
                )}
                {breadcrumb.direction && breadcrumb.parent && (
                  <Icon name="chevronRight" size={11} stroke={2} className="shrink-0 text-ink-3" />
                )}
                {breadcrumb.parent && (
                  // navigates to the parent task breadcrumb
                  <button
                    type="button"
                    data-testid="task-detail-parent"
                    title={breadcrumb.parent.title}
                    onClick={breadcrumb.parent.onOpen}
                    className="touch-hit tasks-core-breadcrumb-item font-medium text-accent-ink hover:underline focus-visible:outline-2 focus-visible:outline-accent"
                  >
                    <Icon name="layers" size={12} stroke={2} className="shrink-0" />
                    <span className="truncate">{breadcrumb.parent.title}</span>
                  </button>
                )}
                {!tabbed && breadcrumb.childProgress && breadcrumb.childProgress.total > 0 && (
                  <>
                    {(breadcrumb.direction || breadcrumb.parent) && (
                      <span className="text-ink-3" aria-hidden="true">·</span>
                    )}
                    <span data-testid="task-detail-child-progress" className="inline-flex shrink-0 items-center gap-1.5 tabular-nums text-ink-3">
                      <span>
                        {t("tasks-core.detail_subtasks_count", {
                          done: breadcrumb.childProgress.done,
                          total: breadcrumb.childProgress.total,
                        })}
                      </span>
                      {(breadcrumb.childProgress.needsYou ?? 0) > 0 && (
                        <span className="font-medium text-attention">
                          {t("tasks-core.detail_subtasks_needs_you", { count: breadcrumb.childProgress.needsYou! })}
                        </span>
                      )}
                    </span>
                  </>
                )}
              </nav>
            )}
          </div>

          {headerActions}
        </header>

        <div className="tasks-core-scroll">
          <TaskStoryJourneyProvider todo={storyTodo}><TaskDetailSections
            tab={tabbed ? detailTab : undefined}
            onTab={setDetailTab}
            progressCount={(showProgressTimeline && progress?.count) || events.length}
            parent={!!breadcrumb?.childProgress?.total}
            decisionCount={decisions.length}
            decisionFormOpen={decisionFormOpen}
            header={<>
            {/* Transient refresh error notice when cached detail is still on screen */}
            {Boolean(error) && (
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-control border border-line bg-inset px-3 py-2 text-tree-row text-ink-2" role="status">
                <span className="min-w-0 flex-1">{errorText(error)}</span>
                {/* retries reading task detail after a transient refresh error */}
                <Button tone="quiet" size="sm" icon="retry" onClick={reload}>
                  {t("tasks-core.retry")}
                </Button>
              </div>
            )}

            {!canWrite && (
              <div className="rounded-control border border-line bg-inset px-3 py-2 text-tree-row text-ink-2">
                {t("tasks-core.readonly_notice")}
              </div>
            )}

            {/* Structured Hero: Title, concise single-line meta & prominent wait banner */}
            <section className="task-detail-hero">
              <div className="flex flex-col gap-1">
                <div className="flex items-start gap-2">
                  {editingTitle && canWrite ? (
                    <textarea
                      ref={titleInputRef}
                      aria-label={t("tasks-core.title_label")}
                      aria-busy={savingTitle || undefined}
                      data-testid="task-title-input"
                      value={titleDraft}
                      disabled={savingTitle}
                      rows={1}
                      onChange={(e) => setTitleDraft(e.target.value.replace(/\r?\n/g, " "))}
                      onBlur={() => {
                        if (titleSkipBlurRef.current) {
                          titleSkipBlurRef.current = false;
                          return;
                        }
                        void commitTitleEdit();
                      }}
                      onKeyDown={(e) => {
                        if (composing(e.nativeEvent)) return;
                        if (e.key === "Enter" && !e.shiftKey) {
                          e.preventDefault();
                          titleSkipBlurRef.current = true;
                          void commitTitleEdit();
                        } else if (e.key === "Escape") {
                          e.preventDefault();
                          e.stopPropagation();
                          cancelEditTitle();
                        }
                      }}
                      className="tasks-core-title-input min-w-0 flex-1"
                    />
                  ) : canWrite ? (
                    // inline title click-to-edit control in task detail body
                    <button
                      type="button"
                      data-testid="task-title-display"
                      aria-label={`${t("tasks-core.title_label")}: ${task.title}`}
                      title={t("tasks-core.click_to_edit_title")}
                      onClick={startEditTitle}
                      className="tasks-core-title-display min-w-0 flex-1"
                    >
                      <h1 className="m-0 text-inherit font-inherit leading-inherit [overflow-wrap:anywhere]">
                        {task.title}
                      </h1>
                    </button>
                  ) : (
                    <h1
                      data-testid="task-title-display"
                      className="tasks-core-title-readonly m-0 min-w-0 flex-1 [overflow-wrap:anywhere]"
                    >
                      {task.title}
                    </h1>
                  )}
                  {(savingTitle || titleSaved) && (
                    <span
                      data-testid="task-title-status"
                      aria-live="polite"
                      className="mt-2 shrink-0 text-submeta whitespace-nowrap text-ink-3"
                    >
                      {savingTitle ? t("tasks-core.saving") : t("tasks-core.saved")}
                    </span>
                  )}
                </div>

                {titleError && (
                  <div className="tasks-core-inline-error" role="alert" data-testid="task-title-error">
                    <span className="min-w-0 flex-1">{titleError}</span>
                    <span onMouseDown={(e) => e.preventDefault()}>
                      {/* retries saving an inline title edit error */}
                      <Button
                        tone="quiet"
                        size="sm"
                        busy={savingTitle}
                        onClick={() => void commitTitleEdit()}
                      >
                        {t("tasks-core.retry_save")}
                      </Button>
                    </span>
                  </div>
                )}
              </div>

              {decision?.check && (
                <div data-task-decision-check className="text-label text-ink-2 [overflow-wrap:anywhere]">{decision.check}</div>
              )}

              {/* Single-assistant view omits redundant assistant name; shown only in multi-assistant hubs */}
              {(task.quiet || (!tabbed && managerDisplayName)) && (
                <div className="flex flex-wrap items-center gap-x-2 gap-y-1.5 text-label text-ink-3" data-testid="task-detail-meta">
                  {task.quiet && <span className="tasks-core-pill" data-tone="muted">{t("tasks-core.quiet_status")}</span>}
                  {!tabbed && managerDisplayName && (
                    <span data-testid="task-detail-manager" className="text-ink-2">
                      {t("tasks-core.meta_manager", { name: managerDisplayName })}
                    </span>
                  )}
                </div>
              )}

              {!tabbed && stageBar}
            </section>
            </>}
            glance={<>
              <TaskGlanceCard glance={glance} />
              <TaskStorySummary todo={storyTodo} glance={glance} />
            </>}
            storyDiagram={<TaskStoryDiagramScene todo={storyTodo} />}
            steps={agentSteps && (
              <section className="tasks-core-section flex flex-col gap-1.5" data-ui-placement={TASKS_AGENT_STEPS} data-testid="task-agent-steps">
                <div className="tasks-core-section-heading">
                  <span>{t("assistant-tasks.overview_steps_heading_plan", { done: agentSteps.done, total: agentSteps.total })}</span>
                  {agentSteps.total > agentSteps.items.length && (
                    <span className="font-normal text-ink-3 tabular-nums" data-testid="task-agent-steps-partial">
                      {t("tasks-core.agent_steps_partial", { shown: agentSteps.items.length, total: agentSteps.total })}
                    </span>
                  )}
                </div>
                <div>
                  <PlanStepRows steps={agentSteps.items} stopped={agentSteps.stopped} wrap />
                </div>
              </section>
            )}
            attention={<>
            {/* Keep failures and pending questions actionable above every tab. */}
            {task.start_error && (
              <TaskStartFailureCard
                startError={task.start_error}
                failure={task.start_failure}
                retryWith={task.retry_with}
                canWrite={canWrite}
                busy={busyAction}
                onRetry={handleRetryStart}
              />
            )}

            {prAuthFailure && (
              <section
                role="status"
                className="task-detail-delivery-auth-notice"
                data-testid="task-delivery-auth-notice"
              >
                <div className="task-detail-delivery-auth-head">
                  <Icon name="warning" size={15} stroke={2.1} className="mt-0.5 shrink-0 text-orange" />
                  <div className="flex min-w-0 flex-1 flex-col gap-1">
                    <div className="flex flex-wrap items-center gap-1.5">
                      <span className="text-meta font-semibold text-ink [overflow-wrap:anywhere]">
                        {t("tasks-core.delivery_pr_auth_title")}
                      </span>
                      <Pill tone="orange">{t("tasks-core.delivery_pr_auth_badge")}</Pill>
                    </div>
                    <p className="m-0 text-label leading-relaxed text-ink-2 [overflow-wrap:anywhere]">
                      {t("tasks-core.delivery_pr_auth_body")}
                    </p>
                  </div>
                </div>
                <div className="task-detail-delivery-auth-actions">
                  {/* opens Automation settings at #delivery-gate to adjust the completion rule */}
                  <Button
                    tone="secondary"
                    size="sm"
                    icon="gear"
                    testId="task-delivery-auth-automation"
                    className="pointer-coarse:min-h-11"
                    onClick={() => openSettings(automationSettingsUrl)}
                  >
                    {t("tasks-core.delivery_pr_auth_open_automation")}
                  </Button>
                  {/* opens the GitHub connector detail to configure authentication */}
                  <Button
                    tone="secondary"
                    size="sm"
                    icon="git"
                    testId="task-delivery-auth-repositories"
                    className="pointer-coarse:min-h-11"
                    onClick={() => openSettings(githubAuthSettingsUrl)}
                  >
                    {t("tasks-core.delivery_pr_auth_open_connector")}
                  </Button>
                </div>
              </section>
            )}

            {later && <DecisionLaterNotice later={later} busy={laterAction.busy}
              onResume={laterAction.canDefer ? () => laterAction.resume(later) : undefined} />}
            {!later && (visibleAsk || activeDismissal) && (
              <section
                className="tasks-core-card flex flex-col gap-3"
                data-emphasis={visibleAsk && !cue?.muted ? "attention" : undefined}
                data-testid="task-ask-card"
              >
                <div className="tasks-core-section-title mb-0">
                  <span className={cx("flex items-center gap-1.5", visibleAsk && !cue?.muted ? "text-attention" : "text-ink-2")}>
                    <Icon name={cue?.muted ? "clock" : "hand"} size={14} />
                    {!visibleAsk ? t("tasks-core.ask_dismissed_label") : cue?.recheck ? t("tasks-core.recheck") :
                      cue?.quiet ? t("tasks-core.cause_decision") : t("tasks-core.section_ask")}
                  </span>
                  {activeDismissal && canWrite && (
                    // undoes dismissing the active ask card in task detail body
                    <Button tone="quiet" size="sm" busy={busyAction === "undo-dismiss"} onClick={handleUndoDismiss}>
                      {t("tasks-core.ask_undo_dismiss")}
                    </Button>
                  )}
                </div>

                {visibleAsk && (
                  <>
                    {acceptanceRecheck && (
                      <div role="status" data-acceptance-recheck className="rounded-control border border-line bg-surface p-3 text-sm leading-relaxed">
                        <div className="font-medium text-ink">{acceptanceRecheckText(task.supervision ?? undefined)}</div>
                        <div className="mt-1 text-label text-ink-2">
                          {t(acceptanceRecheck.queued ? "assistant-brief.recheck_queued" : "assistant-brief.recheck_retrying")}
                        </div>
                      </div>
                    )}
                    <p className="text-sm font-medium text-ink [overflow-wrap:anywhere]">{visibleAsk.verdict}</p>
                    {(visibleAsk.link || visibleAsk.links?.length) && (
                      <div data-task-ask-links className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
                        <EvidenceLinks ask={visibleAsk} todoId={task.id} verification={!visibleAsk.outcome} chip="surface" />
                      </div>
                    )}

                    {kept ? (
                      <div data-ask-kept className="flex flex-col gap-2">
                        <p role="status" className="text-sm text-orange [overflow-wrap:anywhere]">{t("todos.ask_blocked", { option: kept })}</p>
                        {canWrite && (
                          <div className="flex flex-wrap gap-1.5">
                            {/* resends a blocked ask option answer */}
                            <Button tone="primary" size="sm" icon="send" busy={busyAction === `opt:${kept}`} onClick={() => answerAskOption({ option: kept })}>
                              {t("todos.ask_resend")}
                            </Button>
                            {/* Dismiss sends a decline for a blocked answer. */}
                            <Button tone="quiet" size="sm" busy={busyAction === "dismiss"} onClick={handBlockedAnswer}>
                              {t("tasks-core.ask_dismiss")}
                            </Button>
                          </div>
                        )}
                      </div>
                    ) : options.length > 0 ? (
                      <div className="flex flex-wrap gap-2">
                        {options.map((opt, index) => {
                          const permission = execution.choiceFor(opt, index);
                          const isRec = opt === recommendedOption;
                          const action = (
                            // Choosing an option submits the answer immediately.
                            <Button
                              key={opt.label}
                              tone={isRec || opt === primaryExecution ? "primary" : "secondary"}
                              size="sm"
                              aria-describedby={permission?.id}
                              disabled={!canWrite || permission?.blocked || Boolean(busyAction)}
                              busy={busyAction === `opt:${opt.label}`}
                              onClick={() => answerAskOption(permission?.answer ?? { option: opt.label })}
                            >
                              {opt.label}
                              {isRec ? ` · ${t("tasks-core.ask_recommended")}` : ""}
                            </Button>
                          );
                          const option = opt.drops_findings?.length ? (
                            <div key={opt.label} className="flex min-w-0 basis-full flex-col gap-2">
                              <div className="min-w-0 [overflow-wrap:anywhere]">
                                <strong>{opt.label}</strong>
                                <FindingDropScope ids={opt.drops_findings} />
                              </div>
                              {action}
                            </div>
                          ) : action;
                          if (!permission) return option;
                          return (
                            <div key={permission.key} className="flex min-w-0 basis-full flex-col gap-2">
                              <ExecutionPermission choice={permission} disabled={!canWrite || Boolean(busyAction)} />
                              {option}
                            </div>
                          );
                        })}
                      </div>
                    ) : takeKind ? (
                      <div className="flex flex-wrap items-center gap-2">
                        {/* acknowledges or accepts the active ask in task detail body */}
                        <Button
                          tone="primary"
                          size="sm"
                          disabled={!canWrite || returnBusy || Boolean(busyAction) || Boolean(acceptanceRecheck)}
                          busy={busyAction === "accept"}
                          onClick={acceptCurrentAsk}
                        >
                          {takeKind === "ack" && !isUserCheck ? t("tasks-core.ask_ack") : t("tasks-core.ask_accept")}
                        </Button>
                        {showGoalReturn && taskTodo && (
                          // returns a verification ask for rework in task detail body
                          <Suspense fallback={null}>
                            <GoalReturn
                              key={`${task.id}:${visibleAsk.asked_at}`}
                              todo={taskTodo}
                              disabled={!canWrite || Boolean(busyAction)}
                              onBusyChange={setReturnBusy}
                              onReturned={handleAskReturned}
                            />
                          </Suspense>
                        )}
                      </div>
                    ) : null}

                    {visibleAsk.outcome === "decide" && canWrite && !kept && (
                      <>
                        <div className="flex flex-wrap gap-1.5">
                          {!isExpiredQuestionAsk && (
                            <>
                              {/* quick reply telling the agent to decide itself */}
                              <Button tone="quiet" size="sm" busy={busyAction === "resp:decide_yourself"} onClick={() => answerAskResponse("decide_yourself")}>
                                {t("tasks-core.ask_decide_yourself")}
                              </Button>
                              {/* quick reply asking the agent to explain first */}
                              <Button tone="quiet" size="sm" busy={busyAction === "resp:explain_first"} onClick={() => answerAskResponse("explain_first")}>
                                {t("tasks-core.ask_explain_first")}
                              </Button>
                              {/* quick reply indicating answer mismatch */}
                              <Button tone="quiet" size="sm" busy={busyAction === "resp:not_what_i_asked"} onClick={() => answerAskResponse("not_what_i_asked")}>
                                {t("tasks-core.ask_not_what_i_asked")}
                              </Button>
                            </>
                          )}
                          {!isExpiredQuestionAsk && (
                            // dismisses the current decision ask card
                            <Button tone="quiet" size="sm" busy={busyAction === "dismiss"} onClick={handleDismissAsk}>
                              {t("tasks-core.ask_dismiss")}
                            </Button>
                          )}
                        </div>

                        {(!expiredQuestions || expiredQuestions.length <= 1) && (
                          <div className="flex flex-col gap-1">
                            <div className="flex items-center gap-2">
                              <input
                                type="text"
                                value={askReplyText}
                                placeholder={t("tasks-core.ask_reply_placeholder")}
                                onChange={(e) => setAskReplyText(e.target.value)}
                                {...askIme.handlers}
                                onFocus={askIme.reset} // the last question's field may have gone mid-word
                                onBlur={askIme.onBlur}
                                onKeyDown={(e) => {
                                  if (e.key === "Enter" && !askIme.busy(e.nativeEvent) && askReplyText.trim()) {
                                    e.preventDefault();
                                    answerAskText();
                                  }
                                }}
                                className="tasks-core-input flex-1"
                              />
                              {/* sends a custom text reply to the active ask card */}
                              <Button
                                tone="secondary"
                                size="sm"
                                disabled={!askReplyText.trim()}
                                busy={busyAction === "ask-text"}
                                onClick={answerAskText}
                              >
                                {t("tasks-core.ask_send")}
                              </Button>
                            </div>
                            {options.some((o) => o.drops_findings?.length) && (
                              <p data-finding-drop-reply-note className="text-label text-ink-2">
                                {t("assistant-decisionrow.finding_drop_reply_note")}
                              </p>
                            )}
                          </div>
                        )}
                      </>
                    )}
                    {laterAction.canDefer && (
                      <div>{/* defers the active ask decision to later */}<Button tone="quiet" className="min-h-11" disabled={Boolean(busyAction) || returnBusy} busy={laterAction.busy} onClick={laterAction.defer}>
                        {t("assistant-task-actions.later")}
                      </Button></div>
                    )}
                  </>
                )}
              </section>
            )}

            {rolesOn && task.role_pipeline && (
              <Suspense fallback={null}>
                <RolePipelineRail key={paneTaskKey} todoId={task.id} manager={task.manager} workflow={{
                  summary: task.role_pipeline,
                  userCheck: task.supervision?.state === "user_check" && !task.done_at,
                  linkedAgents,
                  EvidenceText: DecisionRichText,
                }} />
              </Suspense>
            )}
            </>}
            stage={tabbed && stageBar}
            progress={<>{showProgressTimeline && (
              <Suspense fallback={null}>
                <TodoProgressTimeline todoId={task.id} manager={targetManager} updatedAt={task.updated_at} agents={tabbed ? task.agents : undefined}
                  sessionTitle={(machine, session) => agentLookup(machine, session)?.title} onProgress={tabbed ? setProgress : undefined} />
              </Suspense>
            )}

            {/* After the timeline: before the wait banner in the default layout, after it on the tabbed Progress tab. The wait slot stays falsy when there is no wait. */}
            <TaskCoveredByBanner taskId={task.id} onOpen={handleSlotOpenTask} />
            </>}
            storyHistory={<TaskStoryJourney todo={storyTodo} />}
            wait={waitReasonText && (!saidWait || task.wait?.until) && !(waitKey === "dependency" && activeGates.length > 0) && (
              <div
                className={tabbed ? "flex flex-wrap items-center gap-2 text-meta text-ink-2" : "task-detail-wait-banner"}
                data-tone={tone}
                data-testid={tabbed ? "task-wait-info" : "task-detail-wait-banner"}
              >
                <Icon
                  name={parsedPhase === "needs_you" && !cue?.muted ? "hand" : "clock"}
                  size={14}
                  stroke={2}
                  className="task-detail-wait-icon"
                />
                <span className="min-w-0 flex-1 font-medium text-ink [overflow-wrap:anywhere]">
                  {!saidWait && waitReasonText}
                </span>
                {task.wait?.until && (
                  <span className="shrink-0 text-submeta text-ink-3 tabular-nums whitespace-nowrap">
                    {t("tasks-core.wait_until", { time: formatDate(task.wait.until) })}
                  </span>
                )}
              </div>
            )}
            blockers={<>
              {tabbed && !activeGates.length && waitKey === "dependency" && (
                <div className="task-hint">
                  {task.wait?.blocked_by?.length ? <>
                    {t("tasks-core.section_active_gates")}
                    {task.wait.blocked_by.map(item => (
                      <TaskTitleLink key={item.id} id={item.id} title={item.title} manager={targetManager} onOpen={handleSlotOpenTask} />
                    ))}
                  </> : waitReasonText}
                </div>
              )}
              <TaskBlockedBySection
                compact={tabbed}
                taskId={task.id}
                manager={targetManager}
                gates={activeGates}
                canWrite={canWrite}
                terminal={terminal}
                formOpen={gateFormOpen}
                onFormOpen={setGateFormOpen}
                busyAction={busyAction}
                onAdd={addGate}
                onMarkDone={(id) => finishGate(id, true)}
                onRemove={(id) => finishGate(id, false)}
                onOpen={(id) => handleSlotOpenTask(id)}
              />
            </>}
            blocks={<TaskBlocksSection blocks={detail.blocks ?? []} manager={targetManager} onOpen={(id) => handleSlotOpenTask(id)} />}
            communication={<AgentCommunicationScopes compact={tabbed} key={`${owner}:${task.manager || effectiveManager}:${task.id}`} manager={task.manager || effectiveManager} todoId={task.id} />}
            sources={(hasExternalSources || (tabbed && canWrite && !breadcrumb?.childProgress?.total)) && (
              <section className="tasks-core-section flex flex-col gap-2.5" data-testid="task-links-section">
                <div className="tasks-core-section-heading">
                  <span className="inline-flex items-center gap-1.5">
                    <span>{t(tabbed ? "tasks-core.sources_title" : "tasks-core.section_sources")}</span>
                    {!tabbed && totalExternalSourceCount > 0 && (
                      <span className="font-normal text-ink-3 tabular-nums">{totalExternalSourceCount}</span>
                    )}
                  </span>
                  {canWrite && (
                    // toggles inline add-external-source form in task body
                    <Button
                      tone="quiet"
                      size="sm"
                      icon="plus"
                      testId="task-links-add-trigger"
                      onClick={() => setLinkFormOpen((v) => !v)}
                    >
                      {t(tabbed ? "tasks-core.attach" : "tasks-core.link_add_source")}
                    </Button>
                  )}
                </div>

                {/* A. Code Repositories & PR / MR / Issue grouped card */}
                {externalSources.repoGroups.length > 0 && (
                  <div className="task-detail-repo-card" data-testid="task-links-repo-card">
                    {externalSources.repoGroups.map((group) => (
                      <div
                        key={group.key}
                        className="task-detail-repo-group"
                        data-testid="task-links-repo-group"
                        data-repo-provider={group.provider}
                      >
                        {(!tabbed || !group.items.length) && <div className="task-detail-repo-head">
                          {group.provider === "github" || group.provider === "gitlab" || group.provider.startsWith("ext:") || group.provider.startsWith("node:") ? (
                            <RepositoryMark provider={group.provider} size={14} />
                          ) : (
                            <Icon name="git" size={14} className="shrink-0 text-ink-3" />
                          )}
                          {group.repoUrl ? (
                            <a
                              href={group.repoUrl}
                              target="_blank"
                              rel="noopener noreferrer"
                              data-repo-header-link
                              aria-label={t("tasks-core.link_repo_open_aria", { repo: group.address })}
                              title={group.repoUrl}
                              className="task-detail-repo-address-link"
                            >
                              <span className="truncate">{group.address}</span>
                              <Icon name="external" size={11} className="shrink-0 text-ink-3" />
                            </a>
                          ) : (
                            <span className="task-detail-repo-address-static">
                              <span className="truncate">{group.address}</span>
                            </span>
                          )}
                          <div className="flex shrink-0 items-center gap-1.5">
                            {group.hasDelivery && (
                              <span className="tasks-core-pill" data-tone="green">
                                {t("tasks-core.link_role_delivery")}
                              </span>
                            )}
                            {!group.hasDelivery && group.hasReference && (
                              <span className="tasks-core-pill" data-tone="muted">
                                {t("tasks-core.link_role_reference")}
                              </span>
                            )}
                            {group.items.length > 0 && (
                              <span
                                className="tasks-core-pill tabular-nums"
                                data-tone="muted"
                                data-testid="task-links-repo-count"
                              >
                                {group.items.length}
                              </span>
                            )}
                          </div>
                        </div>}

                        {group.items.length > 0 && (
                          <ul className="task-detail-repo-items">
                            {group.items.map((item) => {
                              const stateLabel = repoItemStateLabel(item);
                              const itemLabel = (tabbed && item.numberTag ? group.address : item.title) || codeItemKindLabel(item.itemKind);
                              return (
                                <li
                                  key={item.link.id}
                                  className="task-detail-repo-item"
                                  data-testid="task-links-repo-item"
                                  data-item-kind={item.itemKind}
                                  data-link-role={item.link.role}
                                >
                                  <Icon
                                    name={codeItemIcon(item.itemKind)}
                                    size={14}
                                    className="shrink-0 text-ink-3"
                                  />
                                  {item.safeUrl ? (
                                    <a
                                      href={item.safeUrl}
                                      target="_blank"
                                      rel="noopener noreferrer"
                                      data-task-link-anchor
                                      aria-label={t("tasks-core.link_open_aria", {
                                        label: item.numberTag ? `${itemLabel} ${item.numberTag}` : itemLabel,
                                      })}
                                      title={item.safeUrl}
                                      className="task-detail-repo-item-anchor"
                                    >
                                      <span className="task-detail-repo-item-title">{itemLabel}</span>
                                      {item.numberTag && (
                                        <span className="task-detail-repo-item-num">{item.numberTag}</span>
                                      )}
                                      <Icon name="external" size={11} className="ml-auto shrink-0 self-center text-ink-3" />
                                    </a>
                                  ) : (
                                    <span className="task-detail-repo-item-static">
                                      <span className="task-detail-repo-item-title">{itemLabel}</span>
                                      {item.numberTag && (
                                        <span className="task-detail-repo-item-num">{item.numberTag}</span>
                                      )}
                                    </span>
                                  )}
                                  <div className="flex shrink-0 items-center gap-1.5">
                                    {tabbed && <span className="text-meta text-ink-2">{codeItemKindLabel(item.itemKind)}{stateLabel ? "" : ` · ${linkRoleLabel(item.link.role)}`}</span>}
                                    {stateLabel && (
                                      <span className="tasks-core-pill" data-tone={item.stateTone}>
                                        {stateLabel}
                                      </span>
                                    )}
                                    {item.binding && (() => {
                                      const binding = item.binding;
                                      const paused = binding.policy?.mode === "off";
                                      const bindingManager = targetManager ?? effectiveManager;
                                      return (
                                        <>
                                          <span
                                            className="tasks-core-pill"
                                            data-tone={paused ? "muted" : "ai"}
                                            data-testid="task-binding-status"
                                            data-binding-state={paused ? "paused" : "following"}
                                          >
                                            <Icon name={paused ? "pause" : "loop"} size={11} />
                                            <span>{paused ? t("tasks-core.binding_paused") : t("tasks-core.binding_following")}</span>
                                          </span>
                                          {canWrite && bindingManager && (
                                            <>
                                              {/* pauses or resumes a repository external binding row */}
                                              <Button
                                                tone="quiet"
                                                size="sm"
                                                testId="task-binding-toggle"
                                                busy={busyAction === `btog:${binding.id}`}
                                                onClick={() =>
                                                  void runAction(`btog:${binding.id}`, async () => {
                                                    const nextMode = paused ? "realtime" : "off";
                                                    const updated = await saveExternalBinding(
                                                      bindingManager,
                                                      {
                                                        target_kind: binding.target_kind,
                                                        target_id: binding.target_id,
                                                        external_ref: binding.external_ref,
                                                        policy: { ...binding.policy, mode: nextMode },
                                                      },
                                                      binding.id,
                                                    );
                                                    setExternalBindings((prev) =>
                                                      prev.map((b) => (b.id === binding.id ? updated : b)),
                                                    );
                                                    toast(t(paused ? "tasks-core.binding_resumed_toast" : "tasks-core.binding_paused_toast"), "ok");
                                                    onMutated?.();
                                                  })
                                                }
                                              >
                                                {paused ? t("tasks-core.binding_resume") : t("tasks-core.binding_pause")}
                                              </Button>
                                              {/* unbinds a repository external binding row */}
                                              <Button
                                                tone="quiet"
                                                size="sm"
                                                testId="task-binding-unbind"
                                                busy={busyAction === `bdel:${binding.id}`}
                                                onClick={() =>
                                                  void runAction(`bdel:${binding.id}`, async () => {
                                                    await deleteExternalBinding(bindingManager, binding.id);
                                                    setExternalBindings((prev) => prev.filter((b) => b.id !== binding.id));
                                                    toast(t("tasks-core.binding_unbound_toast"), "ok");
                                                    onMutated?.();
                                                    reload();
                                                  })
                                                }
                                              >
                                                {t("tasks-core.binding_unbind")}
                                              </Button>
                                            </>
                                          )}
                                        </>
                                      );
                                    })()}
                                    {canWrite && !item.bindingOnly && (
                                      // In both lists, use the Inbox item ID for Inbox links and the link ID for other sources.
                                      <IconButton
                                        icon="x"
                                        size={24}
                                        iconSize={12}
                                        label={item.inboxItemId ? t("tasks-core.link_inbox_unlink") : t("tasks-core.link_remove")}
                                        disabled={busyAction === `rml:${item.link.id}`}
                                        onClick={() =>
                                          void runAction(`rml:${item.link.id}`, async () => {
                                            if (item.inboxItemId) {
                                              await unlinkInboxItemFromTask(task.id, item.inboxItemId, targetManager);
                                              toast(t("tasks-core.link_inbox_unlinked"), "ok");
                                            } else {
                                              await removeTaskLink(task.id, item.link.id, targetManager);
                                              toast(t("tasks-core.link_removed"), "ok");
                                            }
                                            onMutated?.();
                                            reload();
                                          })
                                        }
                                      />
                                    )}
                                  </div>
                                </li>
                              );
                            })}
                          </ul>
                        )}
                      </div>
                    ))}

                    {canWrite && !tabbed && (
                      <form
                        noValidate
                        onSubmit={submitQuickRepoLink}
                        className="task-detail-repo-paste-form"
                        data-testid="task-links-quick-paste-form"
                      >
                        <div className="task-detail-repo-paste-row">
                          <input
                            type="url"
                            inputMode="url"
                            autoComplete="off"
                            spellCheck={false}
                            value={quickPasteUrl}
                            disabled={busyAction === "quick-link"}
                            data-testid="task-links-quick-paste-input"
                            aria-label={t("tasks-core.link_quick_paste_aria")}
                            placeholder={t("tasks-core.link_quick_paste_placeholder")}
                            onChange={(e) => {
                              setQuickPasteUrl(e.target.value);
                              if (quickPasteError) setQuickPasteError("");
                            }}
                            className="task-detail-repo-paste-input"
                          />
                          <Button
                            type="submit"
                            tone="secondary"
                            size="sm"
                            icon="link"
                            busy={busyAction === "quick-link"}
                            disabled={!quickPasteUrl.trim() || busyAction === "quick-link"}
                            testId="task-links-quick-paste-submit"
                            className="whitespace-nowrap"
                          >
                            {t("tasks-core.link_quick_paste_submit")}
                          </Button>
                        </div>
                        {quickPasteError && (
                          <p
                            role="alert"
                            data-testid="task-links-quick-paste-error"
                            className="m-0 text-submeta text-red"
                          >
                            {quickPasteError}
                          </p>
                        )}
                      </form>
                    )}
                  </div>
                )}

                {/* B. Feishu / Docs / Web / Other External Sources */}
                {externalSources.otherItems.length > 0 && (
                  <div className="task-detail-other-card" data-testid="task-links-other-group">
                    <ul className="task-detail-other-list">
                      {externalSources.otherItems.map((item) => {
                        const badgeText = otherSourceBadgeLabel(item.sourceKind, item.link.kind, item.host);
                        const inboxNavRoute =
                          !item.safeUrl && item.inboxItemId
                            ? itemRoute({ id: item.inboxItemId, manager: targetManager })
                            : undefined;
                        const binding = item.binding;
                        const bindingPaused = binding?.policy?.mode === "off";
                        const bindingManager = targetManager ?? effectiveManager;
                        const rowInner = (
                          <>
                            <span
                              className="task-detail-source-icon"
                              data-source={item.sourceKind}
                              data-source-icon={otherSourceIcon(item.sourceKind)}
                              aria-hidden="true"
                            >
                              <Icon name={otherSourceIcon(item.sourceKind)} size={13} />
                            </span>
                            <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                              <div className="flex flex-wrap items-center gap-1.5">
                                <span className="task-detail-other-title" title={item.title}>{item.title}</span>
                                <span className="task-detail-link-kind">{badgeText}</span>
                                {!binding && (
                                  <span className="tasks-core-pill" data-tone={linkRoleTone(item.link.role)}>
                                    {linkRoleLabel(item.link.role)}
                                  </span>
                                )}
                                {binding && (
                                  <span
                                    className="tasks-core-pill"
                                    data-tone={bindingPaused ? "muted" : "ai"}
                                    data-testid="task-binding-status"
                                    data-binding-state={bindingPaused ? "paused" : "following"}
                                  >
                                    <Icon name={bindingPaused ? "pause" : "loop"} size={11} />
                                    <span>{bindingPaused ? t("tasks-core.binding_paused") : t("tasks-core.binding_following")}</span>
                                  </span>
                                )}
                              </div>
                              {item.secondaryRef && (
                                <span
                                  className="truncate text-submeta text-ink-3"
                                  title={item.secondaryRef}
                                  data-testid="task-links-other-detail"
                                >
                                  {item.secondaryRef}
                                </span>
                              )}
                            </div>
                            {item.safeUrl && (
                              <Icon name="external" size={12} stroke={2} className="shrink-0 text-ink-3" />
                            )}
                          </>
                        );
                        return (
                          <li
                            key={item.link.id}
                            className="task-detail-other-item"
                            data-testid="task-links-other-item"
                            data-source-type={item.sourceKind}
                            data-link-role={item.link.role}
                          >
                            {item.safeUrl ? (
                              <a
                                href={item.safeUrl}
                                target="_blank"
                                rel="noopener noreferrer"
                                data-task-link-anchor
                                aria-label={t("tasks-core.link_open_aria", { label: item.title })}
                                title={item.safeUrl}
                                className="task-detail-other-anchor"
                              >
                                {rowInner}
                              </a>
                            ) : inboxNavRoute ? (
                              <a
                                href={href(inboxNavRoute)}
                                onClick={(e) => onLinkClick(e, inboxNavRoute)}
                                data-task-inbox-anchor
                                className="task-detail-other-anchor"
                              >
                                {rowInner}
                              </a>
                            ) : (
                              <div className="task-detail-other-static">{rowInner}</div>
                            )}
                            <div className="flex shrink-0 items-center gap-1">
                              {binding && canWrite && bindingManager && (
                                <>
                                  {/* pauses or resumes an external source binding row */}
                                  <Button
                                    tone="quiet"
                                    size="sm"
                                    testId="task-binding-toggle"
                                    busy={busyAction === `btog:${binding.id}`}
                                    onClick={() =>
                                      void runAction(`btog:${binding.id}`, async () => {
                                        const nextMode = bindingPaused ? "realtime" : "off";
                                        const updated = await saveExternalBinding(
                                          bindingManager,
                                          {
                                            target_kind: binding.target_kind,
                                            target_id: binding.target_id,
                                            external_ref: binding.external_ref,
                                            policy: { ...binding.policy, mode: nextMode },
                                          },
                                          binding.id,
                                        );
                                        setExternalBindings((prev) =>
                                          prev.map((b) => (b.id === binding.id ? updated : b)),
                                        );
                                        toast(t(bindingPaused ? "tasks-core.binding_resumed_toast" : "tasks-core.binding_paused_toast"), "ok");
                                        onMutated?.();
                                      })
                                    }
                                  >
                                    {bindingPaused ? t("tasks-core.binding_resume") : t("tasks-core.binding_pause")}
                                  </Button>
                                  {/* unbinds an external source binding row */}
                                  <Button
                                    tone="quiet"
                                    size="sm"
                                    testId="task-binding-unbind"
                                    busy={busyAction === `bdel:${binding.id}`}
                                    onClick={() =>
                                      void runAction(`bdel:${binding.id}`, async () => {
                                        await deleteExternalBinding(bindingManager, binding.id);
                                        setExternalBindings((prev) => prev.filter((b) => b.id !== binding.id));
                                        toast(t("tasks-core.binding_unbound_toast"), "ok");
                                        onMutated?.();
                                        reload();
                                      })
                                    }
                                  >
                                    {t("tasks-core.binding_unbind")}
                                  </Button>
                                </>
                              )}
                              {canWrite && !item.bindingOnly && (
                                <IconButton
                                  icon="x"
                                  size={24}
                                  iconSize={12}
                                  label={item.inboxItemId ? t("tasks-core.link_inbox_unlink") : t("tasks-core.link_remove")}
                                  disabled={busyAction === `rml:${item.link.id}`}
                                  onClick={() =>
                                    void runAction(`rml:${item.link.id}`, async () => {
                                      if (item.inboxItemId) {
                                        await unlinkInboxItemFromTask(task.id, item.inboxItemId, targetManager);
                                        toast(t("tasks-core.link_inbox_unlinked"), "ok");
                                      } else {
                                        await removeTaskLink(task.id, item.link.id, targetManager);
                                        toast(t("tasks-core.link_removed"), "ok");
                                      }
                                      onMutated?.();
                                      reload();
                                    })
                                  }
                                />
                              )}
                            </div>
                          </li>
                        );
                      })}
                    </ul>
                  </div>
                )}

                {/* C. Add other external source (URL-first auto-detection + collapsible manual kind/ref) */}
                {linkFormOpen && canWrite && (
                  <form
                    onSubmit={submitLink}
                    data-testid="task-links-add-form"
                    className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3"
                  >
                    <input
                      type="url"
                      inputMode="url"
                      value={linkUrl}
                      placeholder={t("tasks-core.link_url_primary_placeholder")}
                      onChange={(e) => {
                        const nextUrl = e.target.value;
                        setLinkUrl(nextUrl);
                        const parsed = parseExternalSourceUrl(nextUrl);
                        if (parsed && !linkRoleTouched) {
                          setLinkRole(parsed.role);
                        }
                      }}
                      className="tasks-core-input"
                    />
                    {detectedLinkUrl && (
                      <div className="flex flex-wrap items-center gap-1.5 text-submeta text-ink-2" data-testid="task-links-detected">
                        <span className="tasks-core-pill" data-tone="ai">
                          {t("tasks-core.link_detected_prefix", { kind: detectedUrlLabel(detectedLinkUrl.kind) })}
                        </span>
                        <span className="truncate text-ink-3">{detectedLinkUrl.external_ref}</span>
                      </div>
                    )}
                    <div className="flex flex-wrap items-center gap-2">
                      <input
                        type="text"
                        value={linkLabel}
                        placeholder={t("tasks-core.link_label_placeholder")}
                        onChange={(e) => setLinkLabel(e.target.value)}
                        className="tasks-core-input min-w-0 flex-1"
                      />
                      <div className="flex flex-wrap gap-1.5">
                        {TASK_LINK_ROLES.map((role) => (
                          <Button
                            key={role}
                            tone={linkRole === role ? "primary" : "secondary"}
                            size="sm"
                            onClick={() => {
                              setLinkRole(role);
                              setLinkRoleTouched(true);
                            }}
                          >
                            {linkRoleLabel(role)}
                          </Button>
                        ))}
                      </div>
                    </div>
                    <DisclosureSection className="text-submeta text-ink-3" bodyClassName="mt-2 grid grid-cols-1 gap-2 sm:grid-cols-2"
                      headerClassName="flex w-full min-w-0 select-none items-center gap-1.5 py-0.5 font-medium text-ink-2" header={t("tasks-core.link_advanced_fields")}>
                        <input
                          type="text"
                          value={linkKind}
                          placeholder={t("tasks-core.link_kind_placeholder")}
                          onChange={(e) => setLinkKind(e.target.value)}
                          className="tasks-core-input"
                        />
                        <input
                          type="text"
                          value={linkRef}
                          placeholder={t("tasks-core.link_ref_placeholder")}
                          onChange={(e) => setLinkRef(e.target.value)}
                          className="tasks-core-input"
                        />
                    </DisclosureSection>
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setLinkFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button
                        tone="primary"
                        size="sm"
                        type="submit"
                        disabled={!(detectedLinkUrl || (linkKind.trim() && linkRef.trim()))}
                        busy={busyAction === "add-link"}
                      >
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}
              </section>
            )}
            brief={hasBriefSection && (
              <section className="tasks-core-section flex flex-col gap-3" data-testid="task-brief-section">
                {criteria.length === 0 && !(tabbed && showBriefGoal) && expectedTimeMeta && (
                  <div className="tasks-core-section-heading">
                    <span>{t("tasks-core.section_brief")}</span>
                    {expectedTimeMeta}
                  </div>
                )}
                {criteria.length > 0 && (
                  <div className="flex flex-col gap-1" data-task-story-criteria>
                    <div className="tasks-core-section-heading">
                      <span className="inline-flex items-baseline gap-2">
                        <span>{t("tasks-core.brief_criteria")}</span>
                        <span className="text-label font-normal tabular-nums text-ink-3" data-testid="task-criteria-progress">
                          {glance.checks ? `${glance.checks.met} / ${glance.checks.total}` : ""}
                        </span>
                      </span>
                      {expectedTimeMeta}
                    </div>
                    <TaskStoryServedCriteria todo={storyTodo} glance={glance}>
                    {(servedStory) => {
                      const rows = servedStory
                        ? servedStory.criteria.map((storyCriterion) => ({ storyCriterion, detail: criteria.find((c) => c.criterion === storyCriterion.entry.criterion) }))
                        : criteria.map((detail) => ({ detail, storyCriterion: legacyStory.criteria.find((item) => item.entry.criterion === detail.criterion) }));
                      return <ul className="tasks-core-criteria-list" data-testid="task-criteria-list">
                        {rows.map(({ detail: c, storyCriterion }, idx) => {
                          const fallbackMark = c ? criterionMark(c.state) : storyCriterion?.entry.mark ?? "open";
                          const mark = storyCriterion?.entry.mark ?? fallbackMark;
                          const state = mark === "dropped" ? t("task-story.criterion_dropped")
                            : mark === "met" && storyCriterion?.confidence === "reported" ? t("task-story.criterion_reported_met")
                              : mark === "met" && storyCriterion?.confidence === "unknown" ? t("task-story.criterion_met_unknown")
                                : mark === "met" && storyCriterion?.confidence === "verified" ? t("task-story.criterion_verified_short")
                                  : c && mark === fallbackMark ? criterionStateLabel(c.state) : t(`criterion-review.acceptance_${mark}`);
                          return <CriterionLine key={idx} text={storyCriterion?.entry.criterion ?? c?.criterion ?? ""} mark={mark} state={state}
                            evidence={storyCriterion?.entry.evidence || c?.evidence}
                            confidence={storyCriterion?.confidence ?? "unknown"}
                            byline={evidenceAuthorLabel(storyCriterion?.entry.by, { manager: task.manager, lookup: agentLookup })}
                            bylineAt={storyCriterion?.entry.at} />;
                        })}
                      </ul>;
                    }}
                    </TaskStoryServedCriteria>
                  </div>
                )}

                {(showBriefGoal || outOfBounds.length > 0) && (
                  <DisclosureSection testId="task-brief-fold" headerClassName="flex min-h-9 w-full min-w-0 items-center gap-2 text-meta font-medium text-ink pointer-coarse:min-h-11"
                    header={t("task-story.origin")} bodyClassName="flex flex-col gap-2 pb-1 pl-5">
                    {briefWords}
                  </DisclosureSection>
                )}

                {reviewRounds.length > 0 && (
                  <DisclosureSection
                    testId="task-review-rounds"
                    className="task-review-rounds rounded-control border border-line bg-inset/70 px-3 py-2"
                    headerClassName="flex w-full min-w-0 items-center gap-1.5 text-tree-row font-medium text-ink-2"
                    header={t("tasks-core.brief_rounds", { count: reviewRounds.length })}
                  >
                    <ul className="mt-2 flex flex-col gap-1.5">
                      {reviewRounds.map((r) => {
                        const meta = formatReviewRoundMeta(r);
                        return (
                          <li
                            key={r.key}
                            className="flex flex-wrap items-baseline justify-between gap-x-2 gap-y-1 border-t border-line pt-1.5 text-label text-ink-2"
                          >
                            <span className="inline-flex min-w-0 flex-wrap items-baseline gap-2">
                              <span className="font-medium text-ink tabular-nums">
                                {t("tasks-core.round_label", { round: r.round })}
                              </span>
                              {r.verdictLabel && (
                                <span
                                  className="tasks-core-pill"
                                  data-tone={r.verdictTone}
                                  data-testid="task-review-verdict"
                                >
                                  {r.verdictLabel}
                                </span>
                              )}
                            </span>
                            {meta && (
                              <span className="text-ink-3 tabular-nums" data-testid="task-review-meta">
                                {meta}
                              </span>
                            )}
                            {r.note && (
                              <p className="w-full text-ink-2 [overflow-wrap:anywhere]">{r.note}</p>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                  </DisclosureSection>
                )}
              </section>
            )}
            agents={task.agents.length > 0 && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-agents-section">
                <div className="tasks-core-section-heading">
                  <span>{t(tabbed ? "tasks-core.execution_agents" : "tasks-core.section_agents")}</span>
                  {!tabbed && <span className="font-normal text-ink-3 tabular-nums">
                    {t("tasks-core.agent_count", { count: task.agents.length })}
                  </span>}
                </div>

                {activeAgents.length > 0 && (
                  <ul className="flex flex-col gap-1.5" data-testid="task-agents-active-list">
                    {activeAgents.map(({ agent: ag, state }) =>
                      renderLinkedAgentRow(ag, {
                        active: true,
                        pillTone: linkedAgentTone(state),
                        pillLabel: stateName(state),
                      }),
                    )}
                  </ul>
                )}

                {historyAgents.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    <button
                      type="button"
                      data-testid="task-agents-history-toggle"
                      aria-expanded={historyAgentsExpanded}
                      onClick={() => setHistoryAgentsExpanded((v) => !v)}
                      className="task-detail-history-toggle"
                    >
                      <Icon
                        name="chevron"
                        size={11}
                        stroke={2.2}
                        className={cx("task-detail-notes-chevron", historyAgentsExpanded && "rotate-180")}
                      />
                      <span>
                        {historyAgentsExpanded
                          ? t("tasks-core.agents_history_collapse")
                          : t("tasks-core.agents_history_expand", { count: historyAgents.length })}
                      </span>
                    </button>
                    {historyAgentsExpanded && (
                      <ul className="flex flex-col gap-1.5" data-testid="task-agents-history-list">
                        {historyAgents.map(({ agent: ag, pillLabel }) =>
                          renderLinkedAgentRow(ag, {
                            active: false,
                            pillTone: "muted",
                            pillLabel,
                          }),
                        )}
                      </ul>
                    )}
                  </div>
                )}
              </section>
            )}
            externalRun={(Boolean(task.external_run) || extRunFormOpen) && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-external-run-section">
                <div className="tasks-core-section-heading">
                  <span>{t("tasks-core.section_external_run")}</span>
                  {canWrite && (
                    <div className="flex items-center gap-1.5">
                      <Button tone="quiet" size="sm" icon="pencil" onClick={openExternalRunEditor}>
                        {t("tasks-core.external_run_edit")}
                      </Button>
                      {task.external_run && (
                        <Button
                          tone="quiet"
                          size="sm"
                          busy={busyAction === "clear-ext"}
                          onClick={() =>
                            void runAction("clear-ext", async () => {
                              const reply = await clearTaskExternalRun(task.id, targetManager);
                              applyTaskWrittenToCache(reply.task);
                              toast(t("tasks-core.external_run_cleared"), "ok");
                              onMutated?.();
                              reload();
                            })
                          }
                        >
                          {t("tasks-core.external_run_clear")}
                        </Button>
                      )}
                    </div>
                  )}
                </div>

                {extRunFormOpen && canWrite && (
                  <form onSubmit={submitExternalRun} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3">
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <input
                        type="text"
                        value={extSource}
                        placeholder={t("tasks-core.external_run_source_placeholder")}
                        onChange={(e) => setExtSource(e.target.value)}
                        className="tasks-core-input"
                        required
                      />
                      <input
                        type="text"
                        value={extRunId}
                        placeholder={t("tasks-core.external_run_id_placeholder")}
                        onChange={(e) => setExtRunId(e.target.value)}
                        className="tasks-core-input"
                        required
                      />
                    </div>
                    <div className="flex flex-wrap gap-1.5">
                      {TASK_EXTERNAL_RUN_STATUSES.map((st) => (
                        <Button
                          key={st}
                          tone={extStatus === st ? "primary" : "secondary"}
                          size="sm"
                          onClick={() => setExtStatus(st)}
                        >
                          {externalRunStatusLabel(st)}
                        </Button>
                      ))}
                    </div>
                    <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
                      <input
                        type="text"
                        value={extSummary}
                        placeholder={t("tasks-core.external_run_summary_placeholder")}
                        onChange={(e) => setExtSummary(e.target.value)}
                        className="tasks-core-input"
                      />
                      <input
                        type="url"
                        value={extUrl}
                        placeholder={t("tasks-core.external_run_url_placeholder")}
                        onChange={(e) => setExtUrl(e.target.value)}
                        className="tasks-core-input"
                      />
                    </div>
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setExtRunFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button tone="primary" size="sm" type="submit" busy={busyAction === "put-external-run"}>
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}

                {task.external_run && (
                  <div className="tasks-core-item-row">
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <div className="flex flex-wrap items-center gap-1.5">
                        <span className="tasks-core-pill" data-tone={externalRunTone(task.external_run.status)}>
                          {externalRunStatusLabel(task.external_run.status)}
                        </span>
                        <span className="truncate text-meta font-medium text-ink">
                          {task.external_run.source} / {task.external_run.run_id}
                        </span>
                      </div>
                      {task.external_run.summary && (
                        <p className="text-tree-row text-ink-2 [overflow-wrap:anywhere]">{task.external_run.summary}</p>
                      )}
                      <span className="text-submeta text-ink-3 tabular-nums">
                        {t("tasks-core.meta_updated", { time: ago(task.external_run.updated_at) || formatDate(task.external_run.updated_at) })}
                      </span>
                    </div>
                    {(() => {
                      const safeRunUrl = safeWebURL(task.external_run.url);
                      return safeRunUrl ? (
                        // opens the external run URL from task body
                        <Button tone="quiet" size="sm" icon="external" href={safeRunUrl}>
                          {t("tasks-core.link_open")}
                        </Button>
                      ) : null;
                    })()}
                  </div>
                )}
              </section>
            )}
            decisions={(decisions.length > 0 || decisionFormOpen) && (
              <section className="tasks-core-section flex flex-col gap-2" data-testid="task-decisions-section">
                <div className="tasks-core-section-heading">
                  <span className={tabbed && decisions.length ? "sr-only" : "inline-flex items-center gap-1.5"}>
                    <span>{t("tasks-core.section_decisions")}</span>
                    {decisions.length > 0 && (
                      <span className="font-normal text-ink-3 tabular-nums" data-testid="task-decisions-count">
                        {decisions.length}
                      </span>
                    )}
                  </span>
                  {canWrite && (
                    <Button tone="quiet" size="sm" icon="plus" onClick={() => setDecisionFormOpen((v) => !v)}>
                      {t("tasks-core.decision_add")}
                    </Button>
                  )}
                </div>

                {decisionFormOpen && canWrite && (
                  <form onSubmit={submitDecision} className="flex flex-col gap-2 rounded-control border border-line bg-inset p-3">
                    <input
                      type="text"
                      value={decisionQuestion}
                      placeholder={t("tasks-core.decision_question_placeholder")}
                      onChange={(e) => setDecisionQuestion(e.target.value)}
                      className="tasks-core-input"
                      required
                    />
                    <input
                      type="text"
                      value={decisionChoice}
                      placeholder={t("tasks-core.decision_choice_placeholder")}
                      onChange={(e) => setDecisionChoice(e.target.value)}
                      className="tasks-core-input"
                      required
                    />
                    <input
                      type="text"
                      value={decisionReason}
                      placeholder={t("tasks-core.decision_reason_placeholder")}
                      onChange={(e) => setDecisionReason(e.target.value)}
                      className="tasks-core-input"
                    />
                    <div className="flex flex-wrap justify-end gap-2">
                      <Button tone="quiet" size="sm" onClick={() => setDecisionFormOpen(false)}>
                        {t("tasks-core.cancel")}
                      </Button>
                      <Button tone="primary" size="sm" type="submit" busy={busyAction === "record-decision"}>
                        {t("tasks-core.save")}
                      </Button>
                    </div>
                  </form>
                )}

                {decisionGroups.length > 0 && (
                  <div className="tasks-core-decision-card">
                    <ul id={decisionsListId} className="tasks-core-decision-list" data-testid="task-decisions-list">
                      {visibleDecisionGroups.map((group) => {
                        const timeLabel = ago(group.latestCreatedAt) || formatDate(group.latestCreatedAt);
                        const fullTime = formatDate(group.latestCreatedAt, { dateStyle: "medium", timeStyle: "short" });
                        const isGrouped = group.entries.length >= 2;
                        return (
                          <li
                            key={group.key}
                            className="tasks-core-decision-item"
                            data-outcome={group.isOutcome ? "true" : undefined}
                            data-grouped={isGrouped ? "true" : undefined}
                          >
                            <div className="tasks-core-decision-head">
                              <span className="tasks-core-decision-title-wrap">
                                {group.isOutcome && <span className="tasks-core-decision-dot" aria-hidden="true" />}
                                <span className="tasks-core-decision-question">{group.question}</span>
                                {isGrouped && (
                                  <>
                                    <span className="text-ink-3" aria-hidden="true">·</span>
                                    <span
                                      className="tasks-core-decision-count"
                                      data-testid="task-decision-group-count"
                                      aria-label={t("tasks-core.decision_group_count", { count: group.entries.length })}
                                    >
                                      {group.entries.length}
                                    </span>
                                  </>
                                )}
                              </span>
                              {timeLabel && (
                                <span className="tasks-core-decision-time" title={fullTime}>
                                  {timeLabel}
                                </span>
                              )}
                            </div>
                            {isGrouped ? (
                              <ul className="tasks-core-decision-points">
                                {group.entries.map((entry) => (
                                  <li key={entry.id} className="tasks-core-decision-point">
                                    <span className="tasks-core-decision-bullet" aria-hidden="true" />
                                    <div className="tasks-core-decision-point-body">
                                      <p className="tasks-core-decision-choice">
                                        <DecisionRichText text={entry.choice} />
                                      </p>
                                      {entry.reason && (
                                        <p className="tasks-core-decision-reason">
                                          <DecisionRichText text={entry.reason} />
                                        </p>
                                      )}
                                    </div>
                                  </li>
                                ))}
                              </ul>
                            ) : (
                              <>
                                <p className="tasks-core-decision-choice">
                                  <DecisionRichText text={group.entries[0].choice} />
                                </p>
                                {group.entries[0].reason && (
                                  <p className="tasks-core-decision-reason">
                                    <DecisionRichText text={group.entries[0].reason} />
                                  </p>
                                )}
                              </>
                            )}
                          </li>
                        );
                      })}
                    </ul>
                    {hasMoreDecisions && (
                      <button
                        type="button"
                        data-testid="task-decisions-toggle"
                        aria-expanded={decisionsExpanded}
                        aria-controls={decisionsListId}
                        onClick={() => setDecisionsExpanded((v) => !v)}
                        className="tasks-core-decision-toggle"
                      >
                        <Icon
                          name="chevron"
                          size={12}
                          stroke={2.2}
                          className={cx("task-detail-notes-chevron", decisionsExpanded && "rotate-180")}
                        />
                        <span>
                          {decisionsExpanded
                            ? t("tasks-core.decisions_collapse")
                            : t("tasks-core.decisions_expand", { count: hiddenDecisionCount })}
                        </span>
                      </button>
                    )}
                  </div>
                )}
              </section>
            )}
            notes={(editingNotes || Boolean(notesBody) || canWrite) && (
              <section aria-label={t("tasks-core.section_notes")} className="task-detail-spec flex min-w-0 items-start gap-2" data-testid="task-notes-section">
                <div className="flex min-w-0 flex-1 flex-col gap-2">
                  {(savingNotes || notesSaved) && (
                    <span data-testid="task-notes-status" aria-live="polite" className="text-submeta text-ink-3">
                      {savingNotes ? t("tasks-core.saving") : t("tasks-core.saved")}
                    </span>
                  )}

                  {editingNotes && canWrite ? (
                    <div className="tasks-core-notes-box" data-editing="true">
                      <textarea
                        ref={notesInputRef}
                        aria-label={t("tasks-core.notes_label")}
                        aria-busy={savingNotes || undefined}
                        data-testid="task-notes-input"
                        value={notesDraft}
                        disabled={savingNotes}
                        rows={6}
                        placeholder={t("tasks-core.notes_placeholder")}
                        onChange={(e) => setNotesDraft(e.target.value)}
                        onBlur={() => {
                          if (notesSkipBlurRef.current) {
                            notesSkipBlurRef.current = false;
                            return;
                          }
                          void commitNotesEdit();
                        }}
                        onKeyDown={(e) => {
                          if (composing(e.nativeEvent)) return;
                          if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) {
                            e.preventDefault();
                            notesSkipBlurRef.current = true;
                            void commitNotesEdit();
                          } else if (e.key === "Escape") {
                            e.preventDefault();
                            e.stopPropagation();
                            cancelEditNotes();
                          }
                        }}
                        className="tasks-core-notes-input"
                      />
                      <div className="mt-2 flex flex-wrap items-center justify-between gap-2 text-submeta text-ink-3">
                        <span>{t("tasks-core.notes_edit_hint")}</span>
                        <div className="flex shrink-0 items-center gap-1.5" onMouseDown={(e) => e.preventDefault()}>
                          <Button
                            tone="quiet"
                            size="sm"
                            disabled={savingNotes}
                            onClick={cancelEditNotes}
                          >
                            {t("tasks-core.cancel")}
                          </Button>
                          <Button
                            tone="primary"
                            size="sm"
                            busy={savingNotes}
                            onClick={() => {
                              notesSkipBlurRef.current = true;
                              void commitNotesEdit();
                            }}
                          >
                            {t("tasks-core.save")}
                          </Button>
                        </div>
                      </div>
                    </div>
                  ) : notesBody ? (
                    <div className="task-detail-notes-reading" data-testid="task-notes-display">
                      <div
                        id={notesContentId}
                        ref={notesContentRef}
                        className="task-detail-notes-content"
                        data-collapsible={notesOverflow ? "true" : "false"}
                        data-collapsed={notesOverflow && !notesExpanded ? "true" : "false"}
                      >
                        <Markdown text={task.notes ?? ""} small lineBreaks />
                      </div>
                      {notesToggle}
                    </div>
                  ) : canWrite ? (
                    // empty-state click-to-edit trigger for task notes
                    <button
                      type="button"
                      data-testid="task-notes-empty-trigger"
                      onClick={startEditNotes}
                      className="task-detail-notes-empty"
                    >
                      <Icon name="pencil" size={13} className="shrink-0" />
                      <span>{t("tasks-core.notes_placeholder")}</span>
                    </button>
                  ) : null}

                  {notesError && (
                    <div className="tasks-core-inline-error" role="alert" data-testid="task-notes-error">
                      <span className="min-w-0 flex-1">{notesError}</span>
                      <span onMouseDown={(e) => e.preventDefault()}>
                        {/* retries saving an inline notes edit error */}
                        <Button
                          tone="quiet"
                          size="sm"
                          busy={savingNotes}
                          onClick={() => void commitNotesEdit()}
                        >
                          {t("tasks-core.retry_save")}
                        </Button>
                      </span>
                    </div>
                  )}
                </div>
                {canWrite && !editingNotes && Boolean(notesBody) && (
                  // switches task notes section into markdown edit mode
                  <Button
                    tone="quiet"
                    size="sm"
                    icon="pencil"
                    testId="task-notes-edit-btn"
                    onClick={startEditNotes}
                  >
                    {t("tasks-core.notes_edit")}
                  </Button>
                )}
              </section>
            )}
            images={task.images && task.images.length > 0 && (
              <TaskImagesStrip
                taskId={task.id}
                manager={task.manager || effectiveManager}
                images={task.images}
                owner={owner}
              />
            )}
            quickAdd={!tabbed && hasQuickAddRow && (
              <div className="flex flex-wrap items-center gap-1.5 pt-1" data-testid="task-detail-quick-add">
                {links.length === 0 && boundRepositories.length === 0 && !linkFormOpen && (
                  // progressive-disclosure quick-add trigger for external sources
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setLinkFormOpen(true)}>
                    {t("tasks-core.link_add_source")}
                  </Button>
                )}
                {decisions.length === 0 && !decisionFormOpen && (
                  // progressive-disclosure quick-add trigger for decisions
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setDecisionFormOpen(true)}>
                    {t("tasks-core.decision_add")}
                  </Button>
                )}
                {activeGates.length === 0 && !gateFormOpen && !terminal && (
                  // progressive-disclosure quick-add trigger for blocking gates
                  <Button tone="quiet" size="sm" icon="plus" onClick={() => setGateFormOpen(true)}>
                    {t("tasks-core.gate_add")}
                  </Button>
                )}
                {!task.external_run && !extRunFormOpen && (
                  // progressive-disclosure quick-add trigger for external run
                  <Button tone="quiet" size="sm" icon="plus" onClick={openExternalRunEditor}>
                    {t("tasks-core.external_run_edit")}
                  </Button>
                )}
              </div>
            )}
            relations={
              <TaskDetailSlot
                taskId={task.id}
                manager={task.manager || effectiveManager}
                detail={detail}
                canWrite={canWrite}
                onOpenTask={handleSlotOpenTask}
                onMutated={handleSlotMutated}
              />
            }
            history={historicalGates.length > 0 && (
              <DisclosureSection className="task-detail-gates-history" testId="task-gates-history"
                headerClassName="task-detail-gates-history-summary flex w-full min-w-0 items-center gap-1.5" header={t("tasks-core.section_gates_history", { count: historicalGates.length })}>
                <ul className="mt-2 flex flex-col gap-1.5">
                  {historicalGates.map((g) => (
                    <li key={g.id} className="tasks-core-item-row">
                      <div className="flex min-w-0 flex-1 items-center gap-2">
                        <span className="tasks-core-pill shrink-0" data-tone={gateStateTone(g.state)}>
                          {gateStateLabel(g.state)}
                        </span>
                        <BlockerTarget gate={g} manager={targetManager} onOpen={(id) => handleSlotOpenTask(id)} muted />
                      </div>
                    </li>
                  ))}
                </ul>
              </DisclosureSection>
            )}
            events={(!tabbed || !showProgressTimeline || progress?.count === 0) && events.length > 0 && (
              <section className="tasks-core-section flex flex-col gap-1.5" data-testid="task-timeline-section">
                <div className="tasks-core-section-heading">
                  <span>{t("tasks-core.section_timeline")}</span>
                </div>
                <ol className="flex flex-col">
                  {events.map((ev, idx) => (
                    <li key={`${ev.kind}-${ev.at}-${idx}`} className="tasks-core-timeline-item">
                      <span className="tasks-core-timeline-dot" data-kind={ev.kind} aria-hidden="true" />
                      <div className="flex min-w-0 flex-1 flex-wrap items-baseline justify-between gap-2">
                        <div className="flex flex-wrap items-center gap-1.5">
                          <span className="text-meta font-medium text-ink">{eventLabel(ev.kind)}</span>
                          {ev.cause_ref && (
                            <span className="tasks-core-pill" data-tone="muted" data-cause-kind={ev.cause_ref.kind}>
                              {causeLabel(ev.cause_ref.kind)}: {ev.cause_ref.id}
                            </span>
                          )}
                        </div>
                        <span className="text-submeta text-ink-3 tabular-nums">
                          {formatDate(ev.at, { dateStyle: "medium", timeStyle: "short" })}
                        </span>
                      </div>
                    </li>
                  ))}
                </ol>
              </section>
            )}
            dates={<p className="text-label tabular-nums text-ink-3" data-testid="task-detail-dates">
              {t("tasks-core.meta_updated", { time: ago(task.updated_at) || formatDate(task.updated_at) })} · {t("tasks-core.meta_created", { time: formatDate(task.created_at) })}
            </p>}
          /></TaskStoryJourneyProvider>
        </div>

        {unlinkAgent && (
          <Dialog open onClose={() => setUnlinkRef(undefined)} title={t("tasks-core.agent_unbind_prompt")}
            footer={<div className="flex justify-end gap-2">
              {/* dismiss the unlink confirmation */}
              <Button tone="secondary" onClick={() => setUnlinkRef(undefined)}>{t("tasks-core.cancel")}</Button>
              {/* confirm unlinking this task's Agent */}
              <Button tone="danger" testId="task-confirm-unlink" busy={busyAction === `ub:${unlinkRef}`}
                onClick={() => void unlink(unlinkAgent)}>{t("tasks-core.agent_unbind")}</Button>
            </div>}>
            <p className="text-meta text-ink-2 [overflow-wrap:anywhere]">
              {unlinkAgent.title?.trim() || agentLookup(unlinkAgent.machine_id, unlinkAgent.session_id)?.title || t("todo-timeline.agent")}
            </p>
          </Dialog>
        )}

        {pipelineDialog && task && (
          <Dialog open onClose={() => { if (!pipelineBusy) setPipelineDialog(false); }} title={t("role-pipeline.start_title")} width={520}>
            <div className="flex flex-col gap-3">
              <p className="text-meta leading-snug text-ink-2">{t("role-pipeline.start_hint")}</p>
              {task.agents?.some((a) => !a.released_at && !a.dismissed_at) && (
                <p className="rounded-control bg-inset px-3 py-2 text-meta leading-snug text-ink-2">
                  {t("role-pipeline.start_live_agent_hint")}
                </p>
              )}
              <Suspense fallback={<Loading />}>
                {/* ui-placement-ok: the Labs role-pipeline stage composer, inside its confirmation dialog */}
                <RolePipelineUpgradeDialog manager={task.manager} busy={pipelineBusy} onStart={(stages) => void startPipeline(stages)} />
              </Suspense>
              {pipelineError && <p role="alert" className="break-words text-label text-red">{pipelineError}</p>}
            </div>
          </Dialog>
        )}

        {/* Confirmation Dialog for permanent deletion (never window.confirm) */}
        <Dialog
          open={deleteDialogOpen}
          onClose={() => setDeleteDialogOpen(false)}
          title={t("tasks-core.delete_confirm_title")}
          footer={
            <div className="flex justify-end gap-2">
              {/* cancels task permanent-delete confirmation dialog */}
              <Button tone="secondary" onClick={() => setDeleteDialogOpen(false)}>
                {t("tasks-core.cancel")}
              </Button>
              {/* confirms task permanent-delete dialog */}
              <Button tone="danger" busy={busyAction === "delete"} onClick={confirmDelete}>
                {t("tasks-core.action_delete")}
              </Button>
            </div>
          }
        >
          <p className={cx("text-meta leading-relaxed text-ink-2 [overflow-wrap:anywhere]")}>
            {t("tasks-core.delete_confirm_body", { title: task.title })}
          </p>
        </Dialog>
      </div>
    </TaskDetailHeaderContext.Provider>
  );
  return withPanes(detailNode);
}

// TaskCoveredByBanner renders the #31238 forward covered-by relation on the Core task detail. It reads the live
// todo list for the target title; the server also projects covered_by_title when available.
function TaskCoveredByBanner({ taskId, onOpen }: { taskId: string; onOpen: (id: string) => void }) {
  const todos = useStore((s) => s.todos);
  const todo = todos.find((item) => item.id === taskId);
  const targetId = todo?.covered_by;
  if (!targetId) return null;
  const target = todos.find((item) => item.id === targetId);
  const title = todo?.covered_by_title || target?.title || "";
  return (
    <div className="task-detail-wait-banner" data-tone="info" data-testid="task-detail-covered-by">
      <Icon name="link" size={14} stroke={2.2} className="task-detail-wait-icon" />
      <span className="min-w-0 flex-1 font-medium text-ink [overflow-wrap:anywhere]">
        {title ? t("todos.covered_by_task_line", { title }) : t("todos.covered_by_other")}
      </span>
      {/* the covered-by banner's own link, opening the task that covers this one; it belongs to the banner's message, not to a task action set, so it does not go through a registered placement slot */}
      <button
        type="button"
        className="shrink-0 text-accent-ink underline-offset-2 hover:underline"
        onClick={() => onOpen(targetId)}
      >
        {t("todos.open_covering_todo")}
      </button>
    </div>
  );
}
