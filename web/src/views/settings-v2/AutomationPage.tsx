// Settings v2 polished Automation page (#23508):
// Organizes proactive runs (routines, watches, lazy AI twin), consolidated conversation/follow-up flow,
// task dispatch & trust rules, agent follow-up, flat supervision & orchestration, session triage,
// and consolidated session compaction & idle release.
import { Suspense, useCallback, useEffect, useId, useRef, useState, useSyncExternalStore, type FormEvent } from "react";
import { moduleById, moduleOn, useModuleStates } from "../../core/module-host";
import { moduleSwitchedOff } from "../../core/module-switch";
import { currentLanguage, t } from "../../i18n";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { ASSISTANT_PAGES_FEATURE } from "../../lib/extension-ui";
import { lazyPage } from "../../lib/lazy-page";
import { MANAGER_HEADER, useKnownDefault } from "../../lib/manager-choice";
import { navigate } from "../../lib/router";
import { momentLabel, upcoming, type Task } from "../../lib/routines";
import { integrationHref, settingsHref } from "../../lib/settings-href";
import { githubAuthSettingsHref } from "../../lib/delivery-verification";
import { useDeliveryGateAuthStatus } from "../../lib/useDeliveryGateAuthStatus";
import { refreshAssistant, useStore } from "../../lib/store";
import { useInboxSourcesShown } from "../../lib/subscriptions";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { useMedia } from "../../lib/viewport";
import { WORKSPACE_NAMING_VERSION } from "../../lib/workspace-naming";
import { SHEET_QUERY } from "../../ui/overlay";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { PageBoundary } from "../PageBoundary";
import { AgentAutoNaming, supportsAgentAutoNaming, type AgentAutoNamingState } from "../settings/AgentAutoNaming";
import type { AutoCompactProfile } from "../settings/AutoCompactSettings";
import { AutoFreshSegmentControl } from "../settings/AutoFreshSegmentControl";
import type { AutoFreshSegmentSettings, GitHubAuthStatus, TodosV2AttentionPrefs } from "../../lib/types";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { DeliveryGateAuthStatus } from "../../ui/DeliveryGateAuthStatus";
import { Group, Row, settingsFieldClass, SettingsHint, settingsInputClass, Switch } from "../settings/SettingsParts";
import { MainBackgroundDetachPreview } from "../settings/MainBackgroundDetachPreview";
import { TaskAttentionSettingsCard } from "../settings/TaskAttentionSettingsCard";
import { TaskTrust } from "../settings/TaskTrust";
import { TriageSettings } from "../settings/TriageSettings";
import { AutonomousConfirmDialog, OrchestrationPolicyRow, type OrchestrationPolicy } from "../settings/OrchestrationPolicyControl";
import { hasPromptSlim, PromptSlimRows, type PromptSlimInfo } from "../settings/PromptSlimSwitches";
import { resolveWorkspaceCleanupRetention, WorkspaceCleanupRetentionRow } from "../settings/WorkspaceCleanupRetention";
import { ParkWatchAutoApprove } from "../settings/ParkWatchAutoApprove";
import { WatchStallSettings } from "../settings/WatchStallSettings";
import { ReworkEscalationCard } from "../settings/ReworkEscalationCard";
import {
  projectUsageTaskOutcomesRow,
  SCHEDULES_USAGE_TASK_OUTCOMES,
} from "../assistant/schedules-automation-placements";
import {
  SupervisionDigestRows,
  supportsSupervisionDigest,
  type SupervisionDigestPatch,
  type SupervisionDigestState,
} from "../settings/SupervisionDigestRows";

const InboxTwinSettings = lazyPage(() => import("../settings/InboxTwinSettings").then((m) => m.InboxTwinSettings));
const WorkspaceNaming = lazyPage(() => import("../../ui/WorkspaceNaming").then((m) => m.WorkspaceNamingSettingsGroup));

interface AutomationProfile extends AgentAutoNamingState, AutoCompactProfile, TodosV2AttentionPrefs, SupervisionDigestState, PromptSlimInfo {
  manager?: string;
  main_tasks_quiet?: boolean;
  main_background_folded?: boolean;
  main_background_to_notifications?: boolean;
  interject_background?: boolean;
  recent_task_chats?: boolean;
  next_suggestions?: boolean;
  dashboards?: boolean;
  idle_auto_rotate?: boolean;
  idle_auto_rotate_minutes?: number;
  idle_auto_rotate_turns?: number;
  idle_auto_rotate_days?: number;
  auto_fresh_segment?: AutoFreshSegmentSettings;
  start_requested_tasks?: boolean;
  workspace_naming_version?: string;
  task_workspace_preference?: "prefer-existing" | "prefer-new";
  workspace_cleanup_retention?: string;
  tasks_kernel?: boolean;
  agent_tasks?: boolean;
  close_ended_terminals?: boolean;
  agent_cards_to_owner?: boolean;
  agent_card_supervision?: string;
  inbox_signals?: boolean;
  inbox_todo_forward?: boolean;
  idle_close_hours?: number;
  done_close_minutes?: number;
  archive_closed_days?: number;
  main_supervises_own_tasks?: boolean;
  auto_supervision_messages?: boolean;
  auto_supervision_mode?: string;
  supervision_triage?: boolean;
  stale_todo_enabled?: boolean;
  stale_todo_after_minutes?: number;
  stale_todo_brief_after_minutes?: number;
  stale_todo_owner_after_minutes?: number;
  delivery_gate?: string;
  github_auth_status?: GitHubAuthStatus;
  orchestration_policy?: string;
  /** "model_led_retired" when the hub moved the retired model_led tier to guided. */
  orchestration_policy_notice?: string;
  task_lessons?: boolean;
  wait_until?: boolean;
  accept_goal_landing_check?: boolean;
  accept_unlanded_followup_required?: boolean;
  handoff_requires_structure?: boolean;
  autopull_idle_directions?: boolean;
  supervision_batch_minutes?: number;
  claude_interactive?: boolean;
  cache_keepalive?: boolean;
  cache_keepalive_minutes?: number;
  cache_keepalive_max?: number;
  work_guide?: boolean;
  /** Task outcomes entry in usage details (#33451); absent from older hubs (row hidden). */
  usage_task_outcomes?: boolean;
}

const MAX_ARCHIVE_DAYS = 3650;
const MAX_IDLE_HOURS = 8760;
const MAX_DONE_MINUTES = 525600;
const DELIVERY_GATES = ["off", "merged", "live"] as const;
const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
const LEGACY_SUPERVISION_MODES = ["all", "off"] as const;
const CACHE_KEEPALIVE_DEFAULTS = { cache_keepalive: false, cache_keepalive_minutes: 55, cache_keepalive_max: 24 } as const;
const ROTATION_LIMITS = [
  { field: "idle_auto_rotate_minutes", max: 10080 },
  { field: "idle_auto_rotate_turns", max: 10000 },
  { field: "idle_auto_rotate_days", max: 365 },
] as const;
type RotationField = "idle_auto_rotate" | (typeof ROTATION_LIMITS)[number]["field"];

// Compaction bounds match assistant/{profile,profile_write,idle_compact_settings,main_compact_window}.go.
const IDLE_MINUTES = { min: 1, max: 1_440 };
const IDLE_TOKENS = { min: 10_000, max: 10_000_000 };
const COMPACT_NUMBERS = {
  main_compact_window: { defaultValue: 400_000, min: 100_000, max: 10_000_000, range: "range_main" },
  idle_auto_compact_minutes: { defaultValue: 30, ...IDLE_MINUTES, range: "range_minutes" },
  idle_auto_compact_tokens: { defaultValue: 300_000, ...IDLE_TOKENS, range: "range_tokens" },
  agy_idle_auto_compact_minutes: { defaultValue: 10, ...IDLE_MINUTES, range: "range_minutes" },
  agy_idle_auto_compact_tokens: { defaultValue: 200_000, ...IDLE_TOKENS, range: "range_tokens" },
  idle_release_minutes: { defaultValue: 20, min: 5, max: 55, range: "range_minutes" },
} as const;
type CompactNumberField = keyof typeof COMPACT_NUMBERS;
const COMPACT_NUMBER_FIELDS = Object.keys(COMPACT_NUMBERS) as CompactNumberField[];
const COMPACT_IDLE_FIELDS = {
  idle_auto_compact: { minutes: "idle_auto_compact_minutes", tokens: "idle_auto_compact_tokens" },
  agy_idle_auto_compact: { minutes: "agy_idle_auto_compact_minutes", tokens: "agy_idle_auto_compact_tokens" },
} as const;
type CompactToggleField = keyof typeof COMPACT_IDLE_FIELDS;
const COMPACT_TOGGLE_FIELDS = Object.keys(COMPACT_IDLE_FIELDS) as CompactToggleField[];

