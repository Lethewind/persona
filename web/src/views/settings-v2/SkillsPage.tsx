// Settings v2 Skills & Tools page (#24153, #28440):
// Attention-ordered 5-section single page with 1:1 <Group title> right-rail TOC registration:
// 1. Always-loaded Context Budget (anchor="context-budget"): eager bytes/budget bar, 7d/30d, scene, reset defaults.
// 2. Persona Tools & External MCP (anchor="tools-mcp"): call analytics, tri-state pinning, tool-visibility, custom/extension MCP CRUD.
// 3. Persona Shared Skills (anchor="skills"): cross-CLI skills + ZIP upload/undo + call count + always-loaded summary toggle + bounded scroll.
// 4. Saved / Prompts (anchor="saved-prompts"): cross-CLI, cross-device / prompt templates.
// 5. Active CLI Capabilities (anchor="cli-skills"): per-CLI engine tabs with Skills / Built-in Tools / Local MCP sub-views & bounded scroll.
import { useCallback, useEffect, useId, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../../i18n";
import { api, credentialOwner, errorText, isAbort, subscribeCredentialOwner } from "../../lib/api";
import { runsAssistant } from "../../lib/assistant-chat";
import { canonicalLauncher } from "../../lib/assistant-models";
import { machineLaunchers } from "../../lib/launcher-models";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { providerTitle } from "../../lib/provider-names";
import type { MentionSkill, SkillCatalog } from "../../lib/skill-mentions";
import { useStore } from "../../lib/store";
import type { Launcher } from "../../lib/types";
import { Button, IconButton, Loading, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { TabPanel, Tabs } from "../../ui/Tabs";
import { ConfigurationManager } from "../settings/ConfigurationManager";
import { useInstalledExtensionsForManager, type OpenIntegrationHandler } from "../settings/extension-detail-jump";
import { SavedPrompts } from "../settings/SavedPrompts";
import { Group, Pill, Row, RowFailed, SettingsHint } from "../settings/SettingsParts";
import { SkillsGroup } from "../settings/Skills";
import { CapabilitiesBudgetBar } from "./CapabilitiesBudgetBar";
import { CapabilityInspectDrawer, type CapabilityInspectTarget } from "./CapabilityInspectDrawer";
import {
  applyToolVisibilityToggle,
  buildPinUpdatePayload,
  getCapabilityPinning,
  getCapabilityUsage,
  getCLICapabilities,
  getManagedMCPServers,
  getToolVisibility,
  isSensitiveLockedError,
  isUnsupportedCapabilityError,
  putCapabilityPinning,
  putManagedMCPServer,
  putToolVisibility,
  sceneToVisibilityRole,
  type CapabilityPin,
  type CapabilityPinMode,
  type CapabilityScene,
  type CapabilityUsage,
  type CapabilityUsageEntry,
  type CapabilityWindow,
  type CLICapabilities,
  type CLIConfigStatus,
  type CLIToolCategory,
  type ManagedMCPServers,
  type MCPServerUpdate,
  type PinnedSkillSummaries,
} from "./capabilities-api";
import { PersonaToolsMcpSection } from "./PersonaToolsMcpSection";

interface SkillsAssistantInfo {
  manager?: string;
  machine_id?: string;
  main_machine_id?: string;
  launcher?: string;
  cwd?: string;
}

interface CliSkillEntry extends MentionSkill {
  path?: string;
}

interface CliSkillCatalog extends Omit<SkillCatalog, "skills"> {
  skills: CliSkillEntry[];
}

interface LauncherOption {
  name: string;
  display_name?: string;
  agent?: string;
}

type SourceBucket = "workspace" | "user" | "builtin" | "other";
type CliSubView = "skills" | "tools" | "mcp";

const SOURCE_ORDER: readonly SourceBucket[] = ["workspace", "user", "builtin", "other"];

function isSkillCapableLauncher(l: Launcher): boolean {
  if (runsAssistant(l)) return true;
  const agent = (l.agent_type || l.agent || "").toLowerCase();
  return agent === "agy" || l.name === "agy";
}

function classifySkillSource(rawSource: string): { bucket: SourceBucket; location?: string } {
  const trimmed = rawSource.trim();
  const sep = trimmed.indexOf(" · ");
  const head = (sep >= 0 ? trimmed.slice(0, sep) : trimmed).trim().toLowerCase();
  const location = sep >= 0 ? trimmed.slice(sep + 3).trim() : undefined;
  if (head === "project" || head === "repo" || head === "workspace" || head.startsWith("project")) {
    return { bucket: "workspace", location };
  }
  if (head === "user" || head === "mine" || head === "home") {
    return { bucket: "user", location };
  }
  if (head === "builtin" || head === "built-in" || head === "system" || head === "admin") {
    return { bucket: "builtin", location };
  }
  return { bucket: "other", location };
}

function sourceBucketLabel(bucket: SourceBucket): string {
  switch (bucket) {
    case "workspace":
      return t("settings-v2.skills_source_workspace");
    case "user":
      return t("settings-v2.skills_source_user");
    case "builtin":
      return t("settings-v2.skills_source_builtin");
    default:
      return t("settings-v2.skills_source_other");
  }
}

function cliCategoryLabel(category: CLIToolCategory): string {
  switch (category) {
    case "execution":
      return t("settings-v2.cli_tool_cat_execution");
    case "files":
      return t("settings-v2.cli_tool_cat_files");
    case "search":
      return t("settings-v2.cli_tool_cat_search");
    case "web":
      return t("settings-v2.cli_tool_cat_web");
    case "coordination":
      return t("settings-v2.cli_tool_cat_coordination");
    default:
      return category;
  }
}

function configStatusTone(status: CLIConfigStatus): "green" | "orange" | "red" | undefined {
  switch (status) {
    case "read":
      return "green";
    case "invalid":
      return "orange";
    case "unreadable":
      return "red";
    case "missing":
    default:
      return undefined;
  }
}

function configStatusLabel(status: CLIConfigStatus): string {
  switch (status) {
    case "read":
      return t("settings-v2.cli_config_read");
    case "missing":
      return t("settings-v2.cli_config_missing");
    case "invalid":
      return t("settings-v2.cli_config_invalid");
    case "unreadable":
      return t("settings-v2.cli_config_unreadable");
    default:
      return status;
  }
}

export interface SkillsPageProps {
  manager?: string;
  onOpenWriteBoundary: () => void;
  onOpenIntegration?: OpenIntegrationHandler;
}

export function SkillsPage({ manager, onOpenWriteBoundary, onOpenIntegration }: SkillsPageProps) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner);
  return (
    <ConfigurationManager manager={manager}>
      {(target) => (
        <SkillsPageInner
          key={JSON.stringify([target, owner])}
          manager={target}
          onOpenWriteBoundary={onOpenWriteBoundary}
          onOpenIntegration={onOpenIntegration}
        />
      )}
    </ConfigurationManager>
  );
}

