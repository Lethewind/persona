// Settings › Assistant (docs/assistant/assistant.md "Profile and avatar", the iOS app's AssistantProfileView / AssistantNotesView /
// AssistantMemoryView, Android's assistant settings): what Persona does on its own (a line into "Scheduled tasks"), what it knows about you
// ("About me" = `notes`, saved on "Save" or when leaving; "Memory" = the memories you can read, edit or delete), and where
// it runs (read-only here). Its model is Settings › Models › Main chat, not here (#1291).
import { Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { moduleOn, useModuleStates } from "../../core/module-host";
import { t } from "../../i18n";
import { BASE } from "../../lib/base";
import { AssistantTimezone, useAssistantTimezone } from "./AssistantTimezone";
import { settingsHref } from "./nav";
import { integrationHref } from "../../lib/settings-href";
import { githubAuthSettingsHref } from "../../lib/delivery-verification";
import { useDeliveryGateAuthStatus } from "../../lib/useDeliveryGateAuthStatus";
import { SUPERVISE_PURPOSE } from "../../lib/background-supervisor";
import { api, credentialOwner, errorText, subscribeCredentialOwner } from "../../lib/api";
import { applyAssistantDictationConfig, type DictationMode } from "../../lib/dictation-config";
import type { HubExtension } from "../../lib/extensions";
import { MANAGER_HEADER, sameManager, shownManager, useKnownDefault } from "../../lib/manager-choice";
import { useInboxSourcesShown } from "../../lib/subscriptions";
import { WORKSPACE_NAMING_VERSION } from "../../lib/workspace-naming";
import { mainRuntimeDetails, type MainExecution } from "../../lib/main-runtime";
import { BYPASS_MODE, permissionModes } from "../../lib/session-actions";
import { ASSISTANT_PAGES_FEATURE } from "../../lib/extension-ui";
import { ConfigurationManager } from "./ConfigurationManager";
import { AgentAutoNaming, supportsAgentAutoNaming, type AgentAutoNamingState } from "./AgentAutoNaming";
import { AutoCompactSettings, type AutoCompactProfile } from "./AutoCompactSettings";
import { AutoFreshSegmentControl } from "./AutoFreshSegmentControl";
import { AssistantMachineControl, useAssistantMachine, useAssistantMachines } from "./AssistantMachine";
import type { AutoFreshSegmentSettings, GitHubAuthStatus, TodosV2AttentionPrefs } from "../../lib/types";
import { DeliveryGateAuthStatus } from "../../ui/DeliveryGateAuthStatus";
import { aboutMeSaves } from "./about-me-saves";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../../lib/memory";
import { navigate } from "../../lib/router";
import { momentLabel, upcoming, type Task } from "../../lib/routines";
import { patchAssistant, refreshAssistant, useStore } from "../../lib/store";
import { useManagerTaskContracts } from "../../lib/todos-split";
import { Button, cx, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Disclosure, Group, Pill, Row, settingsFieldClass, settingsInputClass, Switch, SettingMetaBadge } from "./SettingsParts";
import { MeetingGlossaryRow, MeetingServiceRow } from "./MeetingTranscriptionRows";
import { hasMeetingCompanionFields, MeetingCompanionRows, type MeetingCompanionPatch } from "./MeetingCompanionRows";
import { SettingsChapter } from "./SettingsToc";
import { SkillsGroup } from "./Skills";
import { lazyPage } from "../../lib/lazy-page";
import { textareaClass } from "../assistant/parts";
import { MemoryDialog, MemoryRow } from "./AssistantMemory";
import { MemoryDreams } from "./MemoryDreams";
import { PersonaAvatar, usePersona } from "../assistant/Persona";
import { TaskTrust } from "./TaskTrust";
import { TaskAttentionSettingsCard } from "./TaskAttentionSettingsCard";
import { DirectionNotes, directionNotesDeps } from "./DirectionNotes";
import { PageBoundary } from "../PageBoundary";
import { AutonomousConfirmDialog, OrchestrationPolicyRow, type OrchestrationPolicy } from "./OrchestrationPolicyControl";
import { DefaultPermissionConfirmDialog } from "./DefaultPermissionConfirmDialog";
import { hasPromptSlim, isPromptSlimLocked, PromptSlimRows, promptSlimOf, type PromptSlimField, type PromptSlimInfo } from "./PromptSlimSwitches";
import { resolveWorkspaceCleanupRetention, WorkspaceCleanupRetentionRow, type WorkspaceCleanupPolicyPatch } from "./WorkspaceCleanupRetention";
import { ParkWatchAutoApprove } from "./ParkWatchAutoApprove";
import { WatchStallSettings } from "./WatchStallSettings";
import { SupervisionDigestRows, supportsSupervisionDigest, type SupervisionDigestPatch } from "./SupervisionDigestRows";

const StandingAuthorizations = lazyPage(() => import("./StandingAuthorizations").then((m) => m.StandingAuthorizations));
const OutboundMessages = lazyPage(() => import("./OutboundMessages").then((m) => m.OutboundMessages));
const InboxTwinSettings = lazyPage(() => import("./InboxTwinSettings").then((m) => m.InboxTwinSettings));
const Repositories = lazyPage(() => import("./Repositories").then((m) => m.Repositories));
const WorkspaceNaming = lazyPage(() => import("../../ui/WorkspaceNaming").then((m) => m.WorkspaceNamingSettingsGroup));

interface AssistantState extends AgentAutoNamingState, AutoCompactProfile, TodosV2AttentionPrefs, PromptSlimInfo {
  dictation_transcription_mode?: DictationMode;
  dictation_transcription_extension?: string;
  dictation_transcription_ready?: boolean;
  manager?: string;
  default_permission_mode?: string;
  readonly_mode?: "sandbox" | "prompt";
  machine_id?: string;
  /** The main chat and the node it is routed through (not where it runs: `MainExecution`'s location). */
  main?: string;
  main_machine_id?: string;
  launcher?: string;
  cwd?: string;
  timezone?: string;
  timezone_picked?: boolean;
  /** Effective legacy values, still persisted by the hub; their defaults are true, 55, 24 and true. */
  cache_keepalive?: boolean;
  cache_keepalive_minutes?: number;
  cache_keepalive_max?: number;
  idle_auto_rotate?: boolean;
  idle_auto_rotate_minutes?: number;
  idle_auto_rotate_turns?: number;
  idle_auto_rotate_days?: number;
  auto_fresh_segment?: AutoFreshSegmentSettings;
  work_guide?: boolean;
  /** Only once saved here (or in the app); `notes_effective` is what Persona is told (hub.json's otherwise). */
  notes?: string;
  notes_effective?: string;
  /** "Notify main chat tasks in the main chat only" (#1731): on by default; tasks opened from now on follow it. */
  main_tasks_quiet?: boolean;
  /** Show non-private approvals from other Assistant chats in the main chat too; on by default for new cards. */
  approval_mirror_main?: boolean;
  /** "Start what I asked for in the chat right away" (#2559): on by default; tasks the user asked for start without the plan card's "Start". */
  start_requested_tasks?: boolean;
  workspace_naming_version?: string;
  task_workspace_preference?: "prefer-existing" | "prefer-new";
  agent_reply_wake_default?: "immediate" | "deferred" | "none";
  workspace_cleanup_retention?: string;
  workspace_reclaim_on_pr_merged?: boolean;
  workspace_reclaim_on_archive?: boolean;
  /** "Fold background rounds" (#4314, docs/assistant/assistant.md "Background rounds"): on by default; unset from a hub before it (on). */
  main_background_folded?: boolean;
  /** "Show scheduled task chats" in the sidebar's Recent (#8324): off by default, one value for all of the user's
   *  devices; unset from a hub before it (no switch). All chats' ⋯ menu has the same switch (lib/recent-task-chats.ts). */
  recent_task_chats?: boolean;
  /** The role a meeting recording pre-selects (#2981, docs/assistant/meeting-minutes.md "Attendance fields"); only from a hub
   *  that attends meetings. */
  meeting_attendance_default?: string;
  /** Which speech service transcribes meetings on the hub ("" Built-In) and the glossary it prefers (phase 5); only from
   *  a hub that transcribes meetings (MeetingTranscriptionRows). */
  meeting_transcription_extension?: string;
  meeting_glossary?: string[];
  meeting_transcription_ready?: boolean;
  meeting_live_explainer?: boolean;
  meeting_live_explainer_context?: string;
  meeting_private_ask_enabled?: boolean;
  meeting_private_ask_mode?: string;
  /** The reminders while a meeting records (#22603): minutes (0: never) and the auto-end; only from a hub that has them. */
  meeting_quiet_minutes?: number;
  meeting_limit_minutes?: number;
  meeting_quiet_auto_end?: boolean;
  /** How many days recordings stay (#3235), in effect; the phone drops its own older ones too. From a hub with
   *  `recording_audio_days` it is that value's old name. */
  recording_days?: number;
  /** How many days recording audio is kept (#16412), in effect: 0 means forever; the phone drops its own older recordings. */
  recording_audio_days?: number;
  /** How many days a recording's text stays in the knowledge base (#16412), in effect: 0 means forever (the default).
   *  Unset from a hub before it, whose `recording_days` cuts the text too. */
  recording_text_days?: number;
  /** How many days a meeting's minutes stay once its transcript went (#3780), in effect: 0 means forever; finite windows
   *  never below the text's days (`recording_days` from a hub before #16412). */
  minutes_days?: number;
  /** "Follow up every agent Persona starts" (#3617, docs/assistant/unified-entry.md "Agent tasks"): off by default; unset
   *  from a hub before it. */
  agent_tasks?: boolean;
  /** "Learn from finished tasks" (#12295, docs/assistant/todos.md "Lessons from accepted tasks"): off by default;
   *  unset from a hub before it. */
  task_lessons?: boolean;
  accept_goal_landing_check?: boolean;
  accept_unlanded_followup_required?: boolean;
  handoff_requires_structure?: boolean;
  wait_until?: boolean;
  close_ended_terminals?: boolean;
  /** "Agents' cards come straight to me" as the older on/off switch (true when scope is "off"); a hub before
   *  `agent_card_supervision` sends only this one, a hub before both neither. */
  agent_cards_to_owner?: boolean;
  /** Which ordinary Agents' cards go to a supervising conversation first (#22285, docs/assistant/unified-entry.md):
   *  "main_only" (default), "supervised", "all" or "off"; unset from a hub before it. */
  agent_card_supervision?: string;
  /** "Tell supervisors about new messages" (#4293, docs/assistant/unified-entry.md "Supervision (#3124)"): off
   *  by default; unset from a hub before it. */
  inbox_signals?: boolean;
  /** Deterministic opt-in auto-forwarding of PR/Issue Inbox events to the bound open to-do's Agent (#12492): off by
   *  default; unset from a hub before it. */
  inbox_todo_forward?: boolean;
  /** Unified Integrations & Extensions Labs trial (#14802): off by default; unset from a hub before it. */
  /** "The main chat supervises its own tasks" (#4927, #5082, docs/assistant/unified-entry.md "Background supervisor"):
   *  off by default, which means the built-in background supervisor follows up the tasks no leader supervises; unset
   *  from a hub before it. */
  main_supervises_own_tasks?: boolean;
  /** "Automatic supervision messages" as the older on/off switch (true unless the mode is off); a hub before
   *  `auto_supervision_mode` sends only this one, a hub before both neither. */
  auto_supervision_messages?: boolean;
  /** Which automatic supervision messages are sent (#16417, docs/assistant/unified-entry.md): "all" (default),
   *  "outcomes" (results and decisions, no routine check-ins) or "off"; unset from a hub before it. */
  auto_supervision_mode?: string;
  supervision_triage?: boolean;
  /** Opt-in routine supervision digest (#24025); absent from a hub before it. */
  supervision_digest_enabled?: boolean;
  supervision_batch_minutes?: number;
  supervision_todo_interval_minutes?: number;
  supervision_dedup_window_minutes?: number;
  /** No-next-step to-do supervision (#25853); effective values are always present on a hub that supports them. */
  stale_todo_enabled?: boolean;
  stale_todo_after_minutes?: number;
  stale_todo_brief_after_minutes?: number;
  stale_todo_owner_after_minutes?: number;
  /** Priority and acceptance decisions are never taken by default (#49379), off by default; absent from a hub before it. */
  direction_decisions_wait?: boolean;
  /** Three-tier PR/Issue delivery closeout gate (#12034): "off", "merged" (default), or "live"; unset from a hub before it. */
  delivery_gate?: string;
  /** Optional Hub GitHub authentication status for PR delivery checks (read-only; omitted on older hubs). */
  github_auth_status?: GitHubAuthStatus;
  /** Task orchestration policy: "guided" (default) or "autonomous"; unset from a hub before it. */
  orchestration_policy?: string;
  /** "model_led_retired" when the hub moved the retired model_led tier to guided: tell the owner once. */
  orchestration_policy_notice?: string;
  autopull_idle_directions?: boolean;
  /** Days a closed session stays listed before it archives itself (#3618, docs/assistant/todos.md "Closed sessions
   *  archive themselves"): 0 is never, at most 3650; unset from a hub before it. */
  archive_closed_days?: number;
  keep_open_pr_sessions?: boolean;
  archive_merged_pr_hours?: number;
  /** "Suggest the next message" (#4644, docs/assistant/assistant.md "Next-message suggestions"): off by default; unset
   *  from a hub before it. */
  next_suggestions?: boolean;
  /** "Let Persona make dashboards" (#15017): off by default (absent is off); the switch is shown only when the hub
   *  announces `assistant_pages`, and only for the default manager, which alone has Dashboards. */
  dashboards?: boolean;
  /** "Run Claude chats in interactive Claude Code" (#10058, docs/assistant/assistant.md "Interactive Claude Code"): off
   *  by default; unset from a hub before it. */
  claude_interactive?: boolean;
  /** Exact owner-reply approval and reconstructable proposal retention: both off by default; absent from an older hub. */
  owner_reply_approval?: boolean;
  persistent_owner_action_cards?: boolean;
  owner_reply_approval_phrases?: string[];
  /** Hours an idle Agent Persona started runs before Persona stops it (#4754, docs/integrations/engines.md "Agents run
   *  in a terminal"); its terminal stays. 0 is never, at most 8760; unset from a hub before it. */
  idle_close_hours?: number;
  /** Minutes a done Agent with no remaining work stays before a guarded stop; 0 disables this tier. */
  done_close_minutes?: number;
  /** How many bytes of a memory extension's always-in-context entries every chat carries (docs/assistant/health.md
   *  "Budgets"): 4096 (4 KB, the default), 8192 (8 KB) or 16384 (16 KB); unset from a hub before it. */
  memory_extension_standing_bytes?: number;
  /** Consolidate durable preferences and explicit corrections from the idle main chat into dreaming.md (#18472):
   *  off by default (or follows manager.json); unset from a hub before it. */
  memory_dreaming?: boolean;
  /** Show per-turn automatically injected reference memories above assistant replies (default true). */
  memory_turn_display?: boolean;
  /** "Follow-up messages while replying" (#3278, #23266): false = queue (default), true = send immediately; omitted on older hubs. */
  interject_background?: boolean;
}

/** `archive_closed_days`' upper bound, the hub's (assistant/profile_write.go). */
const MAX_ARCHIVE_DAYS = 3650;
/** `archive_merged_pr_hours`' upper bound, the hub's (assistant/profile_write.go). */
const MAX_MERGED_PR_HOURS = 8760;
/** `idle_close_hours`' upper bound, the hub's (assistant/tasks_idle.go). */
const MAX_IDLE_HOURS = 8760;
/** `done_close_minutes`' upper bound, one year in minutes. */
const MAX_DONE_MINUTES = 525600;

/** `memory_extension_standing_bytes`' values (bytes), in the picker's order; the hub refuses any other. */
const STANDING_MEMORY_BYTES = [4096, 8192, 16384] as const;

/** The reminder choices while a meeting records (#22603), in minutes; 0 is never. A value set elsewhere shows as it is. */
const MEETING_QUIET_CHOICES = [0, 10, 20, 30, 60];
const MEETING_LIMIT_CHOICES = [0, 60, 120, 180, 240, 360];
const withValue = (choices: number[], v: number) => (choices.includes(v) ? choices : [...choices, v].sort((a, b) => a - b));
const reminderWords = (m: number) =>
  m === 0 ? t("settings-assistantsettings.meeting_reminder_off")
    : m % 60 === 0 ? t("settings-assistantsettings.meeting_reminder_hours", { hours: m / 60 })
      : t("settings-assistantsettings.meeting_reminder_minutes", { minutes: m });

/** `meeting_attendance_default`'s values, in the picker's order. */
const MEETING_ROLES = ["off", "listener", "participant"] as const;
/** `delivery_gate`'s values, in the picker's order. */
const DELIVERY_GATES = ["off", "merged", "live"] as const;
/** `auto_supervision_mode`'s values, in the picker's order; a hub that has only the older switch offers the first and last. */
const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
const LEGACY_SUPERVISION_MODES = ["all", "off"] as const;
/** `agent_card_supervision`'s values, in the picker's order; a hub that has only the older switch offers all and off. */
const AGENT_CARD_SUPERVISION_SCOPES = ["main_only", "supervised", "all", "off"] as const;
const LEGACY_AGENT_CARD_SUPERVISION_SCOPES = ["all", "off"] as const;
const ADVANCED_AUTOMATION_ANCHORS = new Set([
  "advanced-automation", "main-supervises", "auto-supervision-mode", "supervision-triage",
  "supervision-digest", "supervision-batch-minutes", "supervision-todo-interval-minutes", "supervision-dedup-window-minutes",
  "delivery-gate", "orchestration-policy", "claude-interactive", "cache-keepalive", "work-guide",
  "stale-todo-enabled", "stale-todo-after-minutes", "stale-todo-brief-after-minutes", "stale-todo-owner-after-minutes",
  "direction-decisions-wait",
]);
const CACHE_KEEPALIVE_DEFAULTS = { cache_keepalive: false, cache_keepalive_minutes: 55, cache_keepalive_max: 24 } as const;
const ROTATION_LIMITS = [
  { field: "idle_auto_rotate_minutes", max: 10080 },
  { field: "idle_auto_rotate_turns", max: 10000 },
  { field: "idle_auto_rotate_days", max: 365 },
] as const;
type RotationField = "idle_auto_rotate" | (typeof ROTATION_LIMITS)[number]["field"];

/** The automatic supervision mode a hub answered: its mode, else its older switch read as all / off, else none. */
function supervisionModeOf(info: Pick<AssistantState, "auto_supervision_mode" | "auto_supervision_messages"> | null | undefined): string | undefined {
  if (typeof info?.auto_supervision_mode === "string") return info.auto_supervision_mode;
  if (typeof info?.auto_supervision_messages === "boolean") return info.auto_supervision_messages ? "all" : "off";
  return undefined;
}

/** The ordinary-Agent card supervision scope a hub answered: its scope, else its older switch read as off / all, else none. */
function agentCardSupervisionOf(info: Pick<AssistantState, "agent_card_supervision" | "agent_cards_to_owner"> | null | undefined): string | undefined {
  if (typeof info?.agent_card_supervision === "string") return info.agent_card_supervision;
  if (typeof info?.agent_cards_to_owner === "boolean") return info.agent_cards_to_owner ? "off" : "all";
  return undefined;
}

/** Finite day bounds (docs/protocol/protocol.md). All but the old `recording_days` also accept 0, selected as Forever
 *  rather than typed. */
const RETENTION = {
  recording_days: { min: 1, max: 365 },
  recording_audio_days: { min: 1, max: 3650 },
  recording_text_days: { min: 1, max: 3650 },
  minutes_days: { min: 1, max: 3650 },
} as const;
type Retention = keyof typeof RETENTION;

export function AssistantSettings({ bare, manager, revealAnchor }: {
  /** Without its header (the profile page has its own). */ bare?: boolean;
  manager?: string;
  /** A row a settings search picked: its fold opens without the address naming it. */
  revealAnchor?: string | null;
} = {}) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return <ConfigurationManager manager={manager}>{(target) => <AssistantSettingsForManager key={JSON.stringify([target, owner])} manager={target} owner={owner} bare={bare} revealAnchor={revealAnchor} />}</ConfigurationManager>;
}