function supervisionModeOf(info: Pick<AutomationProfile, "auto_supervision_mode" | "auto_supervision_messages"> | null | undefined): string | undefined {
  if (typeof info?.auto_supervision_mode === "string") return info.auto_supervision_mode;
  if (typeof info?.auto_supervision_messages === "boolean") return info.auto_supervision_messages ? "all" : "off";
  return undefined;
}

export interface AutomationPageProps {
  manager?: string;
  onTriageModel: () => void;
  onOpenAdmission?: () => void;
}

export function AutomationPage({ manager, onTriageModel, onOpenAdmission }: AutomationPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <AutomationPageInner
          key={JSON.stringify([target, owner])}
          manager={target}
          owner={owner}
          onTriageModel={onTriageModel}
          onOpenAdmission={onOpenAdmission}
        />
      )}
    </ConfigurationManager>
  );
}

function AutomationPageInner({
  manager,
  owner,
  onTriageModel,
  onOpenAdmission,
}: {
  manager: string;
  owner: string;
  onTriageModel: () => void;
  onOpenAdmission?: () => void;
}) {
  useModuleStates();
  const defaultId = useKnownDefault();
  const hasInboxSources = useInboxSourcesShown() === true;
  const pagesAnnounced = useStore((s) => s.features.includes(ASSISTANT_PAGES_FEATURE));
  const machines = useStore((s) => s.machines);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const publicPlacements = usePublicUIPlacements();
  const phoneLayout = useMedia(SHEET_QUERY);
  const automationPlacements = projectUsageTaskOutcomesRow(publicPlacements, phoneLayout ? "compact" : "regular");

  const [info, setInfo] = useState<AutomationProfile | null>(null);
  const [error, setError] = useState("");
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [busyField, setBusyField] = useState<string | null>(null);
  const [reload, setReload] = useState(0);
  const [inboxTwinEnabled, setInboxTwinEnabled] = useState<boolean>();
  const inboxSignalsHintId = useId();
  const triageHintId = useId();

  const scopedApi: typeof api = useCallback(
    (path, init) => api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } }),
    [manager],
  );
  const githubAuthStatus = useDeliveryGateAuthStatus(manager, info, scopedApi);

  useEffect(() => {
    const controller = new AbortController();
    setError("");
    scopedApi<AutomationProfile>("/assistant", { signal: controller.signal }).then(
      (r) => { if (!controller.signal.aborted) setInfo(r); },
      (e) => { if (!controller.signal.aborted) setError(errorText(e)); },
    );
    scopedApi<{ tasks: Task[] }>("/assistant/tasks", { signal: controller.signal }).then(
      (r) => { if (!controller.signal.aborted) setTasks(r.tasks ?? []); },
      () => { if (!controller.signal.aborted) setTasks([]); },
    );
    return () => controller.abort();
  }, [scopedApi, reload]);

  const patchOptimistic = useCallback(
    async (
      field: string,
      body: Partial<AutomationProfile>,
      opts?: { refresh?: boolean; confirmKey?: keyof AutomationProfile; unconfirmedKey?: string },
    ) => {
      if (busyField) return;
      const before = info;
      setBusyField(field);
      setInfo((cur) => (cur ? { ...cur, ...body } : cur));
      try {
        const r = await scopedApi<AutomationProfile>("/assistant", { method: "PUT", json: body });
        if (opts?.confirmKey) {
          const expected = body[opts.confirmKey];
          if ((r.manager && r.manager !== manager) || r[opts.confirmKey] !== expected) {
            throw new Error(t(opts.unconfirmedKey ?? "settings-assistantsettings.save_failed", { error: "" }));
          }
        }
        setInfo((cur) => (cur ? { ...cur, ...r } : r));
        if (opts?.refresh) void Promise.resolve(refreshAssistant()).catch(() => {});
      } catch (e) {
        setInfo(before);
        toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      } finally {
        setBusyField(null);
      }
    },
    [busyField, info, manager, scopedApi],
  );

  const patchConfirmed = useCallback(
    async (
      field: string,
      body: Record<string, unknown>,
      isConfirmed: (r: AutomationProfile) => boolean,
      unconfirmedKey: string,
      opts?: { refresh?: boolean },
    ) => {
      if (busyField) return;
      setBusyField(field);
      try {
        const r = await scopedApi<AutomationProfile>("/assistant", { method: "PUT", json: body });
        if (r.manager !== manager || !isConfirmed(r)) throw new Error(t(unconfirmedKey));
        setInfo((cur) => (cur ? { ...cur, ...r } : r));
        if (opts?.refresh) void Promise.resolve(refreshAssistant()).catch(() => {});
      } catch (e) {
        toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      } finally {
        setBusyField(null);
      }
    },
    [busyField, manager, scopedApi],
  );

  const saveRotation = async (field: RotationField, value: boolean | number) => {
    const before = info?.[field];
    if (busyField || info?.manager !== manager || before === undefined || before === value) return;
    await patchOptimistic(field, { [field]: value }, {
      confirmKey: field,
      unconfirmedKey: "settings-assistantsettings.idle_auto_rotate_unconfirmed",
    });
  };

  const saveAutoCompact = async (patch: AutoCompactProfile) => {
    const saved = await scopedApi<AutomationProfile>("/assistant", { method: "PUT", json: patch });
    if (saved.manager !== manager) throw new Error(t("settings-autocompact.wrong_assistant"));
    const fields = Object.keys(patch) as (keyof AutoCompactProfile)[];
    const confirmed = Object.fromEntries(fields.map((f) => [f, saved[f]]));
    setInfo((cur) => (cur ? { ...cur, ...confirmed } : cur));
    return saved;
  };

  const saveWorkspaceCleanupRetention = async (value: string) => {
    if (readOnly || busyField || !info) return;
    if (value === resolveWorkspaceCleanupRetention(info.workspace_cleanup_retention)) return;
    const previous = info.workspace_cleanup_retention;
    setBusyField("workspace_cleanup_retention");
    setInfo((cur) => (cur ? { ...cur, workspace_cleanup_retention: value } : cur));
    try {
      const r = await scopedApi<AutomationProfile>("/assistant", {
        method: "PUT",
        json: { workspace_cleanup_retention: value },
      });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r.workspace_cleanup_retention !== value) {
        throw new Error(t("settings-assistantsettings.workspace_cleanup_retention_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, workspace_cleanup_retention: r.workspace_cleanup_retention } : cur));
    } catch (e) {
      if (!mountedRef.current) return;
      setInfo((cur) => (cur ? { ...cur, workspace_cleanup_retention: previous } : cur));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (mountedRef.current) setBusyField(null);
    }
  };

  const saveDigest = async (patch: SupervisionDigestPatch) => {
    if (readOnly || busyField || !info) return;
    const previous = info;
    setBusyField("supervision_digest");
    setInfo((cur) => (cur ? { ...cur, ...patch } : cur));
    try {
      const r = await scopedApi<AutomationProfile>("/assistant", { method: "PUT", json: patch });
      if (!mountedRef.current) return;
      if (r.manager !== manager || Object.entries(patch).some(([key, value]) => r[key as keyof AutomationProfile] !== value)) {
        throw new Error(t("settings-assistantsettings.supervision_digest_unconfirmed"));
      }
      setInfo((cur) => (cur ? { ...cur, ...r } : r));
    } catch (e) {
      if (!mountedRef.current) return;
      setInfo(previous);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (mountedRef.current) setBusyField(null);
    }
  };

  const [autonomousConfirmOpen, setAutonomousConfirmOpen] = useState(false);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  const chooseOrchestrationPolicy = async (policy: OrchestrationPolicy) => {
    if (busyField || policy === info?.orchestration_policy) return;
    if (policy === "autonomous") {
      setAutonomousConfirmOpen(true);
      return;
    }
    await patchConfirmed(
      "orchestration_policy",
      { orchestration_policy: policy },
      (r) => r.orchestration_policy === policy,
      "settings-assistantsettings.orchestration_policy_unconfirmed",
    );
  };

  const confirmAutonomousPolicy = async () => {
    if (busyField) return;
    await patchConfirmed(
      "orchestration_policy",
      { orchestration_policy: "autonomous", confirm_autonomous: true },
      (r) => r.orchestration_policy === "autonomous",
      "settings-assistantsettings.orchestration_policy_unconfirmed",
    );
    if (mountedRef.current) setAutonomousConfirmOpen(false);
  };

  const onCount = tasks?.filter((tk) => tk.enabled).length ?? 0;
  const next = tasks ? upcoming(tasks, 1)[0] : undefined;
  const inboxForwardHref = `${integrationHref({ kind: "data-flow", tab: "rules" }, manager)}#inbox-todo-forward`;
  const openTaskWorkspace = () => navigate(integrationHref({ kind: "builtin_module", id: "task-workspace" }, manager));

  const hasAgentRouting = typeof info?.agent_card_supervision === "string" || typeof info?.agent_cards_to_owner === "boolean";
  const supervisionMode = supervisionModeOf(info);
  const routineMessagesOff = supervisionMode !== undefined && supervisionMode !== "all";
  const supervisionChoices: readonly string[] = typeof info?.auto_supervision_mode === "string"
    ? SUPERVISION_MODES
    : LEGACY_SUPERVISION_MODES;

  const cacheKeepaliveCustomized = info?.cache_keepalive === true
    || (typeof info?.cache_keepalive_minutes === "number" && info.cache_keepalive_minutes !== CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes)
    || (typeof info?.cache_keepalive_max === "number" && info.cache_keepalive_max !== CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max);
  const workGuideCustomized = info?.work_guide === false;

  const hasAgentFollowUp = Boolean(
    info && (
      supportsAgentAutoNaming(info)
      || typeof info.agent_tasks === "boolean"
      || typeof info.close_ended_terminals === "boolean"
      || hasAgentRouting
      || typeof info.inbox_signals === "boolean"
      || typeof info.inbox_todo_forward === "boolean"
      || typeof info.idle_close_hours === "number"
      || typeof info.done_close_minutes === "number"
      || typeof info.archive_closed_days === "number"
    ),
  );

  const hasSupervision = Boolean(
    info && (
      typeof info.main_supervises_own_tasks === "boolean"
      || supervisionMode !== undefined
      || typeof info.supervision_triage === "boolean"
      || supportsSupervisionDigest(info)
      || typeof info.stale_todo_enabled === "boolean"
      || typeof info.delivery_gate === "string"
      || typeof info.orchestration_policy === "string"
      || hasPromptSlim(info)
      || typeof info.claude_interactive === "boolean"
      || cacheKeepaliveCustomized
      || workGuideCustomized
    ),
  );

  const readOnly = !info || info.manager !== manager;
  const inboxSignalsNeedTwin = inboxTwinEnabled === false;

  return (
    <>
      {error && (
        <div className="mb-4 flex items-center gap-3 rounded-card bg-surface px-4 py-3 shadow-card">
          <p role="alert" className="min-w-0 flex-1 break-words text-meta text-red">{error}</p>
          <Button tone="secondary" icon="retry" onClick={() => setReload((n) => n + 1)}>
            {t("settings-assistantsettings.retry")}
          </Button>
        </div>
      )}

      {/* 1. On its own: scheduled runs, watches, and lazy AI twin consolidated into one card */}
      <Group title={t("settings-assistantsettings.proactive_title")} anchor="proactive">
        <Row
          anchor="routines"
          label={t("settings-assistantsettings.routines")}
          hint={
            tasks === null
              ? undefined
              : next
                ? t("settings-assistantsettings.next_task", { when: momentLabel(next.at, new Date()), title: next.title })
                : t("settings-assistantsettings.nothing_scheduled")
          }
          onClick={() => navigate({ name: "routines" })}
        >
          {tasks !== null && (
            <span>
              {onCount === 0
                ? t("settings-assistantsettings.routines_off")
                : t("settings-assistantsettings.routines_on", { count: onCount })}
            </span>
          )}
        </Row>
        <Row
          anchor="watches"
          label={t("assistant-watches.title")}
          hint={t("assistant-watches.settings_hint")}
          onClick={() => navigate("/routines#watches")}
        />
        <PageBoundary page="inbox-twin">
          <Suspense fallback={<div className="px-4 py-3"><Loading /></div>}>
            <InboxTwinSettings manager={manager} bare onEnabledChange={setInboxTwinEnabled} />
          </Suspense>
        </PageBoundary>
      </Group>

      <ParkWatchAutoApprove manager={manager} profile={info} onSaved={(saved) => setInfo((current) => current ? { ...current, ...saved } : current)} />
      <WatchStallSettings manager={manager} profile={info} onSaved={(saved) => setInfo((current) => current ? { ...current, ...saved } : current)} />

      {/* 2. Conversation & follow-up flow: consolidates legacy single-switch cards & footers */}
      {!info && !error ? (
        <Group title={t("settings-v2.section_conversation_flow")} anchor="quiet-tasks">
          <div className="px-4 py-3"><Loading /></div>
        </Group>
      ) : info && (
        <Group title={t("settings-v2.section_conversation_flow")} anchor="conversation-flow">
          <Row
            anchor="quiet-tasks"
            label={t("settings-assistantsettings.quiet_tasks")}
            hint={t("settings-assistantsettings.notifications_footer")}
            wrapHint
          >
            <Switch
              on={info.main_tasks_quiet ?? true}
              disabled={busyField === "main_tasks_quiet"}
              onChange={(on) => void patchOptimistic("main_tasks_quiet", { main_tasks_quiet: on })}
              label={t("settings-assistantsettings.quiet_tasks")}
            />
          </Row>
          <Row
            anchor="background-folded"
            label={t("settings-assistantsettings.background_folded")}
            hint={t("settings-assistantsettings.background_folded_footer")}
            wrapHint
            wrapLabel
          >
            <Switch
              on={info.main_background_folded ?? true}
              disabled={busyField === "main_background_folded"}
              onChange={(on) => void patchOptimistic("main_background_folded", { main_background_folded: on }, { refresh: true })}
              label={t("settings-assistantsettings.background_folded")}
            />
          </Row>
          {typeof info.main_background_to_notifications === "boolean" && (
            <div>
              <Row
                anchor="main-background-to-notifications"
                label={t("settings-assistantsettings.main_background_to_notifications")}
                hint={t("settings-assistantsettings.main_background_to_notifications_footer")}
                wrapHint
                wrapLabel
              >
                <Switch
                  on={info.main_background_to_notifications}
                  disabled={readOnlySession || readOnly || busyField === "main_background_to_notifications"}
                  onChange={(on) => {
                    if (readOnlySession || readOnly) return;
                    void patchConfirmed(
                      "main_background_to_notifications",
                      { main_background_to_notifications: on },
                      (r) => r.main_background_to_notifications === on,
                      "settings-assistantsettings.main_background_to_notifications_unconfirmed",
                      { refresh: true },
                    );
                  }}
                  label={t("settings-assistantsettings.main_background_to_notifications")}
                />
              </Row>
              <div className="px-4 pb-3 pt-0.5">
                <MainBackgroundDetachPreview enabled={info.main_background_to_notifications} />
              </div>
            </div>
          )}
          {/* Unified follow-up delivery mode across Assistant and Agents (#32511): false = Queue (default), true = Steer. */}
          {typeof info.interject_background === "boolean" && (
            <Row
              anchor="follow-up-behavior"
              label={t("settings-assistantsettings.follow_up_behavior")}
              hint={t("settings-assistantsettings.follow_up_behavior_footer")}
              wrapHint
              stackOnNarrow
            >
              <select
                aria-label={t("settings-assistantsettings.follow_up_behavior")}
                value={info.interject_background ? "immediate" : "queue"}
                disabled={busyField === "interject_background"}
                className={cx(settingsFieldClass, "w-full sm:w-auto")}
                onChange={(e) => {
                  const nextVal = e.target.value === "immediate";
                  if (nextVal !== info.interject_background) {
                    void patchOptimistic("interject_background", { interject_background: nextVal }, {
                      refresh: true,
                      confirmKey: "interject_background",
                      unconfirmedKey: "settings-assistantsettings.follow_up_behavior_unconfirmed",
                    });
                  }
                }}
              >
                <option value="queue">{t("settings-assistantsettings.follow_up_behavior_queue")}</option>
                <option value="immediate">{t("settings-assistantsettings.follow_up_behavior_immediate")}</option>
              </select>
            </Row>
          )}
          {typeof info.recent_task_chats === "boolean" && (
            <Row
              anchor="recent-task-chats"
              label={t("settings-assistantsettings.recent_task_chats")}
              hint={t("settings-assistantsettings.recent_task_chats_footer")}
              wrapHint
            >
              <Switch
                on={info.recent_task_chats}
                disabled={busyField === "recent_task_chats"}
                onChange={(on) => void patchOptimistic("recent_task_chats", { recent_task_chats: on }, { refresh: true })}
                label={t("settings-assistantsettings.recent_task_chats")}
              />
            </Row>
          )}
          {typeof info.next_suggestions === "boolean" && (
            <Row
              anchor="next-suggestions"
              label={t("settings-assistantsettings.next_suggestions")}
              hint={t("settings-assistantsettings.next_suggestions_footer")}
              wrapHint
            >
              <Switch
                on={info.next_suggestions}
                disabled={busyField === "next_suggestions"}
                onChange={(on) => void patchOptimistic("next_suggestions", { next_suggestions: on })}
                label={t("settings-assistantsettings.next_suggestions")}
              />
            </Row>
          )}
          {pagesAnnounced && manager === defaultId && (
            <Row
              anchor="dashboards"
              label={t("settings-assistantsettings.dashboards")}
              hint={t("settings-assistantsettings.dashboards_footer")}
              wrapHint
            >
              <Switch
                on={info.dashboards === true}
                disabled={busyField === "dashboards"}
                onChange={(on) => void patchOptimistic("dashboards", { dashboards: on })}
                label={t("settings-assistantsettings.dashboards")}
              />
            </Row>
          )}
          {typeof info.idle_auto_rotate === "boolean" && (
            <>
              <Row
                anchor="main-auto-rotate"
                label={t("settings-assistantsettings.idle_auto_rotate")}
                hint={`${t("settings-assistantsettings.idle_auto_rotate_hint")} ${t("settings-assistantsettings.idle_auto_rotate_clear")}`}
                wrapHint
              >
                <Switch
                  on={info.idle_auto_rotate}
                  disabled={busyField === "idle_auto_rotate" || readOnly}
                  onChange={(on) => void saveRotation("idle_auto_rotate", on)}
                  label={t("settings-assistantsettings.idle_auto_rotate")}
                />
              </Row>
              {info.idle_auto_rotate && ROTATION_LIMITS.map(({ field, max }) => {
                const value = info[field];
                if (typeof value !== "number") return null;
                const label = t(`settings-assistantsettings.${field}`);
                return (
                  <Row key={field} label={label} hint={t(`settings-assistantsettings.${field}_hint`)} wrapHint>
                    <IntegerField
                      value={value}
                      min={1}
                      max={max}
                      label={label}
                      largeTarget
                      disabled={busyField === field || readOnly}
                      onCommit={(v) => void saveRotation(field, v)}
                    />
                  </Row>
                );
              })}
            </>
          )}
          {info.auto_fresh_segment && (
            <AutoFreshSegmentControl key={manager} manager={manager} value={info.auto_fresh_segment} disabled={readOnlySession || readOnly}
              onSaved={(setting) => setInfo((current) => current && { ...current, auto_fresh_segment: setting })} />
          )}
        </Group>
      )}

      {/* 3. Task dispatch & auto-start trust rules */}
      {info && (
        <Group anchor="dispatch-tasks" title={t("settings-assistantsettings.start_title")}>
          <Row
            anchor="start-requested"
            label={t("settings-assistantsettings.start_requested")}
            hint={t("settings-assistantsettings.start_footer")}
            wrapHint
          >
            <Switch
              on={info.start_requested_tasks ?? true}
              disabled={busyField === "start_requested_tasks"}
              onChange={(on) => void patchOptimistic("start_requested_tasks", { start_requested_tasks: on })}
              label={t("settings-assistantsettings.start_requested")}
            />
          </Row>
          <Row
            anchor="workspace-preference"
            label={t("settings-assistantsettings.workspace_preference")}
            hint={t("settings-assistantsettings.workspace_hint")}
            wrapHint
            stackOnNarrow
          >
            <select
              aria-label={t("settings-assistantsettings.workspace_preference")}
              value={info.task_workspace_preference ?? "prefer-existing"}
              disabled={readOnly || busyField === "task_workspace_preference"}
              className={cx(settingsFieldClass, "w-full sm:w-auto")}
              onChange={(e) => {
                const val = e.target.value as "prefer-existing" | "prefer-new";
                void patchConfirmed(
                  "task_workspace_preference",
                  { task_workspace_preference: val },
                  (r) => r.task_workspace_preference === val,
                  "settings-assistantsettings.workspace_unconfirmed",
                );
              }}
            >
              <option value="prefer-existing">{t("settings-assistantsettings.workspace_prefer_existing")}</option>
              <option value="prefer-new">{t("settings-assistantsettings.workspace_prefer_new")}</option>
            </select>
          </Row>
          <WorkspaceCleanupRetentionRow
            value={info.workspace_cleanup_retention}
            disabled={readOnly || busyField === "workspace_cleanup_retention"}
            onChange={(val) => void saveWorkspaceCleanupRetention(val)}
          />
          <TaskTrust manager={manager} machineName={(id) => machines.find((m) => m.id === id)?.name || id} />
          {onOpenAdmission && (
            <Row
              icon="shield"
              anchor="admission-gate"
              label={t("settings-admission.title")}
              hint={t("settings-admission.entry_hint")}
              wrapHint
              onClick={onOpenAdmission}
            />
          )}
          {moduleById("task-workspace") && !moduleSwitchedOff("task-workspace") && (
            info.tasks_kernel === true && moduleOn("task-workspace", undefined, manager) ? (
              <Row
                anchor="task-workspace-moved"
                label={t("settings-assistantsettings.task_workspace_moved_label")}
                hint={t("settings-assistantsettings.task_workspace_moved_hint")}
                wrapHint
                onClick={openTaskWorkspace}
              />
            ) : typeof info.tasks_kernel === "boolean" && !readOnly ? (
              <Row
                anchor="task-workspace-enable"
                label={t("settings-assistantsettings.task_workspace_enable_label")}
                hint={t("settings-assistantsettings.task_workspace_enable_hint")}
                wrapHint
                onClick={openTaskWorkspace}
              />
            ) : null
          )}
        </Group>
      )}

      {info && info.manager === manager && info.workspace_naming_version === WORKSPACE_NAMING_VERSION && (
        <PageBoundary page="workspace-naming">
          <Suspense
            fallback={(
              <Group anchor="workspace-naming" title={t("workspace-naming.title")}>
                <div className="px-4 py-3"><Loading /></div>
              </Group>
            )}
          >
            <WorkspaceNaming
              manager={manager}
              owner={owner}
              version={info.workspace_naming_version}
              title={t("workspace-naming.title")}
              anchor="workspace-naming"
            />
          </Suspense>
        </PageBoundary>
      )}

      {info && (
        <TaskAttentionSettingsCard
          manager={manager}
          initialSettings={info}
          onPrefsSaved={(patch) => setInfo((cur) => (cur ? { ...cur, ...patch } : cur))}
        />
      )}

      {/* 4. Agent follow-up & lifecycle */}
      {hasAgentFollowUp && info && (
        <Group anchor="agents" title={t("settings-assistantsettings.agents_title")}>
          {supportsAgentAutoNaming(info) && (
            <AgentAutoNaming
              info={info}
              manager={manager}
              owner={owner}
              onSaved={(p) => setInfo((cur) => (cur ? { ...cur, ...p } : cur))}
            />
          )}
          {typeof info.agent_tasks === "boolean" && (
            <Row
              label={t("settings-assistantsettings.agent_tasks")}
              hint={t("settings-assistantsettings.agent_tasks_hint")}
              wrapHint
            >
              <Switch
                on={info.agent_tasks}
                disabled={busyField === "agent_tasks"}
                onChange={(on) => void patchOptimistic("agent_tasks", { agent_tasks: on })}
                label={t("settings-assistantsettings.agent_tasks")}
              />
            </Row>
          )}
          {typeof info.wait_until === "boolean" && (
            <Row
              anchor="wait-until"
              label={t("settings-assistantsettings.wait_until")}
              hint={t("settings-assistantsettings.wait_until_hint")}
              wrapHint
            >
              <Switch
                on={info.wait_until}
                disabled={readOnly || busyField === "wait_until"}
                onChange={(on) => void patchOptimistic("wait_until", { wait_until: on }, { confirmKey: "wait_until" })}
                label={t("settings-assistantsettings.wait_until")}
              />
            </Row>
          )}
          {typeof info.close_ended_terminals === "boolean" && (
            <Row
              label={t("settings-assistantsettings.close_ended_terminals")}
              hint={t("settings-assistantsettings.close_ended_terminals_hint")}
              wrapHint
            >
              <Switch
                on={info.close_ended_terminals}
                disabled={busyField === "close_ended_terminals"}
                onChange={(on) => void patchOptimistic("close_ended_terminals", { close_ended_terminals: on })}
                label={t("settings-assistantsettings.close_ended_terminals")}
              />
            </Row>
          )}
          {hasAgentRouting && (
            <Row
              anchor="agent-card-supervision"
              label={t("settings-agent-approval-routing.title")}
              hint={t("settings-agent-approval-routing.open_permissions")}
              wrapHint
              wrapLabel
              onClick={() => navigate(settingsHref("safety", null, false, manager) + "#agent-approval-routing")}
            />
          )}
          {typeof info.inbox_signals === "boolean" && (
            <Row
              label={t("settings-assistantsettings.inbox_signals")}
              hint={t(inboxSignalsNeedTwin ? "settings-assistantsettings.inbox_signals_inactive_hint" : "settings-assistantsettings.inbox_signals_hint")}
              hintId={inboxSignalsHintId}
              muted={inboxSignalsNeedTwin}
              wrapHint
              wrapLabel
            >
              <Switch
                on={info.inbox_signals}
                disabled={busyField === "inbox_signals"}
                className={inboxSignalsNeedTwin ? "opacity-60" : undefined}
                describedBy={inboxSignalsHintId}
                onChange={(on) => void patchOptimistic("inbox_signals", { inbox_signals: on })}
                label={t("settings-assistantsettings.inbox_signals")}
              />
            </Row>
          )}
          {typeof info.inbox_todo_forward === "boolean" && (
            hasInboxSources ? (
              <Row
                anchor="inbox-todo-forward"
                label={t("settings-assistantsettings.inbox_todo_forward")}
                hint={t("settings-assistantsettings.inbox_todo_forward_moved_hint")}
                wrapHint
                onClick={() => navigate(inboxForwardHref)}
              >
                <span>
                  {t(info.inbox_todo_forward ? "settings-assistantsettings.inbox_todo_forward_on" : "settings-assistantsettings.inbox_todo_forward_off")}
                </span>
              </Row>
            ) : (
              <Row
                anchor="inbox-todo-forward"
                label={t("settings-assistantsettings.inbox_todo_forward")}
                hint={t("settings-assistantsettings.inbox_todo_forward_hint")}
                wrapHint
              >
                <Switch
                  on={info.inbox_todo_forward}
                  disabled={busyField === "inbox_todo_forward"}
                  onChange={(on) => void patchOptimistic("inbox_todo_forward", { inbox_todo_forward: on })}
                  label={t("settings-assistantsettings.inbox_todo_forward")}
                />
              </Row>
            )
          )}
          {typeof info.idle_close_hours === "number" && (
            <Row
              label={t("settings-assistantsettings.idle_close")}
              hint={t("settings-assistantsettings.idle_close_hint")}
              wrapHint
            >
              <IntegerField
                value={info.idle_close_hours}
                max={MAX_IDLE_HOURS}
                label={t("settings-assistantsettings.idle_close")}
                disabled={busyField === "idle_close_hours"}
                onCommit={(hours) => void patchOptimistic("idle_close_hours", { idle_close_hours: hours })}
              />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.idle_close_unit")}</span>
            </Row>
          )}
          {typeof info.done_close_minutes === "number" && (
            <Row
              label={t("settings-assistantsettings.done_close")}
              hint={t("settings-assistantsettings.done_close_hint")}
              wrapHint
            >
              <IntegerField
                value={info.done_close_minutes}
                max={MAX_DONE_MINUTES}
                label={t("settings-assistantsettings.done_close")}
                disabled={busyField === "done_close_minutes"}
                onCommit={(minutes) => void patchOptimistic("done_close_minutes", { done_close_minutes: minutes })}
              />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.done_close_unit")}</span>
            </Row>
          )}
          {typeof info.archive_closed_days === "number" && (
            <Row
              label={t("settings-assistantsettings.archive_closed")}
              hint={t("settings-assistantsettings.archive_closed_hint")}
              wrapHint
            >
              <IntegerField
                value={info.archive_closed_days}
                max={MAX_ARCHIVE_DAYS}
                label={t("settings-assistantsettings.archive_closed")}
                disabled={busyField === "archive_closed_days"}
                onCommit={(days) => void patchOptimistic("archive_closed_days", { archive_closed_days: days })}
              />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.archive_closed_unit")}</span>
            </Row>
          )}
        </Group>
      )}

      {/* 5. Flat supervision & orchestration (no nested Advanced Disclosure wrapper) */}
      {hasSupervision && info && (
        <Group anchor="advanced-automation" title={t("settings-v2.section_supervision")}>
          {typeof info.main_supervises_own_tasks === "boolean" && (
            <Row
              anchor="main-supervises"
              label={t("settings-assistantsettings.main_supervises")}
              hint={t("settings-assistantsettings.main_supervises_hint")}
              wrapHint
            >
              <Switch
                on={info.main_supervises_own_tasks}
                disabled={busyField === "main_supervises_own_tasks"}
                onChange={(on) => void patchOptimistic("main_supervises_own_tasks", { main_supervises_own_tasks: on })}
                label={t("settings-assistantsettings.main_supervises")}
              />
            </Row>
          )}
          {supervisionMode !== undefined && (
            <Row
              anchor="auto-supervision-mode"
              label={t("settings-assistantsettings.auto_supervision_mode")}
              hint={t("settings-assistantsettings.auto_supervision_mode_hint")}
              wrapHint
              stackOnNarrow
            >
              <select
                aria-label={t("settings-assistantsettings.auto_supervision_mode")}
                value={supervisionMode}
                disabled={readOnly || busyField === "auto_supervision_mode"}
                className={settingsFieldClass}
                onChange={(e) => {
                  const mode = e.target.value;
                  const body = typeof info.auto_supervision_mode === "string"
                    ? { auto_supervision_mode: mode }
                    : { auto_supervision_messages: mode !== "off" };
                  void patchConfirmed(
                    "auto_supervision_mode",
                    body,
                    (r) => supervisionModeOf(r) === mode,
                    "settings-assistantsettings.auto_supervision_mode_unconfirmed",
                  );
                }}
              >
                {!supervisionChoices.includes(supervisionMode) && (
                  <option value={supervisionMode} disabled>{supervisionMode}</option>
                )}
                {supervisionChoices.map((m) => (
                  <option key={m} value={m}>{t(`settings-assistantsettings.auto_supervision_mode_${m}`)}</option>
                ))}
              </select>
            </Row>
          )}
          {typeof info.supervision_triage === "boolean" && (
            <Row
              anchor="supervision-triage"
              label={t("settings-assistantsettings.supervision_triage")}
              hint={t(routineMessagesOff ? "settings-assistantsettings.supervision_routine_inactive_hint" : "settings-assistantsettings.supervision_triage_hint")}
              hintId={triageHintId}
              muted={routineMessagesOff}
              wrapHint
              wrapLabel
            >
              <Switch
                on={info.supervision_triage}
                disabled={readOnly || busyField === "supervision_triage"}
                className={routineMessagesOff ? "opacity-60" : undefined}
                describedBy={triageHintId}
                onChange={(on) => void patchConfirmed(
                  "supervision_triage",
                  { supervision_triage: on },
                  (r) => r.supervision_triage === on,
                  "settings-assistantsettings.supervision_triage_unconfirmed",
                )}
                label={t("settings-assistantsettings.supervision_triage")}
              />
            </Row>
          )}
          <SupervisionDigestRows
            info={info}
            disabled={readOnly || busyField === "supervision_digest"}
            routineMessagesOff={routineMessagesOff}
            onSave={(patch) => void saveDigest(patch)}
          />
          {typeof info.stale_todo_enabled === "boolean" && (
            <Row
              anchor="stale-todo-enabled"
              label={t("settings-assistantsettings.stale_todo_enabled")}
              hint={t("settings-assistantsettings.stale_todo_enabled_hint")}
              wrapHint
              stackOnNarrow
            >
              <Switch
                on={info.stale_todo_enabled === true}
                disabled={readOnly || busyField === "stale_todo_enabled"}
                onChange={(on) => void patchConfirmed(
                  "stale_todo_enabled",
                  { stale_todo_enabled: on },
                  (r) => r.stale_todo_enabled === on,
                  "settings-assistantsettings.stale_todo_unconfirmed",
                )}
                label={t("settings-assistantsettings.stale_todo_enabled")}
              />
            </Row>
          )}
          {typeof info.stale_todo_enabled === "boolean" && info.stale_todo_enabled && ([
            { field: "stale_todo_after_minutes", labelKey: "stale_todo_supervisor", fallback: 1440 },
            { field: "stale_todo_brief_after_minutes", labelKey: "stale_todo_brief", fallback: 4320 },
            { field: "stale_todo_owner_after_minutes", labelKey: "stale_todo_owner", fallback: 10080 },
          ] as const).map(({ field, labelKey, fallback }) => {
            if (typeof info[field] !== "number") return null;
            const label = t(`settings-assistantsettings.${labelKey}`);
            return (
              <Row
                key={field}
                anchor={field.replaceAll("_", "-")}
                label={label}
                hint={t(`settings-assistantsettings.${labelKey}_hint`)}
                wrapHint
                stackOnNarrow
              >
                <IntegerField
                  value={info[field] ?? fallback}
                  min={1}
                  max={10080}
                  label={label}
                  largeTarget
                  disabled={readOnly || busyField === field}
                  onCommit={(minutes) => void patchConfirmed(
                    field,
                    { [field]: minutes },
                    (r) => r[field] === minutes,
                    "settings-assistantsettings.stale_todo_unconfirmed",
                  )}
                />
                <span className="whitespace-nowrap">{t("settings-assistantsettings.supervision_digest_minutes")}</span>
              </Row>
            );
          })}
          {typeof info.delivery_gate === "string" && (
            <>
              <Row
                anchor="delivery-gate"
                label={t("settings-assistantsettings.delivery_gate")}
                hint={t("settings-assistantsettings.delivery_gate_hint")}
                wrapHint
                stackOnNarrow
              >
                <select
                  aria-label={t("settings-assistantsettings.delivery_gate")}
                  value={info.delivery_gate}
                  disabled={readOnly || busyField === "delivery_gate"}
                  className={settingsFieldClass}
                  onChange={(e) => {
                    const gate = e.target.value;
                    void patchConfirmed(
                      "delivery_gate",
                      { delivery_gate: gate },
                      (r) => r.delivery_gate === gate,
                      "settings-assistantsettings.delivery_gate_unconfirmed",
                    );
                  }}
                >
                  {!(DELIVERY_GATES as readonly string[]).includes(info.delivery_gate) && (
                    <option value={info.delivery_gate} disabled>{info.delivery_gate}</option>
                  )}
                  {DELIVERY_GATES.map((gate) => (
                    <option key={gate} value={gate}>{t(`settings-assistantsettings.delivery_gate_${gate}`)}</option>
                  ))}
                </select>
              </Row>
              <DeliveryGateAuthStatus
                deliveryGate={info.delivery_gate}
                authStatus={githubAuthStatus}
                githubAuthHref={githubAuthSettingsHref(manager !== defaultId ? manager : undefined)}
              />
            </>
          )}
          {typeof info.accept_goal_landing_check === "boolean" && (
            <Row
              anchor="accept-goal-landing-check"
              label={t("settings-assistantsettings.accept_goal_landing_check")}
              hint={t("settings-assistantsettings.accept_goal_landing_check_hint")}
              wrapHint
            >
              <Switch
                on={info.accept_goal_landing_check}
                disabled={readOnly || busyField === "accept_goal_landing_check"}
                onChange={(on) => void patchOptimistic("accept_goal_landing_check", { accept_goal_landing_check: on }, { confirmKey: "accept_goal_landing_check" })}
                label={t("settings-assistantsettings.accept_goal_landing_check")}
              />
            </Row>
          )}
          {typeof info.accept_unlanded_followup_required === "boolean" && (
            <Row
              anchor="accept-unlanded-followup"
              label={t("settings-assistantsettings.accept_unlanded_followup_required")}
              hint={t("settings-assistantsettings.accept_unlanded_followup_required_hint")}
              wrapHint
            >
              <Switch
                on={info.accept_unlanded_followup_required}
                disabled={readOnly || busyField === "accept_unlanded_followup_required"}
                onChange={(on) => void patchOptimistic("accept_unlanded_followup_required", { accept_unlanded_followup_required: on }, { confirmKey: "accept_unlanded_followup_required" })}
                label={t("settings-assistantsettings.accept_unlanded_followup_required")}
              />
            </Row>
          )}
          {typeof info.handoff_requires_structure === "boolean" && (
            <Row
              anchor="handoff-requires-structure"
              label={t("settings-assistantsettings.handoff_requires_structure")}
              hint={t("settings-assistantsettings.handoff_requires_structure_hint")}
              wrapHint
            >
              <Switch
                on={info.handoff_requires_structure}
                disabled={readOnly || busyField === "handoff_requires_structure"}
                onChange={(on) => void patchOptimistic("handoff_requires_structure", { handoff_requires_structure: on }, { confirmKey: "handoff_requires_structure" })}
                label={t("settings-assistantsettings.handoff_requires_structure")}
              />
            </Row>
          )}
          {typeof info.orchestration_policy === "string" && (
            <OrchestrationPolicyRow
              value={info.orchestration_policy}
              notice={info.orchestration_policy_notice}
              disabled={readOnly || busyField === "orchestration_policy"}
              onSelect={(pol) => {
                void chooseOrchestrationPolicy(pol);
              }}
            />
          )}
          <PromptSlimRows
            info={info}
            disabled={readOnly}
            busyField={busyField}
            onChange={(field, on) => void patchOptimistic(field, { [field]: on }, {
              confirmKey: field,
              unconfirmedKey: "settings-assistantsettings.prompt_slim_unconfirmed",
            })}
          />
          {/* Opt-in per-tier rework escalation ladder: its own manager-scoped JSON document and save lifecycle (#31963). */}
          <ReworkEscalationCard disabled={readOnly} requester={scopedApi} />
          {/* Task outcomes in Resources → Token usage: independent of dispatch_mode, off by default (#33451/#33440).
              The row is itself a hidden-by-default placement entry; the owner reveals it in the Interface Layout
              editor. The typeof guard keeps old hubs (no field) from rendering it; confirm + rollback stay intact. */}
          {typeof info.usage_task_outcomes === "boolean" && automationPlacements.usageTaskOutcomesRowVisible && (
            <Row
              anchor="usage-task-outcomes"
              data-ui-placement={SCHEDULES_USAGE_TASK_OUTCOMES}
              label={t("settings-assistantsettings.usage_task_outcomes")}
              hint={t("settings-assistantsettings.usage_task_outcomes_hint")}
              wrapHint
            >
              <Switch
                data-ui-placement={SCHEDULES_USAGE_TASK_OUTCOMES}
                on={info.usage_task_outcomes}
                disabled={readOnly || busyField === "usage_task_outcomes"}
                onChange={(on) => void patchOptimistic("usage_task_outcomes", { usage_task_outcomes: on }, {
                  confirmKey: "usage_task_outcomes",
                  unconfirmedKey: "settings-assistantsettings.save_failed",
                })}
                label={t("settings-assistantsettings.usage_task_outcomes")}
              />
            </Row>
          )}
          {typeof info.claude_interactive === "boolean" && (
            <Row
              anchor="claude-interactive"
              label={t("settings-assistantsettings.claude_interactive")}
              hint={t("settings-assistantsettings.claude_interactive_footer")}
              wrapHint
            >
              <Switch
                on={info.claude_interactive}
                disabled={busyField === "claude_interactive"}
                onChange={(on) => void patchOptimistic("claude_interactive", { claude_interactive: on })}
                label={t("settings-assistantsettings.claude_interactive")}
              />
            </Row>
          )}
          {cacheKeepaliveCustomized && (
            <Row
              anchor="cache-keepalive"
              label={t("settings-assistantsettings.cache_keepalive")}
              hint={`${t("settings-assistantsettings.cache_keepalive_warning")} ${t("settings-assistantsettings.cache_keepalive_current", {
                state: t(info.cache_keepalive === false ? "settings-configuration.off" : "settings-configuration.on"),
                minutes: info.cache_keepalive_minutes ?? CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes,
                max: info.cache_keepalive_max ?? CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max,
              })}`}
              wrapHint
              stackOnNarrow
            >
              <Button
                size="sm"
                className="pointer-coarse:min-h-11"
                busy={busyField === "restore_cache"}
                disabled={readOnly}
                aria-label={`${t("settings-assistantsettings.restore_default")}: ${t("settings-assistantsettings.cache_keepalive")}`}
                onClick={() => void patchConfirmed(
                  "restore_cache",
                  CACHE_KEEPALIVE_DEFAULTS,
                  (r) =>
                    r.cache_keepalive === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive
                    && r.cache_keepalive_minutes === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes
                    && r.cache_keepalive_max === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max,
                  "settings-assistantsettings.restore_unconfirmed",
                  { refresh: true },
                )}
              >
                {t("settings-assistantsettings.restore_default")}
              </Button>
            </Row>
          )}
          {workGuideCustomized && (
            <Row
              anchor="work-guide"
              label={t("settings-assistantsettings.work_guide")}
              hint={t("settings-configuration.off")}
              wrapHint
              stackOnNarrow
            >
              <Button
                size="sm"
                className="pointer-coarse:min-h-11"
                busy={busyField === "restore_work"}
                disabled={readOnly}
                aria-label={`${t("settings-assistantsettings.restore_default")}: ${t("settings-assistantsettings.work_guide")}`}
                onClick={() => void patchConfirmed(
                  "restore_work",
                  { work_guide: true, expected_work_guide: info.work_guide },
                  (r) => r.work_guide === true,
                  "settings-assistantsettings.restore_unconfirmed",
                  { refresh: true },
                )}
              >
                {t("settings-assistantsettings.restore_default")}
              </Button>
            </Row>
          )}
        </Group>
      )}

      {/* 6. Session triage & rules */}
      <TriageSettings onModel={onTriageModel} />

      {/* 7. Consolidated session compaction & idle release */}
      {info && (
        <SessionCompactionGroup
          profile={info}
          readOnly={readOnly}
          onSave={saveAutoCompact}
        />
      )}

      <AutonomousConfirmDialog
        open={autonomousConfirmOpen}
        busy={busyField === "orchestration_policy"}
        onCancel={() => setAutonomousConfirmOpen(false)}
        onConfirm={() => void confirmAutonomousPolicy()}
      />
    </>
  );
}

type CompactDraft = Partial<Record<CompactNumberField, string> & Record<CompactToggleField, boolean>>;
type CompactFeedback = { kind: "idle" | "saving" | "saved" } | { kind: "error"; text: string };

function SessionCompactionGroup({
  profile,
  readOnly,
  onSave,
}: {
  profile: AutoCompactProfile;
  readOnly: boolean;
  onSave: (patch: AutoCompactProfile) => Promise<AutoCompactProfile>;
}) {
  const [draft, setDraft] = useState<CompactDraft>({});
  const [feedback, setFeedback] = useState<CompactFeedback>({ kind: "idle" });
  const [mainUnsupported, setMainUnsupported] = useState(false);
  const saving = feedback.kind === "saving";

  const toggleOn = (field: CompactToggleField) => draft[field] ?? profile[field] ?? true;
  const hasToggle = (field: CompactToggleField) => typeof profile[field] === "boolean";
  const hasNumber = (field: CompactNumberField) => field === "main_compact_window" ? !mainUnsupported : typeof profile[field] === "number";
  const canEditNumber = (field: CompactNumberField) => {
    const toggle = COMPACT_TOGGLE_FIELDS.find((key) => field === COMPACT_IDLE_FIELDS[key].minutes || field === COMPACT_IDLE_FIELDS[key].tokens);
    return !readOnly && hasNumber(field) && (!toggle || toggleOn(toggle));
  };
  const savedNumber = (field: CompactNumberField) => profile[field] ?? COMPACT_NUMBERS[field].defaultValue;

  const invalid = new Set<CompactNumberField>();
  const patch: AutoCompactProfile = {};
  for (const toggle of COMPACT_TOGGLE_FIELDS) {
    if (!readOnly && hasToggle(toggle) && draft[toggle] !== undefined && draft[toggle] !== profile[toggle]) {
      patch[toggle] = draft[toggle];
    }
  }
  for (const field of COMPACT_NUMBER_FIELDS) {
    const value = draft[field];
    if (value === undefined || !canEditNumber(field)) continue;
    const parsed = Number(value);
    const { min, max } = COMPACT_NUMBERS[field];
    const valid = value !== "" && Number.isInteger(parsed)
      && ((parsed >= min && parsed <= max) || (field === "main_compact_window" && parsed === 0));
    if (!valid) invalid.add(field);
    else if (parsed !== savedNumber(field)) patch[field] = parsed;
  }

  const fields = Object.keys(patch) as (keyof AutoCompactProfile)[];
  const canSave = !saving && fields.length > 0 && invalid.size === 0;
  const legacy = readOnly || COMPACT_NUMBER_FIELDS.some((f) => !hasNumber(f)) || COMPACT_TOGGLE_FIELDS.some((tg) => !hasToggle(tg));

  const edit = (change: CompactDraft) => {
    setDraft((cur) => ({ ...cur, ...change }));
    setFeedback({ kind: "idle" });
  };

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (!canSave) return;
    setFeedback({ kind: "saving" });
    try {
      const result = await onSave(patch);
      if (fields.some((f) => result[f] !== patch[f])) {
        if (patch.main_compact_window !== undefined && result.main_compact_window == null) setMainUnsupported(true);
        setFeedback({ kind: "error", text: t("settings-autocompact.unconfirmed") });
        return;
      }
      setDraft({});
      setFeedback({ kind: "saved" });
    } catch (error) {
      setFeedback({ kind: "error", text: t("settings-autocompact.save_error", { error: errorText(error) }) });
    }
  }

  return (
    <form noValidate onSubmit={(event) => void submit(event)}>
      <Group anchor="auto-compaction" title={t("settings-autocompact.title")}>
        {legacy && <SettingsHint caution>{t("settings-autocompact.legacy")}</SettingsHint>}
        <CompactNumberRow
          anchor="main-compact-window"
          field="main_compact_window"
          label={t("settings-autocompact.main_window")}
          description={t("settings-autocompact.main_hint")}
          value={canEditNumber("main_compact_window") ? draft.main_compact_window ?? String(savedNumber("main_compact_window")) : String(savedNumber("main_compact_window"))}
          invalid={invalid.has("main_compact_window")}
          disabled={!canEditNumber("main_compact_window") || saving}
          onChange={(v) => edit({ main_compact_window: v })}
        />
        <Row
          anchor="idle-auto-compact"
          label={t("settings-autocompact.idle_enabled")}
          hint={t("settings-autocompact.idle_hint")}
          wrapHint
          wrapLabel
        >
          <Switch
            on={toggleOn("idle_auto_compact")}
            onChange={(on) => edit({ idle_auto_compact: on })}
            label={t("settings-autocompact.idle_enabled")}
            disabled={readOnly || !hasToggle("idle_auto_compact") || saving}
          />
        </Row>
        <CompactNumberRow
          field="idle_auto_compact_minutes"
          label={t("settings-autocompact.idle_minutes")}
          value={canEditNumber("idle_auto_compact_minutes") ? draft.idle_auto_compact_minutes ?? String(savedNumber("idle_auto_compact_minutes")) : String(savedNumber("idle_auto_compact_minutes"))}
          invalid={invalid.has("idle_auto_compact_minutes")}
          disabled={!canEditNumber("idle_auto_compact_minutes") || saving}
          muted={!toggleOn("idle_auto_compact")}
          onChange={(v) => edit({ idle_auto_compact_minutes: v })}
        />
        <CompactNumberRow
          field="idle_auto_compact_tokens"
          label={t("settings-autocompact.context_tokens")}
          value={canEditNumber("idle_auto_compact_tokens") ? draft.idle_auto_compact_tokens ?? String(savedNumber("idle_auto_compact_tokens")) : String(savedNumber("idle_auto_compact_tokens"))}
          invalid={invalid.has("idle_auto_compact_tokens")}
          disabled={!canEditNumber("idle_auto_compact_tokens") || saving}
          muted={!toggleOn("idle_auto_compact")}
          onChange={(v) => edit({ idle_auto_compact_tokens: v })}
        />
        <Row
          anchor="agy-idle-auto-compact"
          label={t("settings-autocompact.agy_enabled")}
          hint={t("settings-autocompact.agy_hint")}
          wrapHint
          wrapLabel
        >
          <Switch
            on={toggleOn("agy_idle_auto_compact")}
            onChange={(on) => edit({ agy_idle_auto_compact: on })}
            label={t("settings-autocompact.agy_enabled")}
            disabled={readOnly || !hasToggle("agy_idle_auto_compact") || saving}
          />
        </Row>
        <CompactNumberRow
          field="agy_idle_auto_compact_minutes"
          label={t("settings-autocompact.idle_minutes")}
          value={canEditNumber("agy_idle_auto_compact_minutes") ? draft.agy_idle_auto_compact_minutes ?? String(savedNumber("agy_idle_auto_compact_minutes")) : String(savedNumber("agy_idle_auto_compact_minutes"))}
          invalid={invalid.has("agy_idle_auto_compact_minutes")}
          disabled={!canEditNumber("agy_idle_auto_compact_minutes") || saving}
          muted={!toggleOn("agy_idle_auto_compact")}
          onChange={(v) => edit({ agy_idle_auto_compact_minutes: v })}
        />
        <CompactNumberRow
          field="agy_idle_auto_compact_tokens"
          label={t("settings-autocompact.context_tokens")}
          value={canEditNumber("agy_idle_auto_compact_tokens") ? draft.agy_idle_auto_compact_tokens ?? String(savedNumber("agy_idle_auto_compact_tokens")) : String(savedNumber("agy_idle_auto_compact_tokens"))}
          invalid={invalid.has("agy_idle_auto_compact_tokens")}
          disabled={!canEditNumber("agy_idle_auto_compact_tokens") || saving}
          muted={!toggleOn("agy_idle_auto_compact")}
          onChange={(v) => edit({ agy_idle_auto_compact_tokens: v })}
        />
        <CompactNumberRow
          anchor="idle-release"
          field="idle_release_minutes"
          label={t("settings-autocompact.release_minutes")}
          description={t("settings-autocompact.release_hint")}
          value={canEditNumber("idle_release_minutes") ? draft.idle_release_minutes ?? String(savedNumber("idle_release_minutes")) : String(savedNumber("idle_release_minutes"))}
          invalid={invalid.has("idle_release_minutes")}
          disabled={!canEditNumber("idle_release_minutes") || saving}
          onChange={(v) => edit({ idle_release_minutes: v })}
        />
        <div className="flex flex-wrap items-center justify-end gap-2 px-4 py-3">
          <span role="status" className="mr-auto text-submeta text-ink-3">
            {saving ? t("settings-autocompact.saving") : feedback.kind === "saved" ? t("settings-autocompact.saved") : ""}
          </span>
          {(fields.length > 0 || invalid.size > 0) && (
            <Button
              tone="quiet"
              className="pointer-coarse:min-h-11"
              disabled={saving}
              onClick={() => {
                setDraft({});
                setFeedback({ kind: "idle" });
              }}
            >
              {t("common.cancel")}
            </Button>
          )}
          <Button type="submit" tone="primary" className="pointer-coarse:min-h-11" busy={saving} disabled={!canSave}>
            {t("settings-autocompact.save")}
          </Button>
        </div>
        {feedback.kind === "error" && <SettingsHint alert>{feedback.text}</SettingsHint>}
      </Group>
    </form>
  );
}