function SkillsPageInner({
  manager,
  onOpenWriteBoundary,
  onOpenIntegration,
}: {
  manager: string;
  onOpenWriteBoundary: () => void;
  onOpenIntegration?: OpenIntegrationHandler;
}) {
  const [windowRange, setWindowRange] = useState<CapabilityWindow>("7d");
  const [scene, setScene] = useState<CapabilityScene>("main");

  const [usage, setUsage] = useState<CapabilityUsage | null>(null);
  const [usageLoading, setUsageLoading] = useState(true);
  const [usageError, setUsageError] = useState("");
  const [usageUnsupported, setUsageUnsupported] = useState(false);

  const [overrides, setOverrides] = useState<CapabilityPin[]>([]);
  const [mcpState, setMcpState] = useState<ManagedMCPServers | null>(null);
  const [mcpLoading, setMcpLoading] = useState(true);
  const [mcpError, setMcpError] = useState("");
  const [mcpUnsupported, setMcpUnsupported] = useState(false);

  const [busyKey, setBusyKey] = useState<string | null>(null);
  const [resetting, setResetting] = useState(false);
  const [usageTick, setUsageTick] = useState(0);
  const [mcpTick, setMcpTick] = useState(0);
  const [cliCapsTick, setCliCapsTick] = useState(0);
  const [pinnedSummaries, setPinnedSummaries] = useState<PinnedSkillSummaries | null>(null);
  const [inspectTarget, setInspectTarget] = useState<CapabilityInspectTarget | null>(null);

  const usageAbort = useRef<AbortController | null>(null);
  const mcpAbort = useRef<AbortController | null>(null);

  // Load usage report + pinning overrides
  useEffect(() => {
    usageAbort.current?.abort();
    const ac = new AbortController();
    usageAbort.current = ac;
    setUsageLoading(true);
    setUsageError("");

    Promise.all([
      getCapabilityUsage(manager, { window: windowRange, scene }, ac.signal),
      getCapabilityPinning(manager, ac.signal).catch((e) => {
        if (isUnsupportedCapabilityError(e) || isAbort(e)) return { overrides: [] };
        return { overrides: [] };
      }),
    ]).then(
      ([report, pinDoc]) => {
        if (ac.signal.aborted) return;
        setUsage(report);
        setOverrides(pinDoc.overrides);
        setUsageUnsupported(false);
        setUsageLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        if (isUnsupportedCapabilityError(e)) {
          setUsageUnsupported(true);
          setUsage(null);
          setOverrides([]);
        } else {
          setUsageError(errorText(e));
        }
        setUsageLoading(false);
      },
    );

    return () => ac.abort();
  }, [manager, windowRange, scene, usageTick]);

  // Load external MCP servers
  useEffect(() => {
    mcpAbort.current?.abort();
    const ac = new AbortController();
    mcpAbort.current = ac;
    setMcpLoading(true);
    setMcpError("");

    getManagedMCPServers(manager, ac.signal).then(
      (res) => {
        if (ac.signal.aborted) return;
        setMcpState(res);
        setMcpUnsupported(false);
        setMcpLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        if (isUnsupportedCapabilityError(e)) {
          setMcpUnsupported(true);
          setMcpState(null);
        } else {
          setMcpError(errorText(e));
        }
        setMcpLoading(false);
      },
    );

    return () => ac.abort();
  }, [manager, mcpTick]);

  const hasEnabledExtensionMcp = useMemo(
    () =>
      Boolean(
        onOpenIntegration &&
          mcpState?.mcp_servers.some(
            (srv) => srv.source === "extension" && srv.enabled && Boolean(srv.extension_id?.trim()),
          ),
      ),
    [mcpState, onOpenIntegration],
  );
  const installedExtensions = useInstalledExtensionsForManager(manager, hasEnabledExtensionMcp, mcpTick);

  const toolEntries = useMemo(
    () => (usage?.items ?? []).filter((it) => it.kind === "tool"),
    [usage],
  );

  const mcpUsageByName = useMemo(() => {
    const map = new Map<string, CapabilityUsageEntry>();
    for (const it of usage?.items ?? []) {
      if (it.kind === "mcp_server") map.set(it.name, it);
    }
    return map;
  }, [usage]);

  const skillUsageByName = useMemo(() => {
    const map = new Map<string, CapabilityUsageEntry>();
    for (const it of usage?.items ?? []) {
      if (it.kind === "skill") map.set(it.name, it);
    }
    return map;
  }, [usage]);

  const cliToolUsageByName = useMemo(() => {
    const map = new Map<string, CapabilityUsageEntry>();
    for (const it of usage?.items ?? []) {
      if (it.kind === "cli_tool") map.set(it.name, it);
    }
    return map;
  }, [usage]);

  const pinnedSkillNames = useMemo(() => {
    const set = new Set<string>();
    for (const ov of overrides) {
      if (ov.kind === "skill" && ov.mode === "pinned" && (!ov.scene || ov.scene === "*" || ov.scene === scene)) {
        set.add(ov.name);
      }
    }
    for (const it of usage?.items ?? []) {
      if (it.kind === "skill" && it.pin_override === "pinned") {
        set.add(it.name);
      }
    }
    return set;
  }, [overrides, scene, usage]);

  const overrideCount = useMemo(() => {
    if (overrides.length > 0) return overrides.length;
    return (usage?.items ?? []).filter((it) => it.pin_override && it.pin_override !== "default").length;
  }, [overrides, usage]);

  // A scene switch must never show the previous scene's budget or loading states while the
  // new report loads: clear them together and let the loading branch take over.
  const handleSceneChange = useCallback((next: CapabilityScene) => {
    setScene(next);
    setUsage(null);
  }, []);

  const handleResetAll = useCallback(async () => {
    setResetting(true);
    try {
      const updated = await putCapabilityPinning(manager, { reset_all: true });
      setOverrides(updated.overrides);
      setUsageTick((n) => n + 1);
      setMcpTick((n) => n + 1);
      setCliCapsTick((n) => n + 1);
      toast(t("settings-v2.cap_reset_done"));
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      setResetting(false);
    }
  }, [manager]);

  const handleSetToolPin = useCallback(
    async (toolName: string, mode: CapabilityPinMode) => {
      if (scene === "all") return; // the all-scenes overview is read-only
      const key = `pin:tool:${toolName}`;
      setBusyKey(key);
      try {
        const payload = buildPinUpdatePayload("tool", toolName, scene, mode, overrides);
        const updated = await putCapabilityPinning(manager, payload);
        setOverrides(updated.overrides);
        setUsageTick((n) => n + 1);
      } catch (e) {
        if (isSensitiveLockedError(e)) {
          toast(t("settings-v2.cap_sensitive_locked_hint"), "error");
        } else {
          toast(errorText(e), "error");
        }
      } finally {
        setBusyKey(null);
      }
    },
    [manager, overrides, scene],
  );

  const handleToggleToolVisibility = useCallback(
    async (toolName: string, enabled: boolean) => {
      const role = sceneToVisibilityRole(scene);
      if (!role) return; // the all-scenes overview has no visibility role and never writes
      const key = `vis:${toolName}`;
      setBusyKey(key);
      try {
        const current = await getToolVisibility(manager);
        const next = applyToolVisibilityToggle(current, role, toolName, enabled);
        await putToolVisibility(manager, next);
        setUsageTick((n) => n + 1);
      } catch (e) {
        toast(errorText(e), "error");
      } finally {
        setBusyKey(null);
      }
    },
    [manager, scene],
  );

  const handleSaveMCPServer = useCallback(
    async (update: MCPServerUpdate, clearOverride?: boolean) => {
      const key = `mcp:${update.source}:${update.name}`;
      setBusyKey(key);
      try {
        const nextState = await putManagedMCPServer(manager, update);
        setMcpState(nextState);
        if (clearOverride) {
          await putCapabilityPinning(manager, { kind: "mcp_server", name: update.name, mode: "default" });
        }
        setUsageTick((n) => n + 1);
      } catch (e) {
        toast(errorText(e), "error");
        throw e;
      } finally {
        setBusyKey(null);
      }
    },
    [manager],
  );

  const handleToggleSkillPin = useCallback(
    async (skillName: string, nextPinned: boolean) => {
      const key = `pin:skill:${skillName}`;
      setBusyKey(key);
      try {
        const payload = nextPinned
          ? { kind: "skill" as const, name: skillName, mode: "pinned" as const }
          : buildPinUpdatePayload("skill", skillName, "all", "default", overrides);
        const updated = await putCapabilityPinning(manager, payload);
        setOverrides(updated.overrides);
        setUsageTick((n) => n + 1);
        setCliCapsTick((n) => n + 1);
      } catch (e) {
        toast(errorText(e), "error");
      } finally {
        setBusyKey(null);
      }
    },
    [manager, overrides],
  );

  const pinBusySkill = busyKey?.startsWith("pin:skill:") ? busyKey.slice("pin:skill:".length) : null;

  const handleInspectTool = useCallback(
    (toolName: string) => {
      setInspectTarget({ kind: "tool", name: toolName, scene });
    },
    [scene],
  );

  const handleInspectSharedSkill = useCallback((skillName: string, machineId?: string) => {
    setInspectTarget({ kind: "skill", name: skillName, scope: "shared", machineId });
  }, []);

  const handleInspectCliSkill = useCallback(
    (skillName: string, machineId: string, launcher: string, launcherLabel?: string) => {
      setInspectTarget({ kind: "skill", name: skillName, scope: "cli", machineId, launcher, launcherLabel });
    },
    [],
  );

  return (
    <div className="sv2-skills-page" data-sv2-skills-page="">
      <CapabilitiesBudgetBar
        manager={manager}
        usage={usage}
        loading={usageLoading}
        error={usageError}
        unsupported={usageUnsupported}
        windowRange={windowRange}
        scene={scene}
        overrideCount={overrideCount}
        resetting={resetting}
        onWindowChange={setWindowRange}
        onSceneChange={handleSceneChange}
        onResetAll={handleResetAll}
        onRetry={() => setUsageTick((n) => n + 1)}
        onSurfaceChanged={() => setUsageTick((n) => n + 1)}
      />

      <PersonaToolsMcpSection
        manager={manager}
        scene={scene}
        usageLoading={usageLoading}
        usageError={usageError}
        usageUnsupported={usageUnsupported}
        toolEntries={toolEntries}
        mcpUsageByName={mcpUsageByName}
        mcpState={mcpState}
        mcpLoading={mcpLoading}
        mcpError={mcpError}
        mcpUnsupported={mcpUnsupported}
        installedExtensions={installedExtensions}
        busyKey={busyKey}
        onSetToolPin={handleSetToolPin}
        onToggleToolVisibility={handleToggleToolVisibility}
        onSaveMCPServer={handleSaveMCPServer}
        onOpenIntegration={onOpenIntegration}
        onInspectTool={handleInspectTool}
        onRetryUsage={() => setUsageTick((n) => n + 1)}
        onRetryMcp={() => setMcpTick((n) => n + 1)}
        onSelectEditableScene={() => handleSceneChange("main")}
      />

      <SkillsGroup
        manager={manager}
        title={t("settings-v2.skills_shared_title")}
        tocTitle={t("settings-v2.skills_shared_title")}
        intro={t("settings-v2.skills_shared_intro")}
        skillUsageByName={skillUsageByName}
        pinnedSkillNames={pinnedSkillNames}
        onToggleSkillPin={usageUnsupported ? undefined : handleToggleSkillPin}
        pinBusySkill={pinBusySkill}
        pinnedSummaries={pinnedSummaries}
        onInspectSkill={handleInspectSharedSkill}
        scrollable
      />

      <SavedPrompts />

      <CliCapabilitiesCard
        manager={manager}
        skillUsageByName={skillUsageByName}
        cliToolUsageByName={cliToolUsageByName}
        externalReloadTick={cliCapsTick}
        onPinnedSummariesChange={setPinnedSummaries}
        onOpenWriteBoundary={onOpenWriteBoundary}
        onInspectCliSkill={handleInspectCliSkill}
      />

      <CapabilityInspectDrawer
        manager={manager}
        target={inspectTarget}
        onClose={() => setInspectTarget(null)}
      />
    </div>
  );
}