function AssistantSettingsForManager({ manager, owner, bare, revealAnchor }: { manager: string; owner: string; bare?: boolean; revealAnchor?: string | null }) {
  useModuleStates();
  const [outboundRevision, setOutboundRevision] = useState(0);
  const outboundChanged = useCallback(() => setOutboundRevision(n => n + 1), []);
  const [notesSaves] = useState(() => aboutMeSaves(manager, owner));
  const scopedApi: typeof api = useCallback((path, init) => api(path, { ...init, headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager } }), [manager]);
  const [directionNotes] = useState(() => directionNotesDeps(scopedApi));
  const persona = usePersona();
  const defaultId = useKnownDefault();
  const hasInboxSources = useInboxSourcesShown() === true;
  const machines = useAssistantMachines(manager);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const [info, setInfo] = useState<AssistantState | null>(null);
  const loadGeneration = useRef(0);
  const timezone = useAssistantTimezone(manager, scopedApi, setInfo);
  const githubAuthStatus = useDeliveryGateAuthStatus(manager, info, scopedApi);
  const taskContracts = useManagerTaskContracts(manager);
  const workspaceSettingsInModule = taskContracts && moduleOn("task-workspace", undefined, manager);
  const taskWorkspaceHref = integrationHref({ kind: "builtin_module", id: "task-workspace" }, manager);
  const [dictationBusy, setDictationBusy] = useState(false);
  const [speechServices, setSpeechServices] = useState<HubExtension[]>([]);
  useEffect(() => {
    if (info && info.manager === manager && manager === defaultId && owner === credentialOwner()) applyAssistantDictationConfig(info);
  }, [info?.manager, info?.dictation_transcription_mode, info?.dictation_transcription_extension, info?.dictation_transcription_ready, manager, defaultId, owner]);
  const transcriptionRows = typeof info?.dictation_transcription_mode === "string" || typeof info?.meeting_transcription_extension === "string";
  useEffect(() => {
    if (!transcriptionRows) return;
    let live = true;
    void scopedApi<{ extensions?: HubExtension[] }>("/extensions").then(r => { if (live) setSpeechServices(r.extensions ?? []); }, () => { if (live) setSpeechServices([]); });
    return () => { live = false; };
  // The page remounts when its manager changes.
  }, [transcriptionRows]);
  const [meetingTxBusy, setMeetingTxBusy] = useState(false);
  // the meeting transcription's service and glossary: the hub's answer is what shows (it trims and drops repeats)
  const saveMeetingTranscription = async (patch: { meeting_transcription_extension?: string; meeting_glossary?: string[] }): Promise<boolean> => {
    setMeetingTxBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (r.manager !== manager || (patch.meeting_transcription_extension !== undefined && r.meeting_transcription_extension !== patch.meeting_transcription_extension)) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed")); // "this meeting setting", as attendance's
      }
      setInfo((i) => i ? { ...i, meeting_transcription_extension: r.meeting_transcription_extension, meeting_glossary: r.meeting_glossary, meeting_transcription_ready: r.meeting_transcription_ready } : i);
      return true;
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setMeetingTxBusy(false);
    }
  };
  const setDictation = async (field: "dictation_transcription_mode" | "dictation_transcription_extension", value: string) => {
    setDictationBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: value } });
      if (r.manager !== manager || r[field] !== value) throw new Error(t("settings-assistantsettings.dictation_unconfirmed"));
      setInfo(i => i ? { ...i, dictation_transcription_mode: r.dictation_transcription_mode, dictation_transcription_extension: r.dictation_transcription_extension, dictation_transcription_ready: r.dictation_transcription_ready } : i);
      if (manager === defaultId && owner === credentialOwner()) applyAssistantDictationConfig(r);
    } catch (e) { toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error"); }
    finally { setDictationBusy(false); }
  };
  // where and with what the main chat runs (docs/assistant/assistant.md "Main conversation execution on the web"): kept
  // here, out of the Assistant screen's line (audit item 80); nothing when the hub does not report it
  const [execution, setExecution] = useState<MainExecution | null>(null);
  const [error, setError] = useState("");
  const [tasks, setTasks] = useState<Task[] | null>(null);
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [memoryError, setMemoryError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);
  const [quietBusy, setQuietBusy] = useState(false);
  const [foldBusy, setFoldBusy] = useState(false);
  const [recentBusy, setRecentBusy] = useState(false);
  const settingsHash = location.hash.slice(1);
  const [advancedOpen, setAdvancedOpen] = useState(() => ADVANCED_AUTOMATION_ANCHORS.has(location.hash.slice(1))
    || (!!revealAnchor && ADVANCED_AUTOMATION_ANCHORS.has(revealAnchor)));
  useEffect(() => {
    if (ADVANCED_AUTOMATION_ANCHORS.has(settingsHash)) setAdvancedOpen(true);
  }, [settingsHash]);
  // A settings search's result names a row here rather than in the address (Settings.tsx's scroll anchor): its fold opens,
  // and stays as the user leaves it once the search's anchor clears.
  useEffect(() => {
    if (revealAnchor && ADVANCED_AUTOMATION_ANCHORS.has(revealAnchor)) setAdvancedOpen(true);
  }, [revealAnchor]);
  const focusedPermissionsAnchor = useRef(false);
  useEffect(() => {
    if (revealAnchor !== "default-permissions") {
      focusedPermissionsAnchor.current = false;
      return;
    }
    if (!info || info.manager !== manager || focusedPermissionsAnchor.current) return;
    const select = document.querySelector<HTMLSelectElement>('[data-settings-row="default-permissions"] select');
    if (!select) return;
    focusedPermissionsAnchor.current = true;
    select.focus({ preventScroll: true });
  }, [revealAnchor, info, manager]);
  const [startBusy, setStartBusy] = useState(false);
  const [permissionBusy, setPermissionBusy] = useState(false);
  const [permissionConfirmOpen, setPermissionConfirmOpen] = useState(false);
  const pendingPermissionMode = useRef<string>(BYPASS_MODE);
  const [readonlyBusy, setReadonlyBusy] = useState(false);
  const [workspaceBusy, setWorkspaceBusy] = useState(false);
  const [replyWakeBusy, setReplyWakeBusy] = useState(false);
  const setReplyWakeDefault = async (value: "immediate" | "deferred" | "none") => {
    setReplyWakeBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { agent_reply_wake_default: value } });
      if (r.manager !== manager || r.agent_reply_wake_default !== value) {
        throw new Error(t("settings-assistantsettings.reply_wake_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, agent_reply_wake_default: r.agent_reply_wake_default } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setReplyWakeBusy(false); }
  };
  const [workspaceRetentionBusy, setWorkspaceRetentionBusy] = useState(false);
  const setWorkspacePreference = async (value: "prefer-existing" | "prefer-new") => {
    setWorkspaceBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { task_workspace_preference: value } });
      if (r.manager !== manager || r.task_workspace_preference !== value) throw new Error(t("settings-assistantsettings.workspace_unconfirmed"));
      setInfo((i) => i ? { ...i, task_workspace_preference: r.task_workspace_preference } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setWorkspaceBusy(false); }
  };
  const setWorkspaceCleanupRetention = async (value: string) => {
    if (!info || info.manager !== manager || workspaceRetentionBusy) return;
    if (value === resolveWorkspaceCleanupRetention(info.workspace_cleanup_retention)) return;
    const previous = info.workspace_cleanup_retention;
    setWorkspaceRetentionBusy(true);
    setInfo((i) => i ? { ...i, workspace_cleanup_retention: value } : i);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { workspace_cleanup_retention: value } });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r.workspace_cleanup_retention !== value) {
        throw new Error(t("settings-assistantsettings.workspace_cleanup_retention_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, workspace_cleanup_retention: r.workspace_cleanup_retention } : i);
    } catch (e) {
      if (!mountedRef.current) return;
      setInfo((i) => i ? { ...i, workspace_cleanup_retention: previous } : i);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (mountedRef.current) setWorkspaceRetentionBusy(false);
    }
  };
  const setWorkspaceCleanupPolicy = async (patch: WorkspaceCleanupPolicyPatch) => {
    if (!info || info.manager !== manager || workspaceRetentionBusy) return;
    const key = "workspace_reclaim_on_pr_merged" in patch ? "workspace_reclaim_on_pr_merged" : "workspace_reclaim_on_archive";
    const value = patch[key as keyof WorkspaceCleanupPolicyPatch];
    const previous = info[key];
    setWorkspaceRetentionBusy(true);
    setInfo((i) => (i ? { ...i, ...patch } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r[key] !== value) {
        throw new Error(t("settings-assistantsettings.workspace_reclaim_policy_unconfirmed"));
      }
      setInfo((i) => (i ? { ...i, [key]: r[key] } : i));
    } catch (e) {
      if (!mountedRef.current) return;
      setInfo((i) => (i ? { ...i, [key]: previous } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (mountedRef.current) setWorkspaceRetentionBusy(false);
    }
  };
  const savePermissionMode = async (mode: string, confirmFullAccess: boolean) => {
    setPermissionBusy(true);
    try {
      const payload = confirmFullAccess
        ? { default_permission_mode: mode, confirm_autonomous: true }
        : { default_permission_mode: mode };
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: payload });
      if (r.manager !== manager || r.default_permission_mode !== mode) throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      setInfo((i) => i ? { ...i, default_permission_mode: r.default_permission_mode } : i);
      setPermissionConfirmOpen(false);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setPermissionBusy(false); }
  };
  const setPermission = (mode: string) => {
    if (permissionBusy || info?.manager !== manager) return;
    if (mode === BYPASS_MODE) {
      pendingPermissionMode.current = mode;
      setPermissionConfirmOpen(true);
      return;
    }
    void savePermissionMode(mode, false);
  };
  const confirmPermission = () => void savePermissionMode(pendingPermissionMode.current, true);
  const setReadonlyMode = async (mode: "sandbox" | "prompt") => {
    setReadonlyBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { readonly_mode: mode } });
      if (r.manager !== manager || r.readonly_mode !== mode) throw new Error(t("settings-assistantsettings.readonly_mode_unconfirmed"));
      setInfo((i) => i ? { ...i, readonly_mode: r.readonly_mode } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setReadonlyBusy(false); }
  };
  const [deliveryBusy, setDeliveryBusy] = useState(false);
  const setDeliveryGate = async (gate: string) => {
    setDeliveryBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { delivery_gate: gate } });
      if (r.manager !== manager || r.delivery_gate !== gate) throw new Error(t("settings-assistantsettings.delivery_gate_unconfirmed"));
      setInfo((i) => i ? { ...i, delivery_gate: r.delivery_gate, ...(r.github_auth_status !== undefined ? { github_auth_status: r.github_auth_status } : {}) } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setDeliveryBusy(false); }
  };

  const [orchestrationBusy, setOrchestrationBusy] = useState(false);
  const [promptSlimBusy, setPromptSlimBusy] = useState<PromptSlimField | null>(null);
  const [autonomousConfirmOpen, setAutonomousConfirmOpen] = useState(false);
  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);
  const saveOrchestrationPolicyDirectly = async (policy: string, confirmAutonomous?: boolean) => {
    const payload = confirmAutonomous
      ? { orchestration_policy: policy, confirm_autonomous: true }
      : { orchestration_policy: policy };
    const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: payload });
    if (!mountedRef.current) return;
    if (r.manager !== manager || r.orchestration_policy !== policy) throw new Error(t("settings-assistantsettings.orchestration_policy_unconfirmed"));
    // The tier decides what the slimming switches apply, so take the effective values the hub now reports.
    setInfo((i) => i ? { ...i, orchestration_policy: r.orchestration_policy, ...promptSlimOf(r) } : i);
  };
  const setOrchestrationPolicy = async (policy: OrchestrationPolicy) => {
    if (orchestrationBusy || policy === info?.orchestration_policy) return;
    if (policy === "autonomous") {
      setAutonomousConfirmOpen(true);
      return;
    }
    setOrchestrationBusy(true);
    try {
      await saveOrchestrationPolicyDirectly(policy);
    } catch (e) {
      if (mountedRef.current) toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { if (mountedRef.current) setOrchestrationBusy(false); }
  };
  const confirmAutonomousPolicy = async () => {
    if (orchestrationBusy) return;
    setOrchestrationBusy(true);
    try {
      await saveOrchestrationPolicyDirectly("autonomous", true);
    } catch (e) {
      if (mountedRef.current) toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      if (mountedRef.current) {
        setOrchestrationBusy(false);
        setAutonomousConfirmOpen(false);
      }
    }
  };
  // Each switch saves only its own field; schedule switches locked under Autonomous are read-only and never call this.
  const setPromptSlim = async (field: PromptSlimField, on: boolean) => {
    if (promptSlimBusy || info?.manager !== manager || isPromptSlimLocked(info, field)) return;
    setPromptSlimBusy(field);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: on } });
      if (!mountedRef.current) return;
      if (r.manager !== manager || r[field] !== on) throw new Error(t("settings-assistantsettings.prompt_slim_unconfirmed"));
      setInfo((i) => i ? { ...i, [field]: r[field] } : i);
    } catch (e) {
      if (mountedRef.current) toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { if (mountedRef.current) setPromptSlimBusy(null); }
  };

  const [agentCardSupervisionBusy, setAgentCardSupervisionBusy] = useState(false);
  const agentCardSupervision = agentCardSupervisionOf(info);
  const agentCardSupervisionChoices: readonly string[] = typeof info?.agent_card_supervision === "string"
    ? AGENT_CARD_SUPERVISION_SCOPES
    : LEGACY_AGENT_CARD_SUPERVISION_SCOPES;
  // A hub with the scope takes the scope; one with only the older switch takes the switch (off = true, all = false).
  const setAgentCardSupervision = async (scope: string) => {
    setAgentCardSupervisionBusy(true);
    try {
      const body = typeof info?.agent_card_supervision === "string"
        ? { agent_card_supervision: scope }
        : { agent_cards_to_owner: scope === "off" };
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: body });
      if (r.manager !== manager || agentCardSupervisionOf(r) !== scope) {
        throw new Error(t("settings-assistantsettings.agent_card_supervision_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, agent_card_supervision: r.agent_card_supervision, agent_cards_to_owner: r.agent_cards_to_owner } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setAgentCardSupervisionBusy(false); }
  };

  const [supervisionBusy, setSupervisionBusy] = useState(false);
  const supervisionMode = supervisionModeOf(info);
  const supervisionChoices: readonly string[] = typeof info?.auto_supervision_mode === "string" ? SUPERVISION_MODES : LEGACY_SUPERVISION_MODES;
  // A hub with the mode takes the mode; one with only the older switch takes the switch (all / off).
  const setSupervisionMode = async (mode: string) => {
    setSupervisionBusy(true);
    try {
      const body = typeof info?.auto_supervision_mode === "string" ? { auto_supervision_mode: mode } : { auto_supervision_messages: mode !== "off" };
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: body });
      if (r.manager !== manager || supervisionModeOf(r) !== mode) throw new Error(t("settings-assistantsettings.auto_supervision_mode_unconfirmed"));
      setInfo((i) => i ? { ...i, auto_supervision_mode: r.auto_supervision_mode, auto_supervision_messages: r.auto_supervision_messages } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setSupervisionBusy(false); }
  };

  const [supervisionTriageBusy, setSupervisionTriageBusy] = useState(false);
  const setSupervisionTriage = async (on: boolean) => {
    setSupervisionTriageBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { supervision_triage: on } });
      if (r.manager !== manager || r.supervision_triage !== on) throw new Error(t("settings-assistantsettings.supervision_triage_unconfirmed"));
      setInfo((i) => i ? { ...i, supervision_triage: r.supervision_triage } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setSupervisionTriageBusy(false); }
  };

  const [digestBusy, setDigestBusy] = useState(false);
  const saveDigest = async (patch: SupervisionDigestPatch) => {
    if (!info) return;
    const previous = Object.fromEntries(Object.keys(patch).map(key => [key, info[key as keyof AssistantState]]));
    setInfo((i) => i ? { ...i, ...patch } : i);
    setDigestBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (r.manager !== manager || Object.entries(patch).some(([key, value]) => r[key as keyof AssistantState] !== value)) {
        throw new Error(t("settings-assistantsettings.supervision_digest_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, ...patch } : i);
    } catch (e) {
      setInfo((i) => i ? { ...i, ...previous } : i);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setDigestBusy(false); }
  };

  const [staleTodoBusy, setStaleTodoBusy] = useState(false);
  const supportsStaleTodo = typeof info?.stale_todo_enabled === "boolean" &&
    typeof info.stale_todo_after_minutes === "number" &&
    typeof info.stale_todo_brief_after_minutes === "number" &&
    typeof info.stale_todo_owner_after_minutes === "number";
  const saveStaleTodo = async (patch: {
    stale_todo_enabled?: boolean;
    stale_todo_after_minutes?: number;
    stale_todo_brief_after_minutes?: number;
    stale_todo_owner_after_minutes?: number;
  }) => {
    if (!info) return;
    const previous = Object.fromEntries(Object.keys(patch).map(key => [key, info[key as keyof AssistantState]]));
    setInfo((i) => i ? { ...i, ...patch } : i);
    setStaleTodoBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (r.manager !== manager || Object.entries(patch).some(([key, value]) => r[key as keyof AssistantState] !== value)) {
        throw new Error(t("settings-assistantsettings.stale_todo_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, ...patch } : i);
    } catch (e) {
      setInfo((i) => i ? { ...i, ...previous } : i);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setStaleTodoBusy(false); }
  };

  const [guardBusy, setGuardBusy] = useState(false);
  // The meeting reminders (#22603), confirmed by the hub's echo as the other meeting settings.
  const saveMeetingGuard = async (patch: { meeting_quiet_minutes?: number; meeting_limit_minutes?: number; meeting_quiet_auto_end?: boolean }) => {
    setGuardBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (r.manager !== manager || Object.entries(patch).some(([k, v]) => r[k as keyof typeof patch] !== v)) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, meeting_quiet_minutes: r.meeting_quiet_minutes, meeting_limit_minutes: r.meeting_limit_minutes, meeting_quiet_auto_end: r.meeting_quiet_auto_end } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setGuardBusy(false); }
  };

  const [meetingBusy, setMeetingBusy] = useState(false);
  const setMeetingRole = async (role: string) => {
    setMeetingBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { meeting_attendance_default: role } });
      if (r.manager !== manager || r.meeting_attendance_default !== role) throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      setInfo((i) => i ? { ...i, meeting_attendance_default: r.meeting_attendance_default } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setMeetingBusy(false); }
  };

  const [meetingCompanionBusy, setMeetingCompanionBusy] = useState(false);
  const saveMeetingCompanion = async (patch: MeetingCompanionPatch): Promise<boolean> => {
    setMeetingCompanionBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      if (r.manager !== manager) throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      if (patch.meeting_live_explainer !== undefined && r.meeting_live_explainer !== patch.meeting_live_explainer) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      if (
        patch.meeting_live_explainer_context !== undefined &&
        (r.meeting_live_explainer_context ?? "") !== patch.meeting_live_explainer_context
      ) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      if (patch.meeting_private_ask_enabled !== undefined && r.meeting_private_ask_enabled !== patch.meeting_private_ask_enabled) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      if (patch.meeting_private_ask_mode !== undefined && r.meeting_private_ask_mode !== patch.meeting_private_ask_mode) {
        throw new Error(t("settings-assistantsettings.meeting_attendance_unconfirmed"));
      }
      setInfo((i) =>
        i
          ? {
              ...i,
              meeting_live_explainer: r.meeting_live_explainer,
              meeting_live_explainer_context: r.meeting_live_explainer_context,
              meeting_private_ask_enabled: r.meeting_private_ask_enabled,
              meeting_private_ask_mode: r.meeting_private_ask_mode,
            }
          : i,
      );
      return true;
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setMeetingCompanionBusy(false);
    }
  };

  const [standingBusy, setStandingBusy] = useState(false);
  // Confirmed by the echo, like the meeting role: the picker shows the hub's value until it answers.
  const setStandingBytes = async (bytes: number) => {
    setStandingBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_extension_standing_bytes: bytes } });
      if (r.manager !== manager || r.memory_extension_standing_bytes !== bytes) throw new Error(t("settings-assistantsettings.standing_memory_unconfirmed"));
      setInfo((i) => i ? { ...i, memory_extension_standing_bytes: r.memory_extension_standing_bytes } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setStandingBusy(false); }
  };

  const [retentionBusy, setRetentionBusy] = useState(false);
  const [retentionTries, setRetentionTries] = useState(0);
  // Confirmed by the echo: the hub answers the days in effect (minutes never fewer than the recordings' own).
  const setRetention = async (field: Retention, days: number) => {
    setRetentionBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: days } });
      // Minutes never go before the text: forever while it is kept forever, else at least its days.
      const text = r.recording_text_days ?? r.recording_days;
      const want = field === "minutes_days" && days !== 0 ? (text === 0 ? 0 : Math.max(days, text ?? days)) : days;
      if (r.manager !== manager || r[field] !== want) throw new Error(t("settings-assistantsettings.retention_unconfirmed"));
      setInfo((i) => i ? { ...i, recording_days: r.recording_days, recording_audio_days: r.recording_audio_days,
        recording_text_days: r.recording_text_days, minutes_days: r.minutes_days } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setRetentionBusy(false); setRetentionTries((n) => n + 1); }
  };

  const [suggestBusy, setSuggestBusy] = useState(false);
  const setSuggestions = async (on: boolean) => {
    setSuggestBusy(true);
    setInfo((i) => (i ? { ...i, next_suggestions: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { next_suggestions: on } });
      setInfo((i) => (i ? { ...i, next_suggestions: r.next_suggestions ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, next_suggestions: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSuggestBusy(false);
    }
  };

  // Dashboards (#15017): only the owner changes it, the hub confirms the value shown
  const pagesAnnounced = useStore((s) => s.features.includes(ASSISTANT_PAGES_FEATURE));
  const [dashboardsBusy, setDashboardsBusy] = useState(false);
  const setDashboards = async (on: boolean) => {
    setDashboardsBusy(true);
    setInfo((i) => (i ? { ...i, dashboards: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { dashboards: on } });
      setInfo((i) => (i ? { ...i, dashboards: r.dashboards === true } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, dashboards: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setDashboardsBusy(false);
    }
  };

  const [interactiveBusy, setInteractiveBusy] = useState(false);
  const setInteractive = async (on: boolean) => {
    setInteractiveBusy(true);
    setInfo((i) => (i ? { ...i, claude_interactive: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { claude_interactive: on } });
      setInfo((i) => (i ? { ...i, claude_interactive: r.claude_interactive ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, claude_interactive: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInteractiveBusy(false);
    }
  };

  const [restoreBusy, setRestoreBusy] = useState<"cache" | "work" | null>(null);
  // The permanent controls were removed, not the persisted behavior. Offer only the non-default values a way back.
  const restoreAdvancedDefault = async (kind: "cache" | "work") => {
    if (!info || restoreBusy) return;
    const patch = kind === "cache" ? CACHE_KEEPALIVE_DEFAULTS : { work_guide: true, expected_work_guide: info.work_guide };
    setRestoreBusy(kind);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      const confirmed = kind === "cache"
        ? r.cache_keepalive === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive
          && r.cache_keepalive_minutes === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes
          && r.cache_keepalive_max === CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max
        : r.work_guide === true;
      if (r.manager !== manager || !confirmed) throw new Error(t("settings-assistantsettings.restore_unconfirmed"));
      setInfo((i) => i ? {
        ...i,
        ...(kind === "cache" ? {
          cache_keepalive: r.cache_keepalive,
          cache_keepalive_minutes: r.cache_keepalive_minutes,
          cache_keepalive_max: r.cache_keepalive_max,
        } : { work_guide: r.work_guide }),
      } : i);
      void refreshAssistant().catch(() => {});
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setRestoreBusy(null);
    }
  };

  const [ownerApprovalBusy, setOwnerApprovalBusy] = useState(false);
  const setOwnerApproval = async (field: "owner_reply_approval" | "persistent_owner_action_cards", on: boolean) => {
    const before = info;
    setOwnerApprovalBusy(true);
    setInfo((i) => i ? { ...i, [field]: on } : i);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: on } });
      if (r.manager !== manager || r[field] !== on) throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      setInfo((i) => i ? { ...i, [field]: r[field] } : i);
    } catch (e) {
      setInfo((i) => i && before ? { ...i, [field]: before[field] } : i);
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally { setOwnerApprovalBusy(false); }
  };
  const setOwnerApprovalPhrases = async (phrases: string[]) => {
    setOwnerApprovalBusy(true);
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { owner_reply_approval_phrases: phrases } });
      if (r.manager !== manager || JSON.stringify(r.owner_reply_approval_phrases) !== JSON.stringify(phrases)) {
        throw new Error(t("settings-assistantsettings.owner_approval_unconfirmed"));
      }
      setInfo((i) => i ? { ...i, owner_reply_approval_phrases: r.owner_reply_approval_phrases } : i);
    } catch (e) {
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
      throw e;
    } finally { setOwnerApprovalBusy(false); }
  };

  const setFolded = async (on: boolean) => {
    setFoldBusy(true);
    setInfo((i) => (i ? { ...i, main_background_folded: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_background_folded: on } });
      setInfo((i) => (i ? { ...i, main_background_folded: r.main_background_folded ?? on } : i));
      // the main conversation reads it from the store's /assistant answer
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_background_folded: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setFoldBusy(false);
    }
  };

  const [interjectBusy, setInterjectBusy] = useState(false);
  const setInterjectBackground = async (on: boolean) => {
    const before = info?.interject_background;
    if (interjectBusy || typeof before !== "boolean" || before === on) return;
    setInterjectBusy(true);
    setInfo((i) => (i ? { ...i, interject_background: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { interject_background: on } });
      if ((r.manager && r.manager !== manager) || r.interject_background !== on) {
        throw new Error(t("settings-assistantsettings.follow_up_behavior_unconfirmed"));
      }
      setInfo((i) => (i ? { ...i, interject_background: r.interject_background } : i));
      void Promise.resolve(refreshAssistant()).catch(() => {});
    } catch (e) {
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, interject_background: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setInterjectBusy(false);
    }
  };

  const setRecentTaskChats = async (on: boolean) => {
    setRecentBusy(true);
    setInfo((i) => (i ? { ...i, recent_task_chats: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { recent_task_chats: on } });
      setInfo((i) => (i ? { ...i, recent_task_chats: r.recent_task_chats ?? on } : i));
      // the sidebar reads it from the store's /assistant answer
      void refreshAssistant().catch(() => {});
    } catch (e) {
      setInfo((i) => (i ? { ...i, recent_task_chats: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setRecentBusy(false);
    }
  };

  const setQuiet = async (on: boolean) => {
    setQuietBusy(true);
    setInfo((i) => (i ? { ...i, main_tasks_quiet: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { main_tasks_quiet: on } });
      setInfo((i) => (i ? { ...i, main_tasks_quiet: r.main_tasks_quiet ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, main_tasks_quiet: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setQuietBusy(false);
    }
  };

  const [mirrorBusy, setMirrorBusy] = useState(false);
  const setApprovalMirror = async (on: boolean) => {
    setMirrorBusy(true);
    setInfo((i) => (i ? { ...i, approval_mirror_main: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { approval_mirror_main: on } });
      setInfo((i) => (i ? { ...i, approval_mirror_main: r.approval_mirror_main ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, approval_mirror_main: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setMirrorBusy(false);
    }
  };

  const [lessonsBusy, setLessonsBusy] = useState(false);
  // "Learn from finished tasks" (#12295): shown as chosen at once, taken back with the reason when the hub refuses.
  const setTaskLessons = async (on: boolean) => {
    setLessonsBusy(true);
    setInfo((i) => (i ? { ...i, task_lessons: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { task_lessons: on } });
      setInfo((i) => (i ? { ...i, task_lessons: r.task_lessons ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, task_lessons: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setLessonsBusy(false);
    }
  };

  const [waitUntilBusy, setWaitUntilBusy] = useState(false);
  const setWaitUntil = async (on: boolean) => {
    setWaitUntilBusy(true);
    setInfo((i) => (i ? { ...i, wait_until: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { wait_until: on } });
      setInfo((i) => (i ? { ...i, wait_until: r.wait_until ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, wait_until: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setWaitUntilBusy(false);
    }
  };

  const [landingGuardBusy, setLandingGuardBusy] = useState<string | null>(null);
  const setLandingGuard = async (field: "accept_goal_landing_check" | "accept_unlanded_followup_required" | "handoff_requires_structure", on: boolean) => {
    setLandingGuardBusy(field);
    setInfo((i) => (i ? { ...i, [field]: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: on } });
      setInfo((i) => (i ? { ...i, [field]: r[field] ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, [field]: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setLandingGuardBusy(null);
    }
  };

  const [decisionsWaitBusy, setDecisionsWaitBusy] = useState(false);
  // The switch goes back unless the hub says it saved this value: a page that says "waits" must not hide a default.
  const setDecisionsWait = async (on: boolean) => {
    const before = info?.direction_decisions_wait;
    setDecisionsWaitBusy(true);
    setInfo((i) => (i ? { ...i, direction_decisions_wait: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { direction_decisions_wait: on } });
      if (r.manager !== manager || r.direction_decisions_wait !== on) throw new Error(t("settings-assistantsettings.supervision_triage_unconfirmed"));
    } catch (e) {
      setInfo((i) => (i ? { ...i, direction_decisions_wait: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setDecisionsWaitBusy(false);
    }
  };

  const [dreamingBusy, setDreamingBusy] = useState(false);
  const setMemoryDreaming = async (on: boolean) => {
    const before = info?.memory_dreaming;
    setDreamingBusy(true);
    setInfo((i) => (i ? { ...i, memory_dreaming: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_dreaming: on } });
      if (r.manager !== manager || r.memory_dreaming !== on) throw new Error(t("settings-assistantsettings.memory_dreaming_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_dreaming: r.memory_dreaming } : i));
    } catch (e) {
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, memory_dreaming: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setDreamingBusy(false);
    }
  };

  const [turnDisplayBusy, setTurnDisplayBusy] = useState(false);
  const setMemoryTurnDisplay = async (on: boolean) => {
    const before = info?.memory_turn_display;
    setTurnDisplayBusy(true);
    setInfo((i) => (i ? { ...i, memory_turn_display: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { memory_turn_display: on } });
      if (r.manager !== manager || r.memory_turn_display !== on) throw new Error(t("settings-assistantsettings.memory_turn_display_unconfirmed"));
      setInfo((i) => (i ? { ...i, memory_turn_display: r.memory_turn_display } : i));
      if (sameManager(manager, shownManager())) patchAssistant({ memory_turn_display: r.memory_turn_display });
      void Promise.resolve(refreshAssistant()).catch(() => {});
    } catch (e) {
      setInfo((i) => (i && typeof before === "boolean" ? { ...i, memory_turn_display: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setTurnDisplayBusy(false);
    }
  };

  const [rotationBusy, setRotationBusy] = useState(false);
  const setRotation = async (field: RotationField, value: boolean | number) => {
    const before = info?.[field];
    if (rotationBusy || info?.manager !== manager || before === undefined || before === value) return;
    setRotationBusy(true);
    setInfo((i) => (i ? { ...i, [field]: value } : i));
    try {
      const saved = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { [field]: value } });
      if (saved.manager !== manager || saved[field] !== value) throw new Error(t("settings-assistantsettings.idle_auto_rotate_unconfirmed"));
    } catch (e) {
      setInfo((i) => (i ? { ...i, [field]: before } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setRotationBusy(false);
    }
  };

  const saveAutoCompact = async (patch: AutoCompactProfile) => {
    const saved = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
    if (!saved || typeof saved !== "object" || Array.isArray(saved)) return saved as unknown as AutoCompactProfile;
    if (saved.manager !== manager) throw new Error(t("settings-autocompact.wrong_assistant"));
    if (mountedRef.current) {
      const fields = Object.keys(patch) as (keyof AutoCompactProfile)[];
      const confirmed = Object.fromEntries(fields.map((field) => [field, saved[field]]));
      setInfo((current) => current && { ...current, ...confirmed });
    }
    return saved;
  };

  const [agentsBusy, setAgentsBusy] = useState(false);
  // One field of the Agents group (#3617, #3618, #4293, #5082, #12492): shown as chosen at once, taken back with the reason when the hub refuses.
  const setAgents = async (patch: { agent_tasks: boolean } | { close_ended_terminals: boolean } | { inbox_signals: boolean } | { inbox_todo_forward: boolean } | { main_supervises_own_tasks: boolean } | { archive_closed_days: number } | { keep_open_pr_sessions: boolean } | { archive_merged_pr_hours: number } | { idle_close_hours: number } | { done_close_minutes: number }) => {
    const before = info;
    setAgentsBusy(true);
    setInfo((i) => (i ? { ...i, ...patch } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: patch });
      // what the hub saved, when it says
      setInfo((i) => (i ? { ...i, agent_tasks: r.agent_tasks ?? i.agent_tasks, close_ended_terminals: r.close_ended_terminals ?? i.close_ended_terminals, inbox_signals: r.inbox_signals ?? i.inbox_signals, inbox_todo_forward: r.inbox_todo_forward ?? i.inbox_todo_forward, main_supervises_own_tasks: r.main_supervises_own_tasks ?? i.main_supervises_own_tasks, archive_closed_days: r.archive_closed_days ?? i.archive_closed_days, keep_open_pr_sessions: r.keep_open_pr_sessions ?? i.keep_open_pr_sessions, archive_merged_pr_hours: r.archive_merged_pr_hours ?? i.archive_merged_pr_hours, idle_close_hours: r.idle_close_hours ?? i.idle_close_hours, done_close_minutes: r.done_close_minutes ?? i.done_close_minutes } : i));
    } catch (e) {
      setInfo((i) => (i && before ? { ...i, agent_tasks: before.agent_tasks, close_ended_terminals: before.close_ended_terminals, inbox_signals: before.inbox_signals, inbox_todo_forward: before.inbox_todo_forward, main_supervises_own_tasks: before.main_supervises_own_tasks, archive_closed_days: before.archive_closed_days, keep_open_pr_sessions: before.keep_open_pr_sessions, archive_merged_pr_hours: before.archive_merged_pr_hours, idle_close_hours: before.idle_close_hours, done_close_minutes: before.done_close_minutes } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setAgentsBusy(false);
    }
  };

  const setStartRequested = async (on: boolean) => {
    setStartBusy(true);
    setInfo((i) => (i ? { ...i, start_requested_tasks: on } : i));
    try {
      const r = await scopedApi<AssistantState>("/assistant", { method: "PUT", json: { start_requested_tasks: on } });
      setInfo((i) => (i ? { ...i, start_requested_tasks: r.start_requested_tasks ?? on } : i));
    } catch (e) {
      setInfo((i) => (i ? { ...i, start_requested_tasks: !on } : i));
      toast(t("settings-assistantsettings.save_failed", { error: errorText(e) }), "error");
    } finally {
      setStartBusy(false);
    }
  };

  const loadMemory = async (generation?: number) => {
    const current = () => generation === undefined || loadGeneration.current === generation;
    try {
      const r = await scopedApi<{ files: MemoryFile[] }>("/assistant/memory?view=cards");
      if (!current()) return;
      setFiles(r.files ?? []);
      setMemoryError("");
    } catch (e) {
      if (!current()) return;
      setMemoryError(errorText(e));
      setFiles((f) => f ?? []);
    }
  };

  const load = () => {
    const generation = ++loadGeneration.current;
    const current = () => loadGeneration.current === generation;
    setError("");
    const accept = timezone.startProfileRead();
    scopedApi<AssistantState>("/assistant").then(r => {
      if (!current()) return;
      accept(r);
      if (r.manager === manager && manager === defaultId && owner === credentialOwner()) applyAssistantDictationConfig(r);
    }, (e) => { if (current()) setError(errorText(e)); });
    scopedApi<MainExecution>("/assistant?view=main-runtime").then(
      (r) => { if (current()) setExecution(r); },
      () => { if (current()) setExecution(null); },
    );
    scopedApi<{ tasks: Task[] }>("/assistant/tasks").then(
      (r) => { if (current()) setTasks(r.tasks ?? []); },
      () => { if (current()) setTasks([]); },
    );
    void loadMemory(generation);
  };
  useEffect(() => {
    load();
    return () => { loadGeneration.current++; };
  }, []);

  const machineSave = useAssistantMachine({ manager, info, setInfo, scopedApi, setError, onSaved: load });
  const machine = machines.find((m) => m.id === info?.machine_id);
  const machineName = machine?.name || info?.machine_id || "";
  // a report routed through another node than the main chat's is not this main chat's (MainRuntimeBadge's rule)
  const routed = info?.main_machine_id && execution?.machine_id && execution.machine_id !== info.main_machine_id;
  const runtime = routed ? {} : mainRuntimeDetails(info?.main, execution ?? undefined);
  const entries = useMemo(() => memoryEntries(files ?? []), [files]);
  const openEntry = useMemo(
    () => (open ? (entries.find((e) => e.file.name === open.file.name) ?? open) : null),
    [entries, open],
  );
  const readOnly = Boolean(info?.manager && info.manager !== manager);
  const on = tasks?.filter((task) => task.enabled).length ?? 0;
  const next = tasks ? upcoming(tasks, 1)[0] : undefined;
  const inboxForwardSourcesHref = `${integrationHref({ kind: "data-flow", tab: "rules" }, manager)}#inbox-todo-forward`;

  const hasMeetingsOrRecordings =
    typeof info?.dictation_transcription_mode === "string" || typeof info?.meeting_attendance_default === "string" ||
    typeof info?.meeting_transcription_extension === "string" || Array.isArray(info?.meeting_glossary) ||
    hasMeetingCompanionFields(info) ||
    (typeof info?.recording_text_days === "number" && typeof info.recording_audio_days === "number") ||
    typeof info?.recording_days === "number";
  const cacheKeepaliveCustomized = info?.cache_keepalive === true ||
    (typeof info?.cache_keepalive_minutes === "number" && info.cache_keepalive_minutes !== CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes) ||
    (typeof info?.cache_keepalive_max === "number" && info.cache_keepalive_max !== CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max);
  const workGuideCustomized = info?.work_guide === false;
  const hasAdvancedAutomation = typeof info?.main_supervises_own_tasks === "boolean" || supervisionMode !== undefined ||
    typeof info?.supervision_triage === "boolean" || supportsSupervisionDigest(info) || typeof info?.stale_todo_enabled === "boolean" || typeof info?.direction_decisions_wait === "boolean" || typeof info?.delivery_gate === "string" ||
    typeof info?.orchestration_policy === "string" || hasPromptSlim(info) || typeof info?.claude_interactive === "boolean" ||
    cacheKeepaliveCustomized || workGuideCustomized;
  const advancedAutomationCustomized = info?.main_supervises_own_tasks === true ||
    (supervisionMode !== undefined && supervisionMode !== "all") || info?.supervision_triage === true || info?.supervision_digest_enabled === true || info?.direction_decisions_wait === true ||
    (typeof info?.delivery_gate === "string" && info.delivery_gate !== "merged") ||
    (typeof info?.orchestration_policy === "string" && info.orchestration_policy !== "guided") || info?.claude_interactive === true ||
    cacheKeepaliveCustomized || workGuideCustomized;

  if (!info && !error) return <Loading />;

  return (
    <>
      {!bare && <div className="mb-6 flex items-center gap-3 px-1">
        <PersonaAvatar
          size={44}
          fallback={
            <span className="flex size-11 shrink-0 items-center justify-center rounded-full bg-ink text-surface">
              <Icon name="spark" size={18} />
            </span>
          }
        />
        <div className="min-w-0 flex-1">
          <div className="text-[15px] font-semibold text-ink">{persona.name}</div>
          <div className="truncate text-[12px] text-ink-3">{machineName ? t("settings-assistantsettings.subtitle_on", { machine: machineName }) : t("settings-assistantsettings.subtitle")}</div>
        </div>
        {machine && <Pill tone={machine.online ? "green" : undefined}>{machine.online ? t("settings-assistantsettings.online") : t("settings-assistantsettings.offline")}</Pill>}
      </div>}
      {error && <div className="mb-4 flex items-center gap-3">
        <p role="alert" className="min-w-0 flex-1 text-[13px] break-words text-red">{error}</p>
        <Button icon="retry" onClick={load}>{t("settings-assistantsettings.retry")}</Button>
      </div>}

      <SettingsChapter id="proactive" title={t("settings-toc.assistant_proactive")}>
      <Group title={t("settings-assistantsettings.proactive_title")} footer={t("settings-assistantsettings.proactive_footer")}>
        <Row
          anchor="routines"
          label={t("settings-assistantsettings.routines")}
          hint={tasks === null ? undefined : next ? t("settings-assistantsettings.next_task", { when: momentLabel(next.at, new Date()), title: next.title }) : t("settings-assistantsettings.nothing_scheduled")}
          onClick={() => navigate({ name: "routines" })}
        >
          {tasks !== null && <span>{on === 0 ? t("settings-assistantsettings.routines_off") : t("settings-assistantsettings.routines_on", { count: on })}</span>}
        </Row>
        <Row
          anchor="watches"
          label={t("assistant-watches.title")}
          hint={t("assistant-watches.settings_hint")}
          onClick={() => navigate("/routines#watches")}
        />
      </Group>

      <Group title={t("settings-assistantsettings.notifications_title")} footer={t("settings-assistantsettings.notifications_footer")}>
        <Row label={t("settings-assistantsettings.quiet_tasks")} anchor="quiet-tasks">
          <Switch on={info?.main_tasks_quiet ?? true} onChange={(on) => void setQuiet(on)} disabled={!info || quietBusy} label={t("settings-assistantsettings.quiet_tasks")} />
        </Row>
      </Group>

      <Group footer={t("settings-assistantsettings.background_folded_footer")} anchor="background-folded">
        <Row label={t("settings-assistantsettings.background_folded")}>
          <Switch on={info?.main_background_folded ?? true} onChange={(on) => void setFolded(on)} disabled={!info || foldBusy} label={t("settings-assistantsettings.background_folded")} />
        </Row>
      </Group>

      {/* Unified follow-up delivery mode across Assistant and Agents (#3278, #23266, #32511): Queue (false, default) or Steer (true); hidden on older hubs. */}
      {typeof info?.interject_background === "boolean" && (
        <Group footer={t("settings-assistantsettings.follow_up_behavior_footer")} anchor="follow-up-behavior">
          <Row label={t("settings-assistantsettings.follow_up_behavior")}>
            <select
              aria-label={t("settings-assistantsettings.follow_up_behavior")}
              value={info.interject_background ? "immediate" : "queue"}
              disabled={interjectBusy}
              className={cx(settingsFieldClass, "w-full sm:w-auto")}
              onChange={(e) => void setInterjectBackground(e.target.value === "immediate")}
            >
              <option value="queue">{t("settings-assistantsettings.follow_up_behavior_queue")}</option>
              <option value="immediate">{t("settings-assistantsettings.follow_up_behavior_immediate")}</option>
            </select>
          </Row>
        </Group>
      )}

      {typeof info?.idle_auto_rotate === "boolean" && (
        <Group anchor="main-auto-rotate" footer={t("settings-assistantsettings.idle_auto_rotate_clear")}>
          <Row label={t("settings-assistantsettings.idle_auto_rotate")} hint={t("settings-assistantsettings.idle_auto_rotate_hint")} wrapHint>
            <Switch on={info.idle_auto_rotate} onChange={(on) => void setRotation("idle_auto_rotate", on)}
              disabled={rotationBusy || info.manager !== manager} label={t("settings-assistantsettings.idle_auto_rotate")} />
          </Row>
          {info.idle_auto_rotate && ROTATION_LIMITS.map(({ field, max }) => {
            const value = info[field];
            if (typeof value !== "number") return null;
            const label = t(`settings-assistantsettings.${field}`);
            return (
              <Row key={field} label={label} hint={t(`settings-assistantsettings.${field}_hint`)} wrapHint>
                <IntegerSettingField value={value} min={1} max={max} label={label} largeTarget disabled={rotationBusy || info.manager !== manager}
                  onCommit={(limit) => void setRotation(field, limit)} />
              </Row>
            );
          })}
        </Group>
      )}

      {info?.auto_fresh_segment && (
        <Group>
          <AutoFreshSegmentControl key={manager} manager={manager} value={info.auto_fresh_segment} disabled={readOnlySession || info.manager !== manager}
            onSaved={(setting) => setInfo((current) => current && { ...current, auto_fresh_segment: setting })} />
        </Group>
      )}

      {/* Show scheduled task chats in the sidebar's Recent (#8324): only from a hub that has the setting */}
      {typeof info?.recent_task_chats === "boolean" && (
        <Group title={t("settings-assistantsettings.recent_task_chats_title")} footer={t("settings-assistantsettings.recent_task_chats_footer")} anchor="recent-task-chats">
          <Row label={t("settings-assistantsettings.recent_task_chats")}>
            <Switch on={info.recent_task_chats} onChange={(on) => void setRecentTaskChats(on)} disabled={recentBusy} label={t("settings-assistantsettings.recent_task_chats")} />
          </Row>
        </Group>
      )}

      {/* The next-message suggestion for chats without one of their own (#4644): only from a hub that has the setting */}
      {typeof info?.next_suggestions === "boolean" && (
        <Group anchor="next-suggestions" footer={t("settings-assistantsettings.next_suggestions_footer")}>
          <Row label={t("settings-assistantsettings.next_suggestions")}>
            <Switch on={info.next_suggestions} onChange={(on) => void setSuggestions(on)} disabled={suggestBusy} label={t("settings-assistantsettings.next_suggestions")} />
          </Row>
        </Group>
      )}

      {/* Dashboards (#15017): only from a hub whose default manager has them, and only for that manager */}
      {pagesAnnounced && info && manager === defaultId && (
        <Group anchor="dashboards" footer={t("settings-assistantsettings.dashboards_footer")}>
          <Row label={t("settings-assistantsettings.dashboards")}>
            <Switch on={info.dashboards === true} onChange={(on) => void setDashboards(on)} disabled={dashboardsBusy} label={t("settings-assistantsettings.dashboards")} />
          </Row>
        </Group>
      )}
      </SettingsChapter>

      <SettingsChapter id="inbox-twin" title={t("settings-inbox-twin.chapter")}>
        <PageBoundary page="inbox-twin">
          <Suspense fallback={<Loading />}>
            <InboxTwinSettings manager={manager} />
          </Suspense>
        </PageBoundary>
      </SettingsChapter>

      <SettingsChapter id="tasks-agents" title={t("settings-toc.assistant_tasks_agents")}>
      <ParkWatchAutoApprove manager={manager} profile={info} onSaved={(saved) => setInfo((current) => current ? { ...current, ...saved } : current)} />
      <WatchStallSettings manager={manager} profile={info} onSaved={(saved) => setInfo((current) => current ? { ...current, ...saved } : current)} />
      <Group anchor="dispatch-tasks" title={t("settings-assistantsettings.start_title")} footer={t("settings-assistantsettings.start_footer")}>
        <Row label={t("settings-assistantsettings.start_requested")} anchor="start-requested">
          <Switch on={info?.start_requested_tasks ?? true} onChange={(on) => void setStartRequested(on)} disabled={!info || startBusy} label={t("settings-assistantsettings.start_requested")} />
        </Row>
        <Row label={t("settings-assistantsettings.workspace_preference")} hint={t("settings-assistantsettings.workspace_hint")} wrapHint stackOnNarrow anchor="workspace-preference">
          <select aria-label={t("settings-assistantsettings.workspace_preference")} value={info?.task_workspace_preference ?? "prefer-existing"}
            disabled={!info || info.manager !== manager || workspaceBusy}
            className={cx(settingsFieldClass, "w-full sm:w-auto")}
            onChange={(e) => void setWorkspacePreference(e.target.value as "prefer-existing" | "prefer-new")}>
            <option value="prefer-existing">{t("settings-assistantsettings.workspace_prefer_existing")}</option>
            <option value="prefer-new">{t("settings-assistantsettings.workspace_prefer_new")}</option>
          </select>
        </Row>
        {info?.agent_reply_wake_default && (
          <Row label={t("settings-assistantsettings.reply_wake_default")} hint={t("settings-assistantsettings.reply_wake_default_hint")} wrapHint stackOnNarrow anchor="reply-wake-default">
            <select aria-label={t("settings-assistantsettings.reply_wake_default")}
              value={info.agent_reply_wake_default}
              disabled={!info || info.manager !== manager || replyWakeBusy}
              className={cx(settingsFieldClass, "w-full sm:w-auto")}
              onChange={(e) => void setReplyWakeDefault(e.target.value as "immediate" | "deferred" | "none")}>
              <option value="immediate">{t("settings-assistantsettings.reply_wake_immediate")}</option>
              <option value="deferred">{t("settings-assistantsettings.reply_wake_deferred")}</option>
              <option value="none">{t("settings-assistantsettings.reply_wake_none")}</option>
            </select>
          </Row>
        )}
        <WorkspaceCleanupRetentionRow
          value={info?.workspace_cleanup_retention}
          reclaimOnPRMerged={info?.workspace_reclaim_on_pr_merged}
          reclaimOnArchive={info?.workspace_reclaim_on_archive}
          disabled={!info || info.manager !== manager || workspaceRetentionBusy}
          policyDisabled={!info || info.manager !== manager || workspaceRetentionBusy}
          manager={manager}
          machines={machines}
          onChange={(val) => void setWorkspaceCleanupRetention(val)}
          onPolicyChange={(patch) => void setWorkspaceCleanupPolicy(patch)}
        />
        <TaskTrust manager={manager} machineName={(id) => machines.find((machine) => machine.id === id)?.name || id} />
      </Group>

      {info?.manager === manager && info.workspace_naming_version === WORKSPACE_NAMING_VERSION && (
        <PageBoundary page="workspace-naming">
          <Suspense fallback={<Group anchor="workspace-naming"><Loading /></Group>}>
            <WorkspaceNaming
              manager={manager}
              owner={owner}
              version={info.workspace_naming_version}
              anchor="workspace-naming"
            />
          </Suspense>
        </PageBoundary>
      )}

      {info && (
        <TaskAttentionSettingsCard
          manager={manager}
          initialSettings={info}
          onPrefsSaved={(patch) => setInfo((current) => (current ? { ...current, ...patch } : current))}
        />
      )}

      <Group>
        <Row icon="plug" label={t("settings-nav.tab_integrations")}
          onClick={() => navigate(integrationHref({ kind: "list" }, manager))} />
      </Group>

      {workspaceSettingsInModule && (
        <Group anchor="task-workspace-settings" title={t("settings-assistantsettings.task_workspace_moved_title")}>
          <a
            data-settings-row="task-workspace-moved"
            data-task-workspace-moved=""
            href={BASE + taskWorkspaceHref}
            onClick={(e) => {
              if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
              e.preventDefault();
              navigate(taskWorkspaceHref);
            }}
            className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
          >
            <div className="min-w-0 flex-1">
              <div className="truncate text-meta text-ink">{t("settings-assistantsettings.task_workspace_moved_label")}</div>
              <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-assistantsettings.task_workspace_moved_hint")}</div>
            </div>
            <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
          </a>
        </Group>
      )}

      {/* Everyday Agent follow-up and retention. Internal supervision and orchestration controls live below in Advanced automation. */}
      {(supportsAgentAutoNaming(info) || typeof info?.agent_tasks === "boolean" || typeof info?.close_ended_terminals === "boolean" || agentCardSupervision !== undefined || typeof info?.inbox_signals === "boolean" || typeof info?.inbox_todo_forward === "boolean" || typeof info?.idle_close_hours === "number" || typeof info?.done_close_minutes === "number" || typeof info?.archive_closed_days === "number" || typeof info?.keep_open_pr_sessions === "boolean" || typeof info?.archive_merged_pr_hours === "number") && info && (
        <Group anchor="agents" title={t("settings-assistantsettings.agents_title")}>
          {supportsAgentAutoNaming(info) && <AgentAutoNaming info={info} manager={manager} owner={owner}
            onSaved={(patch) => setInfo((current) => current ? { ...current, ...patch } : current)} />}
          {typeof info.agent_tasks === "boolean" && (
            <Row label={t("settings-assistantsettings.agent_tasks")} hint={t("settings-assistantsettings.agent_tasks_hint")} wrapHint>
              <Switch on={info.agent_tasks} onChange={(on) => void setAgents({ agent_tasks: on })} disabled={agentsBusy} label={t("settings-assistantsettings.agent_tasks")} />
            </Row>
          )}
          {/* closing an Agent's terminal when its session ends (#10355): off by default, only from a hub that has it */}
          {typeof info.wait_until === "boolean" && (
            <Row anchor="wait-until" label={t("settings-assistantsettings.wait_until")} hint={t("settings-assistantsettings.wait_until_hint")} wrapHint>
              <Switch on={info.wait_until} onChange={(on) => void setWaitUntil(on)} disabled={waitUntilBusy || info.manager !== manager} label={t("settings-assistantsettings.wait_until")} />
            </Row>
          )}
          {typeof info.close_ended_terminals === "boolean" && (
            <Row label={t("settings-assistantsettings.close_ended_terminals")} hint={t("settings-assistantsettings.close_ended_terminals_hint")} wrapHint>
              <Switch on={info.close_ended_terminals} onChange={(on) => void setAgents({ close_ended_terminals: on })} disabled={agentsBusy} label={t("settings-assistantsettings.close_ended_terminals")} />
            </Row>
          )}
          {/* Which ordinary Agents' cards go to a supervisor first (#22285; older switch #20354): main_only by default, only from a hub that has it */}
          {agentCardSupervision !== undefined && (
            <Row anchor="agent-card-supervision" label={t("settings-assistantsettings.agent_card_supervision")} hint={t("settings-assistantsettings.agent_card_supervision_hint")} wrapHint stackOnNarrow>
              <select aria-label={t("settings-assistantsettings.agent_card_supervision")} value={agentCardSupervision}
                disabled={info.manager !== manager || agentCardSupervisionBusy}
                className={settingsFieldClass}
                onChange={(e) => void setAgentCardSupervision(e.target.value)}>
                {!agentCardSupervisionChoices.includes(agentCardSupervision) && <option value={agentCardSupervision} disabled>{agentCardSupervision}</option>}
                {agentCardSupervisionChoices.map((scope) => <option key={scope} value={scope}>{t(`settings-assistantsettings.agent_card_supervision_${scope}`)}</option>)}
              </select>
            </Row>
          )}
          {typeof info.inbox_signals === "boolean" && (
            <Row label={t("settings-assistantsettings.inbox_signals")} hint={t("settings-assistantsettings.inbox_signals_hint")} wrapHint>
              <Switch on={info.inbox_signals} onChange={(on) => void setAgents({ inbox_signals: on })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_signals")} />
            </Row>
          )}
          {typeof info.inbox_todo_forward === "boolean" && (
            hasInboxSources ? (
              <a
                data-settings-row="inbox-todo-forward"
                href={BASE + inboxForwardSourcesHref}
                onClick={(e) => {
                  if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
                  e.preventDefault();
                  navigate(inboxForwardSourcesHref);
                }}
                className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
              >
                <div className="min-w-0 flex-1">
                  <div className="truncate text-meta text-ink">{t("settings-assistantsettings.inbox_todo_forward")}</div>
                  <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-assistantsettings.inbox_todo_forward_moved_hint")}</div>
                </div>
                <div className="flex shrink-0 items-center gap-2 text-label text-ink-2">
                  <span>{t(info.inbox_todo_forward ? "settings-assistantsettings.inbox_todo_forward_on" : "settings-assistantsettings.inbox_todo_forward_off")}</span>
                  <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
                </div>
              </a>
            ) : (
              <Row anchor="inbox-todo-forward" label={t("settings-assistantsettings.inbox_todo_forward")} hint={t("settings-assistantsettings.inbox_todo_forward_hint")} wrapHint>
                <Switch on={info.inbox_todo_forward} onChange={(on) => void setAgents({ inbox_todo_forward: on })} disabled={agentsBusy} label={t("settings-assistantsettings.inbox_todo_forward")} />
              </Row>
            )
          )}
          {typeof info.idle_close_hours === "number" && (
            <Row label={t("settings-assistantsettings.idle_close")} hint={t("settings-assistantsettings.idle_close_hint")} wrapHint>
              <IntegerSettingField value={info.idle_close_hours} max={MAX_IDLE_HOURS} disabled={agentsBusy} label={t("settings-assistantsettings.idle_close")} onCommit={(hours) => void setAgents({ idle_close_hours: hours })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.idle_close_unit")}</span>
            </Row>
          )}
          {typeof info.done_close_minutes === "number" && (
            <Row label={t("settings-assistantsettings.done_close")} hint={t("settings-assistantsettings.done_close_hint")} wrapHint>
              <IntegerSettingField value={info.done_close_minutes} max={MAX_DONE_MINUTES} disabled={agentsBusy} label={t("settings-assistantsettings.done_close")} onCommit={(minutes) => void setAgents({ done_close_minutes: minutes })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.done_close_unit")}</span>
            </Row>
          )}
          {typeof info.archive_closed_days === "number" && (
            <Row label={t("settings-assistantsettings.archive_closed")} hint={t("settings-assistantsettings.archive_closed_hint")} wrapHint>
              <IntegerSettingField value={info.archive_closed_days} disabled={agentsBusy} label={t("settings-assistantsettings.archive_closed")} onCommit={(days) => void setAgents({ archive_closed_days: days })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.archive_closed_unit")}</span>
            </Row>
          )}
          {typeof info.keep_open_pr_sessions === "boolean" && (
            <Row label={t("settings-assistantsettings.keep_open_pr_sessions")} hint={t("settings-assistantsettings.keep_open_pr_sessions_hint")} wrapHint>
              <Switch on={info.keep_open_pr_sessions} onChange={(on) => void setAgents({ keep_open_pr_sessions: on })} disabled={agentsBusy} label={t("settings-assistantsettings.keep_open_pr_sessions")} />
            </Row>
          )}
          {typeof info.archive_merged_pr_hours === "number" && (
            <Row label={t("settings-assistantsettings.archive_merged_pr")} hint={t("settings-assistantsettings.archive_merged_pr_hint")} wrapHint>
              <IntegerSettingField value={info.archive_merged_pr_hours} max={MAX_MERGED_PR_HOURS} disabled={agentsBusy} label={t("settings-assistantsettings.archive_merged_pr")} onCommit={(hours) => void setAgents({ archive_merged_pr_hours: hours })} />
              <span className="whitespace-nowrap">{t("settings-assistantsettings.archive_merged_pr_unit")}</span>
            </Row>
          )}
        </Group>
      )}

      {hasAdvancedAutomation && info && (
        <div data-settings-group="advanced-automation">
          <Disclosure
            title={t("settings-assistantsettings.advanced_automation")}
            badge={advancedAutomationCustomized ? t("settings-assistantsettings.advanced_automation_customized") : undefined}
            open={advancedOpen}
            onToggle={() => setAdvancedOpen((open) => !open)}
          >
            <Group>
              {typeof info.main_supervises_own_tasks === "boolean" && (
                <Row anchor="main-supervises" label={t("settings-assistantsettings.main_supervises")} hint={t("settings-assistantsettings.main_supervises_hint")} wrapHint>
                  <Switch on={info.main_supervises_own_tasks} onChange={(on) => void setAgents({ main_supervises_own_tasks: on })} disabled={agentsBusy} label={t("settings-assistantsettings.main_supervises")} />
                </Row>
              )}
              {supervisionMode !== undefined && (
                <Row label={t("settings-assistantsettings.auto_supervision_mode")} hint={t("settings-assistantsettings.auto_supervision_mode_hint")} wrapHint stackOnNarrow anchor="auto-supervision-mode">
                  <select aria-label={t("settings-assistantsettings.auto_supervision_mode")} value={supervisionMode}
                    disabled={info.manager !== manager || supervisionBusy}
                    className={settingsFieldClass}
                    onChange={(e) => void setSupervisionMode(e.target.value)}>
                    {!supervisionChoices.includes(supervisionMode) && <option value={supervisionMode} disabled>{supervisionMode}</option>}
                    {supervisionChoices.map((m) => <option key={m} value={m}>{t(`settings-assistantsettings.auto_supervision_mode_${m}`)}</option>)}
                  </select>
                </Row>
              )}
              {typeof info.supervision_triage === "boolean" && (
                <Row label={t("settings-assistantsettings.supervision_triage")} hint={t("settings-assistantsettings.supervision_triage_hint")} wrapHint anchor="supervision-triage">
                  <Switch on={info.supervision_triage} onChange={(on) => void setSupervisionTriage(on)} disabled={info.manager !== manager || supervisionTriageBusy} label={t("settings-assistantsettings.supervision_triage")} />
                </Row>
              )}
              <SupervisionDigestRows
                info={info}
                disabled={info.manager !== manager || digestBusy}
                onSave={(patch) => void saveDigest(patch)}
              />
              {supportsStaleTodo && (
                <Row label={t("settings-assistantsettings.stale_todo_enabled")} hint={t("settings-assistantsettings.stale_todo_enabled_hint")} wrapHint wrapLabel stackOnNarrow anchor="stale-todo-enabled">
                  <Switch on={info.stale_todo_enabled === true} onChange={(on) => void saveStaleTodo({ stale_todo_enabled: on })}
                    disabled={info.manager !== manager || staleTodoBusy} label={t("settings-assistantsettings.stale_todo_enabled")} />
                </Row>
              )}
              {supportsStaleTodo && info.stale_todo_enabled && ([
                { field: "stale_todo_after_minutes", labelKey: "stale_todo_supervisor", fallback: 1440 },
                { field: "stale_todo_brief_after_minutes", labelKey: "stale_todo_brief", fallback: 4320 },
                { field: "stale_todo_owner_after_minutes", labelKey: "stale_todo_owner", fallback: 10080 },
              ] as const).map(({ field, labelKey, fallback }) => {
                const label = t(`settings-assistantsettings.${labelKey}`);
                const anchor = field.replaceAll("_", "-");
                return (
                  <Row key={field} label={label} hint={t(`settings-assistantsettings.${labelKey}_hint`)} wrapHint wrapLabel stackOnNarrow anchor={anchor}>
                    <IntegerSettingField value={info[field] ?? fallback} min={1} max={10080} disabled={info.manager !== manager || staleTodoBusy}
                      label={label} largeTarget onCommit={(minutes) => void saveStaleTodo({ [field]: minutes })} />
                    <span className="whitespace-nowrap">{t("settings-assistantsettings.supervision_digest_minutes")}</span>
                  </Row>
                );
              })}
              {typeof info.direction_decisions_wait === "boolean" && (
                <Row anchor="direction-decisions-wait" label={t("settings-assistantsettings.direction_decisions_wait")} hint={t("settings-assistantsettings.direction_decisions_wait_hint")} wrapHint wrapLabel stackOnNarrow>
                  <Switch on={info.direction_decisions_wait} disabled={info.manager !== manager || decisionsWaitBusy} onChange={(on) => void setDecisionsWait(on)} label={t("settings-assistantsettings.direction_decisions_wait")} />
                </Row>
              )}
              {typeof info.delivery_gate === "string" && (
                <>
                  <Row label={t("settings-assistantsettings.delivery_gate")} hint={t("settings-assistantsettings.delivery_gate_hint")} wrapHint stackOnNarrow anchor="delivery-gate">
                    <select aria-label={t("settings-assistantsettings.delivery_gate")} value={info.delivery_gate}
                      disabled={info.manager !== manager || deliveryBusy}
                      className={settingsFieldClass}
                      onChange={(e) => void setDeliveryGate(e.target.value)}>
                      {!(DELIVERY_GATES as readonly string[]).includes(info.delivery_gate) && <option value={info.delivery_gate} disabled>{info.delivery_gate}</option>}
                      {DELIVERY_GATES.map((gate) => <option key={gate} value={gate}>{t(`settings-assistantsettings.delivery_gate_${gate}`)}</option>)}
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
                <Row anchor="accept-goal-landing-check" label={t("settings-assistantsettings.accept_goal_landing_check")} hint={t("settings-assistantsettings.accept_goal_landing_check_hint")} wrapHint>
                  <Switch on={info.accept_goal_landing_check} disabled={info.manager !== manager || landingGuardBusy === "accept_goal_landing_check"} onChange={(on) => void setLandingGuard("accept_goal_landing_check", on)} label={t("settings-assistantsettings.accept_goal_landing_check")} />
                </Row>
              )}
              {typeof info.accept_unlanded_followup_required === "boolean" && (
                <Row anchor="accept-unlanded-followup" label={t("settings-assistantsettings.accept_unlanded_followup_required")} hint={t("settings-assistantsettings.accept_unlanded_followup_required_hint")} wrapHint>
                  <Switch on={info.accept_unlanded_followup_required} disabled={info.manager !== manager || landingGuardBusy === "accept_unlanded_followup_required"} onChange={(on) => void setLandingGuard("accept_unlanded_followup_required", on)} label={t("settings-assistantsettings.accept_unlanded_followup_required")} />
                </Row>
              )}
              {typeof info.handoff_requires_structure === "boolean" && (
                <Row anchor="handoff-requires-structure" label={t("settings-assistantsettings.handoff_requires_structure")} hint={t("settings-assistantsettings.handoff_requires_structure_hint")} wrapHint>
                  <Switch on={info.handoff_requires_structure} disabled={info.manager !== manager || landingGuardBusy === "handoff_requires_structure"} onChange={(on) => void setLandingGuard("handoff_requires_structure", on)} label={t("settings-assistantsettings.handoff_requires_structure")} />
                </Row>
              )}
              {typeof info.orchestration_policy === "string" && (
                <OrchestrationPolicyRow
                  value={info.orchestration_policy}
                  notice={info.orchestration_policy_notice}
                  disabled={info.manager !== manager || orchestrationBusy}
                  onSelect={(policy) => void setOrchestrationPolicy(policy)}
                />
              )}
              <PromptSlimRows
                info={info}
                disabled={info.manager !== manager || orchestrationBusy}
                busyField={promptSlimBusy}
                onChange={(field, on) => void setPromptSlim(field, on)}
              />
              {typeof info.claude_interactive === "boolean" && (
                <Row anchor="claude-interactive" label={t("settings-assistantsettings.claude_interactive")} hint={t("settings-assistantsettings.claude_interactive_footer")} wrapHint stackOnNarrow>
                  <Switch on={info.claude_interactive} onChange={(on) => void setInteractive(on)} disabled={interactiveBusy} label={t("settings-assistantsettings.claude_interactive")} />
                </Row>
              )}
              {cacheKeepaliveCustomized && (
                <Row anchor="cache-keepalive" label={t("settings-assistantsettings.cache_keepalive")}
                  hint={t("settings-assistantsettings.cache_keepalive_warning") + " " + t("settings-assistantsettings.cache_keepalive_current", {
                    state: t(info.cache_keepalive === false ? "settings-configuration.off" : "settings-configuration.on"),
                    minutes: info.cache_keepalive_minutes ?? CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_minutes,
                    max: info.cache_keepalive_max ?? CACHE_KEEPALIVE_DEFAULTS.cache_keepalive_max,
                  })}
                  wrapHint stackOnNarrow>
                  <Button size="sm" className="pointer-coarse:min-h-11" busy={restoreBusy === "cache"} disabled={info.manager !== manager}
                    aria-label={`${t("settings-assistantsettings.restore_default")}: ${t("settings-assistantsettings.cache_keepalive")}`}
                    onClick={() => void restoreAdvancedDefault("cache")}>
                    {t("settings-assistantsettings.restore_default")}
                  </Button>
                </Row>
              )}
              {workGuideCustomized && (
                <Row anchor="work-guide" label={t("settings-assistantsettings.work_guide")} hint={t("settings-configuration.off")} wrapHint stackOnNarrow>
                  <Button size="sm" className="pointer-coarse:min-h-11" busy={restoreBusy === "work"} disabled={info.manager !== manager}
                    aria-label={`${t("settings-assistantsettings.restore_default")}: ${t("settings-assistantsettings.work_guide")}`}
                    onClick={() => void restoreAdvancedDefault("work")}>
                    {t("settings-assistantsettings.restore_default")}
                  </Button>
                </Row>
              )}
            </Group>
          </Disclosure>
        </div>
      )}
      </SettingsChapter>

      <SettingsChapter id="models-permissions" title={t("settings-toc.assistant_models_permissions")}>
      <Group title={t("settings-nav.tab_model_config")}>
        <a href={BASE + settingsHref("models", "agent.new", false, null, "model-config")} className="flex items-center justify-between px-4 py-3 text-[13px] text-ink hover:bg-hover">
          <span>{t("settings-assistantsettings.task_models")}</span><Icon name="chevronRight" size={12} className="text-ink-3" />
        </a>
        <a href={BASE + settingsHref("models", "assistant", false, null, "model-config")} className="flex items-center justify-between px-4 py-3 text-[13px] text-ink hover:bg-hover">
          <span>{t("settings-assistantsettings.main_chat_model")}</span><Icon name="chevronRight" size={12} className="text-ink-3" />
        </a>
        {/* the background supervisor's own model (#5082): only from a hub that has it */}
        {typeof info?.main_supervises_own_tasks === "boolean" && (
          <a href={BASE + settingsHref("models", SUPERVISE_PURPOSE, false, null, "model-config")} className="flex items-center justify-between px-4 py-3 text-[13px] text-ink hover:bg-hover">
            <span>{t("settings-assistantsettings.background_supervisor_model")}</span><Icon name="chevronRight" size={12} className="text-ink-3" />
          </a>
        )}
      </Group>

      <Group title={t("settings-assistantsettings.default_permissions")} footer={t("settings-assistantsettings.default_permissions_hint")}>
        <Row label={<span className="flex flex-wrap items-center gap-1.5">{t("settings-assistantsettings.default_permissions")}<SettingMetaBadge kind="nextSession" /></span>} anchor="default-permissions">
          <select aria-label={t("settings-assistantsettings.default_permissions")} value={info?.default_permission_mode ?? ""} disabled={!info || info.manager !== manager || permissionBusy}
            className={settingsFieldClass}
            onChange={(e) => void setPermission(e.target.value)}>
            <option value="" disabled>{t("settings-assistantsettings.default_permissions_unset")}</option>
            {permissionModes().map((mode) => <option key={mode.id} value={mode.id}>{mode.title}</option>)}
          </select>
        </Row>
        <Row label={t("settings-assistantsettings.readonly_mode")} hint={t("settings-assistantsettings.readonly_mode_hint")} wrapHint stackOnNarrow anchor="readonly-mode">
          <select aria-label={t("settings-assistantsettings.readonly_mode")} value={info?.readonly_mode ?? "sandbox"}
            disabled={!info || info.manager !== manager || readonlyBusy}
            className={settingsFieldClass}
            onChange={(e) => void setReadonlyMode(e.target.value as "sandbox" | "prompt")}>
            <option value="sandbox">{t("settings-assistantsettings.readonly_mode_sandbox")}</option>
            <option value="prompt">{t("settings-assistantsettings.readonly_mode_prompt")}</option>
          </select>
        </Row>
      </Group>

      {typeof info?.approval_mirror_main === "boolean" && (
        <Group anchor="approval-routing">
          <Row label={t("settings-assistantsettings.approval_mirror_main")} hint={t("settings-assistantsettings.approval_mirror_main_hint")} wrapHint stackOnNarrow anchor="approval-mirror-main">
            <Switch on={info.approval_mirror_main} onChange={(on) => void setApprovalMirror(on)} disabled={mirrorBusy || info.manager !== manager} label={t("settings-assistantsettings.approval_mirror_main")} />
          </Row>
        </Group>
      )}
      </SettingsChapter>

      {info && <AutoCompactSettings key={manager} profile={info} readOnly={info.manager !== manager} onSave={saveAutoCompact} />}

      <SettingsChapter id="outbound-auth" title={t("settings-toc.assistant_outbound_auth")}>
      <PageBoundary page="outbound-messages">
        <Suspense fallback={<Loading />}>
          <OutboundMessages manager={manager} changed={outboundChanged} />
        </Suspense>
      </PageBoundary>
      {typeof info?.owner_reply_approval === "boolean" && typeof info.persistent_owner_action_cards === "boolean" && Array.isArray(info.owner_reply_approval_phrases) && (
        <Group anchor="owner-reply-approval" title={t("settings-assistantsettings.owner_approval_title")} footer={t("settings-assistantsettings.owner_approval_footer")}>
          <Row label={t("settings-assistantsettings.owner_approval_switch")} hint={t("settings-assistantsettings.owner_approval_switch_hint")} wrapHint>
            <Switch on={info.owner_reply_approval} onChange={(on) => void setOwnerApproval("owner_reply_approval", on)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_switch")} />
          </Row>
          <Row label={t("settings-assistantsettings.owner_approval_persistent")} hint={t("settings-assistantsettings.owner_approval_persistent_hint")} wrapHint>
            <Switch on={info.persistent_owner_action_cards} onChange={(on) => void setOwnerApproval("persistent_owner_action_cards", on)} disabled={ownerApprovalBusy} label={t("settings-assistantsettings.owner_approval_persistent")} />
          </Row>
          <OwnerApprovalPhrasesField value={info.owner_reply_approval_phrases} disabled={ownerApprovalBusy} onSave={setOwnerApprovalPhrases} />
        </Group>
      )}

      <PageBoundary page="standing-authorizations">
        <Suspense fallback={<Group title={t("settings-standing.title")}><Loading /></Group>}>
          <StandingAuthorizations key={outboundRevision} manager={manager} />
        </Suspense>
      </PageBoundary>
      </SettingsChapter>

      {hasMeetingsOrRecordings && (
        <SettingsChapter id="meetings-recordings" title={t("settings-toc.assistant_meetings_recordings")}>
          {typeof info?.dictation_transcription_mode === "string" && <Group anchor="voice-dictation" title={t("settings-assistantsettings.dictation_title")}
            footer={info.dictation_transcription_mode === "device" ? undefined : t(info.dictation_transcription_ready ? "settings-assistantsettings.dictation_ready" : info.dictation_transcription_mode === "hub" ? "settings-assistantsettings.dictation_not_ready_hub" : "settings-assistantsettings.dictation_not_ready")}>
            <Row label={t("settings-assistantsettings.dictation_engine")}>
              <select aria-label={t("settings-assistantsettings.dictation_engine")} className={settingsInputClass} disabled={info.manager !== manager || dictationBusy} value={info.dictation_transcription_mode} onChange={e => void setDictation("dictation_transcription_mode", e.target.value)}>
                {(["auto", "hub", "device"] as const).map(mode => <option key={mode} value={mode}>{t(`settings-assistantsettings.dictation_${mode}`)}</option>)}
              </select>
            </Row>
            {info.dictation_transcription_mode !== "device" && <Row label={t("settings-assistantsettings.dictation_service")}>
              <select aria-label={t("settings-assistantsettings.dictation_service")} className={settingsInputClass} disabled={info.manager !== manager || dictationBusy} value={info.dictation_transcription_extension ?? ""} onChange={e => void setDictation("dictation_transcription_extension", e.target.value)}>
                <option value="">{t("settings-assistantsettings.dictation_default")}</option>
                {speechServices.filter(ext => !ext.manager || ext.manager === manager).flatMap(ext => (ext.contributes?.transcription ?? []).map(id => <option key={`${ext.id}/${id}`} value={`${ext.id}/${id}`}>{ext.name}{(ext.contributes?.transcription?.length ?? 0) > 1 ? ` · ${id}` : ""}</option>))}
                {!!info.dictation_transcription_extension && !speechServices.some(ext => `${ext.id}/` === info.dictation_transcription_extension?.split("/")[0] + "/" && ext.contributes?.transcription?.includes(info.dictation_transcription_extension?.split("/")[1] ?? "")) && <option value={info.dictation_transcription_extension}>{t("settings-assistantsettings.dictation_service_missing")}</option>}
              </select>
            </Row>}
          </Group>}
          {typeof info?.meeting_attendance_default === "string" && (
            <Group anchor="meetings" title={t("settings-assistantsettings.meetings_title")} footer={t("settings-assistantsettings.meeting_attendance_footer")}>
              <Row label={t("settings-assistantsettings.meeting_attendance")}>
                <select aria-label={t("settings-assistantsettings.meeting_attendance")} value={info.meeting_attendance_default} disabled={info.manager !== manager || meetingBusy}
                  className={settingsFieldClass}
                  onChange={(e) => void setMeetingRole(e.target.value)}>
                  {/* A role this page does not know yet stays shown as it is, not as the first option. */}
                  {!(MEETING_ROLES as readonly string[]).includes(info.meeting_attendance_default) && <option value={info.meeting_attendance_default} disabled>{info.meeting_attendance_default}</option>}
                  {MEETING_ROLES.map((role) => <option key={role} value={role}>{t(`settings-assistantsettings.meeting_attendance_${role}`)}</option>)}
                </select>
              </Row>
            </Group>
          )}
          {/* the meeting transcription's service and glossary (M12): the hub's, shared with the iPhone */}
          {(typeof info?.meeting_transcription_extension === "string" || Array.isArray(info?.meeting_glossary)) && (
            <Group anchor="meeting-transcription" title={t("settings-assistantsettings.meeting_transcription_title")}>
              {typeof info?.meeting_transcription_extension === "string" && (
                <MeetingServiceRow value={info.meeting_transcription_extension} services={speechServices} manager={manager} disabled={info.manager !== manager || meetingTxBusy}
                  onChange={(v) => void saveMeetingTranscription({ meeting_transcription_extension: v })} />
              )}
              {Array.isArray(info?.meeting_glossary) && (
                <MeetingGlossaryRow terms={info.meeting_glossary} disabled={info.manager !== manager || meetingTxBusy} onSave={(terms) => saveMeetingTranscription({ meeting_glossary: terms })} />
              )}
            </Group>
          )}
          {hasMeetingCompanionFields(info) && (
            <Group anchor="meeting-companion" title={t("settings-assistantsettings.meeting_companion_title")} footer={t("settings-assistantsettings.meeting_companion_models_hint")}>
              <MeetingCompanionRows
                liveExplainer={info?.meeting_live_explainer}
                liveExplainerContext={info?.meeting_live_explainer_context}
                privateAskEnabled={info?.meeting_private_ask_enabled}
                privateAskMode={info?.meeting_private_ask_mode}
                disabled={info?.manager !== manager || meetingCompanionBusy}
                onSave={saveMeetingCompanion}
              />
            </Group>
          )}
          {/* the reminders while a meeting records (#22603): hub transcription bills by the second */}
          {typeof info?.meeting_quiet_minutes === "number" && typeof info.meeting_limit_minutes === "number" && (
            <Group anchor="meeting-reminders" title={t("settings-assistantsettings.meeting_reminders_title")} footer={t("settings-assistantsettings.meeting_reminders_footer")}>
              <Row label={t("settings-assistantsettings.meeting_quiet_reminder")}>
                <select aria-label={t("settings-assistantsettings.meeting_quiet_reminder")} className={settingsFieldClass} value={info.meeting_quiet_minutes}
                  disabled={info.manager !== manager || guardBusy} onChange={(e) => void saveMeetingGuard({ meeting_quiet_minutes: Number(e.target.value) })}>
                  {withValue(MEETING_QUIET_CHOICES, info.meeting_quiet_minutes).map((m) => <option key={m} value={m}>{reminderWords(m)}</option>)}
                </select>
              </Row>
              <Row label={t("settings-assistantsettings.meeting_limit_reminder")}>
                <select aria-label={t("settings-assistantsettings.meeting_limit_reminder")} className={settingsFieldClass} value={info.meeting_limit_minutes}
                  disabled={info.manager !== manager || guardBusy} onChange={(e) => void saveMeetingGuard({ meeting_limit_minutes: Number(e.target.value) })}>
                  {withValue(MEETING_LIMIT_CHOICES, info.meeting_limit_minutes).map((m) => <option key={m} value={m}>{reminderWords(m)}</option>)}
                </select>
              </Row>
              <Row label={t("settings-assistantsettings.meeting_quiet_auto_end")}>
                <Switch on={info.meeting_quiet_auto_end === true} onChange={(on) => void saveMeetingGuard({ meeting_quiet_auto_end: on })}
                  disabled={info.manager !== manager || guardBusy || info.meeting_quiet_minutes === 0} label={t("settings-assistantsettings.meeting_quiet_auto_end")} />
              </Row>
            </Group>
          )}

          {typeof info?.recording_text_days === "number" && typeof info.recording_audio_days === "number" ? (
            // A hub with separate audio and text retentions (#16412).
            <Group anchor="recordings" title={t("settings-assistantsettings.recordings_title")} footer={t("settings-assistantsettings.recordings_footer_split")}>
              <DaysRow field="recording_audio_days" label={t("settings-assistantsettings.recording_audio_days")} value={info.recording_audio_days} tries={retentionTries}
                disabled={info.manager !== manager || retentionBusy} onSave={(days) => void setRetention("recording_audio_days", days)} />
              <DaysRow field="recording_text_days" label={t("settings-assistantsettings.recording_text_days")} value={info.recording_text_days} tries={retentionTries}
                disabled={info.manager !== manager || retentionBusy} onSave={(days) => void setRetention("recording_text_days", days)} />
              {typeof info.minutes_days === "number" && <DaysRow field="minutes_days" label={t("settings-assistantsettings.minutes_days")} value={info.minutes_days} tries={retentionTries}
                disabled={info.manager !== manager || retentionBusy} onSave={(days) => void setRetention("minutes_days", days)} />}
            </Group>
          ) : typeof info?.recording_days === "number" && (
            // A manager from before minutes_days (#3780) deletes a recording's minutes with it: only one that says the minutes'
            // days promises they stay longer.
            <Group anchor="recordings" title={t("settings-assistantsettings.recordings_title")}
              footer={t(typeof info.minutes_days === "number" ? "settings-assistantsettings.recordings_footer" : "settings-assistantsettings.recordings_footer_with_minutes")}>
              <DaysRow field="recording_days" label={t("settings-assistantsettings.recording_days")} value={info.recording_days} tries={retentionTries}
                disabled={info.manager !== manager || retentionBusy} onSave={(days) => void setRetention("recording_days", days)} />
              {typeof info.minutes_days === "number" && <DaysRow field="minutes_days" label={t("settings-assistantsettings.minutes_days")} value={info.minutes_days} tries={retentionTries}
                disabled={info.manager !== manager || retentionBusy} onSave={(days) => void setRetention("minutes_days", days)} />}
            </Group>
          )}
        </SettingsChapter>
      )}

      <SettingsChapter id="memory-repos" title={t("settings-toc.assistant_memory_repos")}>
      <Group anchor="knows" title={t("settings-assistantsettings.knows_title")} footer={t("settings-assistantsettings.knows_footer")}>
        {info && <AboutMe notesSaves={notesSaves} info={info} readOnly={readOnly} onSaved={(notes) => setInfo((i) => (i ? { ...i, notes, notes_effective: notes.trim() } : i))} />}
        <div className="flex items-center gap-2 px-4 pt-3 pb-1.5">
          <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.memory")}</span>
          {files && entries.length > 0 && <span className="text-[11.5px] text-ink-3 tabular-nums">{t("settings-assistantsettings.memory_count", { count: entries.length })}</span>}
        </div>
        {files === null ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : entries.length === 0 ? (
          <p className="px-4 py-4 text-[12.5px] leading-relaxed text-ink-3">{memoryError ? t("settings-assistantsettings.memory_load_failed", { error: memoryError }) : t("settings-assistantsettings.memory_empty")}</p>
        ) : (
          entries.map((e) => <MemoryRow key={e.file.name} e={e} onOpen={() => setOpen(e)} />)
        )}
      </Group>

      {typeof info?.memory_turn_display === "boolean" && (
        <Group anchor="memory-turn-display">
          <Row label={t("settings-assistantsettings.memory_turn_display")} hint={t("settings-assistantsettings.memory_turn_display_hint")} wrapHint>
            <Switch
              on={info.memory_turn_display}
              onChange={(on) => void setMemoryTurnDisplay(on)}
              disabled={turnDisplayBusy || info.manager !== manager}
              label={t("settings-assistantsettings.memory_turn_display")}
            />
          </Row>
        </Group>
      )}

      {typeof info?.memory_dreaming === "boolean" && (
        <Group anchor="memory-dreaming" footer={t("settings-assistantsettings.memory_dreaming_footer")}>
          <Row label={t("settings-assistantsettings.memory_dreaming")} hint={t("settings-assistantsettings.memory_dreaming_hint")} wrapHint>
            <Switch
              on={info.memory_dreaming}
              onChange={(on) => void setMemoryDreaming(on)}
              disabled={dreamingBusy || info.manager !== manager}
              label={t("settings-assistantsettings.memory_dreaming")}
            />
          </Row>
          <MemoryDreams manager={manager} owner={owner} saving={dreamingBusy} readOnly={info.manager !== manager}
            onMemoryChanged={() => void loadMemory()} />
        </Group>
      )}

      {/* The memory extension's always-included memory (docs/assistant/health.md "Budgets"): only from a hub that has the choice. */}
      {typeof info?.memory_extension_standing_bytes === "number" && (
        <Group anchor="standing-memory" footer={t("settings-assistantsettings.standing_memory_footer")}>
          <Row label={t("settings-assistantsettings.standing_memory")} hint={t("settings-assistantsettings.standing_memory_hint")} wrapHint>
            <select aria-label={t("settings-assistantsettings.standing_memory")} value={String(info.memory_extension_standing_bytes)} disabled={info.manager !== manager || standingBusy}
              className={settingsFieldClass}
              onChange={(e) => void setStandingBytes(Number(e.target.value))}>
              {/* A value this page does not know stays shown as it is, not as the first option. */}
              {!(STANDING_MEMORY_BYTES as readonly number[]).includes(info.memory_extension_standing_bytes) && <option value={String(info.memory_extension_standing_bytes)} disabled>{info.memory_extension_standing_bytes}</option>}
              {STANDING_MEMORY_BYTES.map((bytes) => <option key={bytes} value={String(bytes)}>{t(`settings-assistantsettings.standing_memory_${bytes / 1024}kb`)}</option>)}
            </select>
          </Row>
        </Group>
      )}

      {!workspaceSettingsInModule && (
        <DirectionNotes deps={directionNotes} readOnly={readOnly} onOpenPermissions={() => {
          const select = document.querySelector<HTMLSelectElement>('[data-settings-row="default-permissions"] select');
          select?.scrollIntoView?.({ block: "center" });
          select?.focus({ preventScroll: true });
        }} />
      )}

      {/* Learning from finished tasks (#12295): off by default, only from a hub that has it; the lessons are on each
          project's page in Knowledge */}
      {typeof info?.task_lessons === "boolean" && (
        <Group anchor="task-lessons" footer={t("settings-assistantsettings.task_lessons_footer")}>
          <Row label={t("settings-assistantsettings.task_lessons")} hint={t("settings-assistantsettings.task_lessons_hint")} wrapHint>
            <Switch on={info.task_lessons} onChange={(on) => void setTaskLessons(on)} disabled={lessonsBusy || info.manager !== manager} label={t("settings-assistantsettings.task_lessons")} />
          </Row>
        </Group>
      )}

      <PageBoundary page="repositories">
        <Suspense fallback={<Group title={t("settings-repositories.title")}><Loading /></Group>}>
          <Repositories
            manager={manager}
            owner={owner}
            defaultExpanded={
              settingsHash === "repositories" ||
              settingsHash === "repository-mirror-defaults" ||
              revealAnchor === "repositories" ||
              revealAnchor === "repository-mirror-defaults"
            }
          />
        </Suspense>
      </PageBoundary>
      {!workspaceSettingsInModule && taskContracts && (
        <Group anchor="task-workspace-enable">
          <a
            data-task-workspace-enable-cta=""
            href={BASE + taskWorkspaceHref}
            onClick={(e) => {
              if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey || e.button !== 0) return;
              e.preventDefault();
              navigate(taskWorkspaceHref);
            }}
            className="flex items-center justify-between gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
          >
            <div className="min-w-0 flex-1">
              <div className="truncate text-meta text-ink">{t("settings-assistantsettings.task_workspace_enable_label")}</div>
              <div className="mt-0.5 text-submeta leading-snug text-ink-3">{t("settings-assistantsettings.task_workspace_enable_hint")}</div>
            </div>
            <Icon name="chevronRight" size={12} stroke={2} className="shrink-0 text-ink-3" />
          </a>
        </Group>
      )}


      <SkillsGroup manager={manager} />

      <Group
        anchor="runs-on"
        title={t("settings-assistantsettings.runs_on_title")}
        footer={machineName ? t("settings-assistantsettings.runs_on_footer", { machine: machineName }) : t("settings-assistantsettings.runs_on_none")}
      >
        <Row
          label={t("settings-assistantsettings.machine")}
          anchor="runs-on-machine"
          hint={machines.length > 0 ? t("settings-assistantsettings.machine_hint") : undefined}
          wrapHint
          stackOnNarrow={machines.length > 0}
        >
          <AssistantMachineControl
            manager={manager}
            info={info}
            machines={machines}
            saving={machineSave.saving}
            onChange={(nextId) => void machineSave.save(nextId)}
          />
        </Row>
        {runtime.place && (
          <Row label={t("settings-assistantsettings.main_place")}>
            <span data-main-runtime-place className="max-w-[220px] truncate" title={runtime.place}>{runtime.place}</span>
          </Row>
        )}
        {runtime.runtime && (
          <Row label={t("settings-assistantsettings.main_runtime")} hint={runtime.note} wrapHint>
            <span data-main-runtime-tool className="max-w-[220px] truncate" title={runtime.runtime}>{runtime.runtime}</span>
          </Row>
        )}
        <Row label={t("settings-assistantsettings.cwd")} mono anchor="runs-on-cwd">
          <span className="max-w-[300px] truncate" title={info?.cwd}>{info?.cwd || "~/.persona/assistant"}</span>
        </Row>
        {info && <AssistantTimezone profile={info} timezone={timezone} />}
      </Group>

      </SettingsChapter>

      {openEntry && (
        <MemoryDialog
          scopedApi={scopedApi}
          key={openEntry.file.name}
          entry={openEntry}
          readOnly={readOnly}
          onClose={() => setOpen(null)}
          onChanged={() => void loadMemory()}
        />
      )}
      <AutonomousConfirmDialog
        open={autonomousConfirmOpen}
        busy={orchestrationBusy}
        onCancel={() => setAutonomousConfirmOpen(false)}
        onConfirm={() => void confirmAutonomousPolicy()}
      />
      <DefaultPermissionConfirmDialog
        open={permissionConfirmOpen}
        busy={permissionBusy}
        onCancel={() => setPermissionConfirmOpen(false)}
        onConfirm={confirmPermission}
      />
    </>
  );
}

/** A whole number (days, or hours), 0 to `max` (`MAX_ARCHIVE_DAYS` by default): saved when the field is left or Enter is
 *  pressed, and only when it changed; anything else goes back to the saved value. */
function OwnerApprovalPhrasesField({ value, disabled, onSave }: { value: string[]; disabled: boolean; onSave: (phrases: string[]) => Promise<void> }) {
  const [draft, setDraft] = useState(value.join("\n"));
  const [saving, setSaving] = useState(false);
  useEffect(() => { if (!saving) setDraft(value.join("\n")); }, [value, saving]);
  const phrases = draft.split("\n").map((phrase) => phrase.trim()).filter(Boolean);
  const changed = JSON.stringify(phrases) !== JSON.stringify(value);
  const save = async () => {
    setSaving(true);
    try { await onSave(phrases); } catch { /* the parent shows the confirmed value and the error */ } finally { setSaving(false); }
  };
  return <div className="px-4 py-3">
    <label className="mb-2 block text-meta font-medium text-ink" htmlFor="owner-approval-phrases">{t("settings-assistantsettings.owner_approval_phrases")}</label>
    <textarea id="owner-approval-phrases" aria-label={t("settings-assistantsettings.owner_approval_phrases")} className={cx(textareaClass, "min-h-24 font-mono")}
      value={draft} disabled={disabled || saving} onChange={(e) => setDraft(e.target.value)} />
    <div className="mt-2 flex items-center gap-3">
      <p className="min-w-0 flex-1 text-label leading-relaxed text-ink-3">{t("settings-assistantsettings.owner_approval_phrases_hint")}</p>
      <Button disabled={disabled || saving || !changed || phrases.length === 0} onClick={() => void save()}>{t("settings-assistantsettings.owner_approval_save_phrases")}</Button>
    </div>
  </div>;
}

function IntegerSettingField({ value, min = 0, max = MAX_ARCHIVE_DAYS, disabled, label, largeTarget, onCommit }: { value: number; min?: number; max?: number; disabled?: boolean; label: string; largeTarget?: boolean; onCommit: (value: number) => void }) {
  const [draft, setDraft] = useState(String(value));
  const [was, setWas] = useState(value);
  if (was !== value) {
    // the hub's answer (or a refused change taken back) replaces what is typed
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

/** "About me": what Persona is told about you. Until saved here it shows hub.json's text; saving (even empty) makes this the
 *  one. Saved with "Save", and when leaving the page with changes. */
function AboutMe({
  notesSaves,
  info,
  readOnly = false,
  onSaved,
}: {
  notesSaves: ReturnType<typeof aboutMeSaves>;
  info: AssistantState;
  readOnly?: boolean;
  onSaved: (notes: string) => void;
}) {
  const original = info.notes ?? info.notes_effective ?? "";
  const [text, setText] = useState(() => (readOnly ? original : notesSaves.pending?.value ?? notesSaves.saved ?? original));
  const [base, setBase] = useState(() => (readOnly ? original : notesSaves.saved ?? original));
  const [busy, setBusy] = useState(false);
  const changed = text !== base;
  const latest = useRef({ text, changed });
  latest.current = { text, changed };
  const readOnlyRef = useRef(readOnly);
  readOnlyRef.current = readOnly;
  const wasReadOnlyRef = useRef(readOnly);
  const editor = useRef({ generation: 0, mounted: false });
  const onSavedRef = useRef(onSaved);
  onSavedRef.current = onSaved;

  useEffect(() => {
    if (readOnly) {
      setText(original);
      setBase(original);
      latest.current = { text: original, changed: false };
    } else if (wasReadOnlyRef.current) {
      const nextBase = notesSaves.saved ?? original;
      const nextText = notesSaves.pending?.value ?? nextBase;
      setBase(nextBase);
      setText(nextText);
      latest.current = { text: nextText, changed: nextText !== nextBase };
    }
    wasReadOnlyRef.current = readOnly;
  }, [readOnly, original, notesSaves]);

  const acknowledge = useCallback(
    async (value: string, promise: Promise<boolean>, quiet: boolean, notify = true) => {
      if (readOnlyRef.current) return;
      const generation = editor.current.generation;
      if (editor.current.mounted) setBusy(true);
      const current = () => notesSaves.current(generation) && (quiet || editor.current.mounted);
      try {
        const ok = await promise;
        if (!current() || readOnlyRef.current) return;
        if (!ok) {
          if (notify || latest.current.text === value) {
            toast(
              t("settings-assistantsettings.about_save_failed", {
                error: t("settings-assistantsettings.memory_read_only"),
              }),
              "error",
            );
          }
          return;
        }
        if (editor.current.mounted) {
          // Acknowledging A advances the baseline only; a newer edited B stays dirty.
          setBase(value);
          onSavedRef.current(value);
          void refreshAssistant().catch(() => {});
        }
        if (notify) toast(t(quiet ? "settings-assistantsettings.about_saved" : "settings-assistantsettings.saved_new_chats"), "ok");
      } catch (e) {
        if (current() && !readOnlyRef.current && (notify || latest.current.text === value)) {
          toast(t("settings-assistantsettings.about_save_failed", { error: errorText(e) }), "error");
        }
      } finally {
        if (current() && editor.current.mounted) setBusy(false);
      }
    },
    [notesSaves],
  );
  const save = useCallback(
    (value = text, quiet = false) => {
      if (readOnlyRef.current) return Promise.resolve();
      return acknowledge(value, notesSaves.save(value), quiet);
    },
    [acknowledge, notesSaves, text],
  );

  useEffect(() => {
    editor.current = { generation: notesSaves.attach(), mounted: true };
    // A remount may have read the hub before its predecessor's queued write committed.
    if (!readOnlyRef.current) {
      const pending = notesSaves.pending;
      if (pending) void acknowledge(pending.value, pending.promise, true, false);
      else if (notesSaves.saved !== undefined) {
        setBase(notesSaves.saved);
        onSavedRef.current(notesSaves.saved);
      }
    }
    return () => {
      editor.current.mounted = false;
      const { text: value, changed: dirty } = latest.current;
      if (!readOnlyRef.current && (dirty || (notesSaves.pending && notesSaves.pending.value !== value))) {
        void acknowledge(value, notesSaves.save(value), true);
      }
      notesSaves.detach();
    };
  }, [acknowledge, notesSaves]);

  return (
    <div className="px-4 py-3">
      <div className="mb-2 flex items-center gap-2">
        <span className="flex-1 text-[13px] font-medium text-ink">{t("settings-assistantsettings.about_me")}</span>
        {info.notes === undefined && original && <span className="text-[11px] text-ink-3">{t("settings-assistantsettings.from_hub")}</span>}
      </div>
      <textarea
        className={cx(textareaClass, "min-h-[132px]")}
        rows={6}
        value={text}
        disabled={readOnly}
        aria-label={t("settings-assistantsettings.about_me")}
        placeholder={t("settings-assistantsettings.about_placeholder")}
        onChange={(e) => {
          if (!readOnlyRef.current) setText(e.target.value);
        }}
      />
      <div className="mt-2 flex items-start gap-3">
        <p className="min-w-0 flex-1 text-[11.5px] leading-relaxed text-ink-3">
          {t("settings-assistantsettings.about_note")}
          {info.notes === undefined && original ? t("settings-assistantsettings.about_note_hub") : ""}
        </p>
        {changed && (
          <Button
            tone="quiet"
            disabled={busy || readOnly}
            onClick={() => {
              if (!readOnlyRef.current) setText(base);
            }}
          >
            {t("settings-assistantsettings.revert")}
          </Button>
        )}
        <Button tone="primary" busy={busy} disabled={readOnly || !changed} onClick={() => void save()}>
          {t("common.save")}
        </Button>
      </div>
    </div>
  );
}

/** One retention in days (#3780): saved on Enter or on leaving the field, and only as a whole number within the hub's
 *  bounds (said under it otherwise). The field shows the hub's value again after every try (`tries`), so a refused,
 *  unconfirmed or raised one (minutes never below the recordings' days) shows what is in effect. */
function DaysRow({ field, label, value, tries, disabled, onSave }: { field: Retention; label: string; value: number; tries: number; disabled: boolean; onSave: (days: number) => void }) {
  const { min, max } = RETENTION[field];
  const canForever = field !== "recording_days";
  const savedForever = canForever && value === 0;
  const [forever, setForever] = useState(savedForever);
  const [draft, setDraft] = useState(String(value));
  useEffect(() => { setDraft(String(value)); setForever(savedForever); }, [value, tries, savedForever]);
  const reset = () => { setDraft(String(value)); setForever(savedForever); };
  const days = Number(draft.trim());
  const valid = forever || /^\d+$/.test(draft.trim()) && days >= min && days <= max;
  const commit = () => {
    if (forever || !valid || disabled) return;
    if (days !== value) onSave(days);
    else setDraft(String(value));
  };
  return (
    <Row label={label} hint={valid ? undefined : t("settings-assistantsettings.days_range", { min, max })}>
      {canForever && <select aria-label={label} value={forever ? "forever" : "days"} disabled={disabled}
        className={settingsInputClass} onChange={(e) => {
          if (e.target.value === "forever") {
            if (!savedForever) onSave(0);
            else reset();
          } else {
            // Exposing the editor must not shorten retention before the user commits their intended days.
            setDraft(String(value || 365));
            setForever(false);
          }
        }}>
        <option value="forever">{t("settings-assistantsettings.forever")}</option>
        <option value="days">{t("settings-assistantsettings.days_unit")}</option>
      </select>}
      {!forever && <input type="number" inputMode="numeric" min={min} max={max} step={1} aria-label={label} aria-invalid={!valid || undefined}
        value={draft} disabled={disabled} onChange={(e) => setDraft(e.target.value)} onBlur={commit}
        onKeyDown={(e) => { if (e.key === "Enter") commit(); else if (e.key === "Escape") reset(); }}
        className={`${settingsInputClass} max-w-20 text-right tabular-nums`} />}
      {field === "recording_days" && <span>{t("settings-assistantsettings.days_unit")}</span>}
    </Row>
  );
}