function CompactNumberRow({
  anchor,
  field,
  label,
  description,
  value,
  invalid,
  disabled,
  muted,
  onChange,
}: {
  anchor?: string;
  field: CompactNumberField;
  label: string;
  description?: string;
  value: string;
  invalid: boolean;
  disabled: boolean;
  muted?: boolean;
  onChange: (value: string) => void;
}) {
  const hintId = useId();
  const { min, max, range } = COMPACT_NUMBERS[field];
  const locale = currentLanguage();
  const rangeText = t(`settings-autocompact.${range}`, { min: min.toLocaleString(locale), max: max.toLocaleString(locale) });
  const hintText = invalid
    ? t("settings-autocompact.number_invalid", { range: rangeText })
    : description
      ? `${rangeText} · ${description}`
      : rangeText;

  return (
    <Row
      anchor={anchor}
      label={label}
      muted={muted}
      wrapHint
      wrapLabel
      hint={
        <span id={hintId} title={hintText} className={invalid ? "text-red" : undefined}>
          {hintText}
        </span>
      }
    >
      <input
        type="number"
        inputMode="numeric"
        step={1}
        min={field === "main_compact_window" ? 0 : min}
        max={max}
        className={cx("w-28 text-right tabular-nums", settingsFieldClass)}
        aria-label={label}
        aria-describedby={hintId}
        aria-invalid={invalid || undefined}
        value={value}
        disabled={disabled}
        onChange={(event) => onChange(event.target.value)}
      />
    </Row>
  );
}

function IntegerField({
  value,
  min = 0,
  max = MAX_ARCHIVE_DAYS,
  disabled,
  label,
  largeTarget,
  onCommit,
}: {
  value: number;
  min?: number;
  max?: number;
  disabled?: boolean;
  label: string;
  largeTarget?: boolean;
  onCommit: (value: number) => void;
}) {
  const [draft, setDraft] = useState(String(value));
  const [was, setWas] = useState(value);
  if (was !== value) {
    setWas(value);
    setDraft(String(value));
  }
  const commit = () => {
    const next = Number(draft);
    setDraft(String(value));
    if (draft.trim() === "" || !Number.isInteger(next) || next < min || next > max) return;
    if (next !== value) onCommit(next);
  };
  return (
    <input
      type="number"
      inputMode="numeric"
      min={min}
      max={max}
      step={1}
      aria-label={label}
      value={draft}
      disabled={disabled}
      onChange={(e) => setDraft(e.target.value)}
      onBlur={commit}
      onKeyDown={(e) => {
        if (e.key === "Enter") e.currentTarget.blur();
      }}
      className={cx(settingsInputClass, "max-w-20 shrink-0 text-right tabular-nums", largeTarget && "min-h-11")}
    />
  );
}