// The launchers' tabs and the panel keep the ids the page has always used.
const SKILLS_IDS = { tab: (name: string) => `skills-cli-tab-${name}`, panel: (name: string) => `skills-cli-panel-${name}` };

function CliCapabilitiesCard({
  manager,
  skillUsageByName,
  cliToolUsageByName,
  externalReloadTick,
  onPinnedSummariesChange,
  onOpenWriteBoundary,
  onInspectCliSkill,
}: {
  manager: string;
  skillUsageByName: ReadonlyMap<string, CapabilityUsageEntry>;
  cliToolUsageByName: ReadonlyMap<string, CapabilityUsageEntry>;
  externalReloadTick: number;
  onPinnedSummariesChange: (summaries: PinnedSkillSummaries | null) => void;
  onOpenWriteBoundary: () => void;
  onInspectCliSkill: (skillName: string, machineId: string, launcher: string, launcherLabel?: string) => void;
}) {
  const subTabBase = useId();
  const machines = useStore((s) => s.machines);
  const [info, setInfo] = useState<SkillsAssistantInfo | null>(null);
  const [infoLoaded, setInfoLoaded] = useState(false);
  const [infoLoading, setInfoLoading] = useState(true);
  const [infoError, setInfoError] = useState("");
  const [launchers, setLaunchers] = useState<LauncherOption[]>([]);
  const [launchersLoading, setLaunchersLoading] = useState(false);
  const [defaultLauncher, setDefaultLauncher] = useState("");
  const [activeLauncher, setActiveLauncher] = useState("");

  const [subView, setSubView] = useState<CliSubView>("skills");
  const [cliSearch, setCliSearch] = useState("");

  const [catalog, setCatalog] = useState<CliSkillCatalog | null>(null);
  const [skillsLoading, setSkillsLoading] = useState(false);
  const [skillsError, setSkillsError] = useState("");

  const [cliCaps, setCliCaps] = useState<CLICapabilities | null>(null);
  const [cliCapsLoading, setCliCapsLoading] = useState(false);
  const [cliCapsError, setCliCapsError] = useState("");
  const [cliCapsUnsupported, setCliCapsUnsupported] = useState(false);

  const [expandedId, setExpandedId] = useState<string | null>(null);
  const [launcherReloadTick, setLauncherReloadTick] = useState(0);
  const [reloadTick, setReloadTick] = useState(0);

  const infoAbort = useRef<AbortController | null>(null);
  const launchersAbort = useRef<AbortController | null>(null);
  const skillsAbort = useRef<AbortController | null>(null);
  const cliCapsAbort = useRef<AbortController | null>(null);

  const scopedApi: typeof api = useCallback(
    (path, init) =>
      api(path, {
        ...init,
        headers: { ...Object.fromEntries(new Headers(init?.headers)), [MANAGER_HEADER]: manager },
      }),
    [manager],
  );

  // 1. Load assistant execution metadata (machine_id, default launcher, cwd).
  const loadInfo = useCallback(() => {
    infoAbort.current?.abort();
    const ac = new AbortController();
    infoAbort.current = ac;
    setInfoLoading(true);
    setInfoError("");
    scopedApi<SkillsAssistantInfo>("/assistant", { signal: ac.signal }).then(
      (r) => {
        if (ac.signal.aborted) return;
        setInfo(r);
        setInfoLoaded(true);
        setInfoLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setInfoError(errorText(e));
        setInfoLoaded(true);
        setInfoLoading(false);
      },
    );
  }, [scopedApi]);

  useEffect(() => {
    loadInfo();
    return () => infoAbort.current?.abort();
  }, [loadInfo]);

  const machineId = info?.machine_id || info?.main_machine_id || "";
  const machine = machines.find((m) => m.id === machineId);
  const machineName = machine?.name || machineId;
  const machineOffline = Boolean(machine && !machine.online);
  const infoDefaultLauncher = canonicalLauncher(info?.launcher?.trim() || "");

  // 2. Discover available CLI launchers on the assistant's machine.
  useEffect(() => {
    if (!infoLoaded || infoLoading) return;
    launchersAbort.current?.abort();
    if (!machineId || machineOffline) {
      setLaunchers([]);
      setDefaultLauncher("");
      setActiveLauncher("");
      setCatalog(null);
      setCliCaps(null);
      onPinnedSummariesChange(null);
      setLaunchersLoading(false);
      return;
    }

    const ac = new AbortController();
    launchersAbort.current = ac;
    setLaunchersLoading(true);

    machineLaunchers(machineId, { purpose: "assistant", manager, signal: ac.signal }).then(
      (res) => {
        if (ac.signal.aborted) return;
        const resolvedDefault = canonicalLauncher(res.default?.provider?.trim() || infoDefaultLauncher || "");
        const seen = new Set<string>();
        const opts: LauncherOption[] = [];
        for (const item of res.launchers ?? []) {
          if (!item.name || seen.has(item.name) || !isSkillCapableLauncher(item)) continue;
          seen.add(item.name);
          opts.push({ name: item.name, display_name: item.display_name, agent: item.agent_type || item.agent });
        }
        if (resolvedDefault && !seen.has(resolvedDefault)) {
          opts.unshift({ name: resolvedDefault });
          seen.add(resolvedDefault);
        }
        if (opts.length === 0) {
          opts.push({ name: resolvedDefault || "claude" });
        }
        const initial = (resolvedDefault && opts.some((o) => o.name === resolvedDefault)) ? resolvedDefault : opts[0].name;
        setLaunchers(opts);
        setDefaultLauncher(initial);
        setActiveLauncher((cur) => (cur && opts.some((o) => o.name === cur) ? cur : initial));
        setLaunchersLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        const fallbackName = infoDefaultLauncher || "claude";
        setLaunchers([{ name: fallbackName }]);
        setDefaultLauncher(fallbackName);
        setActiveLauncher((cur) => cur || fallbackName);
        setLaunchersLoading(false);
      },
    );

    return () => ac.abort();
  }, [infoLoaded, infoLoading, infoDefaultLauncher, launcherReloadTick, machineId, machineOffline, manager, onPinnedSummariesChange]);

  // 3. Query GET /api/v1/assistant/skills?machine_id=<machine>&launcher=<launcher>.
  useEffect(() => {
    if (!infoLoaded || infoLoading) return;
    if (!machineId || machineOffline || !activeLauncher) {
      skillsAbort.current?.abort();
      setCatalog(null);
      setSkillsLoading(false);
      setSkillsError("");
      return;
    }

    skillsAbort.current?.abort();
    const ac = new AbortController();
    skillsAbort.current = ac;
    setCatalog(null);
    setSkillsLoading(true);
    setSkillsError("");
    setExpandedId(null);

    const query = new URLSearchParams({ machine_id: machineId, launcher: activeLauncher });
    scopedApi<CliSkillCatalog>(`/assistant/skills?${query.toString()}`, { signal: ac.signal }).then(
      (res) => {
        if (ac.signal.aborted) return;
        if (res.catalog_version !== 1) {
          setCatalog(null);
          setSkillsError(t("settings-v2.skills_cli_unsupported"));
          setSkillsLoading(false);
          return;
        }
        setCatalog({ ...res, skills: res.skills ?? [] });
        setSkillsLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        setCatalog(null);
        setSkillsError(errorText(e));
        setSkillsLoading(false);
      },
    );

    return () => ac.abort();
  }, [activeLauncher, infoLoaded, infoLoading, machineId, machineOffline, reloadTick, scopedApi]);

  // 4. Query GET /api/v1/assistant/cli-capabilities?machine_id=<machine>&launcher=<launcher>.
  useEffect(() => {
    if (!infoLoaded || infoLoading) return;
    if (!machineId || machineOffline || !activeLauncher) {
      cliCapsAbort.current?.abort();
      setCliCaps(null);
      setCliCapsLoading(false);
      setCliCapsError("");
      setCliCapsUnsupported(false);
      onPinnedSummariesChange(null);
      return;
    }

    cliCapsAbort.current?.abort();
    const ac = new AbortController();
    cliCapsAbort.current = ac;
    setCliCaps(null);
    setCliCapsLoading(true);
    setCliCapsError("");
    setCliCapsUnsupported(false);

    getCLICapabilities(manager, { machineId, launcher: activeLauncher }, ac.signal).then(
      (res) => {
        if (ac.signal.aborted) return;
        setCliCaps(res);
        onPinnedSummariesChange(res.pinned_skill_summaries ?? null);
        setCliCapsLoading(false);
      },
      (e) => {
        if (ac.signal.aborted || isAbort(e)) return;
        if (isUnsupportedCapabilityError(e)) {
          setCliCapsUnsupported(true);
          setCliCaps(null);
          onPinnedSummariesChange(null);
        } else {
          setCliCapsError(errorText(e));
          setCliCaps(null);
        }
        setCliCapsLoading(false);
      },
    );

    return () => ac.abort();
  }, [activeLauncher, externalReloadTick, infoLoaded, infoLoading, machineId, machineOffline, manager, onPinnedSummariesChange, reloadTick]);

  const refreshAll = useCallback(() => {
    setLauncherReloadTick((n) => n + 1);
    setReloadTick((n) => n + 1);
  }, []);

  const selectLauncher = useCallback(
    (next: string) => {
      if (next !== activeLauncher) {
        setCatalog(null);
        setCliCaps(null);
        setActiveLauncher(next);
      }
    },
    [activeLauncher],
  );

  const activeOption = useMemo(
    () => launchers.find((l) => l.name === activeLauncher) ?? (activeLauncher ? { name: activeLauncher } : null),
    [activeLauncher, launchers],
  );
  const activeLabel = activeOption ? providerTitle(activeOption) : activeLauncher;

  const q = cliSearch.trim().toLowerCase();

  const groupedSkills = useMemo(() => {
    const skills = (catalog?.skills ?? []).filter((skill) => {
      if (!q) return true;
      const hay = `${skill.name} ${skill.description ?? ""} ${skill.source ?? ""} ${skill.path ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
    const byBucket = new Map<SourceBucket, { skill: CliSkillEntry; location?: string }[]>();
    for (const skill of skills) {
      const { bucket, location } = classifySkillSource(skill.source || "");
      const arr = byBucket.get(bucket) ?? [];
      arr.push({ skill, location });
      byBucket.set(bucket, arr);
    }
    return SOURCE_ORDER.filter((b) => (byBucket.get(b)?.length ?? 0) > 0).map((bucket) => ({
      bucket,
      label: sourceBucketLabel(bucket),
      items: byBucket.get(bucket)!,
    }));
  }, [catalog, q]);

  const filteredBuiltinTools = useMemo(() => {
    const tools = cliCaps?.tools ?? [];
    if (!q) return tools;
    return tools.filter((tool) => {
      const hay = `${tool.name} ${tool.category} ${tool.description ?? ""}`.toLowerCase();
      return hay.includes(q);
    });
  }, [cliCaps, q]);

  const filteredLocalMcp = useMemo(() => {
    const servers = cliCaps?.mcp_servers ?? [];
    if (!q) return servers;
    return servers.filter((srv) => {
      const hay = `${srv.name} ${srv.transport} ${srv.command ?? ""} ${srv.url_host ?? ""} ${srv.source_path}`.toLowerCase();
      return hay.includes(q);
    });
  }, [cliCaps, q]);

  const totalSkillsCount = catalog?.skills.length ?? 0;
  const totalToolsCount = cliCaps?.tools.length ?? 0;
  const totalLocalMcpCount = cliCaps?.mcp_servers.length ?? 0;

  return (
    <Group
      anchor="cli-skills"
      tocTitle={t("settings-v2.skills_cli_title")}
      title={
        <span className="flex items-center gap-2">
          {t("settings-v2.skills_cli_title")}
          {catalog && totalSkillsCount > 0 && (
            <span className="font-normal tabular-nums">{t("settings-skills.count", { count: totalSkillsCount })}</span>
          )}
        </span>
      }
      right={
        machineId && activeLauncher && !machineOffline ? (
          <Button
            tone="quiet"
            icon="retry"
            size="sm"
            disabled={launchersLoading || skillsLoading || cliCapsLoading}
            onClick={refreshAll}
          >
            {t("settings-v2.skills_cli_refresh")}
          </Button>
        ) : undefined
      }
      footer={
        catalog && catalog.complete === false
          ? t("settings-v2.skills_cli_partial_footer")
          : t("settings-v2.skills_cli_footer")
      }
    >
      {launchers.length > 0 && (
        <div className="sv2-engine-bar">
          <Tabs
            label={t("settings-v2.skills_cli_tablist")}
            value={activeLauncher}
            onChange={selectLauncher}
            elementIds={SKILLS_IDS}
            items={launchers.map((opt) => ({
              id: opt.name,
              label: providerTitle(opt),
              testId: `skills-cli-tab-${opt.name}`,
              trailing: opt.name === defaultLauncher && launchers.length > 1
                ? <span className="sv2-skill-default-tag">{t("settings-v2.skills_cli_default_badge")}</span>
                : undefined,
            }))}
          />
          <p className="sv2-engine-hint">
            {machineName
              ? t("settings-v2.skills_cli_hint_on", { machine: machineName })
              : t("settings-v2.skills_cli_hint")}
          </p>
        </div>
      )}

      <div
        id={activeLauncher ? `skills-cli-panel-${activeLauncher}` : undefined}
        role="tabpanel"
        aria-labelledby={activeLauncher ? `skills-cli-tab-${activeLauncher}` : undefined}
        data-skills-cli-panel={activeLauncher || undefined}
      >
        {!infoLoaded || infoLoading ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : infoError && !machineId ? (
          <RowFailed text={infoError} retry={t("settings-skills.retry")} onRetry={loadInfo} />
        ) : !machineId ? (
          <SettingsHint>{t("settings-v2.skills_cli_no_machine")}</SettingsHint>
        ) : machineOffline ? (
          <RowFailed
            text={t("settings-v2.skills_cli_offline", { machine: machineName })}
            retry={t("settings-skills.retry")}
            onRetry={loadInfo}
          />
        ) : launchersLoading || !activeLauncher ? (
          <div className="px-4 py-4">
            <Loading />
          </div>
        ) : (
          <div className="sv2-cap-scroll-box sv2-cap-scroll-cli" data-cli-capabilities-scroll="">
            <div className="sv2-cap-sticky-toolbar">
              <div className="sv2-cap-cli-subbar">
                <Tabs
                  idBase={subTabBase}
                  label={t("settings-v2.cli_subview_tablist")}
                  value={subView}
                  onChange={setSubView}
                  items={[
                    {
                      id: "skills",
                      label: t("settings-v2.cli_subtab_skills"),
                      count: catalog ? totalSkillsCount : undefined,
                      testId: "cli-subtab-skills",
                    },
                    {
                      id: "tools",
                      label: t("settings-v2.cli_subtab_tools"),
                      count: cliCaps ? totalToolsCount : undefined,
                      testId: "cli-subtab-tools",
                    },
                    {
                      id: "mcp",
                      label: t("settings-v2.cli_subtab_mcp"),
                      count: cliCaps ? totalLocalMcpCount : undefined,
                      testId: "cli-subtab-mcp",
                    },
                  ]}
                />
                <SearchField
                  value={cliSearch}
                  onChange={setCliSearch}
                  placeholder={t("settings-v2.cli_search_placeholder")}
                  tone="inset"
                  className="mt-2 w-full"
                />
              </div>
            </div>

            {subView === "skills" && (
              <TabPanel idBase={subTabBase} id="skills" data-cli-subpanel="skills">
                {skillsLoading ? (
                  <div className="px-4 py-4">
                    <Loading />
                  </div>
                ) : skillsError ? (
                  <RowFailed
                    text={t("settings-v2.skills_cli_failed", { engine: activeLabel, error: skillsError })}
                    retry={t("settings-skills.retry")}
                    onRetry={() => setReloadTick((n) => n + 1)}
                  />
                ) : groupedSkills.length === 0 ? (
                  <SettingsHint>
                    {q
                      ? t("settings-v2.cli_search_empty")
                      : t("settings-v2.skills_cli_empty", { engine: activeLabel })}
                  </SettingsHint>
                ) : (
                  groupedSkills.map((group) => (
                    <div key={group.bucket} data-skills-source-group={group.bucket}>
                      <div className="sv2-skill-source-head">
                        <span>{group.label}</span>
                        <span className="tabular-nums">{group.items.length}</span>
                      </div>
                      <div className="divide-y divide-line">
                        {group.items.map(({ skill, location }) => {
                          const key = skill.id || `${skill.source}:${skill.name}`;
                          const expanded = expandedId === key;
                          const usage = skillUsageByName.get(skill.name);
                          const resolvedLocation =
                            skill.path ||
                            (location && location !== "." ? location : undefined) ||
                            (group.bucket === "workspace" && info?.cwd ? info.cwd : location);
                          return (
                            <div key={key} className="sv2-skill-item">
                              <div className="sv2-skill-row-wrap">
                                <button
                                  type="button"
                                  aria-expanded={expanded}
                                  data-cli-skill={skill.name}
                                  onClick={() => setExpandedId((cur) => (cur === key ? null : key))}
                                  className="sv2-skill-row"
                                >
                                  <div className="min-w-0 flex-1">
                                    <div className="sv2-skill-name truncate">{skill.name}</div>
                                    {skill.description && (
                                      <div className="sv2-skill-desc truncate" title={skill.description}>
                                        {skill.description}
                                      </div>
                                    )}
                                  </div>
                                  <div className="flex shrink-0 items-center gap-2">
                                    {usage && usage.calls_total > 0 && (
                                      <Pill>{t("settings-v2.cap_metric_calls_short", { total: usage.calls_total })}</Pill>
                                    )}
                                    <Pill tone={group.bucket === "builtin" ? undefined : "accent"}>{group.label}</Pill>
                                    <Icon
                                      name="chevron"
                                      size={12}
                                      stroke={2.2}
                                      className="sv2-skill-chevron"
                                      style={{ transform: expanded ? "rotate(180deg)" : "none" }}
                                    />
                                  </div>
                                </button>
                                <div className="sv2-skill-row-inspect">
                                  <IconButton
                                    icon="read"
                                    size={26}
                                    iconSize={13}
                                    label={t("settings-v2.cap_inspect_skill_aria", { name: skill.name })}
                                    title={t("settings-v2.cap_inspect_view_content")}
                                    testId={`cli-skill-inspect-${skill.name}`}
                                    onClick={() => onInspectCliSkill(skill.name, machineId, activeLauncher, activeLabel)}
                                  />
                                </div>
                              </div>

                              {expanded && (
                                <div data-cli-skill-detail={skill.name} className="sv2-skill-detail">
                                  {skill.description ? (
                                    <p className="sv2-skill-detail-desc">{skill.description}</p>
                                  ) : (
                                    <p className="sv2-skill-detail-empty">{t("settings-v2.skills_cli_no_description")}</p>
                                  )}
                                  <dl className="sv2-skill-meta">
                                    <dt>{t("settings-v2.skills_detail_source")}</dt>
                                    <dd>{skill.source || group.label}</dd>
                                    <dt>{t("settings-v2.skills_detail_engine")}</dt>
                                    <dd>
                                      {activeLabel}
                                      {activeOption && activeLabel.toLowerCase() !== activeOption.name.toLowerCase() && (
                                        <span className="ml-1.5 font-mono text-ink-3">({activeOption.name})</span>
                                      )}
                                    </dd>
                                    {resolvedLocation && (
                                      <>
                                        <dt>{t("settings-v2.skills_detail_path")}</dt>
                                        <dd className="font-mono break-all">{resolvedLocation}</dd>
                                      </>
                                    )}
                                    <dt>{t("settings-v2.skills_detail_usage")}</dt>
                                    <dd className="font-mono">@{skill.name}</dd>
                                  </dl>
                                  <div className="sv2-skill-detail-actions">
                                    <Button
                                      tone="secondary"
                                      size="sm"
                                      icon="read"
                                      testId={`cli-skill-inspect-detail-${skill.name}`}
                                      onClick={() => onInspectCliSkill(skill.name, machineId, activeLauncher, activeLabel)}
                                    >
                                      {t("settings-v2.cap_inspect_view_content")}
                                    </Button>
                                  </div>
                                </div>
                              )}
                            </div>
                          );
                        })}
                      </div>
                    </div>
                  ))
                )}
              </TabPanel>
            )}

            {subView === "tools" && (
              <TabPanel idBase={subTabBase} id="tools" data-cli-subpanel="tools">
                {cliCaps?.write_boundary && (
                  <Row
                    anchor="cli-write-boundary"
                    label={t("settings-v2.cli_write_boundary_title")}
                    hint={
                      <>
                        {t(`settings-v2.cli_write_boundary_${cliCaps.write_boundary.mode}`)}
                        {cliCaps.write_boundary.os_sandbox && <> {t("settings-v2.cli_write_boundary_sandbox")}</>}
                      </>
                    }
                    wrapHint
                    wrapLabel
                    onClick={onOpenWriteBoundary}
                  />
                )}
                {cliCapsLoading ? (
                  <div className="px-4 py-4">
                    <Loading />
                  </div>
                ) : cliCapsUnsupported ? (
                  <SettingsHint>{t("settings-v2.cli_caps_unsupported")}</SettingsHint>
                ) : cliCapsError ? (
                  <RowFailed
                    text={t("settings-v2.cli_caps_failed", { engine: activeLabel, error: cliCapsError })}
                    retry={t("settings-skills.retry")}
                    onRetry={() => setReloadTick((n) => n + 1)}
                  />
                ) : filteredBuiltinTools.length === 0 ? (
                  <SettingsHint>
                    {q
                      ? t("settings-v2.cli_search_empty")
                      : cliCaps?.status_text || t("settings-v2.cli_tools_empty", { engine: activeLabel })}
                  </SettingsHint>
                ) : (
                  <div className="divide-y divide-line">
                    {filteredBuiltinTools.map((tool) => {
                      const usage = cliToolUsageByName.get(tool.name);
                      return (
                        <div key={tool.name} className="sv2-cap-cli-row" data-cli-builtin-tool={tool.name}>
                          <div className="min-w-0 flex-1">
                            <div className="sv2-cap-title-line">
                              <span className="sv2-cap-name font-mono truncate">{tool.name}</span>
                              <Pill>{cliCategoryLabel(tool.category)}</Pill>
                            </div>
                            {tool.description && (
                              <p className="sv2-skill-desc">{tool.description}</p>
                            )}
                          </div>
                          {usage && usage.calls_total > 0 && (
                            <Pill tone="accent" data-cli-tool-calls={tool.name}>
                              {t("settings-v2.cap_metric_calls_short", { total: usage.calls_total })}
                            </Pill>
                          )}
                        </div>
                      );
                    })}
                  </div>
                )}
              </TabPanel>
            )}

            {subView === "mcp" && (
              <TabPanel idBase={subTabBase} id="mcp" data-cli-subpanel="mcp">
                {cliCapsLoading ? (
                  <div className="px-4 py-4">
                    <Loading />
                  </div>
                ) : cliCapsUnsupported ? (
                  <SettingsHint>{t("settings-v2.cli_caps_unsupported")}</SettingsHint>
                ) : cliCapsError ? (
                  <RowFailed
                    text={t("settings-v2.cli_caps_failed", { engine: activeLabel, error: cliCapsError })}
                    retry={t("settings-skills.retry")}
                    onRetry={() => setReloadTick((n) => n + 1)}
                  />
                ) : (
                  <>
                    {cliCaps && cliCaps.status !== "ready" && cliCaps.status_text && (
                      <div className="sv2-cap-status-banner" data-cli-caps-status={cliCaps.status}>
                        <Pill tone={cliCaps.status === "partial" ? "orange" : undefined}>
                          {cliCaps.status}
                        </Pill>
                        <span className="text-submeta text-ink-2">{cliCaps.status_text}</span>
                      </div>
                    )}

                    {filteredLocalMcp.length === 0 ? (
                      <SettingsHint>
                        {q
                          ? t("settings-v2.cli_search_empty")
                          : cliCaps?.status_text || t("settings-v2.cli_local_mcp_empty", { engine: activeLabel })}
                      </SettingsHint>
                    ) : (
                      <div className="divide-y divide-line">
                        {filteredLocalMcp.map((srv) => {
                          const endpoint = srv.transport === "http" ? srv.url_host : srv.command;
                          return (
                            <div key={`${srv.source_path}:${srv.name}`} className="sv2-cap-cli-row" data-cli-local-mcp={srv.name}>
                              <div className="min-w-0 flex-1">
                                <div className="sv2-cap-title-line">
                                  <span className="sv2-cap-name font-mono truncate">{srv.name}</span>
                                  <Pill tone="outline">{srv.transport}</Pill>
                                  <Pill tone={srv.enabled ? "green" : undefined}>
                                    {srv.enabled ? t("settings-v2.cli_mcp_enabled") : t("settings-v2.cli_mcp_disabled")}
                                  </Pill>
                                </div>
                                <div className="sv2-cap-metrics">
                                  {endpoint && <span className="font-mono truncate">{endpoint}</span>}
                                  {srv.source_path && (
                                    <span className="font-mono truncate" title={srv.source_path}>
                                      {srv.source_path}
                                    </span>
                                  )}
                                </div>
                                {srv.env_keys.length > 0 && (
                                  <div className="sv2-cap-env-pills">
                                    {srv.env_keys.map((k) => (
                                      <span key={k} className="sv2-cap-env-chip font-mono">
                                        {k}
                                      </span>
                                    ))}
                                  </div>
                                )}
                              </div>
                            </div>
                          );
                        })}
                      </div>
                    )}

                    {cliCaps && cliCaps.config_files.length > 0 && (
                      <div className="sv2-cap-config-files" data-cli-config-files="">
                        <div className="sv2-cap-config-files-title">
                          {t("settings-v2.cli_config_files_title")}
                        </div>
                        <div className="flex flex-col gap-1">
                          {cliCaps.config_files.map((cf) => (
                            <div key={cf.path} className="sv2-cap-config-file-row" data-cli-config-file={cf.path}>
                              <span className="min-w-0 flex-1 truncate font-mono text-submeta text-ink-2" title={cf.path}>
                                {cf.path}
                              </span>
                              <Pill tone={configStatusTone(cf.status)}>{configStatusLabel(cf.status)}</Pill>
                            </div>
                          ))}
                        </div>
                      </div>
                    )}
                  </>
                )}
              </TabPanel>
            )}
          </div>
        )}
      </div>
    </Group>
  );
}
