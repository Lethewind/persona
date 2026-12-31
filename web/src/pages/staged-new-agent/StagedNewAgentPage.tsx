// Staged New Agent conversation page (/agents/new): Codex-inspired empty conversation canvas with a
// pre-session configuration strip (computer, workspace/folder, options, quick empty start) directly
// above a unified ChatView-style composer. Zero sessions are created on the hub until the user sends
// a first message or clicks the quick empty-start action.
import { Fragment, Suspense, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { agentId, providerAgent } from "../../lib/agent-kind";
import { agySpecAccount, isAgyAccount, usesAgyAccount } from "../../lib/agy-account-group";
import { api, ApiError, credentialOwner, enc, errorText, getToken, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { base64File, pickAttachment, releaseAttachments, type LocalAttachment } from "../../lib/attachments";
import { MAX_RUNS } from "../../lib/compare-runs";
import { startCompare } from "../../lib/compare-runner";
import { withContexts } from "../../lib/context-xml";
import { useScopedMachines } from "../../lib/current-assistant";
import { CODEX_APP_SOURCE, projectsFolder, startsInDesktopApp } from "../../lib/desktop-start";
import type { DraftImage } from "../../lib/drafts";
import { currentHosts, engineName, startHosts } from "../../lib/engines";
import { blockedByComputer, pickOfSpec, plainEngine, runtimeLabel, type CombinationVerdict, type ExecutionSpec } from "../../lib/execution";
import { isWindowsDriveRoot, normalizeWindowsFolder, orderRecentFolders, pathBreadcrumbs } from "../../lib/folder-picker";
import { baseName, shortPath } from "../../lib/format";
import { MAX_PICTURE_SOURCE } from "../../lib/image-limits";
import { initialLauncher, launcherBlock } from "../../lib/launcher-health";
import {
  defaultModel, effortChoices, effortRule, fitEffort, followedBinding, inlineTextStart, launcherAgent, listedModel,
  listedModes, machineLaunchers, nativeOmpStart, pickerLauncher, startCatalogHost, startPicks, tierLeftOut,
  type MachineLaunchers, type OrchestratorConfig, type PickerTier, type UnavailableLauncher,
} from "../../lib/launcher-models";
import { lazyPage } from "../../lib/lazy-page";
import type { ContextRef } from "../../lib/links";
import { machinePath } from "../../lib/machine-route";
import { defaultManager, otherManager, stampedHeaders, useKnownDefault } from "../../lib/manager-choice";
import type { PlacementRecommendation } from "../../lib/machine-resources";
import { modelPurpose, modelSummary, type ModelBinding } from "../../lib/model-config";
import type { ModelPickerIntent } from "../../lib/model-switch";
import { browserStartKeys, launchAgent, type NewAgentPreset } from "../../lib/new-agent";
import { formatFollowDetail, resolveFollowBinding, resolvedStartModel } from "../../lib/new-agent-follow";
import { hostListChoice, hostListKey, listedHost } from "../../lib/new-agent-host";
import { choiceCarries, type ModelChoice } from "../../lib/new-agent-panel";
import {
  firstStartBlocker, forgetMissingFolder, isBotFolder, isResolvingTildeFolder, machineHistory, recentDirFolder, recentSessionFolder,
  usableProjectFolder, validAbsoluteFolder, type AdvancedBlockerField,
} from "../../lib/new-agent-start";
import { whenStarted } from "../../lib/new-agent-started";
import { opensAsOrcaChat, type DefaultOpens } from "../../lib/orca-chat";
import { isOrchestratorModelId, normalizeOrchestratorConfig, resolveOrchestratorRoleDefaults, validateRoleModelInput } from "../../lib/orchestrator-models";
import {
  formatRecommendationSummary, rankMachinesByRecommendation, resolveAutoMachineName,
} from "../../lib/placement-recommend";
import { AUTO_MACHINE } from "../../lib/plan-edits";
import { launcherTitle, namedLauncher, namesFromProviders, providerLabel, type Named } from "../../lib/provider-names";
import { providersPath } from "../../lib/readiness";
import {
  clearRecentSetups, forgetSetup, formHolds, loadRecentSetups, machineModel, recentCards, rememberSetup,
  setupKey, setupTime, type RecentCard, type RecentSetup,
} from "../../lib/recent-setups";
import { navigate } from "../../lib/router";
import { effortTitle, modeTitle, permissionModes } from "../../lib/session-actions";
import { readModels } from "../../lib/session-models";
import { startSpeedOptions, startSpeedTier } from "../../lib/session-speed";
import { settingsHref } from "../../lib/settings-href";
import { getState, useStore } from "../../lib/store";
import type { Launcher } from "../../lib/types";
import { startingWith, typedFolder } from "../../lib/typed-folder";
import { startBlocked, ultracodeStartOffered } from "../../lib/ultracode";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import type { UIPlacementFormFactor } from "../../lib/ui-placements-projection";
import { hasFinePointer, PHONE, useMedia } from "../../lib/viewport";
import { useWorkspaceCatalog, type HostWorkspace } from "../../lib/workspace-catalog";
import { workspaceTarget } from "../../lib/workspace-catalog-more";
import { directoryKey } from "../../lib/workspace-directory";
import { startChoices, startGroups } from "../../lib/workspace-start";
import type { WorkspaceTarget } from "../../lib/workspace-target";
import { addAgentWorktree, agentBranch, agentNameHint, worktreeStatus, type WorktreeStatus } from "../../lib/worktree";
import { useNewAgentSlotSurface } from "../../core/new-agent-slot-surface";
import { Button, cx, EASE, IconButton, Pill, Spinner, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ProviderName } from "../../ui/ProviderName";
import { ViewableAttachmentTray } from "../../ui/ViewableAttachmentTray";
import { ForwardBar } from "../../views/chat/ForwardBar";
import { UltracodeStartRow } from "../../views/chat/UltracodeControls";
import { resolveComposerLayout } from "../../views/chat/composer-layout/resolve";
import { ExecutionCheck } from "../../views/execution/ExecutionCheck";
import { useExecutionCatalog } from "../../views/execution/hooks";
import { blockedText, specText } from "../../views/execution/VerdictNote";
import { LauncherBlockedHelp } from "../../views/LauncherBlockedHelp";
import { useAddComputer } from "../../views/machines/AddComputerEntry";
import { NewAgentModel, useModelList } from "../../views/NewAgentModel";
import { OrchestratorPickers } from "../../views/settings/OrchestratorPickers";
import { AnchoredPopover } from "./AnchoredPopover";
import { FolderSelector, type DirsSnapshot, type DriveRoot } from "./FolderPopover";
import {
  AGENTS_LAUNCH_COMPARE_RUNS,
  AGENTS_LAUNCH_EMPTY_START,
  AGENTS_LAUNCH_ENGINE_HOST,
  AGENTS_LAUNCH_MACHINE,
  AGENTS_LAUNCH_WORKSPACE,
  AGENTS_LAUNCH_WORKTREE,
  projectAgentsLaunchBar,
  type AgentsLaunchBarControlID,
} from "./launch-bar-layout";
import { MachineRecommendationStrip, MachineSelector, type MachineChipOption } from "./MachinePopover";
import { MoreOptionsSelector } from "./MoreOptionsPopover";
import { PermissionModeControl } from "./PermissionModeControl";
import { RecentSetupsGrid } from "./RecentSetupsGrid";
import { StartProblem } from "./StartProblem";
import { aboutComputer, foundNowhere, lacksLauncher, useAutoComputer } from "./useAutoComputer";
import { useFirstMessageDraft } from "./useFirstMessageDraft";

const ForwardGroupBar = lazyPage(() => import("../../views/chat/ForwardGroup").then((m) => m.ForwardGroupBar));

const draftImageFile = (img: DraftImage) => base64File(img.name, img.mime, img.data);

/** Classifies a launcher's permission-mode controls so preset picks and rendering share one rule (#8261, #17239). */
function launcherPermissionKinds(agent: string, entry: Launcher | undefined, nativeOmp = false) {
  const listed = listedModes(entry);
  const agyModes = agent === "agy" ? listed : undefined;
  const claudeModes = effortRule(agent) === "any" && (Boolean(agyModes) || !listed);
  const providerModes = claudeModes || nativeOmp ? undefined : listed;
  return { agyModes, claudeModes, providerModes };
}

type OpenPopover = null | "machine" | "folder" | "more" | "permission" | "host" | "runs";

export interface StagedNewAgentPageProps {
  /** Mobile sidebar drawer toggle when rendered as the /agents/new page. */
  onToggleSidebar?: () => void;
  /** Optional preset delivered by openNewAgent(preset). */
  preset?: NewAgentPreset | null;
  /** Monotonic revision bumped on each openNewAgent trigger so repeated triggers re-apply cleanly. */
  presetRev?: number;
  /** Called after starting or clearing a preset. */
  onClose?: () => void;
  /** Defaults to true for the routed page; false unmounts/resets ephemeral state for controlled harnesses. */
  open?: boolean;
}

export function StagedNewAgentRoute(props: StagedNewAgentPageProps) {
  return <StagedNewAgentPage {...props} />;
}

export function StagedNewAgentPage({
  open = true,
  onToggleSidebar,
  onClose,
  preset,
  presetRev = 0,
}: StagedNewAgentPageProps) {
  const active = open !== false;
  const scopedMachines = useScopedMachines();
  const sourceMachine = useStore((s) => preset?.continuation && s.machines.find((m) => m.id === preset.machineId));
  const machines = useMemo(
    () => (sourceMachine && !scopedMachines.some((m) => m.id === sourceMachine.id) ? [...scopedMachines, sourceMachine] : scopedMachines),
    [scopedMachines, sourceMachine],
  );
  const online = useMemo(() => machines.filter((m) => m.online), [machines]);
  const loaded = useStore((s) => s.loaded);
  const none = loaded && machines.length === 0;
  const adding = useAddComputer();

  const [mid, setRawMid] = useState(() => localStorage.getItem("new.machine") ?? "");
  const [autoMachine, setAutoMachine] = useState(() => !preset?.machineId && !preset?.workspace);
  const autoMachineRef = useRef(autoMachine);
  autoMachineRef.current = autoMachine;
  const picked = online.find((m) => m.id === mid);
  const windowsMachine = picked?.os?.toLowerCase() === "windows";

  const [cwd, setCwd] = useState("");
  const [cwdFor, setCwdFor] = useState("");
  const [dirsSettledFor, setDirsSettledFor] = useState("");
  const [resolvedFolder, setResolvedFolder] = useState<{ key: string; path: string } | null>(null);
  const [cwdPicked, setCwdPicked] = useState(false);

  type CwdAutoStage = "manual" | "empty" | "home" | "session" | "saved" | "recent";
  const [cwdAutoStage, setCwdAutoStage] = useState<CwdAutoStage>("manual");
  const cwdAutoRef = useRef<{ mid: string; stage: CwdAutoStage }>({ mid: "", stage: "manual" });
  const setCwdAuto = (machineId: string, stage: CwdAutoStage) => {
    cwdAutoRef.current = { mid: machineId, stage };
    setCwdAutoStage(stage);
  };
  const pickCwd = (dir: string) => {
    setCwd(dir);
    setCwdPicked(true);
    setCwdAuto(mid, "manual");
  };

  const [naming, setNaming] = useState(false);
  const [workspace, setWorkspace] = useState<WorkspaceTarget | null>(null);
  const [workspacePicked, setWorkspacePicked] = useState(false);
  const [launcher, setLauncher] = useState("");
  const [launchers, setLaunchers] = useState<Launcher[]>([]);
  const [skipped, setSkipped] = useState<UnavailableLauncher[]>([]);
  const [providerNames, setProviderNames] = useState<Named[]>([]);
  const [unified, setUnified] = useState(true);
  const [modelDefault, setModelDefault] = useState("");
  const [configured, setConfigured] = useState<ModelBinding | null>(null);
  const [readingLaunchers, setLoadingModels] = useState(false);
  const [readingHost, setReadingHost] = useState(false);
  const loadingModels = readingLaunchers || readingHost;
  const [launchersOf, setLaunchersOf] = useState("");
  const [launchersHost, setLaunchersHost] = useState("");
  const [hostAttempt, setHostAttempt] = useState(0);
  const hostLists = useRef(new Map<string, MachineLaunchers>());
  const purposeRead = useRef<Awaited<ReturnType<typeof modelPurpose>> | null>(null);
  const [unread, setUnread] = useState<{ mid: string; reason: string } | null>(null);
  const readLaunchersAgain = useRef(() => {});
  const [helpFor, setHelpFor] = useState("");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [orchestrator, setOrchestrator] = useState<OrchestratorConfig | undefined>(undefined);
  const [executionRoute, setExecutionRoute] = useState<{ runtime?: string; channel?: string }>({});
  useEffect(() => setExecutionRoute({}), [mid]);
  const explicitRoute = !launcher && Boolean(executionRoute.runtime || executionRoute.channel);
  const [tiers, setTiers] = useState<PickerTier[]>([]);
  const [tier, setTier] = useState<PickerTier | null>(null);
  const [execBlocked, setExecBlocked] = useState(false);
  const [execBlock, setExecBlock] = useState<CombinationVerdict | null>(null);
  const [dropped, setDropped] = useState<{ name: string; computer: string; engine?: string } | null>(null);
  const hostCarry = useRef<(ModelChoice & { tier: PickerTier | null }) | null>(null);
  const readThisTime = useRef(new Set<string>());
  const [ultracode, setUltracode] = useState(false);
  const [speedChoice, setSpeedChoice] = useState<{ key: string; value: string }>();
  const features = useStore((s) => s.features);
  const [mode, setMode] = useState("");
  const [providerMode, setProviderMode] = useState("");
  const [defaultOpens, setDefaultOpens] = useState<DefaultOpens | undefined>();
  const presetModeRestore = useRef<{ mode: string; providerMode: string } | null>(null);
  const chooseMode = (next: string) => {
    modeChosen.current = true;
    holdAuto();
    presetModeRestore.current = null;
    setMode(next);
  };
  const chooseProviderMode = (next: string) => {
    holdAuto();
    presetModeRestore.current = null;
    setProviderMode(next);
  };
  const [host, setHost] = useState("");
  const { useNewAgentSlots } = useNewAgentSlotSurface();
  const newAgentSlots = useNewAgentSlots(active, mid);
  const [dirs, setDirs] = useState<DirsSnapshot | null>(null);
  const [dirsPrefix, setDirsPrefix] = useState("");
  const [browse, setBrowse] = useState("");
  const [folderView, setFolderView] = useState<"browse" | "recent">("browse");
  const [driveRoots, setDriveRoots] = useState<DriveRoot[]>([]);
  const [drivesView, setDrivesView] = useState(false);
  const [driveRootsLoading, setDriveRootsLoading] = useState(false);
  const [driveRootsError, setDriveRootsError] = useState("");
  const [driveRootsRetry, setDriveRootsRetry] = useState(0);
  const driveRequest = useRef(0);
  const driveMachine = useRef(mid);
  const [follow, setFollow] = useState({ text: "", typed: false });
  const typing = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(typing.current), []);

  const typeCwd = (text: string) => {
    holdAuto();
    pickCwd(text);
    setFolderView("browse");
    clearTimeout(typing.current);
    typing.current = setTimeout(() => {
      setFollow({ text, typed: true });
      setBrowse("");
    }, 250);
  };
  const followFilled = (dir: string) => {
    clearTimeout(typing.current);
    setFollow({ text: dir, typed: false });
    setBrowse("");
    setFolderView("browse");
  };
  const navigateFolder = (dir: string) => {
    clearTimeout(typing.current);
    const next = windowsMachine ? normalizeWindowsFolder(dir) : dir;
    holdAuto();
    pickCwd(next);
    setBrowse(next);
    setDrivesView(false);
    setFolderView("browse");
  };
  const resetDriveChoices = useCallback(() => {
    driveRequest.current++;
    setDriveRoots([]);
    setDriveRootsLoading(false);
    setDriveRootsError("");
    setDrivesView(false);
  }, []);
  useLayoutEffect(() => {
    driveMachine.current = mid;
    resetDriveChoices();
  }, [mid, resetDriveChoices]);
  const clearCwd = () => {
    setCwd("");
    setCwdPicked(false);
    setCwdAuto(mid, "manual");
    followFilled("");
  };

  const [loadingDirs, setLoadingDirs] = useState(false);
  const { prompt, revision: promptRevision, open: openDraft, type: typePrompt, clearSent: clearSentPrompt } = useFirstMessageDraft(preset);
  const keys = useMemo(browserStartKeys, []);
  const [attachments, setAttachments] = useState<LocalAttachment[]>([]);
  const [forwards, setForwards] = useState<ContextRef[]>([]);
  const [dragging, setDragging] = useState(false);
  const fileInput = useRef<HTMLInputElement>(null);
  const submitted = useRef(false);
  const preparation = useRef<AbortController | null>(null);
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const knownDefault = useKnownDefault();
  const pickedMachine = machines.find((m) => m.id === mid);
  const hosts = pickedMachine ? startHosts(pickedMachine) : [];
  const hostDefault = pickedMachine ? currentHosts(pickedMachine).default : "";
  const presetHost = preset?.machineId === mid && preset.host && hosts.includes(preset.host) ? preset.host : "";
  const firstListHost = listedHost(presetHost, hostDefault);
  const continuationTodo = preset?.continuation?.todo;
  const manager = pickedMachine?.manager || knownDefault || defaultManager();
  const purposeManager = otherManager(pickedMachine?.manager);
  const dispatchHeaders = useMemo(() => stampedHeaders(purposeManager), [purposeManager]);
  // Auto asks for the launcher this start runs. Never the default a computer's own list names: it can differ from one
  // computer to the next, and Auto would go back and forth between them. The last one asked for stays while the next
  // computer's launchers are read, when the form holds none.
  const [newAgentLauncher, setNewAgentLauncher] = useState<string>();
  const askedLauncher = useRef<string | undefined>(undefined);
  if (askedLauncher.current === undefined || (launchersOf === mid && !loadingModels)) {
    askedLauncher.current = (explicitRoute ? agySpecAccount(executionRoute) : unified && launcher) || newAgentLauncher;
  }
  // Of a route picked by hand the hub is not asked: its answer is about another engine, and a move would drop the route.
  const askedForThis = !explicitRoute || Boolean(agySpecAccount(executionRoute));
  const [autoStaysOn, setAutoStaysOn] = useState("");
  /** The computer was changed by the person, not by Auto (choosing Auto, or the link to its computer, is the person's). */
  const changedByHand = useRef(false);
  /** An Antigravity account was picked by hand: a move to another computer asks for one there. */
  const pickedAccount = useRef(isAgyAccount(preset?.launcher));
  /** A permission mode was chosen on this page: a move the page offers takes it along, whatever the next computer
   *  remembers. One that only this computer remembers stays here. */
  const modeChosen = useRef(false);
  const modeCarry = useRef<string | null>(null);
  /** Something was chosen for this computer: Auto, whose answer can take seconds, no longer leaves it. */
  const holdAuto = () => { if (autoMachine) setAutoStaysOn(mid); };
  const { state: dispatchState, recommendations: dispatchRecs, answeredFor, best: bestMachineId, target: autoTargetId } = useAutoComputer({
    enabled: active && !none, launcher: askedLauncher.current, headers: dispatchHeaders, scope: `${credential}|${purposeManager ?? ""}`,
    online, stayOn: autoMachine && autoStaysOn === mid ? mid : "",
  });
  const answeredEngine = askedForThis && plainEngine(answeredFor) ? runtimeLabel(answeredFor) : "";

  const setMid = (next: string) => {
    changedByHand.current = true;
    if (next === AUTO_MACHINE) {
      autoMachineRef.current = true;
      setAutoMachine(true);
      if (bestMachineId) {
        // the one the choice named: leaving an Antigravity account behind clears the launcher, and the best for the next
        // question could be a third computer
        setAutoStaysOn(bestMachineId);
        setRawMid(bestMachineId);
      }
      return;
    }
    autoMachineRef.current = false;
    setAutoMachine(false);
    localStorage.setItem("new.machine", next);
    setRawMid(next);
  };

  const targetOnline = online.some((m) => m.id === mid);
  const workspaceCurrent = !workspace || (workspace.owner === credential && workspace.manager === manager
    && workspace.machineId === mid && workspace.cwd === cwd && Boolean(workspace.host.trim() && workspace.workspaceId.trim()));
  const catalog = useWorkspaceCatalog(active);
  const workspaceGroups = useMemo(
    () => (catalog.owner === credential && catalog.manager === manager ? startGroups(startChoices(catalog.workspaces, mid)) : []),
    [catalog, credential, manager, mid],
  );
  const retirePreparation = () => {
    const previous = preparation.current;
    preparation.current = null;
    previous?.abort();
  };
  const dismiss = () => {
    retirePreparation();
    submitted.current = true;
    onClose?.();
  };

  const presetCwd = useRef<{ mid: string; cwd: string } | null>(null);
  const [recents, setRecents] = useState(loadRecentSetups);
  const [pickedSetup, setPickedSetup] = useState("");
  const pendingSetup = useRef<RecentSetup | null>(null);
  const shownMid = useRef("");
  const [accountIntent, setAccountIntent] = useState<ModelPickerIntent>();
  const [confirmedAccount, setConfirmedAccount] = useState<{ machine: string; launcher: string }>();
  const choiceNow = useRef<ModelChoice>({ launcher: "", model: "", effort: "" });
  choiceNow.current = { launcher, model, effort, ...executionRoute };
  const previousLauncher = useRef("");
  const tierNow = useRef(tier);
  tierNow.current = tier;
  const namesNow = useRef<Named[]>([]);
  namesNow.current = [...launchers, ...providerNames];
  const touched = useRef(false);
  const carrying = useRef<ModelChoice | null>(null);
  const firstMessage = useRef<HTMLTextAreaElement>(null);
  const stageScrollRef = useRef<HTMLDivElement>(null);
  const [openPopover, setOpenPopover] = useState<OpenPopover>(null);
  const machineTriggerRef = useRef<HTMLButtonElement>(null);
  const folderTriggerRef = useRef<HTMLButtonElement>(null);
  const moreTriggerRef = useRef<HTMLButtonElement>(null);
  const hostTriggerRef = useRef<HTMLButtonElement>(null);
  const runsTriggerRef = useRef<HTMLButtonElement>(null);
  const folderInputRef = useRef<HTMLInputElement>(null);
  const workspaceCardRef = useRef<HTMLDivElement>(null);
  const worktreeBranchRef = useRef<HTMLInputElement>(null);
  const autoExpandedKey = useRef("");
  const attachmentsRef = useRef(attachments);
  attachmentsRef.current = attachments;
  const handleModelPanelOpenChange = useCallback((isOpen: boolean) => {
    if (isOpen) setOpenPopover(null);
  }, []);
  const placements = usePublicUIPlacements();
  const compact = useMedia(PHONE);
  const formFactor: UIPlacementFormFactor = compact ? "compact" : "regular";
  const launchBar = useMemo(() => projectAgentsLaunchBar(placements, formFactor), [placements, formFactor]);
  const composerPlan = useMemo(() => resolveComposerLayout(placements, formFactor, "standalone"), [placements, formFactor]);

  // Auto-grow composer textarea smoothly up to 220px.
  useLayoutEffect(() => {
    const el = firstMessage.current;
    if (!active || !el) return;
    el.style.height = "auto";
    if (el.scrollHeight > 0) el.style.height = `${Math.min(el.scrollHeight, 220)}px`;
  }, [active, prompt]);

  useEffect(() => {
    if (!active) {
      setForwards([]);
      setOpenPopover(null);
      shownMid.current = "";
      previousLauncher.current = "";
      setAccountIntent(undefined);
      setConfirmedAccount(undefined);
      touched.current = false;
      carrying.current = null;
      setAutoStaysOn("");
      readThisTime.current.clear();
      return;
    }
    submitted.current = false;
    setEffort("");
    setOrchestrator(undefined);
    setProviderMode("");
    presetModeRestore.current = null;
    setTier(null);
    setDropped(null);
    setRecents(loadRecentSetups());
    setPickedSetup("");
    setUltracode(false);
    setSpeedChoice(undefined);
    setInWorktree(false);
    setWtBranch("");
    setWtError("");
    setRunTimes(1);
    setFolderView("browse");
    setOpenPopover(null);
  }, [active]);

  const [inWorktree, setInWorktree] = useState(false);
  const [wtBranch, setWtBranch] = useState("");
  const [wtBusy, setWtBusy] = useState(false);
  const [wtError, setWtError] = useState("");
  const [runTimes, setRunTimes] = useState(1);

  useLayoutEffect(() => {
    submitted.current = false;
    setWtBusy(false);
    setWtError("");
    return retirePreparation;
  }, [active, preset, presetRev, mid, cwd, cwdPicked, workspace, manager, credential, targetOnline]);

  const enginePicked = workspacePicked && (workspace?.host === "paseo" || workspace?.host === "orca");
  const pickedEngine = enginePicked ? workspace?.host : undefined;
  const [repo, setRepo] = useState<WorktreeStatus | null>(null);
  useEffect(() => {
    setRepo(null);
    const dir = cwd.trim();
    if (!active || !mid || !dir || (workspace && !pickedEngine)) return;
    const c = new AbortController();
    const kind = pickedEngine ?? (host || undefined);
    const timer = setTimeout(() => void worktreeStatus(mid, dir, c.signal, kind).then((st) => { if (!c.signal.aborted) setRepo(st); }), 400);
    return () => {
      clearTimeout(timer);
      c.abort();
    };
  }, [active, mid, cwd, workspace, pickedEngine, manager, credential, host]);
  const worktreeOffered = (!workspace || enginePicked) && Boolean(repo?.path);

  const clearWorkspace = () => {
    retirePreparation();
    presetCwd.current = null;
    setWorkspace(null);
    setWorkspacePicked(false);
    setHost("");
    setInWorktree(false);
    setRepo(null);
  };
  const chooseHost = (next: string) => {
    holdAuto();
    setHost(next);
  };
  const pickWorkspace = (w: HostWorkspace) => {
    holdAuto();
    retirePreparation();
    presetCwd.current = null;
    setWorkspace(workspaceTarget(w, catalog.owner, catalog.manager));
    setWorkspacePicked(true);
    pickCwd(w.cwd);
    setHost("");
    setInWorktree(false);
    setRepo(null);
  };

  const restoreMachineDefaultFolder = (machineId: string) => {
    const storeState = getState();
    const history = machineHistory(storeState, machineId);
    const saved = localStorage.getItem(`new.cwd.${machineId}`) ?? "";
    if (saved.trim() && !isBotFolder(saved, history) && (!validAbsoluteFolder(saved) || usableProjectFolder(saved))) {
      setCwd(saved);
      setCwdPicked(false);
      setCwdAuto(machineId, validAbsoluteFolder(saved) ? "saved" : "manual");
      followFilled(saved);
      return;
    }
    const fromSession = recentSessionFolder(history, machineId);
    const machineHome = validAbsoluteFolder(storeState.machines.find((m) => m.id === machineId)?.home);
    const initial = fromSession || machineHome;
    setCwd(initial);
    setCwdPicked(false);
    setCwdAuto(machineId, fromSession ? "session" : machineHome ? "home" : "empty");
    followFilled("");
  };

  useEffect(() => {
    if (!active) return;
    presetCwd.current = null;
    setWorkspacePicked(false);
    setOpenPopover(null);
    setInWorktree(false);
    setWtBranch("");
    setWtError("");
    setRunTimes(1);
    setTier(null);
    setDropped(null);
    setHelpFor("");
    openDraft(preset);
    if (!preset) {
      autoMachineRef.current = true;
      setAutoMachine(true);
      setWorkspace(null);
      setForwards([]);
      setHost("");
      if (mid && shownMid.current === mid) restoreMachineDefaultFolder(mid);
      return;
    }
    if (!preset.workspace && !preset.machineId) {
      autoMachineRef.current = true;
      setAutoMachine(true);
    }
    setForwards(preset.forwards?.length ? preset.forwards : []);
    if (preset.images?.length) {
      const pickedFiles: LocalAttachment[] = [];
      for (const img of preset.images) {
        try { pickedFiles.push(pickAttachment(draftImageFile(img))); }
        catch (e) { toast(errorText(e), "error"); }
      }
      setAttachments((current) => [...current, ...pickedFiles]);
    }
    const target = preset.workspace;
    setWorkspace(target
      ? {
          ...target,
          owner: target.owner ?? credentialOwner(),
          manager: target.manager ?? (getState().machines.find((m) => m.id === target.machineId)?.manager || defaultManager()),
        }
      : null);
    if (target) {
      presetCwd.current = target.machineId === mid ? null : { mid: target.machineId, cwd: target.cwd };
      setMid(target.machineId);
      pickCwd(target.cwd);
      followFilled(target.cwd);
      setInWorktree(false);
      return;
    }
    if (preset.machineId) {
      const sameMachine = preset.machineId === mid && shownMid.current === mid;
      setMid(preset.machineId);
      if (preset.cwd !== undefined) {
        presetCwd.current = sameMachine ? null : { mid: preset.machineId, cwd: preset.cwd };
        pickCwd(preset.cwd);
        followFilled(preset.cwd);
      } else if (sameMachine) {
        restoreMachineDefaultFolder(preset.machineId);
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, preset, presetRev]);

  useEffect(() => () => releaseAttachments(attachmentsRef.current), []);

  const addFiles = (files: FileList | File[]) => {
    const pickedFiles: LocalAttachment[] = [];
    for (const file of Array.from(files)) {
      try { pickedFiles.push(pickAttachment(file, MAX_PICTURE_SOURCE)); }
      catch (e) { toast(errorText(e), "error"); }
    }
    setAttachments((current) => [...current, ...pickedFiles]);
  };

  useEffect(() => {
    if (active && !workspace && !preset?.workspace && !preset?.machineId && !presetCwd.current && !online.some((m) => m.id === mid) && online[0]) {
      setRawMid(online[0].id);
    }
  }, [active, online, mid, workspace, preset]);

  useLayoutEffect(() => {
    if (active && autoMachine && autoTargetId && !workspace && !preset?.workspace && !preset?.machineId && !presetCwd.current && autoTargetId !== mid) {
      changedByHand.current = false;
      if (autoStaysOn === mid) setAutoStaysOn(autoTargetId); // the pick went along: no further move takes it away
      setRawMid(autoTargetId);
    }
  }, [active, autoMachine, autoTargetId, mid, workspace, preset]);

  const restoreLauncher = (machine: string, card: RecentSetup | null, ls: Launcher[], effective: ModelBinding | null, carry: ModelChoice | null = null) => {
    if (!card && carry && usesAgyAccount(carry)) {
      if (!ls.some((l) => isAgyAccount(l.name)) && !isAgyAccount(pickerLauncher("", effective ?? {}))) {
        setDropped({ name: launcherTitle(carry.launcher || agySpecAccount(carry) || "agy", [...ls, ...providerNames]), computer: machines.find((m) => m.id === machine)?.name ?? machine });
      }
      setLauncher("");
      setModel("");
      setEffort("");
      return;
    }
    if (!card && carry && (carry.launcher || effective !== null) && choiceCarries(carry, ls)) {
      touched.current = true;
      setLauncher(carry.launcher);
      setModel(carry.launcher ? carry.model : "");
      setEffort(carry.launcher ? carry.effort : "");
      return;
    }
    if (!card && carry?.launcher) {
      setDropped({ name: launcherTitle(carry.launcher, [...ls, ...providerNames]), computer: machines.find((m) => m.id === machine)?.name ?? machine });
      setEffort("");
    }
    const own = card && (card.launcher ? ls.some((l) => l.name === card.launcher) : effective !== null);
    const chosen = own ? card.launcher : effective !== null ? "" : initialLauncher(localStorage.getItem(`new.launcher.${machine}`), ls);
    const runsNow = pickerLauncher(chosen, followedBinding(chosen, effective));
    const pickedModel = !runsNow ? "" : own ? card.model : chosen ? machineModel(loadRecentSetups(), machine, chosen) : "";
    setLauncher(chosen);
    setModel(pickedModel);
    setOrchestrator(undefined);
  };

  useEffect(() => { if (active) hostLists.current.clear(); }, [active]);
  useEffect(() => {
    if (!active || !mid) return;
    if (!autoMachineRef.current) localStorage.setItem("new.machine", mid);
    const before = shownMid.current;
    if (before !== mid) setConfirmedAccount(undefined);
    shownMid.current = mid;
    const prior = hostCarry.current ?? choiceNow.current;
    const effectivePrior = prior.launcher || prior.channel ? prior : { ...prior, launcher: previousLauncher.current };
    // Auto leaving a computer before anything was picked opens the next one as it opens by itself: no account to ask about
    const agyLeft = usesAgyAccount(effectivePrior) && (usesAgyAccount(prior) || changedByHand.current);
    const carry = before && before !== mid ? (carrying.current ?? (agyLeft ? effectivePrior : touched.current ? prior : null)) : null;
    if (carry && usesAgyAccount(carry)) {
      setAccountIntent({ intent: "switch-account", launcher: "agy", model: carry.model });
    } else if (preset?.machineId === mid && preset.accountIntent) {
      setAccountIntent(preset.accountIntent);
    }
    carrying.current = carry;
    touched.current = false;
    hostCarry.current = null;
    setLaunchers([]);
    setSkipped([]);
    setProviderNames([]);
    setHelpFor("");
    setDropped(null);
    let controller = new AbortController();
    setLauncher("");
    setModel("");
    setOrchestrator(undefined);
    setTiers([]);
    setTier(null);
    presetModeRestore.current = null;
    setModelDefault("");
    setConfigured(null);

    const read = () => {
      const { signal } = controller;
      setUnread(null);
      setLoadingModels(true);
      const purpose = modelPurpose("agent.new", purposeManager).catch((e) => {
        if (e instanceof ApiError && e.status === 404) return null;
        throw e;
      });
      const expect = (name: string) => { if (!signal.aborted) setNewAgentLauncher(name); };
      purpose.then((config) => expect(pickerLauncher("", config?.purpose.effective ?? {})), () => expect(""));
      Promise.all([machineLaunchers(mid, { host: firstListHost || undefined, signal }), purpose])
        .then(([r, config]) => {
          if (signal.aborted) return;
          const ls = r.launchers ?? [];
          const hasUnified = config !== null || Boolean(r.default);
          const effective = hasUnified ? resolveFollowBinding(r.default, config ? (config.purpose.effective ?? {}) : null) : null;
          setLaunchers(ls);
          // no Antigravity account here: none to pick, and nothing to open the model panel for
          if (preset?.machineId !== mid || !preset.accountIntent) setAccountIntent((intent) => (ls.some((l) => isAgyAccount(l.name)) ? intent : undefined));
          setSkipped(r.unavailable ?? []);
          setTiers(r.tiers ?? []);
          setDefaultOpens(r.default_opens);
          setLaunchersOf(mid);
          setLaunchersHost(firstListHost);
          hostLists.current.set(hostListKey(mid, firstListHost), r);
          purposeRead.current = config;
          setUnified(hasUnified);
          setConfigured(effective);
          if (config) {
            setModelDefault(modelSummary(config.purpose, config.providers));
            setProviderNames(namesFromProviders(config.providers));
          }
          const card = pendingSetup.current?.machine === mid ? pendingSetup.current : null;
          if (card) pendingSetup.current = null;
          carrying.current = null;
          restoreLauncher(mid, card, ls, effective, carry);
          const expectedSource = preset?.launcher === "codex-app" ? "codex_app" : preset?.launcher === "claude-desktop" ? "claude_desktop" : undefined;
          if (!card && !carry && !touched.current && preset?.machineId === mid && preset.launcher && ls.some((l) => l.name === preset.launcher && (!expectedSource || l.source === expectedSource))) {
            setLauncher(preset.launcher);
            setModel("");
            setEffort("");
          }
        })
        .catch((e) => { if (!signal.aborted) setUnread({ mid, reason: errorText(e) }); })
        .finally(() => { if (!signal.aborted) setLoadingModels(false); });
    };
    read();
    readLaunchersAgain.current = () => {
      controller.abort();
      controller = new AbortController();
      read();
    };
    const p = presetCwd.current;
    if (p?.mid === mid) presetCwd.current = null;
    const card = pendingSetup.current?.machine === mid ? pendingSetup.current : null;
    const saved = localStorage.getItem(`new.cwd.${mid}`) ?? "";
    const storeState = getState();
    const history = machineHistory(storeState, mid);
    if (card) {
      setCwd(card.cwd);
      setCwdPicked(Boolean(card.cwd));
      setCwdAuto(mid, "manual");
      followFilled(card.cwd);
    } else if (p?.mid === mid) {
      setCwd(p.cwd);
      setCwdPicked(true);
      setCwdAuto(mid, "manual");
      followFilled(p.cwd);
    } else if (saved.trim() && !isBotFolder(saved, history) && (!validAbsoluteFolder(saved) || usableProjectFolder(saved))) {
      setCwd(saved);
      setCwdPicked(false);
      setCwdAuto(mid, validAbsoluteFolder(saved) ? "saved" : "manual");
      followFilled(saved);
    } else {
      const fromSession = recentSessionFolder(history, mid);
      const machineHome = validAbsoluteFolder(storeState.machines.find((m) => m.id === mid)?.home);
      const initial = fromSession || machineHome;
      setCwd(initial);
      setCwdPicked(false);
      setCwdAuto(mid, fromSession ? "session" : machineHome ? "home" : "empty");
      followFilled("");
    }
    setMode(card?.agent_type === "claude" ? card.mode : modeCarry.current ?? localStorage.getItem(`new.mode.${mid}`) ?? "");
    modeChosen.current = modeCarry.current !== null;
    modeCarry.current = null;
    setCwdFor(mid);
    setDirsSettledFor("");
    setNaming(false);
    return () => {
      controller.abort();
      readLaunchersAgain.current = () => {};
      setLaunchersOf("");
      setCwdFor("");
      setDirsSettledFor("");
      setUnread(null);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, mid, purposeManager, firstListHost]);

  const launchersFailed = unread?.mid === mid ? unread.reason : "";
  const retryLaunchers = () => {
    if (launchersOf === mid && launchersHost !== listHost) setHostAttempt((n) => n + 1);
    else readLaunchersAgain.current();
    firstMessage.current?.focus({ preventScroll: true });
  };

  const followed = followedBinding(launcher, unified ? configured : null);
  const listLauncher = launchersOf === mid ? pickerLauncher(launcher, followed) : "";
  if (launchersOf === mid) previousLauncher.current = listLauncher;
  const listEntry = launchers.find((l) => l.name === listLauncher);
  const desktopStart = !explicitRoute && startsInDesktopApp(listEntry);
  const opensIn = desktopStart ? undefined : workspace?.host ?? (host || undefined);
  const startHost = workspace?.host ?? (host || hostDefault);
  const catalogHost = startCatalogHost(listEntry, opensIn, startHost);
  const listHost = listedHost(startHost, hostDefault);

  useEffect(() => {
    if (!active || !mid || launchersOf !== mid || readingLaunchers || launchersHost === listHost) return;
    const take = (r: MachineLaunchers) => {
      const ls = r.launchers ?? [];
      const config = purposeRead.current;
      const hasUnified = config !== null || Boolean(r.default);
      const effective = hasUnified ? resolveFollowBinding(r.default, config ? (config.purpose.effective ?? {}) : null) : null;
      const namesList = namesNow.current;
      setLaunchers(ls);
      setSkipped(r.unavailable ?? []);
      setTiers(r.tiers ?? []);
      setDefaultOpens(r.default_opens);
      setUnified(hasUnified);
      setConfigured(effective);
      setLaunchersHost(listHost);
      const carried = hostCarry.current;
      const held = carried ?? { ...choiceNow.current, tier: tierNow.current };
      const fits = hostListChoice(held.launcher, Boolean(carried), ls);
      if (fits === "keep") return;
      if (fits === "restore") {
        hostCarry.current = null;
        setDropped(null);
        setLauncher(held.launcher);
        setModel(held.model);
        setEffort(held.effort);
        setTier(held.tier);
        return;
      }
      hostCarry.current = held;
      setDropped({ name: launcherTitle(held.launcher, namesList), computer: picked?.name ?? mid, engine: engineName(listHost || hostDefault, picked) });
      setLauncher(effective !== null ? "" : initialLauncher(null, ls));
      setModel("");
      setEffort("");
      setTier(null);
      setOrchestrator(undefined);
    };
    const key = hostListKey(mid, listHost);
    const known = hostLists.current.get(key);
    setUnread(null);
    if (known) {
      take(known);
      return;
    }
    const controller = new AbortController();
    setReadingHost(true);
    machineLaunchers(mid, { host: listHost || undefined, signal: controller.signal })
      .then((r) => {
        if (controller.signal.aborted) return;
        hostLists.current.set(key, r);
        take(r);
      })
      .catch((e) => { if (!controller.signal.aborted) setUnread({ mid, reason: errorText(e) }); })
      .finally(() => { if (!controller.signal.aborted) setReadingHost(false); });
    return () => {
      controller.abort();
      setReadingHost(false);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [active, mid, listHost, launchersOf, readingLaunchers, launchersHost, hostAttempt]);

  useEffect(() => {
    if (!active || !mid || !listLauncher) return;
    const key = JSON.stringify([mid, listLauncher, catalogHost]);
    void readModels(mid, listLauncher, { again: !readThisTime.current.has(key), first: true, host: catalogHost });
    readThisTime.current.add(key);
  }, [active, mid, listLauncher, catalogHost]);
  const models = useModelList(active ? mid : "", listLauncher, catalogHost);
  useEffect(() => {
    if (!explicitRoute && !tier && models.list === null) setModel("");
  }, [models.list, tier, explicitRoute]);

  const pickModel = (c: ModelChoice, tierPreset: PickerTier | null = null) => {
    touched.current = true;
    pickedAccount.current = usesAgyAccount(c);
    holdAuto();
    carrying.current = null;
    hostCarry.current = null;
    setHelpFor("");
    setDropped(null);
    const changed = c.launcher !== launcher || c.model !== model || c.effort !== effort;
    if (tierPreset || changed) setTier(tierPreset);
    if (!tierPreset && changed && presetModeRestore.current) {
      setMode(presetModeRestore.current.mode);
      setProviderMode(presetModeRestore.current.providerMode);
      presetModeRestore.current = null;
    }
    setExecutionRoute({ runtime: c.runtime, channel: c.channel });
    setLauncher(c.launcher);
    setModel(c.model);
    if (tierPreset) {
      setOrchestrator(normalizeOrchestratorConfig(tierPreset.orchestrator));
    } else if (c.launcher !== launcher || (c.model && !isOrchestratorModelId(c.model))) {
      setOrchestrator(undefined);
    }
    setEffort(isOrchestratorModelId(c.model) ? "" : c.effort);
  };

  const pickTier = (x: PickerTier) => {
    const base = presetModeRestore.current ?? { mode, providerMode };
    pickModel({ launcher: x.launcher, model: x.model ?? "", effort: x.effort ?? "" }, x);
    setOrchestrator(normalizeOrchestratorConfig(x.orchestrator));
    const targetLauncher = launchers.find((l) => l.name === x.launcher);
    const targetAgent = launcherAgent(x.launcher, launchers, undefined);
    const { agyModes: targetAgyModes, claudeModes: targetClaudeModes, providerModes: targetProviderModes } = launcherPermissionKinds(targetAgent, targetLauncher);
    if (targetProviderModes) {
      setMode(base.mode);
      setProviderMode(x.permission_mode && targetProviderModes.includes(x.permission_mode) ? x.permission_mode : "");
      presetModeRestore.current = base;
    } else if (targetClaudeModes) {
      setProviderMode(base.providerMode);
      if (x.permission_mode) {
        setMode(!targetAgyModes || targetAgyModes.includes(x.permission_mode) ? x.permission_mode : "");
        presetModeRestore.current = base;
      } else {
        setMode(base.mode);
        presetModeRestore.current = null;
      }
    } else {
      setMode(base.mode);
      setProviderMode(base.providerMode);
      presetModeRestore.current = null;
    }
  };
  const followDefault = () => {
    pickModel({ launcher: "", model: "", effort: "" });
    setOrchestrator(undefined);
  };

  useEffect(() => { setHost(presetHost); }, [active, mid, presetHost]);
  const agent = explicitRoute && executionRoute.runtime ? executionRoute.runtime : launcherAgent(listLauncher, launchers, models.list);
  const nativeOmp = nativeOmpStart(agent, listEntry, startHost);
  const previousCatalog = useRef({ host: opensIn, nativeOmp, launcher: listLauncher, agent });
  useLayoutEffect(() => {
    const previous = previousCatalog.current;
    previousCatalog.current = { host: opensIn, nativeOmp, launcher: listLauncher, agent };
    const changedAgyHost = previous.host !== opensIn && (agent === "agy" || previous.agent === "agy");
    const leftNativeOmp = previous.nativeOmp && !nativeOmp;
    if (active && previous.launcher === listLauncher && (changedAgyHost || leftNativeOmp)) {
      setModel("");
      setEffort("");
      setTier(null);
    }
  }, [active, opensIn, nativeOmp, listLauncher, agent]);

  const { agyModes, claudeModes, providerModes } = launcherPermissionKinds(agent, listEntry, nativeOmp);
  const claudeModeOptions = agyModes ? permissionModes().filter((m) => agyModes.includes(m.id)) : permissionModes();
  const effectiveClaudeMode = agyModes && mode && !agyModes.includes(mode) ? "" : mode;
  const resolvedDefaultPermissionMode = (!explicitRoute ? (followed?.permission_mode || listEntry?.default_permission_mode) : listEntry?.default_permission_mode) || "";
  const resolvedClaudeDefault = resolvedDefaultPermissionMode && (!agyModes || agyModes.includes(resolvedDefaultPermissionMode)) ? resolvedDefaultPermissionMode : "";
  const resolvedClaudeMode = effectiveClaudeMode || resolvedClaudeDefault;
  const resolvedProviderDefault = providerModes
    ? (resolvedDefaultPermissionMode && resolvedDefaultPermissionMode !== "default" && providerModes.includes(resolvedDefaultPermissionMode) ? resolvedDefaultPermissionMode : "")
    : "";
  const resolvedProviderMode = providerModes
    ? (providerMode && providerMode !== "default" && providerModes.includes(providerMode) ? providerMode : resolvedProviderDefault)
    : "";

  const codex = agent === "codex";
  const needsFirst = codex && (desktopStart || listEntry?.prompt_optional !== true);

  const runs = launchersOf === mid ? listLauncher : "";
  const exactLauncher = explicitRoute ? agySpecAccount(executionRoute) : launcher;
  const accountRequired = accountIntent && !(confirmedAccount?.machine === mid
    && confirmedAccount.launcher === exactLauncher && launchers.some((item) => item.name === exactLauncher));
  const runsBlock = runs ? launcherBlock(launchers.find((l) => l.name === runs)) : null;

  const desktopSource = listEntry?.source;
  const codexApp = desktopSource === CODEX_APP_SOURCE;
  const desktopScratch = desktopStart && (!cwdPicked || !cwd.trim()) && !workspace;
  const presetProject = desktopStart && preset?.machineId === mid && preset.launcher === listLauncher ? preset.desktopProjectId : undefined;
  const projectRoots = catalog.owner === credential && catalog.manager === manager
    ? catalog.workspaces.filter((w) => w.machine_id === mid && w.source === desktopSource && w.source_id === presetProject).map((w) => w.cwd) : [];
  const projectForDirectory = (directory: string) => {
    const selectedDirectory = directoryKey(directory);
    return presetProject && selectedDirectory && (projectRoots.length ? projectRoots : [preset?.cwd ?? ""]).some((path) => {
      const root = directoryKey(path);
      return root !== null && (selectedDirectory === root || selectedDirectory.startsWith(root.endsWith("/") ? root : `${root}/`));
    }) ? presetProject : undefined;
  };
  const desktopProjectId = projectForDirectory(desktopScratch ? "" : cwd.trim());
  const presetSource = preset?.launcher === "codex-app" ? "codex_app" : preset?.launcher === "claude-desktop" ? "claude_desktop" : undefined;
  const presetUnavailable = Boolean(presetSource && preset?.machineId === mid && !loadingModels && !touched.current
    && !launchers.some((l) => l.name === preset.launcher && l.source === presetSource));
  const runsOffered = inWorktree && worktreeOffered && !desktopScratch && !preset?.onStarted && !preset?.continuation;
  const runCount = runsOffered ? runTimes : 1;
  const desktopProjects = useMemo(
    () => (desktopStart ? projectsFolder(getState().sessions[mid] ?? [], codexApp) ?? "" : ""),
    [mid, desktopStart, codexApp],
  );
  const browseStart = desktopStart ? desktopProjects : "";
  const following = browse || desktopScratch ? null : typedFolder(follow.text);
  const listing = browse || following?.path || browseStart;
  const folderRequestKey = JSON.stringify([mid, listing, manager, credential]);
  const near = following && (follow.typed ? following.near : { path: browseStart, prefix: "" });
  const nearPath = near?.path;
  const nearPrefix = near?.prefix ?? "";

  useEffect(() => {
    if (!active || !mid || !windowsMachine || workspace) {
      if (!windowsMachine) {
        driveRequest.current++;
        setDriveRoots([]);
        setDriveRootsLoading(false);
        setDriveRootsError("");
        setDrivesView(false);
      }
      return;
    }
    const machine = mid;
    const request = ++driveRequest.current;
    setDriveRoots([]);
    setDriveRootsLoading(true);
    setDriveRootsError("");
    const controller = new AbortController();
    api<{ roots?: { label?: string; path?: string; kind?: string }[] }>(`/machines/${enc(mid)}/files/roots`, { signal: controller.signal })
      .then((res) => {
        if (controller.signal.aborted || request !== driveRequest.current || driveMachine.current !== machine) return;
        setDriveRoots((res.roots ?? []).flatMap((root) => (root.kind === "drive" && root.path
          ? [{ path: normalizeWindowsFolder(root.path), label: root.label?.trim() || root.path }]
          : [])));
      })
      .catch((error) => {
        if (controller.signal.aborted || request !== driveRequest.current || driveMachine.current !== machine || isAbort(error)) return;
        setDriveRoots([]);
        setDriveRootsError(errorText(error));
      })
      .finally(() => {
        if (!controller.signal.aborted && request === driveRequest.current && driveMachine.current === machine) setDriveRootsLoading(false);
      });
    return () => controller.abort();
  }, [active, mid, windowsMachine, workspace, manager, credential, driveRootsRetry]);

  const checkDefault = !desktopScratch && !workspace && (cwdAutoStage === "saved" || cwdAutoStage === "session");
  useEffect(() => {
    if (!active || !mid || !checkDefault || cwdFor !== mid || dirsSettledFor !== mid || loadingDirs) return;
    const controller = new AbortController();
    const candidate = cwdAutoRef.current;
    const path = cwd.trim();
    type Stat = { path: string; kind: string; missing_confirmed?: boolean };
    api<{ stats?: Stat[] }>(`/machines/${enc(mid)}/stat?path=${enc(path)}`, { signal: controller.signal, timeout: 2_000 })
      .then((r) => r.stats?.find((s) => s.path === path))
      .catch(() => undefined)
      .then((stat) => {
        if (controller.signal.aborted || candidate !== cwdAutoRef.current || candidate.mid !== mid) return;
        if (stat?.kind !== "file" && !(stat?.kind === "missing" && stat.missing_confirmed)) {
          setCwdAuto(mid, "manual");
          return;
        }
        if (candidate.stage === "saved") forgetMissingFolder(mid, cwd);
        const recent = recentDirFolder(dirs?.recent?.filter((r) => directoryKey(r.path) !== directoryKey(path)), machineHistory(getState(), mid));
        const home = validAbsoluteFolder(pickedMachine?.home) || (!listing ? validAbsoluteFolder(dirs?.path) : "");
        const fallback = recent || home;
        setCwd(fallback);
        setCwdAuto(mid, recent ? "recent" : home ? "home" : "empty");
        followFilled("");
      });
    return () => controller.abort();
  }, [active, mid, checkDefault, cwdFor, dirsSettledFor, loadingDirs, cwd, dirs, pickedMachine?.home, listing, manager, credential]);

  useEffect(() => {
    if (!active || !mid || workspace) return;
    if (cwdAutoRef.current.mid !== mid || cwdAutoRef.current.stage !== "empty") return;
    const home = validAbsoluteFolder(pickedMachine?.home);
    if (!home) return;
    setCwd(home);
    setCwdPicked(false);
    setCwdAuto(mid, "home");
  }, [active, mid, workspace, pickedMachine?.home]);

  useEffect(() => {
    if (!active || !mid || cwdFor !== mid || workspace || drivesView) return;
    const controller = new AbortController();
    const read = (path: string) => api<DirsSnapshot>(`/machines/${enc(mid)}/dirs?path=${enc(path)}`, { signal: controller.signal });
    setLoadingDirs(true);
    read(listing)
      .then((nextDirs) => ({ dirs: nextDirs, prefix: "" }))
      .catch((error) => {
        if (isAbort(error) || nearPath === undefined) throw error;
        return read(nearPath).then((nextDirs) => ({ dirs: nextDirs, prefix: nearPrefix }));
      })
      .then(({ dirs: nextDirs, prefix }) => {
        if (controller.signal.aborted) return;
        setDirs(nextDirs);
        setDirsPrefix(prefix);
        setResolvedFolder(prefix ? null : { key: folderRequestKey, path: nextDirs.path });
        if (cwdAutoRef.current.mid === mid && cwdAutoRef.current.stage !== "manual" && cwdAutoRef.current.stage !== "saved") {
          const fromRecent = recentDirFolder(nextDirs.recent, machineHistory(getState(), mid));
          if (fromRecent) {
            setCwd(fromRecent);
            setCwdPicked(false);
            setCwdAuto(mid, "recent");
          } else if (cwdAutoRef.current.stage === "empty") {
            const fallbackHome = validAbsoluteFolder(pickedMachine?.home) || (!listing ? validAbsoluteFolder(nextDirs.path) : "");
            if (fallbackHome) {
              setCwd(fallbackHome);
              setCwdPicked(false);
              setCwdAuto(mid, "home");
            }
          }
        }
      })
      .catch((error) => {
        if (controller.signal.aborted || isAbort(error)) return;
        setDirs(null);
        setDirsPrefix("");
      })
      .finally(() => {
        if (controller.signal.aborted) return;
        setLoadingDirs(false);
        setDirsSettledFor(mid);
      });
    return () => controller.abort();
  }, [active, mid, cwdFor, listing, nearPath, nearPrefix, workspace, manager, credential, drivesView, folderRequestKey, pickedMachine?.home]);

  useEffect(() => { if (!desktopStart) setNaming(false); }, [desktopStart]);

  const recentFolders = useMemo(() => orderRecentFolders(dirs?.recent), [dirs?.recent]);
  const showRecent = !drivesView && folderView === "recent" && recentFolders.length > 0;
  const pathCrumbs = useMemo(() => pathBreadcrumbs(dirs?.path ?? ""), [dirs?.path]);
  const breadcrumbs = useMemo(() => {
    const thisPC = { label: t("newagent.this_pc"), path: "drives" };
    if (drivesView) return [thisPC];
    return windowsMachine ? [thisPC, ...pathCrumbs] : pathCrumbs;
  }, [drivesView, windowsMachine, pathCrumbs]);
  const currentDrive = (() => {
    const match = /^([A-Za-z]):(?:[\\/]|$)/.exec(dirs?.path || cwd);
    return match ? `${match[1].toUpperCase()}:\\` : "";
  })();
  const driveRoot = windowsMachine && isWindowsDriveRoot(dirs?.path ?? "");
  const canUp = !drivesView && (Boolean(dirs?.parent && dirs.parent !== dirs.path) || (driveRoot && driveRoots.length > 0));
  const openDrives = () => {
    setDrivesView(true);
    setFolderView("browse");
    setLoadingDirs(false);
    setNaming(false);
  };
  const visibleEntries = useMemo(() => startingWith(dirs?.entries, dirsPrefix), [dirs?.entries, dirsPrefix]);

  const defaultRuns = unified && launchersOf === mid ? pickerLauncher("", followedBinding("", configured)) : "";
  const defaultEntry = launchers.find((l) => l.name === defaultRuns);
  const defaultBlock = defaultRuns ? launcherBlock(defaultEntry) : null;
  const helpLauncher = helpFor ? launchers.find((l) => l.name === helpFor) : undefined;
  const helpBlock = helpLauncher ? launcherBlock(helpLauncher) : null;
  const names: Named[] = [...launchers, ...providerNames];
  const rule = effortRule(agent, listEntry, models.list);
  const efforts = effortChoices(models.list, model, followed, rule);
  const effortsKey = efforts.join(" ");
  const effortsSettled = rule !== "listed" || models.list !== undefined || Boolean(models.error);
  useEffect(() => {
    if (!explicitRoute && !tier && effortsSettled) setEffort((e) => fitEffort(e, effortsKey ? effortsKey.split(" ") : []));
  }, [effortsKey, effortsSettled, tier, explicitRoute]);

  const ultracodeShown = !desktopStart && !loadingModels && efforts.length > 0 && ultracodeStartOffered(features, agent);
  const startModelOptions = { agent, list: models.list, followed, launcher: listEntry, nativeOmp };
  const picks = startPicks({ ...startModelOptions, model, effort });
  const presetNeedsModels = Boolean(tier && (tier.model || tier.effort || tier.orchestrator) && listLauncher === tier.launcher
    && (models.loading || (models.list === undefined && !models.error)));
  const presetCatalogFailed = Boolean(tier && (tier.model || tier.effort || tier.orchestrator) && listLauncher === tier.launcher
    && !models.loading && (models.list === null || Boolean(models.error)));
  const startModel = resolvedStartModel({ model: picks.model, followed, launcher: listEntry, list: models.list });
  const startEffectiveModel = (startModel || model || followed.model || (models.list ? defaultModel(models.list.models)?.id : "") || "").trim();
  const startIsOrchestrator = agent === "agy" && isOrchestratorModelId(startEffectiveModel);
  const startOrchDefaults = startIsOrchestrator
    ? resolveOrchestratorRoleDefaults({
        models: models.list?.models ?? [],
        selectedModel: startEffectiveModel,
        inherited: !model && listLauncher === defaultRuns ? configured?.orchestrator : undefined,
        localDefault: models.list?.local_default,
      })
    : undefined;
  const startOrchestrator = startIsOrchestrator ? normalizeOrchestratorConfig(orchestrator) : undefined;
  const startOrchProblem = startIsOrchestrator
    ? [orchestrator?.planner, orchestrator?.executor].some(
        (val) => Boolean(val && validateRoleModelInput(val, models.list?.models ?? []).problem !== undefined),
      )
    : false;
  const speedModel = !loadingModels && !desktopStart && agent === "codex" && features.includes("session_start_service_tier") && models.list?.supports_start_service_tier
    ? (startModel ? listedModel(models.list.models, startModel) : defaultModel(models.list.models))
    : undefined;
  const speedOptions = startSpeedOptions(speedModel);
  const speedKey = speedOptions && JSON.stringify([mid, startHost, listLauncher, speedModel?.id]);
  const explicitSpeed = speedOptions?.some(({ id }) => id === speedChoice?.value) && speedChoice?.key === speedKey
    ? speedChoice?.value
    : undefined;
  const speed = explicitSpeed ?? "standard";
  const fasterServiceTier = speed !== "standard" ? startSpeedTier(speedModel, speed) : undefined;
  useEffect(() => {
    setSpeedChoice((choice) => (choice?.key === speedKey ? choice : undefined));
  }, [speedKey]);

  const tierMissed = tier && listLauncher === tier.launcher && models.list !== undefined && models.list !== null ? tierLeftOut(tier, startModelOptions) : [];
  const defaultList = useModelList(active ? mid : "", defaultRuns, startCatalogHost(defaultEntry, opensIn, startHost)).list;
  const followDetail = formatFollowDetail(unified ? configured : null, defaultRuns, defaultList, names) || modelDefault;
  const ultracodeBlocked = ultracodeShown ? startBlocked(picked?.claude_version) : "";
  const orcaChat = launchersOf === mid && !desktopStart ? opensAsOrcaChat(defaultOpens, {
    launcher, tier: Boolean(tier), model, host: opensIn, mode: claudeModes ? effectiveClaudeMode : "",
    ultracode: ultracodeShown && !ultracodeBlocked && ultracode, serviceTier: fasterServiceTier,
  }) : null;

  const cards = useMemo(() => recentCards(recents, machines), [recents, machines]);
  const presetFolder = Boolean(preset?.machineId && preset.cwd !== undefined);

  useLayoutEffect(() => {
    if (!active) return;
    if (stageScrollRef.current) stageScrollRef.current.scrollTop = 0;
  }, [active, presetRev]);

  useEffect(() => {
    if (!active) return;
    firstMessage.current?.focus({ preventScroll: true });
  }, [active, presetRev]);

  const settled = launchersOf === mid && !loadingModels;
  const pickedCard = pickedSetup ? cards.find((c) => setupKey(c.setup) === pickedSetup) : undefined;
  const pickedShown = pickedCard && (!settled || formHolds(pickedCard.setup, { machine: mid, cwd, launcher, model, mode, effort })) ? pickedSetup : "";

  const pickSetup = ({ setup, online: up }: RecentCard) => {
    if (!up || !online.some((m) => m.id === setup.machine)) return;
    setConfirmedAccount(isAgyAccount(setup.launcher) ? { machine: setup.machine, launcher: setup.launcher } : undefined);
    if (setup.launcher && !isAgyAccount(setup.launcher)) setAccountIntent(undefined);
    pickedAccount.current = isAgyAccount(setup.launcher);
    setPickedSetup(setupKey(setup));
    setTier(null);
    presetModeRestore.current = null;
    touched.current = false;
    carrying.current = null;
    hostCarry.current = null;
    setEffort(setup.agent_type === "claude" ? setup.effort : "");
    pendingSetup.current = null;
    if (workspacePicked) clearWorkspace();
    if (setup.machine !== mid) {
      pendingSetup.current = setup;
      setMid(setup.machine);
    } else {
      setMid(setup.machine); // it names this computer: Auto must not leave it for another that runs its launcher too
      setCwd(setup.cwd);
      setCwdPicked(Boolean(setup.cwd));
      setCwdAuto(mid, "manual");
      followFilled(setup.cwd);
      if (setup.agent_type === "claude") setMode(setup.mode);
      if (launchersOf === mid) restoreLauncher(mid, setup, launchers, unified ? configured : null);
      else pendingSetup.current = setup;
    }
    setDropped(null);
    setHelpFor("");
    firstMessage.current?.focus({ preventScroll: true });
  };

  const launchDirectory = directoryKey(cwd.trim()) !== null ? cwd.trim()
    : !loadingDirs && !dirsPrefix && following?.path === cwd.trim() && listing === cwd.trim()
      && resolvedFolder?.key === folderRequestKey
      && directoryKey(resolvedFolder.path) !== null ? resolvedFolder.path : "";
  const directoryBlocked = !desktopScratch && (!launchDirectory || checkDefault);
  const resolvingFolder = checkDefault || (directoryBlocked && isResolvingTildeFolder(cwd.trim(), following?.path, loadingDirs));
  // read from the store as it changes: the sessions that name a bot's home can come after the folder
  const botFolder = useStore((s) => !desktopScratch && isBotFolder(launchDirectory, machineHistory(s, mid)));
  const startBlocker = firstStartBlocker({
    hasPickedMachine: Boolean(pickedMachine),
    targetOnline,
    loadingModels: loadingModels || (Boolean(mid) && targetOnline && cwdFor !== mid),
    accountRequired: Boolean(accountRequired),
    presetUnavailable,
    presetNeedsModels,
    presetCatalogFailed,
    execBlocked,
    startOrchProblem,
    workspaceCurrent,
    desktopScratch,
    cwd,
    directoryBlocked,
    botFolder,
    waitingForDefaultFolder: cwdAutoStage !== "manual" && (loadingDirs || dirsSettledFor !== mid),
    resolvingFolder,
    needsFirst,
    hasPrompt: Boolean(prompt.trim() || forwards.length),
  });
  const startBlockerText = startBlocker ? t(startBlocker.key, { machine: pickedMachine?.name || mid }) : "";
  const advancedBlockerField: AdvancedBlockerField | null = (!startBlocker?.transient ? startBlocker?.advancedField : undefined) ?? (wtError ? "worktree" : null);
  const advancedBlockerTone = wtError ? "error" : startBlocker?.tone;
  const folderHighlighted = advancedBlockerField === "folder";
  const workspaceHighlighted = advancedBlockerField === "workspace";
  const worktreeHighlighted = advancedBlockerField === "worktree";

  // Automatically open the responsible popover and focus its field when Start is blocked by folder, workspace, or worktree.
  useEffect(() => {
    if (!active || !advancedBlockerField) {
      autoExpandedKey.current = "";
      return;
    }
    const key = `${mid}:${startBlocker?.code ?? ""}:${wtError ? "wt" : ""}`;
    if (autoExpandedKey.current === key) return;
    const neededPopover: OpenPopover = advancedBlockerField === "worktree" ? "more" : "folder";
    if (openPopover !== neededPopover) {
      setOpenPopover(neededPopover);
      return;
    }
    autoExpandedKey.current = key;
    if (advancedBlockerField === "folder") {
      if (document.activeElement !== folderInputRef.current) {
        folderInputRef.current?.focus({ preventScroll: true });
      }
      folderInputRef.current?.scrollIntoView?.({ block: "nearest" });
    } else if (advancedBlockerField === "workspace") {
      workspaceCardRef.current?.scrollIntoView?.({ block: "nearest" });
    } else if (advancedBlockerField === "worktree") {
      worktreeBranchRef.current?.focus({ preventScroll: true });
      worktreeBranchRef.current?.scrollIntoView?.({ block: "nearest" });
    }
  }, [active, mid, advancedBlockerField, startBlocker?.code, wtError, openPopover]);

  const catalogFailed = catalog.owner === credential && catalog.manager === manager
    && (catalog.failedMachines === null || catalog.failedMachines?.includes(mid));

  const computerRecs = useMemo(() => (askedForThis ? dispatchRecs : dispatchRecs?.map(aboutComputer)), [askedForThis, dispatchRecs]);
  const rankedMachines = useMemo(
    () => rankMachinesByRecommendation(machines, computerRecs),
    [machines, computerRecs],
  );
  const autoTargetName = resolveAutoMachineName(autoTargetId, undefined, dispatchRecs, machines);
  /** What the hub says of a computer, a missing engine by its product name. */
  const recommendationText = (rec: PlacementRecommendation | undefined) => rec && answeredEngine && lacksLauncher(rec)
    ? [t("newagent.machine_lacks", { engine: answeredEngine }), ...rec.exclusions!.filter((x) => x.key !== "launcher_missing").map((x) => x.reason.trim())].filter(Boolean).join(" · ")
    : formatRecommendationSummary(rec);
  const showAutoChoice = Boolean(autoTargetId && !(workspace && !workspacePicked) && !preset?.machineId && !preset?.workspace);
  const machineChips: MachineChipOption[] = [
    ...(showAutoChoice
      ? [{
          id: AUTO_MACHINE,
          name: autoTargetName ? t("newagent.machine_auto_recommended", { name: autoTargetName }) : t("newagent.machine_auto"),
          online: true,
          isAutoChoice: true,
          eligible: true,
          headroom: recommendationText(computerRecs?.find((r) => r.machine_id === autoTargetId)),
        } as MachineChipOption]
      : []),
    ...rankedMachines.map((m) => {
      const rec = computerRecs?.find((r) => r.machine_id === m.id);
      return {
        ...m,
        headroom: recommendationText(rec),
        eligible: rec ? rec.eligible : m.online,
      };
    }),
  ];
  const activeAutoRec = autoTargetId ? computerRecs?.find((r) => r.machine_id === autoTargetId) : undefined;
  const activeAutoSummary = recommendationText(activeAutoRec);
  const selectedRec = computerRecs?.find((r) => r.machine_id === mid);
  const selectedRecSummary = recommendationText(selectedRec);
  const showMachineRecommendation = !(workspace && !workspacePicked);
  // This start can't run on this computer: said once, right under the send button (StartProblem), in place of the notes
  // each part of the page has of it. `execBlock` is null while the combination is checked again: the reason is then plain.
  const { catalog: executionCatalog } = useExecutionCatalog(mid || undefined, active);
  const blocked = startBlocker?.code === "execution_blocked";
  const cannotRun = !presetUnavailable && (blocked || startBlocker?.code === "machine_offline");
  const waysHere = blocked ? execBlock?.alternatives ?? [] : [];
  const answered = dispatchState.status === "ready";
  // the model is named as what can't run, unless one of the other ways runs it
  const lostModel = explicitRoute && !model || waysHere.some((way) => (way.model ?? model) === startEffectiveModel) ? "" : startEffectiveModel;
  const blockReason = blocked && execBlock ? blockedText(executionCatalog, execBlock, mid, lostModel) : startBlockerText;
  const nowhere = Boolean(blocked && answered && answeredEngine) && execBlock?.reasons?.[0]?.code === "runtime_not_ready" && foundNowhere(dispatchRecs, 2);
  const problemReason = nowhere ? t("newagent.found_nowhere_else", { reason: blockReason }) : blockReason;
  const canMove = Boolean(showMachineRecommendation && askedForThis && answered && bestMachineId && bestMachineId !== mid && (!blocked || blockedByComputer(execBlock)));
  const pickExecution = (spec: ExecutionSpec) => {
    const p = pickOfSpec(spec);
    pickModel({ ...p, model: p.model ?? "", effort: p.effort ?? "" });
  };
  /** The page's own offer. It keeps a permission mode chosen here. From a computer without any Antigravity account none
   *  is left behind, so the next computer opens as it does by itself, unless an account was picked on the way here. */
  const useBestComputer = () => {
    if (workspacePicked) clearWorkspace();
    resetDriveChoices();
    modeCarry.current = modeChosen.current ? mode : null;
    setMid(AUTO_MACHINE);
    changedByHand.current = pickedAccount.current || launchersOf !== mid || launchers.some((l) => isAgyAccount(l.name));
  };

  const start = (opts?: { empty?: boolean }) => {
    const emptyLaunch = Boolean(opts?.empty);
    if (!active || submitted.current || startBlocker || !online.some((m) => m.id === mid)) return;
    if (emptyLaunch ? needsFirst || runCount > 1 : !hasComposerContent) return;
    if (workspace && (workspace.owner !== credentialOwner()
      || workspace.manager !== (getState().machines.find((m) => m.id === mid)?.manager || defaultManager()))) return;
    submitted.current = true;
    holdAuto();
    const controller = new AbortController();
    preparation.current = controller;
    const owner = credentialOwner();
    const token = getToken();
    const revision = promptRevision.current;
    const onStarted = preset?.onStarted;
    const sent = emptyLaunch
      ? ""
      : (forwards.length ? withContexts(forwards, prompt, attachments.some((a) => a.mime.startsWith("image/"))) : prompt.trim());
    const snapshot = { text: sent, attachments: emptyLaunch ? [] : [...attachments] };
    const current = () => preparation.current === controller && !controller.signal.aborted && owner === credentialOwner()
      && getState().machines.some((m) => m.id === mid && m.online)
      && manager === (getState().machines.find((m) => m.id === mid)?.manager || defaultManager());

    const dir = desktopScratch ? "" : launchDirectory;
    if (dir) localStorage.setItem(`new.cwd.${mid}`, dir);
    if (launcher && !unified) localStorage.setItem(`new.launcher.${mid}`, launcher);

    const permissionMode = claudeModes ? effectiveClaudeMode
      : providerModes ? (providerMode && providerModes.includes(providerMode) ? providerMode : "")
      : tier && listLauncher === tier.launcher && tier.permission_mode ? tier.permission_mode : "";
    const presetFilteredMode = Boolean(agyModes && tier && listLauncher === tier.launcher && tier.permission_mode && !agyModes.includes(tier.permission_mode) && presetModeRestore.current);
    if (claudeModes && !presetFilteredMode && (!agyModes || !mode || agyModes.includes(mode))) {
      if (mode) localStorage.setItem(`new.mode.${mid}`, mode);
      else localStorage.removeItem(`new.mode.${mid}`);
    }

    const claude = agent === "claude";
    const setup = { machine: mid, cwd: dir, launcher, model: picks.model ?? "", agent_type: agent, mode: claude ? permissionMode : "", effort: claude ? (picks.effort ?? "") : "" };
    const ultra = ultracodeShown && !ultracodeBlocked && ultracode ? true : undefined;
    const inline = !workspace && !desktopStart && launchersOf === mid && agent === "traex"
      ? inlineTextStart(launchers.find((l) => l.name === listLauncher), opensIn ?? hostDefault, snapshot.text, snapshot.attachments.length)
      : undefined;
    const launcherDefaultEffort = agent === "agy" && !startIsOrchestrator && !!launcher && !picks.effort;
    const serviceTier = fasterServiceTier;
    const target = {
      ...(explicitRoute ? executionRoute : {}),
      launcher: explicitRoute ? "" : desktopStart || fasterServiceTier || explicitSpeed ? listLauncher : launcher,
      ...picks,
      ...(startIsOrchestrator ? { effort: undefined, orchestrator: startOrchestrator } : explicitRoute ? { model: model || undefined, effort: effort || undefined } : {}),
      serviceTier,
      launcherDefaultEffort: launcherDefaultEffort || undefined,
      permissionMode: permissionMode || undefined,
      host: opensIn,
      ultracode: ultra,
      ...(codex ? { agentType: "codex", inlinePrompt: true } : inline),
    };
    const launchDisplay = {
      displayLauncher: listLauncher || undefined,
      displayEngine: listLauncher ? agentId(providerAgent(agent, listLauncher)) : undefined,
      displayModel: startModel,
    };

    const launch = (launchDir: string, workspaceId: string | undefined) => {
      if (!current()) return;
      const sentAttachments = snapshot.attachments.map((a) => ({ ...a, url: a.url ? URL.createObjectURL(a.file) : undefined }));
      rememberSetup({ ...setup, at: setupTime() });
      const id = launchAgent({
        machineId: mid,
        cwd: launchDir,
        workspaceId: desktopStart ? undefined : workspaceId,
        desktopProjectId: projectForDirectory(launchDir),
        ...target,
        ...newAgentSlots.patch,
        ...launchDisplay,
        text: snapshot.text,
        attachments: sentAttachments,
        todoId: continuationTodo?.id,
      });
      if (onStarted) whenStarted(id, onStarted);
      if (!emptyLaunch) {
        const ids = new Set(snapshot.attachments.map((a) => a.id));
        releaseAttachments(attachmentsRef.current.filter((a) => ids.has(a.id)));
        attachmentsRef.current = attachmentsRef.current.filter((a) => !ids.has(a.id));
        setAttachments(attachmentsRef.current);
        clearSentPrompt(revision);
        setForwards([]);
      }
      dismiss();
    };

    if ((!workspace || enginePicked) && inWorktree && worktreeOffered && !desktopScratch) {
      if (runCount > 1) {
        const hint = agentNameHint(prompt, cwd);
        const id = startCompare({
          mid, cwd: dir, nameHint: hint, branch: wtBranch.trim() || agentBranch(hint), count: runCount, spec: target,
          intoWorkspace: enginePicked, text: snapshot.text, attachments: snapshot.attachments,
        });
        rememberSetup({ ...setup, at: setupTime() });
        releaseAttachments(attachmentsRef.current);
        attachmentsRef.current = [];
        setAttachments([]);
        clearSentPrompt(revision);
        setForwards([]);
        dismiss();
        navigate({ name: "compare", id });
        return;
      }
      setWtBusy(true);
      setWtError("");
      void addAgentWorktree(mid, dir, agentNameHint(emptyLaunch ? "" : prompt, cwd), wtBranch, { signal: controller.signal, token, tokenOwner: owner }, opensIn)
        .then(
          (wt) => launch(wt.path, enginePicked ? wt.workspace_id || undefined : undefined),
          (e) => {
            if (!current()) return;
            submitted.current = false;
            setWtError(errorText(e));
          },
        )
        .finally(() => {
          if (!current()) return;
          preparation.current = null;
          setWtBusy(false);
        });
      return;
    }
    launch(dir, workspace?.workspaceId);
  };

  if (!active) return null;

  const hasStagedHeader = forwards.length > 0 || Boolean(continuationTodo) || attachments.length > 0;
  // what goes with the first message, over its box; without a computer, over the line that says so
  const stagedHeader = hasStagedHeader && (
    <div className="flex flex-col gap-1.5 px-1 pt-0.5">
      {forwards.length > 0 && (
        <div data-new-agent-forward>
          {forwards.length > 1
            ? (
                <Suspense fallback={null}>
                  <ForwardGroupBar forwards={forwards} onRemove={() => setForwards([])} />
                </Suspense>
              )
            : (
                <ForwardBar
                  forward={forwards[0].kind === "context" ? { ...forwards[0], attrs: { author: forwards[0].title } } : forwards[0]}
                  onRemove={() => setForwards([])}
                />
              )}
        </div>
      )}
      {continuationTodo && (
        <p data-new-agent-continuation-todo className="flex min-w-0 items-start gap-1.5 rounded-control bg-inset px-2.5 py-1.5 text-meta text-ink-2 shadow-hairline">
          <Icon name="todo" size={14} className="mt-0.5 shrink-0 text-ink-3" />
          <span className="min-w-0 break-words">{t("chat-chatview.todo_label", { title: continuationTodo.title })}</span>
        </p>
      )}
      {attachments.length > 0 && (
        <ViewableAttachmentTray
          attachments={attachments}
          onRemove={(id) => {
            releaseAttachments(attachments.filter((a) => a.id === id));
            setAttachments((current) => current.filter((a) => a.id !== id));
          }}
        />
      )}
    </div>
  );

  if (none) {
    return (
      <>
        <div data-testid="new-agent-page" className="flex h-full min-w-0 flex-col bg-page">
          <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
            {onToggleSidebar && (
              <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
            )}
          </header>
          <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-4 overflow-y-auto px-4 pb-12 sm:px-7">
            {hasStagedHeader && <div className="w-full max-w-md">{stagedHeader}</div>}
            <div
              data-testid="new-agent-no-computer"
              className="flex w-full max-w-md flex-col items-center gap-4 rounded-card border border-line bg-surface px-6 py-8 text-center shadow-card"
              style={{ animation: `fade-up 160ms ${EASE} backwards` }}
            >
              <span className="flex size-12 items-center justify-center rounded-card bg-inset text-ink-2 shadow-hairline">
                <Icon name="machine" size={22} />
              </span>
              <div className="flex flex-col gap-1.5">
                <h1 className="text-lg font-semibold tracking-tight text-ink">{t("newagent.no_computer_title")}</h1>
                <p className="text-meta leading-relaxed text-ink-2">{t("newagent.no_computer_body")}</p>
              </div>
              <Button tone="primary" icon="plus" onClick={() => adding.open()}>
                {t("machines.add")}
              </Button>
            </div>
          </div>
        </div>
        {adding.dialog}
      </>
    );
  }

  const workspaceLocked = Boolean(workspace && !workspacePicked);
  const hasComposerContent = Boolean(prompt.trim() || attachments.length > 0 || forwards.length > 0);
  const showQuickEmptyStart = !hasComposerContent && !needsFirst && !startBlocker && runCount === 1;

  const canWorktree = worktreeOffered && !desktopScratch;
  const canHosts = !desktopStart && !workspace && hosts.length > 1;

  // Fail-closed reachability overrides: hiding a launch-bar control in the UI Console must never
  // deadlock Start when a blocker requires fixing that field, a preset targets a workspace, or an
  // active non-default launch option (worktree / multi-run / non-default host) would be stranded.
  const machineMustShow = startBlocker?.code === "machine_missing" || startBlocker?.code === "machine_offline";
  const workspaceMustShow = Boolean(folderHighlighted || workspaceHighlighted || preset?.workspace || workspace);
  const worktreeMustShow = Boolean(worktreeHighlighted || wtError || (inWorktree && canWorktree));
  const runsMustShow = runCount > 1 && runsOffered;
  const hostMustShow = Boolean(canHosts && host && host !== hostDefault);

  const effectivePinned: AgentsLaunchBarControlID[] = [...launchBar.pinnedBar];
  const effectiveMore: AgentsLaunchBarControlID[] = [...launchBar.secondaryControls];
  if (machineMustShow && !effectivePinned.includes(AGENTS_LAUNCH_MACHINE) && !effectiveMore.includes(AGENTS_LAUNCH_MACHINE)) {
    effectivePinned.unshift(AGENTS_LAUNCH_MACHINE);
  }
  if (workspaceMustShow && !effectivePinned.includes(AGENTS_LAUNCH_WORKSPACE) && !effectiveMore.includes(AGENTS_LAUNCH_WORKSPACE)) {
    effectivePinned.push(AGENTS_LAUNCH_WORKSPACE);
  }
  if (worktreeMustShow && !effectivePinned.includes(AGENTS_LAUNCH_WORKTREE) && !effectiveMore.includes(AGENTS_LAUNCH_WORKTREE)) {
    effectiveMore.unshift(AGENTS_LAUNCH_WORKTREE);
  }
  if (runsMustShow && !effectivePinned.includes(AGENTS_LAUNCH_COMPARE_RUNS) && !effectiveMore.includes(AGENTS_LAUNCH_COMPARE_RUNS)) {
    effectiveMore.push(AGENTS_LAUNCH_COMPARE_RUNS);
  }
  if (hostMustShow && !effectivePinned.includes(AGENTS_LAUNCH_ENGINE_HOST) && !effectiveMore.includes(AGENTS_LAUNCH_ENGINE_HOST)) {
    effectiveMore.push(AGENTS_LAUNCH_ENGINE_HOST);
  }
  const pinnedSet = new Set<AgentsLaunchBarControlID>(effectivePinned);
  const machinePinned = pinnedSet.has(AGENTS_LAUNCH_MACHINE);
  const workspacePinned = pinnedSet.has(AGENTS_LAUNCH_WORKSPACE);
  const machineLabel = showAutoChoice && autoMachine
    ? (autoTargetName ? t("newagent.machine_auto_recommended", { name: autoTargetName }) : t("newagent.machine_auto"))
    : (pickedMachine?.name ?? t("newagent.computer"));
  const folderLabel = workspace
    ? (workspace.label || baseName(workspace.cwd) || t("newagent-workspace.destination"))
    : desktopScratch
      ? t("newagent.temporary_session")
      : cwd.trim()
        ? shortPath(cwd)
        : t("newagent.choose_folder_pill");

  // Bottom composer actions align with core/composer.actions; input and send stay host-protected.
  const showAttachAction = composerPlan.visibility["core/composer.open-attachments"] !== "hidden";
  const showPermissionAction = composerPlan.visibility["core/composer.permission-mode"] !== "hidden";
  const showModelAction = composerPlan.visibility["core/composer.model"] !== "hidden";

  const machineSelectorEl = (
    <MachineSelector
      open={openPopover === "machine"}
      anchor={machinePinned ? machineTriggerRef.current : moreTriggerRef.current}
      triggerRef={machineTriggerRef}
      hideTrigger={!machinePinned}
      onToggle={() => setOpenPopover((p) => (p === "machine" ? null : "machine"))}
      onClose={() => setOpenPopover(null)}
      machines={machines}
      machineChips={machineChips}
      mid={mid}
      pickedMachine={pickedMachine}
      autoMachine={autoMachine}
      showAutoChoice={showAutoChoice}
      autoTargetName={autoTargetName}
      selectedRec={selectedRec}
      headroomSummary={showAutoChoice && autoMachine ? activeAutoSummary : selectedRecSummary}
      workspaceLocked={workspaceLocked}
      onSelectMachine={(nextId) => {
        if (workspacePicked) clearWorkspace();
        resetDriveChoices();
        setMid(nextId);
      }}
    />
  );

  const folderSelectorEl = (
    <FolderSelector
      open={openPopover === "folder"}
      anchor={workspacePinned ? folderTriggerRef.current : moreTriggerRef.current}
      triggerRef={folderTriggerRef}
      hideTrigger={!workspacePinned}
      onToggle={() => setOpenPopover((p) => (p === "folder" ? null : "folder"))}
      onClose={() => setOpenPopover(null)}
      picked={picked}
      windowsMachine={windowsMachine}
      workspace={workspace}
      workspaceCurrent={workspaceCurrent}
      workspaceGroups={workspaceGroups}
      catalogFailed={Boolean(catalogFailed)}
      onClearWorkspace={clearWorkspace}
      onPickWorkspace={pickWorkspace}
      cwd={cwd}
      onTypeCwd={typeCwd}
      onClearCwd={clearCwd}
      onNavigateFolder={navigateFolder}
      folderInputRef={folderInputRef}
      workspaceCardRef={workspaceCardRef}
      folderHighlighted={folderHighlighted}
      workspaceHighlighted={workspaceHighlighted}
      advancedBlockerTone={advancedBlockerTone}
      directoryBlocked={directoryBlocked}
      resolvingFolder={resolvingFolder}
      desktopStart={desktopStart}
      desktopScratch={desktopScratch}
      codexApp={codexApp}
      onUseTemporary={() => setCwdPicked(false)}
      naming={naming}
      setNaming={setNaming}
      dirs={dirs}
      loadingDirs={loadingDirs}
      visibleEntries={visibleEntries}
      recentFolders={recentFolders}
      folderView={folderView}
      setFolderView={setFolderView}
      showRecent={showRecent}
      breadcrumbs={breadcrumbs}
      canUp={canUp}
      drivesView={drivesView}
      setDrivesView={setDrivesView}
      openDrives={openDrives}
      currentDrive={currentDrive}
      driveRoots={driveRoots}
      driveRootsLoading={driveRootsLoading}
      driveRootsError={driveRootsError}
      onRetryDriveRoots={() => setDriveRootsRetry((n) => n + 1)}
    />
  );

  const renderPinnedControl = (id: AgentsLaunchBarControlID) => {
    switch (id) {
      case AGENTS_LAUNCH_MACHINE:
        return machineSelectorEl;
      case AGENTS_LAUNCH_WORKSPACE:
        return folderSelectorEl;
      case AGENTS_LAUNCH_EMPTY_START:
        return showQuickEmptyStart ? (
          <button
            type="button"
            data-testid="new-agent-quick-start"
            data-ui-placement={AGENTS_LAUNCH_EMPTY_START}
            disabled={wtBusy}
            title={t("newagent.quick_empty_start_hint")}
            onClick={() => start({ empty: true })}
            className="touch-hit inline-flex h-7 shrink-0 items-center gap-1.5 rounded-lg px-2 text-label font-medium whitespace-nowrap text-ink-2 transition-colors duration-150 enabled:hover:bg-hover enabled:hover:text-ink disabled:opacity-45"
          >
            <Icon name="terminal" size={13} stroke={2} className="shrink-0 text-ink-3" />
            <span>{t("newagent.quick_empty_start")}</span>
          </button>
        ) : null;
      case AGENTS_LAUNCH_WORKTREE:
        return canWorktree ? (
          <button
            type="button"
            data-testid="new-agent-worktree-pill"
            data-ui-placement={AGENTS_LAUNCH_WORKTREE}
            aria-pressed={inWorktree}
            title={t("newagent.worktree_hint")}
            onClick={() => setInWorktree((on) => !on)}
            className={cx(
              "touch-hit inline-flex h-7 max-w-44 shrink-0 items-center gap-1.5 rounded-lg px-2 text-label font-medium whitespace-nowrap transition-colors duration-150",
              worktreeHighlighted
                ? "bg-surface text-red ring-1 ring-red"
                : inWorktree
                  ? "bg-accent-tint/80 text-accent-ink hover:bg-accent-tint"
                  : "text-ink-2 hover:bg-hover hover:text-ink",
            )}
          >
            <Icon name="branch" size={12} stroke={2.2} className="shrink-0" />
            <span className="truncate">{wtBranch.trim() || t("newagent.worktree")}</span>
          </button>
        ) : null;
      case AGENTS_LAUNCH_COMPARE_RUNS:
        return runsOffered ? (
          <>
            <button
              ref={runsTriggerRef}
              type="button"
              data-testid="new-agent-runs-pill"
              data-ui-placement={AGENTS_LAUNCH_COMPARE_RUNS}
              aria-haspopup="dialog"
              aria-expanded={openPopover === "runs"}
              onClick={() => setOpenPopover((p) => (p === "runs" ? null : "runs"))}
              className={cx(
                "touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-lg px-2 text-label font-medium whitespace-nowrap transition-colors duration-150",
                runCount > 1
                  ? "bg-accent-tint/80 text-accent-ink hover:bg-accent-tint"
                  : openPopover === "runs"
                    ? "bg-hover text-ink"
                    : "text-ink-2 hover:bg-hover hover:text-ink",
              )}
            >
              <Icon name="layers" size={12} stroke={2.2} className="shrink-0" />
              <span>{t("newagent.advanced_runs", { count: runCount })}</span>
            </button>
            <AnchoredPopover
              open={openPopover === "runs"}
              anchor={runsTriggerRef.current}
              onClose={() => setOpenPopover(null)}
              label={t("newagent.runs")}
              width={240}
              testId="new-agent-runs-popover"
            >
              <div data-new-agent-runs className="flex flex-col gap-2">
                <div className="flex items-center gap-2">
                  <span id="new-agent-runs-pinned" className="shrink-0 text-submeta text-ink-3">{t("newagent.runs")}</span>
                  <div role="radiogroup" aria-labelledby="new-agent-runs-pinned" className="flex gap-1">
                    {Array.from({ length: MAX_RUNS }, (_, i) => i + 1).map((n) => (
                      <button
                        key={n}
                        type="button"
                        role="radio"
                        aria-checked={runTimes === n}
                        onClick={() => { setRunTimes(n); setOpenPopover(null); }}
                        className={cx(
                          "h-7 rounded-control px-2.5 text-label whitespace-nowrap transition-colors",
                          runTimes === n ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-btn hover:bg-hover hover:text-ink",
                        )}
                      >
                        {n}
                      </button>
                    ))}
                  </div>
                </div>
                {runTimes > 1 && (
                  <p className="text-submeta leading-snug text-ink-3">{t("newagent.runs_hint", { count: runTimes })}</p>
                )}
              </div>
            </AnchoredPopover>
          </>
        ) : null;
      case AGENTS_LAUNCH_ENGINE_HOST:
        return canHosts ? (
          <>
            <button
              ref={hostTriggerRef}
              type="button"
              data-testid="new-agent-host-pill"
              data-ui-placement={AGENTS_LAUNCH_ENGINE_HOST}
              aria-haspopup="dialog"
              aria-expanded={openPopover === "host"}
              onClick={() => setOpenPopover((p) => (p === "host" ? null : "host"))}
              className={cx(
                "touch-hit inline-flex h-7 shrink-0 items-center gap-1 rounded-lg px-2 text-label font-medium whitespace-nowrap transition-colors duration-150",
                host && host !== hostDefault
                  ? "bg-accent-tint/80 text-accent-ink hover:bg-accent-tint"
                  : openPopover === "host"
                    ? "bg-hover text-ink"
                    : "text-ink-2 hover:bg-hover hover:text-ink",
              )}
            >
              <Icon name="terminal" size={12} stroke={2} className={cx("shrink-0", host && host !== hostDefault ? "" : "text-ink-3")} />
              <span>{engineName(host || hostDefault, picked)}</span>
              <Icon name="chevron" size={12} stroke={2.2} className="shrink-0 text-ink-3" />
            </button>
            <AnchoredPopover
              open={openPopover === "host"}
              anchor={hostTriggerRef.current}
              onClose={() => setOpenPopover(null)}
              label={t("lib-engines.start_in")}
              width={260}
              testId="new-agent-host-popover"
            >
              <div className="mb-1.5 text-label font-medium text-ink-2">{t("lib-engines.start_in")}</div>
              <div role="radiogroup" aria-label={t("lib-engines.start_in")} data-testid="start-host" className="flex flex-wrap gap-1.5">
                {hosts.map((h) => (
                  <button
                    key={h}
                    type="button"
                    role="radio"
                    aria-checked={(host || hostDefault) === h}
                    onClick={() => { chooseHost(h); setOpenPopover(null); }}
                    className={cx(
                      "h-7 rounded-control px-2.5 text-label whitespace-nowrap transition-colors",
                      (host || hostDefault) === h ? "bg-ink text-surface" : "bg-surface text-ink-2 shadow-btn hover:bg-hover hover:text-ink",
                    )}
                  >
                    {engineName(h, picked)}
                    {h === hostDefault ? ` · ${t("lib-engines.default")}` : ""}
                  </button>
                ))}
              </div>
            </AnchoredPopover>
          </>
        ) : null;
    }
  };

  return (
    <>
      <div data-testid="new-agent-page" className="flex h-full min-w-0 flex-col bg-page">
        {/* Minimal top header matching PersonaAssistant / ChatView */}
        <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
          {onToggleSidebar && (
            <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          )}
        </header>

        {/* Centered scrollable empty-state stage */}
        <div ref={stageScrollRef} data-new-agent-scroll className="flex min-h-0 flex-1 flex-col overflow-y-auto [overflow-anchor:none]">
          <div
            className="mx-auto my-auto flex w-full max-w-168 shrink-0 flex-col items-center gap-5 px-4 pt-6 pb-[10vh]"
            style={{ animation: `fade-up 160ms ${EASE} backwards` }}
          >
            <div className="flex flex-col items-center text-center">
              <span className="mb-3 flex size-11 items-center justify-center rounded-2xl bg-field/70 text-ink-2">
                <Icon name="agent" size={22} stroke={1.8} />
              </span>
              <h1 className="text-xl font-semibold tracking-tight text-ink">
                {t("newagent.title")}
              </h1>
              <p className="mt-1.5 max-w-md text-meta text-ink-2">
                {t("newagent.staged_subtitle")}
              </p>
            </div>

            <div className="flex w-full min-w-0 flex-col gap-2">
          {/* Unified Composer Card aligned with ChatView Composer & core/composer.actions */}
          <div
            data-composer-surface
            className={cx(
              "@container/composer relative flex flex-col gap-1.5 rounded-card border border-line bg-surface p-2 shadow-card transition-shadow duration-150 focus-within:ring-1 focus-within:ring-accent",
              dragging && "ring-2 ring-accent",
            )}
            onDragOver={(e) => { if (e.dataTransfer.types.includes("Files")) { e.preventDefault(); setDragging(true); } }}
            onDragLeave={(e) => { if (!e.currentTarget.contains(e.relatedTarget as Node)) setDragging(false); }}
            onDrop={(e) => { e.preventDefault(); setDragging(false); addFiles(e.dataTransfer.files); }}
          >
            {stagedHeader}

            <textarea
              ref={firstMessage}
              data-composer-input
              autoFocus={typeof document === "undefined" || !document.documentElement.classList.contains("is-spatial")}
              value={prompt}
              onChange={(e) => typePrompt(e.target.value)}
              onPaste={(e) => { if (e.clipboardData.files.length) { e.preventDefault(); addFiles(e.clipboardData.files); } }}
              onKeyDown={(e) => {
                if (e.nativeEvent.isComposing || e.keyCode === 229) return;
                if (e.key === "Enter" && !e.shiftKey && (e.metaKey || e.ctrlKey)) {
                  e.preventDefault();
                  start();
                  return;
                }
                if (e.key === "Enter" && !e.shiftKey && !e.altKey && !e.metaKey && !e.ctrlKey && hasFinePointer() && hasComposerContent) {
                  e.preventDefault();
                  start();
                }
              }}
              rows={2}
              aria-label={t("newagent.first_message")}
              placeholder={t("newagent.prompt_placeholder")}
              className="min-h-12 max-h-56 w-full resize-none overflow-y-auto bg-transparent px-2 pt-1 text-sm leading-relaxed text-ink outline-none placeholder:text-ink-3"
            />

            <div className="flex items-center gap-1 pt-0.5">
              <input
                ref={fileInput}
                type="file"
                multiple
                hidden
                onChange={(e) => {
                  if (e.currentTarget.files) addFiles(e.currentTarget.files);
                  e.currentTarget.value = "";
                }}
              />
              {showAttachAction && (
                <button
                  type="button"
                  data-ui-placement="core/composer.open-attachments"
                  aria-label={t("newagent.add_files")}
                  title={t("newagent.attach_hint")}
                  onClick={() => fileInput.current?.click()}
                  className="touch-hit flex size-8 shrink-0 items-center justify-center rounded-full border border-transparent text-ink-2 transition-colors duration-150 hover:border-line-strong hover:bg-hover hover:text-ink"
                >
                  <Icon name="plus" size={16} stroke={2} />
                </button>
              )}

              {showPermissionAction && (
                <PermissionModeControl
                  open={openPopover === "permission"}
                  onToggle={() => setOpenPopover((p) => (p === "permission" ? null : "permission"))}
                  onClose={() => setOpenPopover(null)}
                  claudeModes={claudeModes}
                  claudeModeOptions={claudeModeOptions}
                  effectiveClaudeMode={effectiveClaudeMode}
                  resolvedClaudeDefault={resolvedClaudeDefault}
                  resolvedClaudeMode={resolvedClaudeMode}
                  onChooseClaudeMode={chooseMode}
                  providerModes={providerModes}
                  providerMode={providerMode}
                  resolvedProviderDefault={resolvedProviderDefault}
                  resolvedProviderMode={resolvedProviderMode}
                  onChooseProviderMode={chooseProviderMode}
                />
              )}

              <div className="ml-auto flex min-w-0 shrink items-center justify-end gap-1.5">
                {showModelAction && (
                  <span className="flex min-w-0 shrink justify-end" data-testid="new-agent-model" data-ui-placement="core/composer.model">
                    <NewAgentModel
                      intent={accountRequired ? accountIntent : undefined}
                      exhaustedLauncher={preset?.machineId === mid ? preset.accountIntent?.launcher : undefined}
                      onManageAccounts={() => {
                        dismiss();
                        navigate(`${machinePath(mid, { subview: "management" })}#agy-accounts`);
                      }}
                      mid={mid}
                      host={opensIn}
                      startHost={startHost}
                      launchers={launchers}
                      ready={settled}
                      onRetry={launchersFailed ? retryLaunchers : undefined}
                      choice={{ launcher, model, effort, ...(explicitRoute ? executionRoute : {}) }}
                      runs={runs}
                      expected={newAgentLauncher}
                      configured={unified ? configured : null}
                      tiers={tiers}
                      unavailable={skipped}
                      follow={unified ? { label: t("newagent.follow_row"), active: launcher === "", detail: followDetail, warning: defaultBlock?.reason } : undefined}
                      fallback={modelDefault || t("chat-modelpill.default_model")}
                      speed={speedOptions && speedKey ? { options: speedOptions, value: speed, onChange: (value) => setSpeedChoice({ key: speedKey, value }) } : undefined}
                      ultracode={ultracodeShown ? <div data-testid="new-agent-ultracode"><UltracodeStartRow on={ultracode} onChange={setUltracode} blocked={ultracodeBlocked} /></div> : undefined}
                      ultracodeOn={ultracodeShown && !ultracodeBlocked && ultracode}
                      onChoice={(choice) => {
                        if (!usesAgyAccount(choice) && (choice.launcher || choice.channel)) setAccountIntent(undefined);
                        pickModel(choice);
                      }}
                      onAccountChoice={(choice) => {
                        setConfirmedAccount({ machine: mid, launcher: choice.launcher });
                        pickModel(choice);
                      }}
                      onPreset={(name) => {
                        const x = tiers.find((v) => v.name === name);
                        if (x) pickTier(x);
                      }}
                      onFollow={followDefault}
                      onHelp={(name) => {
                        if (!skipped.some((u) => u.name === name)) return setHelpFor(name);
                        dismiss();
                        navigate(providersPath(name));
                      }}
                      onConfigure={() => {
                        dismiss();
                        navigate(settingsHref("models", null, false, null, "providers"));
                      }}
                      quiet={cannotRun}
                      onOpenChange={handleModelPanelOpenChange}
                    />
                  </span>
                )}

                {runCount > 1 ? (
                  <Button
                    tone="primary"
                    size="sm"
                    testId="new-agent-start"
                    busy={wtBusy}
                    disabled={Boolean(startBlocker)}
                    aria-describedby={startBlocker ? "new-agent-start-reason" : undefined}
                    onClick={() => start()}
                    className="rounded-full px-3"
                  >
                    {t("newagent.start_runs", { count: runCount })}
                  </Button>
                ) : (
                  <button
                    type="button"
                    data-testid="new-agent-start"
                    aria-label={t("newagent.start")}
                    title={keys ? `${t("newagent.start")} (${keys})` : t("newagent.start")}
                    aria-busy={wtBusy || undefined}
                    aria-describedby={startBlocker ? "new-agent-start-reason" : undefined}
                    disabled={!hasComposerContent || Boolean(startBlocker) || wtBusy}
                    onClick={() => start()}
                    className="button-press touch-hit flex size-8 shrink-0 items-center justify-center rounded-full bg-ink text-surface enabled:hover:opacity-90 enabled:active:scale-[0.94] disabled:opacity-40 dark:disabled:bg-hover-2 dark:disabled:text-ink-3"
                  >
                    {wtBusy ? <Spinner size={14} /> : <Icon name="up" size={16} stroke={2.4} />}
                  </button>
                )}
              </div>
            </div>
          </div>

          {cannotRun && startBlocker && (
            <StartProblem
              code={startBlocker.code}
              reason={problemReason}
              moveTo={canMove ? resolveAutoMachineName(bestMachineId, undefined, dispatchRecs, machines) : ""}
              onMove={() => { useBestComputer(); firstMessage.current?.focus({ preventScroll: true }); }}
              ways={waysHere.map((spec) => specText(executionCatalog, spec) || t("execution.model_default"))}
              onWay={(i) => { pickExecution({ ...waysHere[i]!, model: waysHere[i]!.model ?? model, effort: waysHere[i]!.effort ?? effort }); firstMessage.current?.focus({ preventScroll: true }); }}
            />
          )}

          {/* Pre-session Config Strip governed by core/agents.launch-bar */}
          <div
            data-testid="new-agent-config-strip"
            className="flex flex-wrap items-center gap-1 px-0.5"
          >
            {effectivePinned.filter((id) => id !== AGENTS_LAUNCH_EMPTY_START).map((id) => (
              <Fragment key={id}>{renderPinnedControl(id)}</Fragment>
            ))}

            {/* Keep Machine/Folder popovers mounted when moved to `more` so clicking them from More opens their popover */}
            {!machinePinned && openPopover === "machine" && machineSelectorEl}
            {!workspacePinned && openPopover === "folder" && folderSelectorEl}

            <MoreOptionsSelector
              open={openPopover === "more"}
              anchor={moreTriggerRef.current}
              triggerRef={moreTriggerRef}
              onToggle={() => setOpenPopover((p) => (p === "more" ? null : "more"))}
              onClose={() => setOpenPopover(null)}
              moreOrder={effectiveMore}
              pinnedSet={pinnedSet}
              picked={picked}
              machineLabel={machineLabel}
              folderLabel={folderLabel}
              onOpenMachine={() => setOpenPopover("machine")}
              onOpenFolder={() => setOpenPopover("folder")}
              showQuickEmptyStart={showQuickEmptyStart}
              wtBusy={wtBusy}
              onQuickEmptyStart={() => start({ empty: true })}
              prompt={prompt}
              cwd={cwd}
              desktopStart={desktopStart}
              desktopScratch={desktopScratch}
              workspace={workspace}
              worktreeOffered={worktreeOffered}
              inWorktree={inWorktree}
              setInWorktree={setInWorktree}
              wtBranch={wtBranch}
              setWtBranch={setWtBranch}
              wtError={wtError}
              clearWtError={() => setWtError("")}
              worktreeHighlighted={worktreeHighlighted}
              worktreeBranchRef={worktreeBranchRef}
              repo={repo}
              runsOffered={runsOffered}
              runTimes={runTimes}
              setRunTimes={setRunTimes}
              runCount={runCount}
              hosts={hosts}
              host={host}
              hostDefault={hostDefault}
              setHost={chooseHost}
              extensionSlot={newAgentSlots.slot}
            />

            {pinnedSet.has(AGENTS_LAUNCH_EMPTY_START) && showQuickEmptyStart && (
              <div className="ml-auto flex shrink-0 items-center">
                {renderPinnedControl(AGENTS_LAUNCH_EMPTY_START)}
              </div>
            )}
          </div>

          {showMachineRecommendation && (!cannotRun || dispatchState.status === "error") && (askedForThis || selectedRec?.eligible === false) && (
            <MachineRecommendationStrip
              dispatchState={dispatchState}
              showAutoChoice={showAutoChoice}
              autoMachine={autoMachine}
              autoTargetId={askedForThis ? bestMachineId : mid}
              autoTargetName={resolveAutoMachineName(bestMachineId, undefined, dispatchRecs, machines)}
              mid={mid}
              selectedRec={selectedRec}
              selectedRecSummary={selectedRecSummary}
              workspaceLocked={workspaceLocked}
              engine={answeredEngine}
              onSelectAuto={useBestComputer}
            />
          )}

          {/* Below-composer status, notes, orchestrator pickers, and execution checks */}
          {(startBlocker && !cannotRun || desktopScratch || presetUnavailable || (presetProject && !desktopProjectId)) && (
            <div className="flex flex-col gap-1 px-1">
              {presetUnavailable ? (
                <p
                  id="new-agent-start-reason"
                  data-testid="new-agent-start-reason"
                  data-blocker-code="preset_unavailable"
                  role="alert"
                  className="flex min-w-0 items-start gap-1.5 text-submeta leading-snug text-red"
                >
                  <Icon name="warning" size={12} className="mt-0.5 shrink-0 text-red" />
                  <span className="min-w-0 [overflow-wrap:anywhere]">
                    {t("newagent.desktop_unavailable", { app: presetSource === "codex_app" ? "Codex" : "Claude" })}
                  </span>
                </p>
              ) : startBlocker && !cannotRun ? (
                <span
                  id="new-agent-start-reason"
                  data-testid="new-agent-start-reason"
                  data-blocker-code={startBlocker.code}
                  role={startBlocker.tone === "error" ? "alert" : "status"}
                  aria-live="polite"
                  title={startBlockerText}
                  className={cx(
                    "flex min-w-0 items-start gap-1.5 text-submeta leading-snug",
                    startBlocker.tone === "error" ? "text-red" : startBlocker.tone === "muted" ? "text-ink-3" : "text-ink-2",
                  )}
                >
                  <Icon
                    name={startBlocker.tone === "error" ? "warning" : "info"}
                    size={12}
                    className={cx("mt-0.5 shrink-0", startBlocker.tone === "error" ? "text-red" : "text-ink-3")}
                  />
                  <span className="min-w-0 [overflow-wrap:anywhere]">{startBlockerText}</span>
                </span>
              ) : desktopScratch ? (
                <span className="min-w-0 truncate text-submeta text-ink-3">{t("newagent.temporary_session")}</span>
              ) : null}
              {presetProject && !desktopProjectId && (
                <p role="status" className="text-submeta text-ink-3">
                  {t("newagent.desktop_project_detached")}
                </p>
              )}
            </div>
          )}

          {runs && launchersOf === mid && startIsOrchestrator && (
            <div data-testid="new-agent-orchestrator">
              <OrchestratorPickers
                compact
                models={models.list?.models ?? []}
                value={orchestrator}
                defaults={startOrchDefaults}
                onChange={setOrchestrator}
              />
            </div>
          )}

          <ModelNotes>
            {orcaChat && (
              <Note data-testid="new-agent-orca-chat" icon="info">
                {t(orcaChat.dropped ? "newagent.opens_orca_chat_own" : "newagent.opens_orca_chat", { name: orcaChat.display_name || orcaChat.launcher })}
              </Note>
            )}
            {dropped && (
              <Note data-testid="new-agent-dropped" icon="info">
                {dropped.engine
                  ? t("newagent.host_dropped", { name: dropped.name, engine: dropped.engine })
                  : t("newagent.carry_dropped", { name: dropped.name, computer: dropped.computer })}
              </Note>
            )}
            {launchersFailed && (
              <Note data-testid="new-agent-launchers-failed" icon="warning" tone="orange">
                {t("newagent.launchers_failed")} <span className="text-ink-3">{launchersFailed}</span>{" "}
                <button type="button" onClick={retryLaunchers} className="touch-hit whitespace-nowrap text-accent-ink hover:underline">
                  {t("newagent.retry")}
                </button>
              </Note>
            )}
            {runs && models.list === undefined && models.error && !models.loading && !cannotRun && (
              <Note data-testid="new-agent-models-failed" icon="warning" tone="orange">{t("newagent.models_failed")}</Note>
            )}
            {presetNeedsModels && (
              <Note data-testid="new-agent-preset-loading" icon="info">{t("newagent.preset_loading")}</Note>
            )}
            {presetCatalogFailed && (
              <Note data-testid="new-agent-preset-models-failed" icon="warning" tone="orange">{t("newagent.preset_models_failed")}</Note>
            )}
            {runsBlock && (
              <Note data-testid="new-agent-blocked" icon="warning" tone="orange">
                <Pill tone="orange">{t("newagent.runs_this_time")}</Pill>{" "}
                <ProviderName of={namedLauncher(runs, names)} className="text-ink-2" idClassName="text-submeta" />{" "}
                <span className="text-ink-3">{runsBlock.reason}</span>{" "}
                <button
                  type="button"
                  aria-expanded={helpFor === runs}
                  aria-controls={helpFor === runs ? "new-agent-blocked-help" : undefined}
                  aria-label={t("newagent.how_to_fix_named", { name: launcherTitle(runs, names) })}
                  onClick={() => setHelpFor((cur) => (cur === runs ? "" : runs))}
                  className="whitespace-nowrap text-accent-ink hover:underline"
                >
                  {t("newagent.how_to_fix")}
                </button>
              </Note>
            )}
            {tier && (
              <Note data-testid="new-agent-preset-hint" icon={tierMissed.length ? "warning" : "layers"} tone={tierMissed.length ? "orange" : undefined}>
                {tierMissed.length
                  ? t("newagent.preset_left_out", { what: tierMissed.map((v) => (v === tier.effort ? effortTitle(v) : v)).join(" · ") })
                  : t("newagent.preset_picked", { name: tier.name, what: tier.description || tierRuns(tier, names) })}
              </Note>
            )}
          </ModelNotes>

          <div data-testid="new-agent-execution" className="empty:hidden">
            <ExecutionCheck
              compact
              machine={mid}
              launcher={runs}
              runtime={explicitRoute ? executionRoute.runtime : undefined}
              channel={explicitRoute ? executionRoute.channel : undefined}
              model={model}
              effort={startIsOrchestrator ? "" : effort}
              onBlocked={setExecBlocked}
              onBlock={setExecBlock}
              onPick={(p) => pickModel({ ...p, model: p.model ?? "", effort: p.effort ?? "" })}
            />
          </div>

          {helpLauncher && helpBlock && (
            <LauncherBlockedHelp
              launcher={helpLauncher}
              block={helpBlock}
              onTryAnyway={() => pickModel({ launcher: helpLauncher.name, model: "", effort: "" })}
              onAddProvider={() => {
                dismiss();
                navigate("/settings?tab=models&add=1");
              }}
              onClose={() => setHelpFor("")}
            />
          )}
            </div>
            {launchBar.showRecentSetups && cards.length > 0 && !presetFolder && (
              <RecentSetupsGrid
                names={names}
                cards={cards}
                machines={machines}
                picked={pickedShown}
                onPick={pickSetup}
                onForget={(setup) => setRecents(forgetSetup(setup))}
                onClear={() => {
                  setRecents(clearRecentSetups());
                  setPickedSetup("");
                }}
              />
            )}
          </div>
        </div>
      </div>
      {adding.dialog}
    </>
  );
}

function ModelNotes({ children }: { children: React.ReactNode }) {
  const lines = (Array.isArray(children) ? children : [children]).filter(Boolean);
  if (!lines.length) return null;
  return <div aria-live="polite" className="flex flex-col gap-1 px-1">{lines}</div>;
}

function Note({ icon, tone, children, ...rest }: { icon: "info" | "warning" | "layers"; tone?: "orange"; children: React.ReactNode; "data-testid"?: string }) {
  return (
    <p {...rest} className={cx("flex min-w-0 items-start gap-1.5 text-submeta leading-snug", tone === "orange" ? "text-orange" : "text-ink-3")}>
      <Icon name={icon} size={12} className={cx("mt-px shrink-0", tone === "orange" && "text-orange")} />
      <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
    </p>
  );
}

function tierRuns(x: PickerTier, names: Named[]): string {
  return [providerLabel(namedLauncher(x.launcher, names)), x.model, x.effort && effortTitle(x.effort), x.permission_mode && modeTitle(x.permission_mode)].filter(Boolean).join(" · ");
}
