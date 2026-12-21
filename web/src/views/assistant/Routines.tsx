// Scheduled tasks (docs/assistant/assistant.md "Scheduled tasks", the iOS app's AssistantRoutinesView): everything Persona does on its own on
// one page — what repeats (every day at a time, every N minutes) and the one-offs it scheduled from a conversation, each
// with its rule in words, next and last run, what it runs with and an on/off switch; what comes next and the history
// of runs beside them. A row opens the editor; "New" starts from a template or blank.
import { Chip } from "../inbox/InboxParts";
import { Suspense, lazy, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { api, ApiError, credentialOwner, enc, errorText, getToken, subscribeCredentialOwner } from "../../lib/api";
import { listViewCache, useListViewKey } from "../../lib/list-view-cache";
import { conversationPage } from "../../lib/conversation-page";
import { chosenManager, confirmedDefaultManager, messageManager, onManagerChoice, otherManager, shownManager, stampedHeaders, useChosenManager, useConfirmedDefault } from "../../lib/manager-choice";
import { namedLauncher, providerIdNote, useProviderNames } from "../../lib/provider-names";
import { machineLaunchers, type MachineLaunchers } from "../../lib/launcher-models";
import { href, navigate, onLinkClick } from "../../lib/router";
import { isAutoConversation } from "../../lib/conversation-origins";
import type { AssistantNotification, AssistantNotificationsResponse } from "../../lib/notifications-timeline";
import { noteTaskChatSchedule } from "../../lib/task-chat-fallback";
import {
  taskConversations, parseTime, historyRuns, runPhase, type RunHistory,
  fromTemplate, hm, blankTask, dayLabel, lastRunText, nextText, ruleText, runDays, runsWith, splitTasks, taskBody, taskTitle, TEMPLATES,
  momentLabel, skipNextTarget, untilLabel, untilText, upcoming, type Run, type SkipNextTarget, type Task,
} from "../../lib/routines";
import { isResumed } from "../../lib/reconnect";
import { SCENARIO_TEMPLATES, type ScenarioDefinition } from "../../lib/scenario-routines";
import { acceptBackgroundSeen, maxISO } from "../../lib/background-seen";
import { getState, liveAssistantProfile, onHubEvent, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { Button, cx, IconButton, Loading, Menu, toast, useMenu, useNow, type MenuItem } from "../../ui/atoms";
import { askConfirm } from "../../ui/confirm";
import { contextMenuProps } from "../../ui/context-menu";
import { NARROW, NO_HOVER, useMedia } from "../../ui/media-query";
import type { MenuAt } from "../../ui/menu-model";
import { Icon, type IconName } from "../../ui/icons";
import { useRpgRoleIcons } from "../../ui/RpgRoleIcon";
import { Pill } from "../settings/SettingsParts";
import { Empty, IconTile, SectionTitle, Switch } from "./parts";
import { lazyOverlay } from "../LazyOverlay";
import { ExternalWatchesSection } from "./ExternalWatches";
import { RunLine } from "./RunLine";
import { projectRoutinesAttention, SCHEDULES_ATTENTION_TOGGLE_QUIET } from "./routines-attention-placements";
import { ScenarioTemplateDialog } from "./ScenarioTemplateDialog";
import {
  projectSchedulesAutomationToolbar,
  SCHEDULES_DELETE_ROUTINE,
  SCHEDULES_EDIT_ROUTINE,
  SCHEDULES_NEW_ROUTINE,
  SCHEDULES_RUN_ROUTINE,
  SCHEDULES_SKIP_NEXT,
  type RoutineRowActionID,
} from "./schedules-automation-placements";
import { t } from "../../i18n";

// Loaded on first open so the ~40 KB task editor stays off Routines' initial chunk.
const TaskEditor = lazyOverlay(() => import("./TaskEditor").then((m) => m.TaskEditor));
const RoutinesAttentionSection = lazy(() => import("./RoutinesAttentionSection").then((m) => ({ default: m.RoutinesAttentionSection })));

/** A task's mark, from its title (the iOS app's AssistantScheduleText.symbol). */
function taskIcon(task: Task): IconName {
  // i18n-ignore below: keywords in the title the user or the assistant wrote (iOS AssistantScheduleText.symbol)
  const s = task.title ?? "";
  if (s.includes("早")) return "sun"; // i18n-ignore
  if (s.includes("晚") || s.includes("回顾")) return "moon"; // i18n-ignore
  if (s.includes("周报") || s.includes("报告")) return "read"; // i18n-ignore
  if (s.includes("会")) return "chat"; // i18n-ignore
  if (s.includes("盘点") || s.includes("待办")) return "todo"; // i18n-ignore
  if (s.includes("巡检") || s.includes("检查")) return "search"; // i18n-ignore
  return task.repeat === "once" ? "bell" : task.repeat === "interval" ? "loop" : "clock";
}

const RUNS_SHOWN = 30;

const taskViews = listViewCache<Task[]>();
const runViews = listViewCache<Run[]>();

let routinesScope = 0;
const currentRoutinesScope = () => routinesScope;
function subscribeRoutinesScope(listener: () => void) {
  const changed = () => { routinesScope++; listener(); };
  const stop = [onManagerChoice(changed), subscribeCredentialOwner(changed)];
  return () => { stop.forEach((off) => off()); };
}

export function Routines({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  useSyncExternalStore(subscribeRoutinesScope, currentRoutinesScope, currentRoutinesScope);
  const viewKey = useListViewKey();
  const owner = credentialOwner();
  const hubId = useStore((s) => s.mesh.find((hub) => hub.self)?.hub_id ?? "");
  const confirmedDefault = useConfirmedDefault();
  // Only trust a live authenticated profile (never a restored display snapshot) when roster is unresolved (R9-02).
  const assistantManager = useStore(() => liveAssistantProfile()?.manager);
  const chosen = chosenManager();
  const targetConfirmed = Boolean(chosen || confirmedDefault);
  // Resolve effective manager ownership identically regardless of detach feature flag (B02) and key on
  // effective identity so roster confirmation of the same manager preserves mounted drafts (M03).
  const resolvedManager = chosen ?? (confirmedDefault || assistantManager || "");
  return (
    <RoutinesPage
      key={JSON.stringify([owner, hubId, resolvedManager])}
      hubId={hubId}
      viewKey={viewKey}
      resolvedManager={resolvedManager || undefined}
      targetConfirmed={targetConfirmed}
      onToggleSidebar={onToggleSidebar}
    />
  );
}

function RoutinesPage({
  hubId,
  viewKey,
  resolvedManager,
  targetConfirmed,
  onToggleSidebar,
}: {
  hubId: string;
  viewKey: string;
  resolvedManager?: string;
  targetConfirmed: boolean;
  onToggleSidebar: () => void;
}) {
  const rpgIcons = useRpgRoleIcons();
  const [origin] = useState(() => ({
    manager: resolvedManager || shownManager(),
    chosen: chosenManager(),
    target: resolvedManager,
    hubId,
    token: getToken(),
    owner: credentialOwner(),
  }));
  const detachEnabled = useStore(() => liveAssistantProfile()?.main_background_to_notifications === true);
  const assistantManager = useStore(() => liveAssistantProfile()?.manager);
  const cacheAllowed = targetConfirmed
    ? Boolean(origin.target && origin.target === shownManager())
    : (!origin.target && !assistantManager);
  const alive = useRef(false);
  useLayoutEffect(() => {
    alive.current = true;
    return () => { alive.current = false; };
  }, []);
  const liveHubId = () => getState().mesh.find((hub) => hub.self)?.hub_id ?? "";
  const liveResolvedManager = () => chosenManager() ?? (confirmedDefaultManager() || liveAssistantProfile()?.manager || "");
  const current = useCallback(() => {
    if (!alive.current || credentialOwner() !== origin.owner || liveHubId() !== origin.hubId) return false;
    const liveMgr = liveResolvedManager();
    if (origin.target) return liveMgr === origin.target;
    return !chosenManager();
  }, [origin]);
  const readOptions = useMemo(() => ({
    token: origin.token, tokenOwner: origin.owner, headers: stampedHeaders(origin.target), skipManagerSelection: !origin.target, isAuthContextCurrent: current,
  }), [current, origin]);
  const assistant = useStore((s) => s.assistant);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const targetManager = origin.target;
  const openRunChat = useCallback((sid: string, mid?: string) => {
    const mgr = targetManager ?? origin.manager;
    const assistantMachine = getState().assistant?.machine_id;
    const nameMachine = Boolean((mid && mid !== assistantMachine) || otherManager(mgr));
    navigate(conversationPage(sid, mid, mgr, undefined, nameMachine));
  }, [origin.manager, targetManager]);
  const timezone = (assistant as { timezone?: string } | null)?.timezone;
  const [tasks, setTasks] = useState<Task[] | null>(() => (cacheAllowed ? taskViews.read(viewKey) : undefined) ?? null);
  const [launcherNames, setLauncherNames] = useState<Record<string, MachineLaunchers["launchers"]>>({});
  const [runs, setRuns] = useState<Run[] | null>(() => (cacheAllowed ? runViews.read(viewKey) : undefined) ?? null);
  const [runsGen, setRunsGen] = useState(0);
  const [notifications, setNotifications] = useState<AssistantNotification[] | null>(null);
  const [notificationsGen, setNotificationsGen] = useState(0);
  const [notificationsState, setNotificationsState] = useState<"loading" | "ok" | "unavailable">("loading");
  const [unhandledRoutineCount, setUnhandledRoutineCount] = useState<number | undefined>(undefined);
  const [scheduleIncomplete, setScheduleIncomplete] = useState(false);
  const [handledRunIds, setHandledRunIds] = useState<string[] | undefined>(undefined);
  const [notificationsSeenAt, setNotificationsSeenAt] = useState<string | undefined>(undefined);
  const [showQuietRuns, setShowQuietRuns] = useState(false);
  const toggleExpanded = () => setShowQuietRuns((v) => !v);
  const [error, setError] = useState("");
  const [runsError, setRunsError] = useState("");
  const [editing, setEditing] = useState<Task | null>(null);
  const [scenario, setScenario] = useState<ScenarioDefinition | null>(null);
  const [allRuns, setAllRuns] = useState(false);
  const [tag, setTag] = useState("");
  const [rowMenu, setRowMenu] = useState<{ task: Task; at: MenuAt } | null>(null);
  const menu = useMenu();
  const headerMoreMenu = useMenu();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectSchedulesAutomationToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const attentionPlacement = useMemo(
    () => projectRoutinesAttention(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const newRoutineVis = toolbarPlacement.visibility[SCHEDULES_NEW_ROUTINE];
  const changingSkip = useRef(false);
  const [skipBusy, setSkipBusy] = useState(false);
  const [skipError, setSkipError] = useState("");
  const [watchRefresh, setWatchRefresh] = useState(0);
  // A touch screen sends no right click (iOS Safari has no contextmenu on long press): the footer names it only where it exists.
  const noHover = useMedia(NO_HOVER);
  const nowMs = useNow(30_000);
  const now = useMemo(() => new Date(nowMs), [nowMs]);
  const seq = useRef(0);

  useEffect(() => {
    const controller = new AbortController();
    const machines = [...new Set((tasks ?? []).map((task) => task.execution?.machine_id).filter((id): id is string => !!id))];
    setLauncherNames({});
    // Each computer's catalog is authoritative as soon as it answers.
    for (const id of machines) {
      void machineLaunchers(id, { purpose: "task", manager: origin.target, signal: controller.signal }).then(
        ({ launchers }) => {
          if (!controller.signal.aborted) setLauncherNames((known) => ({ ...known, [id]: launchers }));
        },
        () => {}, // The row keeps the provider names while this catalog is unavailable.
      );
    }
    return () => controller.abort();
  }, [tasks, origin]);

  const loadGen = useRef(0);
  const runSeq = useRef(0);
  const notifySeq = useRef(0);
  const notifySnapshotRef = useRef<{ gen: number; coveredFailureRuns: Set<string>; zeroCount: boolean; incomplete: boolean }>({
    gen: 0, coveredFailureRuns: new Set(), zeroCount: false, incomplete: false,
  });
  const pageTaskIdsRef = useRef<Set<string>>(new Set());
  const tasksLoadedRef = useRef(false);
  const knownHandledRunIdsRef = useRef<Set<string>>(new Set());
  const revalidatedFailureSigRef = useRef("");
  const fetchNotifications = useCallback((gen: number) => {
    const notifyRead = ++notifySeq.current;
    void api<AssistantNotificationsResponse>("/assistant/notifications?limit=200&surface=routines", readOptions).then((reply) => {
      if (notifyRead !== notifySeq.current || !current()) return;
      const list = reply.notifications ?? [];
      const incomplete = reply.schedule_incomplete === true;
      const handled = reply.handled_run_ids ?? (reply.handled_run_ids_complete ? [] : undefined);
      const handledSet = knownHandledRunIdsRef.current;
      for (const id of handled ?? []) handledSet.add(id);
      const covered = new Set<string>(handledSet);
      for (const n of list) {
        if (n.run_id && n.kind === "routine_push" && n.run_status === "failed" &&
          (!n.source || n.source === "schedule_failed" || n.source === "schedule_streak" || n.source === "schedule_run" || n.source === "brief_fallback")) {
          covered.add(n.run_id);
          if (n.ack?.state === "handled") handledSet.add(n.run_id);
          else handledSet.delete(n.run_id);
        }
      }
      notifySnapshotRef.current = { gen, coveredFailureRuns: covered, zeroCount: reply.unhandled_routine_count === 0, incomplete };
      setNotifications(list);
      setNotificationsState("ok");
      setUnhandledRoutineCount(reply.unhandled_routine_count);
      setScheduleIncomplete(incomplete);
      setHandledRunIds(handled !== undefined ? [...handledSet] : (handledSet.size > 0 ? [...handledSet] : undefined));
      setNotificationsGen(gen);
      setNotificationsSeenAt((prev) => maxISO(prev, reply.background_seen?.routines_seen_at));
      if (origin.target) acceptBackgroundSeen(origin.target, reply.background_seen);
    }, () => {
      if (notifyRead !== notifySeq.current || !current()) return;
      setNotificationsState("unavailable");
      setNotificationsGen(gen);
    });
  }, [current, origin.target, readOptions]);
  const load = useCallback(() => {
    if (!current()) return;
    const gen = ++loadGen.current;
    const mine = ++seq.current;
    const runRead = ++runSeq.current;
    void api<{ tasks: Task[] }>("/assistant/tasks", readOptions).then((reply) => {
      if (mine !== seq.current || !current()) return;
      const nextTasks = reply.tasks ?? [];
      pageTaskIdsRef.current = new Set(nextTasks.filter((row) => Boolean(row.page_id)).map((row) => row.id));
      tasksLoadedRef.current = true;
      if (cacheAllowed) taskViews.keep(viewKey, nextTasks);
      noteTaskChatSchedule(origin.owner, origin.target ?? origin.manager, { tasks: nextTasks });
      setTasks(nextTasks);
      setError("");
    }, (e) => {
      if (mine === seq.current && current()) setError(errorText(e));
    });
    void api<RunHistory>("/assistant/runs", readOptions).then((reply) => {
      if (runRead !== runSeq.current || !current()) return;
      const nextRuns = historyRuns(reply);
      if (cacheAllowed) runViews.keep(viewKey, nextRuns);
      noteTaskChatSchedule(origin.owner, origin.target ?? origin.manager, { runs: nextRuns });
      setRuns(nextRuns);
      setRunsError("");
      // If notifications already resolved with zero-count in this same refresh before a newly failed run
      // landed in /runs, mark notifications stale and revalidate once so All quiet never hides the failure (M02).
      const snap = notifySnapshotRef.current;
      if (detachEnabled && !readOnlySession && tasksLoadedRef.current && snap.gen === gen && snap.zeroCount && !snap.incomplete) {
        const uncovered = nextRuns
          .filter((r) => runPhase(r) === "failed" && !r.owner_skipped && !r.condition_skipped && !r.ended && r.status !== "skipped" && !pageTaskIdsRef.current.has(r.ref_id) && !snap.coveredFailureRuns.has(r.id))
          .map((r) => r.id)
          .sort();
        const sig = uncovered.join(",");
        if (uncovered.length > 0 && revalidatedFailureSigRef.current !== sig) {
          revalidatedFailureSigRef.current = sig;
          const nextGen = ++loadGen.current;
          setRunsGen(nextGen);
          fetchNotifications(nextGen);
          return;
        }
      }
      setRunsGen(gen);
    }, (e) => {
      if (runRead === runSeq.current && current()) setRunsError(errorText(e));
    });
    if (detachEnabled) {
      if (readOnlySession) {
        setNotificationsState("unavailable");
        setUnhandledRoutineCount(undefined);
        setScheduleIncomplete(false);
        setNotificationsGen(gen);
      } else {
        fetchNotifications(gen);
      }
    }
  }, [cacheAllowed, current, detachEnabled, fetchNotifications, origin.manager, origin.owner, origin.target, readOnlySession, readOptions, viewKey]);

  useEffect(() => {
    void load();
    // the hub says when the list changed (a run, Persona scheduling something, another device)
    let timer: number | undefined;
    const changed = () => {
      clearTimeout(timer);
      timer = window.setTimeout(() => void load(), 300);
    };
    const off = onHubEvent("assistant_schedule", changed);
    const offNotifications = detachEnabled ? onHubEvent("assistant_notifications", (msg) => {
      if (origin.target && messageManager(msg) !== origin.target) return;
      changed();
    }) : () => {};
    // a reconnect the hub could not resume: the assistant_schedule pushes missed meanwhile are not replayed (#4954)
    const offHello = onHubEvent("hello", (msg) => !isResumed(msg) && changed());
    return () => {
      off();
      offNotifications();
      offHello();
      clearTimeout(timer);
    };
  }, [detachEnabled, load, origin.target]);

  // A revisit also sees confirmed edits. Optimistic rows stay local until the hub accepts them.
  const updateConfirmedTasks = (update: (list: Task[] | null) => Task[] | null) => {
    if (!current()) return;
    if (cacheAllowed) {
      const confirmed = update(taskViews.read(viewKey) ?? null);
      if (confirmed) taskViews.keep(viewKey, confirmed);
    }
    setTasks(update);
  };
  const toggle = async (task: Task, on: boolean) => {
    if (!current()) return;
    const next = { ...task, enabled: on };
    setTasks((list) => list?.map((x) => (x.id === task.id ? next : x)) ?? list);
    seq.current++; // a load already on its way would put the old value back
    try {
      const r = await api<{ task: Task }>(`/assistant/tasks/${enc(task.id)}`, { ...readOptions, method: "PUT", json: taskBody(next, task) });
      if (!current()) return;
      updateConfirmedTasks((list) => list?.map((x) => (x.id === task.id ? r.task : x)) ?? list);
    } catch (e) {
      if (!current()) return;
      // put the row back first: the reload below fails too when the hub is unreachable, and keeps the list it has.
      // Only while it still shows this change: a newer toggle or load already replaced it otherwise.
      setTasks((list) => list?.map((x) => (x === next ? task : x)) ?? list);
      toast(errorText(e), "error");
      void load();
    }
  };

  const saved = (task: Task) => {
    updateConfirmedTasks((list) => (list ? (list.some((x) => x.id === task.id) ? list.map((x) => (x.id === task.id ? task : x)) : [...list, task]) : [task]));
    void load();
  };
  const deleted = (task: Task) => {
    updateConfirmedTasks((list) => list?.filter((x) => x.id !== task.id) ?? list);
    void load();
  };

  // A row's right click (iOS / Mac contextMenu): "Run now" opens the run's conversation, as the editor's does.
  const runNow = async (task: Task) => {
    if (!current()) return;
    if (task.repeat === "once") setTasks((list) => list?.filter((x) => x.id !== task.id) ?? list); // a one-off runs once
    try {
      const r = await api<{ session_id: string; machine_id?: string }>(`/assistant/tasks/${enc(task.id)}/run`, { ...readOptions, method: "POST", json: {} });
      if (!current()) return;
      if (task.repeat === "once") updateConfirmedTasks((list) => list?.filter((x) => x.id !== task.id) ?? list);
      toast(t("assistant-taskeditor.run_started", { title: taskTitle(task) }));
      openRunChat(r.session_id, r.machine_id);
    } catch (e) {
      if (!current()) return;
      toast(e instanceof ApiError && e.status === 409 ? e.message || t("assistant-taskeditor.still_running") : errorText(e), "error");
      // the one-off did not run: bring it back, as toggle does, whether or not the reload can read the list
      if (task.repeat === "once") setTasks((list) => (list && !list.some((x) => x.id === task.id) ? [...list, task] : list));
      void load();
    }
  };
  const remove = async (task: Task) => {
    if (!current()) return;
    try {
      await api(`/assistant/tasks/${enc(task.id)}`, { ...readOptions, method: "DELETE" });
      if (!current()) return;
      toast(t("assistant-taskeditor.deleted", { title: taskTitle(task) }), "ok");
      deleted(task);
    } catch (e) {
      if (current()) toast(errorText(e), "error");
    }
  };
  const changeSkip = async (task: Task, selected: SkipNextTarget) => {
    if (changingSkip.current || !current()) return;
    const latest = tasks?.find((row) => row.id === task.id);
    const currentTarget = latest && skipNextTarget(latest);
    if (!currentTarget || currentTarget.at !== selected.at || currentTarget.cancel !== selected.cancel || currentTarget.token !== selected.token) {
      setSkipError(t("assistant-routines.skip_conflict"));
      void load();
      return;
    }

    changingSkip.current = true;
    setSkipBusy(true);
    setSkipError("");
    const mine = ++seq.current;
    const path = `/assistant/tasks/${enc(task.id)}/skip-next`;
    // Keep unresolved mutations consistently implicit with readOptions; never substitute the "assistant" placeholder (R9-02).
    const options = readOptions;
    try {
      const reply = selected.cancel
        ? await api<{ task: Task }>(`${path}?at=${enc(selected.at)}&token=${enc(selected.token)}`, { ...options, method: "DELETE" })
        : await api<{ task: Task }>(path, { ...options, method: "POST", json: { at: selected.at } });
      if (!current()) return;
      if (seq.current === mine && reply.task?.id === task.id) {
        updateConfirmedTasks((list) => list?.map((row) => row.id === task.id ? reply.task : row) ?? list);
      }
      void load();
    } catch (failure) {
      if (!current()) return;
      setSkipError(failure instanceof ApiError && failure.status === 409
        ? t("assistant-routines.skip_conflict")
        : t("assistant-routines.skip_failed", { error: errorText(failure) }));
      void load();
    } finally {
      changingSkip.current = false;
      if (current()) setSkipBusy(false);
    }
  };
  const confirmAndRemove = async (task: Task) => {
    if (!(await askConfirm({
      title: t("assistant-routines.menu_delete"),
      message: t("assistant-routines.menu_delete_confirm"),
      confirmLabel: t("assistant-routines.menu_delete"),
      destructive: true,
    }))) return;
    await remove(task);
  };
  const rowItems = (task: Task): MenuItem[] => {
    const target = skipNextTarget(task);
    const out: MenuItem[] = [];
    for (const id of toolbarPlacement.routineRowMore) {
      if (id === SCHEDULES_RUN_ROUTINE) {
        out.push(
          // projected run-routine menu action
          { key: "run", label: t("assistant-routines.menu_run"), icon: "play", onSelect: () => void runNow(task) },
        );
      } else if (id === SCHEDULES_SKIP_NEXT && target) {
        out.push(
          // projected skip-next menu action
          {
            key: "skip-next",
            label: t(target.cancel ? "assistant-routines.menu_cancel_skip" : "assistant-routines.menu_skip_next"),
            detail: momentLabel(target.time, now),
            icon: target.cancel ? "undo" as const : "minus" as const,
            disabled: skipBusy,
            onSelect: () => void changeSkip(task, target),
          },
        );
      } else if (id === SCHEDULES_EDIT_ROUTINE) {
        out.push(
          // projected edit-routine menu action
          { key: "edit", label: t("assistant-routines.menu_edit"), icon: "pencil", onSelect: () => setEditing(task) },
        );
      } else if (id === SCHEDULES_DELETE_ROUTINE) {
        out.push(
          // projected delete-routine menu action
          { key: "delete", label: t("assistant-routines.menu_delete"), icon: "trash", danger: true, divider: out.length > 0, closes: true, confirm: t("assistant-routines.menu_delete_confirm"), onSelect: () => void remove(task) },
        );
      }
    }
    return out;
  };
  const openRowMenu = (task: Task) => (at: MenuAt) => {
    if (rowItems(task).length > 0) setRowMenu({ task, at });
  };

  const items: MenuItem[] = [
    ...SCENARIO_TEMPLATES.map((template) => ({
      key: template.key,
      label: t(`assistant-scenario-templates.${template.key}_title`),
      detail: t(`assistant-scenario-templates.${template.key}_menu_detail`),
      icon: template.key === "daily-digest" ? "sun" : template.key === "inbox-triage" ? "todo" : "read",
      onSelect: () => setScenario(template),
    })),
    ...TEMPLATES.map((tpl, index) => ({ key: tpl.key, label: tpl.title, icon: taskIcon(fromTemplate(tpl)), hint: tpl.repeat === "interval" ? t("assistant-routines.every_30_min") : undefined, divider: index === 0, onSelect: () => setEditing(fromTemplate(tpl)) })),
    // blank routine option inside the projected new-routine template menu
    { key: "blank", label: t("assistant-routines.blank"), icon: "pencil" as IconName, onSelect: () => setEditing(blankTask()) },
  ];

  const tags = [...new Set((tasks ?? []).flatMap((task) => task.tags ?? []))];
  const activeTag = tags.includes(tag) ? tag : "";
  const { repeating, oneOff } = splitTasks((tasks ?? []).filter((task) => !activeTag || task.tags?.includes(activeTag)));
  // each task's conversations (#2824): the sidebar folds them into "Automatic", here they are under their task
  const titles = useMemo(() => new Map((assistant?.conversations ?? []).map((c) => [c.session_id, c.title])), [assistant?.conversations]);
  // the user's own (the main one, one the hub says the user opened) are never a task's, even if a run went into them
  const mine = useMemo(() => {
    const own = new Set((assistant?.conversations ?? []).filter((c) => !isAutoConversation(c) && c.origin).map((c) => c.session_id));
    if (assistant?.main) own.add(assistant.main);
    return (sid: string) => own.has(sid);
  }, [assistant?.conversations, assistant?.main]);
  const pageTaskIds = useMemo(() => new Set((tasks ?? []).filter((row) => Boolean(row.page_id)).map((row) => row.id)), [tasks]);
  const chatRouteOf = useCallback((sid: string, mid?: string) => {
    const mgr = targetManager ?? origin.manager;
    const assistantMachine = assistant?.machine_id ?? getState().assistant?.machine_id;
    const nameMachine = Boolean((mid && mid !== assistantMachine) || otherManager(mgr));
    return conversationPage(sid, mid, mgr, undefined, nameMachine);
  }, [assistant?.machine_id, origin.manager, targetManager]);
  const chatsOf = (task: Task) => taskConversations(task, runs ?? [], 3, mine).map((c) => ({ ...c, title: titles.get(c.sid) }));
  const next = upcoming(tasks ?? []);
  const browserTZ = Intl.DateTimeFormat().resolvedOptions().timeZone;
  const quietRunsCount = useMemo(
    () => (runs ?? []).filter((r) => Boolean(r.quiet || r.owner_skipped)).length,
    [runs],
  );
  const displayedRuns = useMemo(() => {
    if (!runs) return null;
    if (!detachEnabled || showQuietRuns || !attentionPlacement.showToggleQuiet) return runs;
    return runs.filter((r) => !r.quiet && !r.owner_skipped);
  }, [attentionPlacement.showToggleQuiet, detachEnabled, runs, showQuietRuns]);
  const hasMoreRuns = (displayedRuns?.length ?? 0) > RUNS_SHOWN;
  const storeRoutinesSeenAt = assistant?.background_seen?.routines_seen_at;
  const effectiveRoutinesSeenAt = maxISO(notificationsSeenAt, storeRoutinesSeenAt);

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        {/* host-owned sidebar navigation toggle */}
        <IconButton icon="sidebar" label={t("assistant-routines.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        {rpgIcons && <rpgIcons.RpgRoleIcon role="courier" size={24} decorative />}
        <h1 className="min-w-0 flex-1 truncate text-[14px] font-semibold text-ink">{t("assistant-routines.title")}</h1>
        {/* host-owned page refresh control */}
        <IconButton icon="retry" label={t("assistant-routines.refresh")} onClick={() => { void load(); setWatchRefresh((n) => n + 1); }} />
        {newRoutineVis === "pinned" && (
          <span data-ui-placement={SCHEDULES_NEW_ROUTINE} className="inline-flex" onClick={menu.open}>
            {/* projected new-routine action */}
            <Button tone="primary" icon="plus">{t("assistant-routines.new")}</Button>
          </span>
        )}
        {newRoutineVis === "more" && (
          <>
            {/* overflow menu trigger for tucked schedules header actions */}
            <IconButton icon="more" label={t("assistant-routines.new")} active={Boolean(headerMoreMenu.anchor)} onClick={headerMoreMenu.open} />
            {headerMoreMenu.anchor && (
              /* overflow menu hosting tucked new-routine template actions */
              <Menu
                anchor={headerMoreMenu.anchor}
                onClose={headerMoreMenu.close}
                align="right"
                width={220}
                items={[
                  // overflow row for projected new-routine action
                  { key: "new-routine", label: t("assistant-routines.new"), icon: "plus", children: items, onSelect: () => {} },
                ]}
              />
            )}
          </>
        )}
        {newRoutineVis === "pinned" && menu.anchor && (
          /* template menu for projected new-routine action */
          <Menu anchor={menu.anchor} onClose={menu.close} items={items} align="right" header={t("assistant-routines.from_template")} width={220} />
        )}
      </header>

      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto flex max-w-[1120px] flex-col gap-6 px-4 py-6 sm:px-8 lg:flex-row lg:items-start">
          <div className="min-w-0 flex-1">
            {detachEnabled && (
              <Suspense fallback={null}>
                <RoutinesAttentionSection
                  notifications={notifications}
                  notificationsState={notificationsState}
                  notificationsFresh={notificationsGen >= runsGen}
                  unhandledRoutineCount={unhandledRoutineCount}
                  scheduleIncomplete={scheduleIncomplete}
                  handledRunIds={handledRunIds}
                  pageTaskIds={pageTaskIds}
                  tasksLoaded={tasks !== null}
                  runs={runs}
                  runsError={Boolean(runsError)}
                  routinesSeenAt={effectiveRoutinesSeenAt}
                  manager={targetManager ?? origin.manager}
                  authoritativeManager={targetManager ?? ""}
                  originOwner={origin.owner}
                  isCurrent={current}
                  readOptions={readOptions}
                  onSeen={(seen) => setNotificationsSeenAt((prev) => maxISO(prev, seen.routines_seen_at))}
                  onHandledRun={(rid) => {
                    knownHandledRunIdsRef.current.add(rid);
                    setHandledRunIds([...knownHandledRunIdsRef.current]);
                  }}
                  onChanged={() => void load()}
                />
              </Suspense>
            )}
            {tags.length > 0 && (
              <div role="group" aria-label={t("assistant-routines.filter_tags")} className="mb-4 flex flex-wrap gap-2">
                {["", ...tags].map((value) => (
                  <Chip key={value} on={activeTag === value} onClick={() => setTag(value)} title={value || undefined}>
                    {value || t("assistant-routines.all_tags")}
                  </Chip>
                ))}
              </div>
            )}
            {skipError && <div className="mb-4 flex items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card">
              <p role="alert" className="min-w-0 flex-1 break-words text-meta text-red">{skipError}</p>
              {/* dismisses the inline skip-next error banner */}
              <Button tone="quiet" onClick={() => setSkipError("")}>{t("ui-atoms.close")}</Button>
            </div>}
            {tasks === null && !error && (
              <div className="flex justify-center py-16">
                <Loading />
              </div>
            )}
            {error && (
              <Empty icon="info" title={t("assistant-routines.load_failed")}>
                {error}
              </Empty>
            )}
            {tasks !== null && tasks.length === 0 && (
              <Empty icon="clock" title={t("assistant-routines.empty_title")}>
                {t("assistant-routines.empty_body")}
              </Empty>
            )}
            {repeating.length > 0 && (
              <section className="mb-6">
                <SectionTitle>{t("assistant-routines.section_scheduled")}</SectionTitle>
                <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                  {repeating.map((task) => (
                    <TaskRow
                      key={task.id}
                      task={task}
                      launchers={launcherNames[task.execution?.machine_id ?? ""]}
                      now={now}
                      chats={chatsOf(task)}
                      chatRouteOf={chatRouteOf}
                      pinnedActions={toolbarPlacement.routineRowPinned}
                      hasMoreActions={rowItems(task).length > 0}
                      skipBusy={skipBusy}
                      onOpen={() => setEditing(task)}
                      onRun={() => void runNow(task)}
                      onSkip={(target) => void changeSkip(task, target)}
                      onEdit={() => setEditing(task)}
                      onDelete={() => void confirmAndRemove(task)}
                      onMenu={openRowMenu(task)}
                      onToggle={(on) => void toggle(task, on)}
                    />
                  ))}
                </div>
                <p className="mt-1.5 px-1 text-[11.5px] leading-relaxed text-ink-3">
                  {timezone && browserTZ && timezone !== browserTZ
                    ? t("assistant-routines.scheduled_footer_browser", { zone: timezone, browser: browserTZ })
                    : timezone
                      ? t("assistant-routines.scheduled_footer_zone", { zone: timezone })
                      : t("assistant-routines.scheduled_footer_local")}
                </p>
              </section>
            )}
            {oneOff.length > 0 && (
              <section className="mb-6">
                <SectionTitle>{t("assistant-routines.section_follow_ups")}</SectionTitle>
                <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                  {oneOff.map((task) => (
                    <TaskRow
                      key={task.id}
                      task={task}
                      launchers={launcherNames[task.execution?.machine_id ?? ""]}
                      now={now}
                      chats={chatsOf(task)}
                      chatRouteOf={chatRouteOf}
                      pinnedActions={toolbarPlacement.routineRowPinned}
                      hasMoreActions={rowItems(task).length > 0}
                      skipBusy={skipBusy}
                      onOpen={() => setEditing(task)}
                      onRun={() => void runNow(task)}
                      onSkip={(target) => void changeSkip(task, target)}
                      onEdit={() => setEditing(task)}
                      onDelete={() => void confirmAndRemove(task)}
                      onMenu={openRowMenu(task)}
                      onToggle={(on) => void toggle(task, on)}
                    />
                  ))}
                </div>
                <p className="mt-1.5 px-1 text-[11.5px] leading-relaxed text-ink-3">{noHover ? t("assistant-routines.follow_ups_footer") : t("assistant-routines.follow_ups_footer_pointer")}</p>
              </section>
            )}
            <ExternalWatchesSection
              viewKey={viewKey}
              cacheAllowed={cacheAllowed}
              originManager={origin.target ?? origin.manager}
              readOptions={readOptions}
              current={current}
              now={now}
              refreshSignal={watchRefresh}
            />
          </div>

          <aside className="w-full shrink-0 lg:sticky lg:top-6 lg:w-[340px]">
            {next.length > 0 && (
              <section className="mb-6">
                <SectionTitle>{t("assistant-routines.section_upcoming")}</SectionTitle>
                <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                  {next.map((u) => (
                    <div key={u.id} className="flex items-center gap-3 px-3.5 py-2.5">
                      <div className="w-[52px] shrink-0">
                        <div className="text-[15px] leading-tight font-semibold text-ink tabular-nums">{hm(u.at)}</div>
                        <div className="text-[11px] text-ink-3">{dayLabel(u.at, now)}</div>
                      </div>
                      <div className="min-w-0 flex-1">
                        <div className="flex items-center gap-1.5">
                          <Icon name={u.repeating ? "loop" : "bell"} size={12} stroke={2.2} className="shrink-0 text-accent-ink" />
                          <span className="truncate text-[13px] font-medium text-ink">{u.title}</span>
                        </div>
                        <div className="truncate text-[11.5px] text-ink-3">{u.detail} · {untilLabel(u.at, now)}</div>
                      </div>
                    </div>
                  ))}
                </div>
              </section>
            )}
            <section>
              <SectionTitle right={
                <span className="inline-flex items-center gap-2.5">
                  {runs && runs.length > 0 && <span className="text-submeta text-ink-3 tabular-nums">{t("assistant-routines.run_count", { count: runs.length })}</span>}
                  <a
                    data-routines-notifications-link
                    href={href({ name: "inbox", view: "history" })}
                    onClick={(e) => onLinkClick(e, { name: "inbox", view: "history" })}
                    className="inline-flex items-center gap-1 text-submeta font-medium text-ink-2 transition-colors hover:text-ink"
                  >
                    <span>{t("notifications.entry_link")}</span>
                    <Icon name="arrowRight" size={11} stroke={2.2} />
                  </a>
                </span>
              }>{t("assistant-routines.section_runs")}</SectionTitle>
              {runsError && (
                <div className="flex items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card">
                  <p role="alert" className="min-w-0 flex-1 text-[12.5px] break-words text-red">{t("assistant-routines.runs_load_failed", { error: runsError })}</p>
                  {/* retries failed routine run history load */}
                  <Button tone="secondary" icon="retry" onClick={() => void load()}>{t("settings-channels.retry")}</Button>
                </div>
              )}
              {runs === null && !runsError && (
                <div className="rounded-card bg-surface px-4 py-6 shadow-card">
                  <Loading />
                </div>
              )}
              {runs?.length === 0 && (
                <div className="rounded-card bg-surface px-4 py-6 text-center text-[12.5px] leading-relaxed text-ink-3 shadow-card">
                  {t("assistant-routines.runs_empty")}
                </div>
              )}
              {runs && runs.length > 0 && (
                <div className="flex flex-col gap-3">
                  {detachEnabled && quietRunsCount > 0 && attentionPlacement.showToggleQuiet && (
                    <div className="flex items-center justify-between gap-2 px-1">
                      <Button
                        tone="quiet"
                        size="sm"
                        data-ui-placement={SCHEDULES_ATTENTION_TOGGLE_QUIET}
                        onClick={toggleExpanded}
                        testId="routines-toggle-quiet-runs"
                      >
                        {showQuietRuns
                          ? t("assistant-routines.runs_hide_quiet", { count: quietRunsCount })
                          : t("assistant-routines.runs_show_quiet", { count: quietRunsCount })}
                      </Button>
                    </div>
                  )}
                  {displayedRuns && displayedRuns.length > 0 ? (
                    runDays(allRuns ? displayedRuns : displayedRuns.slice(0, RUNS_SHOWN), now).map((d) => (
                      <div key={d.day}>
                        <div className="mb-1 px-1 text-[11px] font-medium text-ink-3">{d.day}</div>
                        <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                          {d.runs.map((r) => (
                            <RunLine key={r.id} run={r} now={now} showTitle onOpen={openRunChat} />
                          ))}
                        </div>
                      </div>
                    ))
                  ) : (
                    <div className="rounded-card bg-surface px-4 py-4 text-center text-meta text-ink-3 shadow-card">
                      {t("assistant-routines.runs_only_quiet", { count: quietRunsCount })}
                    </div>
                  )}
                  {!allRuns && runs.length > RUNS_SHOWN && (
                    /* expands the truncated routine run history list */
                    hasMoreRuns && <Button tone="quiet" onClick={() => setAllRuns(true)}>{t("assistant-routines.show_all_runs", { count: displayedRuns?.length ?? runs.length })}</Button>
                  )}
                </div>
              )}
            </section>
          </aside>
        </div>
      </div>

      {rowMenu && (
        /* projected routine row overflow/context menu */
        <Menu anchor={rowMenu.at.anchor ?? null} point={rowMenu.at.point} onClose={() => setRowMenu(null)} items={rowItems(rowMenu.task)} />
      )}

      {scenario && <ScenarioTemplateDialog
        key={scenario.key}
        template={scenario}
        readOptions={readOptions}
        onClose={() => setScenario(null)}
        onReview={(task) => {
          setScenario(null);
          setEditing(task);
        }}
      />}

      {editing && (
        <TaskEditor
          key={editing.id || "new"}
          task={editing}
          sourceLaunchers={launcherNames[editing.execution?.machine_id ?? ""]}
          history={runs ?? undefined}
          latest={tasks?.find((row) => row.id === editing.id)}
          readOptions={readOptions}
          manager={origin.target}
          isCurrent={current}
          onClose={() => setEditing(null)}
          onSaved={saved}
          onDeleted={deleted}
        />
      )}
    </div>
  );
}

/** One task: its mark, title, rule in words, next and last run, what it runs with when not the default, a switch. */
type TaskChat = { sid: string; mid?: string; title?: string; at?: string };

function TaskRow({
  task, launchers, now, chats, chatRouteOf, pinnedActions, hasMoreActions, skipBusy,
  onOpen, onRun, onSkip, onEdit, onDelete, onMenu, onToggle,
}: {
  task: Task;
  launchers?: MachineLaunchers["launchers"];
  now: Date;
  chats: TaskChat[];
  chatRouteOf: (sid: string, mid?: string) => ReturnType<typeof conversationPage>;
  pinnedActions: readonly RoutineRowActionID[];
  hasMoreActions: boolean;
  skipBusy: boolean;
  onOpen: () => void;
  onRun: () => void;
  onSkip: (target: SkipNextTarget) => void;
  onEdit: () => void;
  onDelete: () => void;
  onMenu: (at: MenuAt) => void;
  onToggle: (on: boolean) => void;
}) {
  const providers = useProviderNames(useChosenManager() ?? "");
  const names = launchers ?? providers;
  const with_ = runsWith(task, names);
  const launcher = task.execution?.launcher || task.launcher;
  const launcherId = launcher ? providerIdNote(namedLauncher(launcher, names)) : "";
  const last = lastRunText(task, now);
  const next = nextText(task, now);
  const until = untilText(task, now);
  const skipTarget = skipNextTarget(task);
  const menu = contextMenuProps(onMenu);
  return (
    <div>
    <div className={cx("flex items-start gap-3 px-4 transition-colors hover:bg-hover focus-within:bg-hover", chats.length > 0 ? "pt-3 pb-1.5" : "py-3")}>
    <div
      role="button"
      tabIndex={0}
      onClick={onOpen}
      onContextMenu={menu.onContextMenu}
      onKeyDown={(e) => {
        menu.onKeyDown(e);
        if (e.defaultPrevented) return;
        if (e.key === "Enter" || e.key === " ") {
          e.preventDefault();
          onOpen();
        }
      }}
      aria-label={t("assistant-routines.row_label", { title: taskTitle(task), rule: ruleText(task), next })}
      className="flex min-w-0 flex-1 cursor-pointer items-start gap-3 focus-visible:outline-none"
    >
      <span className={cx("mt-0.5", !task.enabled && "opacity-60")}>
        <IconTile icon={taskIcon(task)} tone={with_?.danger ? "red" : task.enabled ? "accent" : "muted"} />
      </span>
      <div className={cx("min-w-0 flex-1", !task.enabled && "opacity-75")}>
        <div className="flex min-w-0 items-center gap-2">
          <span className="truncate text-[13.5px] font-medium text-ink">{taskTitle(task)}</span>
          {task.created_by === "assistant" && task.repeat !== "once" && <Pill tone="accent">{t("assistant-routines.created_by_persona")}</Pill>}
        </div>
        {(task.tags?.length ?? 0) > 0 && <div className="mt-1 flex flex-wrap gap-1">
          {(task.tags ?? []).map((tag) => <Pill key={tag} tone="accent" wrap className="max-w-full break-all">{tag}</Pill>)}
        </div>}
        <div className="mt-0.5 truncate text-[12px] text-ink-2">
          {ruleText(task)}
          {/* "Push when done" on the rule's line, not as a pill: two pills squeezed the title away on a phone */}
          {task.push === "asked" && ` · ${t("assistant-routines.push_asked")}`}
          {/* and the Inbox setting beside it, so the list shows which tasks land in the Inbox */}
          {task.inbox === "worthy" && ` · ${t("assistant-routines.inbox_worthy")}`}
          {task.inbox === "every" && ` · ${t("assistant-routines.inbox_every")}`}
        </div>
        {until ? <div className="mt-0.5 truncate text-[11.5px] text-ink-3 tabular-nums">{until}</div> : null}
        {next && <div className="mt-0.5 truncate text-[11.5px] text-ink-3 tabular-nums">{next}</div>}
        {with_ && (
          <div className={cx("mt-0.5 flex items-center gap-1 truncate text-[11.5px]", with_.danger ? "font-medium text-red" : "text-ink-3")}>
            <Icon name={with_.danger ? "info" : "gear"} size={11} className="shrink-0" />
            <span className="truncate" title={task.execution ? [with_.text, launcherId].filter(Boolean).join("\n") : launcherId || undefined}>{with_.text}</span>
          </div>
        )}
        {last && (
          <div className={cx("mt-0.5 flex items-center gap-1 text-[11.5px]", last.failed ? "text-red" : "text-ink-3")}>
            <Icon name={last.failed ? "x" : task.last_phase === "succeeded" ? "check" : "clock"} size={11} stroke={2.4} className="shrink-0" />
            <span className="truncate tabular-nums">{last.failed && task.last_error ? t("assistant-routines.last_failed", { text: last.text, error: task.last_error }) : last.text}</span>
          </div>
        )}
      </div>
    </div>
      {pinnedActions.length > 0 && (
        <span className="mt-0.5 flex shrink-0 items-center gap-0.5">
          {pinnedActions.map((actionId) => {
            if (actionId === SCHEDULES_RUN_ROUTINE) {
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected inline run-routine action */}
                  <IconButton icon="play" label={t("assistant-routines.menu_run")} onClick={onRun} />
                </span>
              );
            }
            if (actionId === SCHEDULES_SKIP_NEXT) {
              if (!skipTarget) return null;
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected inline skip-next action */}
                  <IconButton
                    icon={skipTarget.cancel ? "undo" : "minus"}
                    label={t(skipTarget.cancel ? "assistant-routines.menu_cancel_skip" : "assistant-routines.menu_skip_next")}
                    disabled={skipBusy}
                    onClick={() => onSkip(skipTarget)}
                  />
                </span>
              );
            }
            if (actionId === SCHEDULES_EDIT_ROUTINE) {
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected inline edit-routine action */}
                  <IconButton icon="pencil" label={t("assistant-routines.menu_edit")} onClick={onEdit} />
                </span>
              );
            }
            return (
              <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                {/* projected inline delete-routine action */}
                <IconButton icon="trash" label={t("assistant-routines.menu_delete")} onClick={onDelete} />
              </span>
            );
          })}
        </span>
      )}
      <span className="mt-1.5">
        <Switch checked={task.enabled} label={task.enabled ? t("assistant-routines.turn_off", { title: taskTitle(task) }) : t("assistant-routines.turn_on", { title: taskTitle(task) })} onChange={onToggle} />
      </span>
      {skipTarget && hasMoreActions && (
        /* overflow menu trigger for projected routine row actions */
        <IconButton icon="more" label={t("assistant-routines.menu_actions", { title: taskTitle(task) })}
          onClick={(event) => onMenu({ anchor: event.currentTarget })} />
      )}
    </div>
      {chats.length > 0 && (
        // its conversations (#2824), under the row (not inside its button): a tap opens one
        <div aria-label={t("assistant-routines.chats_label", { title: taskTitle(task) })} role="group" className="flex min-w-0 flex-wrap gap-1.5 pb-3 pl-[60px] pr-4">
          {chats.map((c, i) => {
            const at = parseTime(c.at);
            const label = at ? t("assistant-routines.chat_at", { when: dayLabel(at, now), time: hm(at) }) : t("assistant-routines.chat_n", { n: i + 1 });
            const dest = chatRouteOf(c.sid, c.mid);
            return (
              <a
                key={c.sid}
                href={href(dest)}
                onClick={(e) => onLinkClick(e, dest)}
                title={c.title || label}
                className="inline-flex h-6 max-w-full items-center gap-1 whitespace-nowrap rounded-full bg-inset px-2 text-[11.5px] text-ink-2 shadow-hairline transition-colors hover:bg-hover hover:text-ink"
              >
                <Icon name="chat" size={11} className="shrink-0" />
                <span className="truncate tabular-nums">{label}</span>
              </a>
            );
          })}
        </div>
      )}
    </div>
  );
}
