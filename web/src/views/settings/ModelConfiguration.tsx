import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { formatNumber, t } from "../../i18n";
import { ApiError, errorText, invalidateInFlightGets } from "../../lib/api";
import { BASE } from "../../lib/base";
import { codingAgentPermissionHref } from "../../lib/agent-permission-copy";
import { SUPERVISE_PURPOSE } from "../../lib/background-supervisor";
import { machineBelongsToManager, sameManager } from "../../lib/manager-choice";
import { modelPurpose, type ModelConfigurationBody, type ModelPurpose } from "../../lib/model-config";
import {
  buildInheritanceView, canWriteInheritanceOverrides, catalogLists, chooseProvider, clearPurposeOverride, draftFor,
  effectiveOverviewItems, followedCategory, followTargetInfo, formatResetResolved,
  hasInheritanceLayout, INHERITANCE_ROOT_ORDER, inheritanceParentName, inheritanceRootName,
  modelInheritanceConfiguration, modelPatch, primaryInheritanceStatus, purposeGroups, purposeResetScope,
  resetModelOverrides, resolvedOriginLine, resolvedPurposeRowSummary, restoreModelOverrides, saveModelPurpose,
  withPurposeAfter, withUsesAfterCategories,
} from "../../lib/model-config-execution";
import {
  evaluateDefaultLauncherHealth, launcherToProviderId, providerToLauncherName,
} from "../../lib/launcher-fleet-health";
import type { ModelInheritanceRoot, ModelOverrideScope, ModelOverrideUndoReceipt } from "../../lib/model-inheritance-wire";
import { MODEL_ROLES_FEATURE } from "../../lib/model-profiles";
import { effortTitle } from "../../lib/session-actions";
import { useStore } from "../../lib/store";
import { Button, IconButton, Loading, Pill, toast } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { Icon } from "../../ui/icons";
import { SEARCH_FOCUS } from "../../ui/SearchField";
import { scrollBehavior } from "../../ui/stream/motion";
import { CollaborationRoles, type DefaultRoleSummary } from "./CollaborationRoles";
import {
  DefaultLauncherHealthNote, launcherDisplayName, launcherHealthBadgeText, notifyDefaultLauncherSwitched,
  onDefaultLauncherSwitched, useLauncherFleetHealth,
} from "../DefaultLauncherHealthNote";
import { ModelAdvancedOverrides, PurposeRow, type ResetFeedbackBanner } from "./ModelAdvancedOverrides";
import { ModelSwitchAllCard } from "./ModelSwitchAllCard";
import { canSwitchAll } from "../../lib/model-switch-all";
import { ModelProfiles } from "./ModelProfiles";
import { PurposeEditor } from "./ModelPurposeEditor";
import { ConfigurationManager } from "./ConfigurationManager";
import { Group } from "./SettingsParts";

export function ModelConfiguration({
  open,
  onOpen,
  onProviders,
  onJump,
}: {
  open: string | null;
  onOpen: (id: string | null) => void;
  onProviders: () => void;
  onJump?: (target: string) => void;
}) {
  return (
    <ConfigurationManager>
      {(manager) => (
        <ModelConfigurationForManager
          key={manager}
          manager={manager}
          open={open}
          onOpen={onOpen}
          onProviders={onProviders}
          onJump={onJump}
        />
      )}
    </ConfigurationManager>
  );
}

function rootHint(rootId: ModelInheritanceRoot, rolesOwnDispatch: boolean): string {
  if (rootId === "assistant") return t("settings-modelconfiguration.root_assistant_hint");
  if (rootId === "agent.new") {
    return rolesOwnDispatch
      ? t("settings-modelconfiguration.root_agent_new_hint_manual")
      : t("settings-modelconfiguration.root_agent_new_hint");
  }
  return t("settings-modelconfiguration.root_kb_hint");
}

function ModelConfigurationForManager({
  manager,
  open,
  onOpen,
  onProviders,
  onJump,
}: {
  manager: string;
  open: string | null;
  onOpen: (id: string | null) => void;
  onProviders: () => void;
  onJump?: (target: string) => void;
}) {
  const [data, setData] = useState<ModelConfigurationBody | null>(null);
  const [error, setError] = useState("");
  const [query, setQuery] = useState("");
  const [advancedOpen, setAdvancedOpen] = useState(false);
  const [advancedSectionOpen, setAdvancedSectionOpen] = useState(false);
  const [busyResetKey, setBusyResetKey] = useState<string | null>(null);
  const resettingRef = useRef(false);
  const undoReceiptRef = useRef<ModelOverrideUndoReceipt | null>(null);
  const [resetFeedback, setResetFeedback] = useState<ResetFeedbackBanner | null>(null);
  const [resetError, setResetError] = useState("");
  const [resetConflict, setResetConflict] = useState(false);
  const [activeProfileName, setActiveProfileName] = useState<string | undefined>(undefined);
  const [rolesRefresh, setRolesRefresh] = useState(0);
  const [supportsRoleDispatch, setSupportsRoleDispatch] = useState(true);
  const [defaultRole, setDefaultRole] = useState<DefaultRoleSummary | null>(null);
  const [switchingLauncher, setSwitchingLauncher] = useState(false);
  const [switchLauncherError, setSwitchLauncherError] = useState("");
  const switchingLauncherRef = useRef(false);
  const mountedRef = useRef(true);

  const allMachines = useStore((s) => s.machines);
  const scopedMachines = useMemo(
    () => (allMachines ?? []).filter((m) => machineBelongsToManager(m, manager)),
    [allMachines, manager],
  );
  const rolesEnabled = useStore(({ features, assistant }) =>
    features.includes(MODEL_ROLES_FEATURE)
    && assistant?.collaboration_roles === true
    && sameManager(assistant.manager, manager),
  );
  const rolesOwnDispatch = rolesEnabled && supportsRoleDispatch;

  useEffect(() => {
    mountedRef.current = true;
    return () => { mountedRef.current = false; };
  }, []);

  // Each load's number: only the latest one's answer is shown, so an older GET still on its way cannot overwrite a save.
  const loads = useRef(0);
  const load = async (fresh = false) => {
    const at = ++loads.current;
    if (fresh) invalidateInFlightGets("/model-config");
    try {
      const absent = (e: unknown) => { if (e instanceof ApiError && e.status === 404) return undefined; throw e; };
      const catalog = await modelInheritanceConfiguration(manager);
      if (hasInheritanceLayout(catalog)) {
        if (at !== loads.current) return;
        setData(catalog);
        setError("");
        return;
      }
      // Older hub/Manager without inheritance layout: preserve legacy supervisor lookup and grouping.
      const supervise = catalogLists(catalog, SUPERVISE_PURPOSE)
        ? undefined
        : await modelPurpose(SUPERVISE_PURPOSE, manager).catch(absent);
      if (at !== loads.current) return;
      setData(
        withPurposeAfter(
          withUsesAfterCategories(withPurposeAfter(catalog, SUPERVISE_PURPOSE, "assistant", supervise?.purpose)),
          "assistant.main",
          "assistant",
        ),
      );
      setError("");
    } catch (e) {
      if (at !== loads.current) return;
      setError(e instanceof ApiError && e.status === 404 ? t("settings-modelconfiguration.unsupported") : errorText(e));
    }
  };
  useEffect(() => { void load(); }, []);

  const clearTransientResetState = () => {
    undoReceiptRef.current = null;
    setResetFeedback(null);
    setResetError("");
    setResetConflict(false);
  };

  const reload = (opts?: { keepFeedback?: boolean }) => {
    if (!opts?.keepFeedback) clearTransientResetState();
    setRolesRefresh((value) => value + 1);
    return load(true);
  };

  useEffect(() => {
    return onDefaultLauncherSwitched((changedManager) => {
      if (!changedManager || sameManager(changedManager, manager)) void reload({ keepFeedback: true });
    });
  }, [manager]);

  const { fleet: fleetHealth, k1: fleetK1, reload: reloadFleetHealth } = useLauncherFleetHealth({
    machines: scopedMachines,
    manager,
    providers: data?.providers,
    k1: data,
    enabled: Boolean(data),
  });

  const codingPurpose = useMemo(
    () => data?.purposes.find((p) => p.id === "agent.new"),
    [data],
  );
  const codingLauncherReport = useMemo(() => {
    if (!data || !codingPurpose) return null;
    const launcher = providerToLauncherName(codingPurpose.effective?.provider || codingPurpose.override?.provider);
    if (!launcher) return null;
    return evaluateDefaultLauncherHealth({
      currentLauncher: launcher,
      fleet: fleetHealth,
      providers: data.providers,
      allowedProviderIds: codingPurpose.provider_ids,
      k1: fleetK1,
    });
  }, [data, codingPurpose, fleetHealth, fleetK1]);

  const switchDefaultCodingLauncher = useCallback(async (fallbackLauncher: string) => {
    if (!codingPurpose || !data || switchingLauncherRef.current) return;
    switchingLauncherRef.current = true;
    setSwitchingLauncher(true);
    setSwitchLauncherError("");
    const at = loads.current;
    try {
      const nextDraft = chooseProvider(draftFor(codingPurpose), launcherToProviderId(fallbackLauncher));
      const patch = modelPatch(codingPurpose, nextDraft);
      await saveModelPurpose(codingPurpose, patch, manager);
      if (!mountedRef.current || at !== loads.current) return;
      notifyDefaultLauncherSwitched(manager);
      reloadFleetHealth();
      await reload();
      toast(
        t("settings-modelconfiguration.fleet_switched", {
          name: launcherDisplayName(fallbackLauncher, data.providers),
        }),
        "ok",
      );
    } catch (e) {
      if (!mountedRef.current) return;
      const msg = e instanceof ApiError && e.status === 409
        ? t("settings-modelconfiguration.conflict")
        : errorText(e);
      setSwitchLauncherError(msg);
      toast(msg, "error");
      if (e instanceof ApiError && e.status === 409) await reload();
    } finally {
      switchingLauncherRef.current = false;
      if (mountedRef.current) setSwitchingLauncher(false);
    }
  }, [codingPurpose, data, manager, reloadFleetHealth]);

  const inheritanceMode = hasInheritanceLayout(data);
  const overrideWrites = canWriteInheritanceOverrides(data);

  const inheritanceView = useMemo(
    () => (hasInheritanceLayout(data) ? buildInheritanceView(data, query) : null),
    [data, query],
  );
  const legacyGroups = useMemo(
    () => (!inheritanceMode ? purposeGroups(data?.purposes ?? [], query, data?.providers) : []),
    [data, inheritanceMode, query],
  );
  const legacyOverview = useMemo(
    () => (!inheritanceMode && data
      ? effectiveOverviewItems(data.purposes, data.providers, effortTitle).filter((entry) => !rolesOwnDispatch || entry.slot !== "coding")
      : []),
    [data, inheritanceMode, rolesOwnDispatch],
  );
  const primaryPurposeIds = useMemo(
    () => (inheritanceMode
      ? new Set<string>(INHERITANCE_ROOT_ORDER)
      : new Set(legacyOverview.flatMap((entry) => (entry.purpose ? [entry.purpose.id] : [])))),
    [inheritanceMode, legacyOverview],
  );

  useEffect(() => {
    if (!data || !open) return;
    if (inheritanceView && inheritanceView.allIndependent.some((p) => p.id === open)) {
      setAdvancedSectionOpen(true);
      return;
    }
    if (!primaryPurposeIds.has(open)) setAdvancedOpen(true);
  }, [data, inheritanceView, open, primaryPurposeIds]);

  const handleQueryChange = (next: string) => {
    if (next && !query) setAdvancedOpen(true);
    setQuery(next);
    if (next.trim() && hasInheritanceLayout(data)) {
      const nextView = buildInheritanceView(data, next);
      if (nextView.independent.length > 0) setAdvancedSectionOpen(true);
    }
  };

  const followMeta = (purpose: ModelPurpose) => {
    const info = data ? followTargetInfo(purpose, data.purposes, data.providers, activeProfileName, effortTitle) : null;
    const label = !info
      ? t("settings-modelconfiguration.follow_default")
      : info.profileName
        ? t("settings-modelconfiguration.follow_target_with_scheme", { target: info.targetName, scheme: info.profileName })
        : t("settings-modelconfiguration.follow_target", { target: info.targetName });
    const title = info?.targetSummary ? t("settings-modelconfiguration.follow_target_preview", { summary: info.targetSummary }) : undefined;
    return { info, label, title };
  };

  const runOverrideUndo = useCallback(async (explicitReceipt?: ModelOverrideUndoReceipt) => {
    const receipt = explicitReceipt ?? undoReceiptRef.current;
    if (!receipt || resettingRef.current) return;
    resettingRef.current = true;
    setBusyResetKey("undo");
    setResetError("");
    setResetConflict(false);
    try {
      await restoreModelOverrides(receipt, manager);
      undoReceiptRef.current = null;
      setResetFeedback(null);
      await reload({ keepFeedback: true });
      toast(t("settings-modelconfiguration.undo_restored"), "ok");
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        const msg = t("settings-modelconfiguration.override_conflict");
        setResetConflict(true);
        setResetError(msg);
        toast(msg, "error");
      } else if (e instanceof ApiError && e.status === 410) {
        undoReceiptRef.current = null;
        setResetFeedback((prev) => (prev ? { ...prev, hasUndo: false } : null));
        const msg = errorText(e) || t("settings-modelconfiguration.undo_expired");
        setResetError(msg);
        toast(msg, "error");
      } else {
        const msg = errorText(e);
        setResetError(msg);
        toast(msg, "error");
      }
    } finally {
      resettingRef.current = false;
      setBusyResetKey(null);
    }
  }, [manager]);

  const runOverrideReset = useCallback(async (
    scope: ModelOverrideScope,
    key: string,
    targetPurpose?: ModelPurpose,
  ): Promise<boolean> => {
    if (resettingRef.current || !hasInheritanceLayout(data) || !canWriteInheritanceOverrides(data)) return false;
    resettingRef.current = true;
    setBusyResetKey(key);
    setResetError("");
    setResetConflict(false);
    try {
      const result = await resetModelOverrides(
        { scope, expected_revision: data.overrides_revision, dry_run: false },
        manager,
      );
      const receipt = result.undo_receipt ?? null;
      undoReceiptRef.current = receipt;
      setResetFeedback({ result, hasUndo: Boolean(receipt) });
      await reload({ keepFeedback: true });

      const appliedCount = result.applied.length;
      const skippedCount = result.skipped.length;
      let toastText: string;
      if (targetPurpose && appliedCount === 1 && skippedCount === 0) {
        if (targetPurpose.kind === "plugin") {
          toastText = t("settings-modelconfiguration.plugin_reset_done", { name: targetPurpose.name });
        } else {
          const targetName = inheritanceParentName(targetPurpose, data.purposes);
          toastText = targetName
            ? t("settings-modelconfiguration.pinned_reset_done_target", { name: targetPurpose.name, target: targetName })
            : t("settings-modelconfiguration.pinned_reset_done", { name: targetPurpose.name });
        }
      } else if (appliedCount > 0 && skippedCount > 0) {
        toastText = t("settings-modelconfiguration.reset_result_mixed", {
          applied: formatNumber(appliedCount),
          kept: formatNumber(skippedCount),
        });
      } else if (appliedCount > 0) {
        toastText = t("settings-modelconfiguration.reset_result_applied", {
          applied: formatNumber(appliedCount),
        });
      } else {
        toastText = t("settings-modelconfiguration.reset_result_kept_only", {
          kept: formatNumber(skippedCount),
        });
      }

      resettingRef.current = false;
      setBusyResetKey(null);
      toast(
        toastText,
        appliedCount > 0 ? "ok" : "info",
        receipt
          ? {
              label: t("settings-modelconfiguration.undo"),
              run: () => void runOverrideUndo(receipt),
            }
          : undefined,
      );
      return true;
    } catch (e) {
      if (e instanceof ApiError && e.status === 409) {
        const msg = t("settings-modelconfiguration.override_conflict");
        setResetConflict(true);
        setResetError(msg);
        toast(msg, "error");
      } else {
        const msg = errorText(e);
        setResetError(msg);
        toast(msg, "error");
      }
      return false;
    } finally {
      resettingRef.current = false;
      setBusyResetKey(null);
    }
  }, [data, manager, runOverrideUndo]);

  const resetLegacyPinnedPurpose = async (purpose: ModelPurpose) => {
    if (resettingRef.current) return;
    resettingRef.current = true;
    setBusyResetKey(`purpose:${purpose.id}`);
    const { info } = followMeta(purpose);
    try {
      await clearPurposeOverride(purpose, manager);
      await reload();
      toast(
        info
          ? t("settings-modelconfiguration.pinned_reset_done_target", { name: purpose.name, target: info.targetName })
          : t("settings-modelconfiguration.pinned_reset_done", { name: purpose.name }),
        "ok",
      );
    } catch (e) {
      toast(errorText(e), "error");
    } finally {
      resettingRef.current = false;
      setBusyResetKey(null);
    }
  };

  const scrollToRolesCard = () => {
    const target = (defaultRole
      ? document.querySelector<HTMLElement>(`[data-testid="collaboration-role-${defaultRole.id}"]`)
      : null) ?? document.querySelector<HTMLElement>('[data-testid="collaboration-roles-card"]');
    if (!target) return;
    target.scrollIntoView?.({ behavior: scrollBehavior(), block: "nearest" });
    if (typeof target.focus === "function") target.focus({ preventScroll: true });
  };

  const sourceName = (id?: string) => data?.purposes.find((p) => p.id === id)?.name ?? id;
  const categoryOf = (p: ModelPurpose) => (data ? followedCategory(p, data.purposes) : undefined);

  const mainChatPurpose = inheritanceMode
    ? data?.purposes.find((p) => p.id === "assistant.main")
    : undefined;
  const mainChatStatus = mainChatPurpose && data
    ? primaryInheritanceStatus(mainChatPurpose, data.purposes)
    : undefined;
  const mainChatOverridden = Boolean(mainChatPurpose && (mainChatPurpose.inheritance?.overridden_fields.length ?? 0) > 0);
  const mainChatReset = mainChatPurpose?.inheritance?.reset;
  const mainChatResetPreview = mainChatReset
    ? formatResetResolved(mainChatReset.effective_resolved, data?.providers ?? [], effortTitle)
    : "";
  const anyBusy = busyResetKey !== null;

  const noSearchMatches = Boolean(
    data && query.trim() && (inheritanceView ? !inheritanceView.hasMatches : legacyGroups.length === 0),
  );
  const noPurposesAtAll = Boolean(data && !query.trim() && data.purposes.length === 0);

  return (
    <>
      <h2 className="mb-3 px-1 text-card-title font-semibold text-ink">{t("settings-nav.tab_model_config")}</h2>

      {data && (
        <DefaultLauncherHealthNote
          report={codingLauncherReport}
          providers={data.providers}
          switching={switchingLauncher}
          error={switchLauncherError}
          onRecover={(fallback) => void switchDefaultCodingLauncher(fallback)}
        />
      )}

      {data && inheritanceMode && (
        <div data-testid="model-effective-overview" className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
          <h3 className="mb-2 text-label font-semibold text-ink">{t("settings-modelconfiguration.overview_title")}</h3>
          <div className="divide-y divide-line">
            {INHERITANCE_ROOT_ORDER.map((rootId) => {
              const purpose = data.purposes.find((p) => p.id === rootId);
              const title = inheritanceRootName(rootId);
              const resolvedText = purpose ? resolvedPurposeRowSummary(purpose, data.providers, effortTitle) : "";
              const originLabel = resolvedOriginLine(purpose, data.providers);
              const slotTestId = rootId === "assistant" ? "overview-slot-assistant" : rootId === "agent.new" ? "overview-slot-coding" : "overview-slot-background";
              const body = (
                <>
                  <div className="flex flex-wrap items-center gap-1.5 text-label font-medium text-ink">
                    <span>{title}</span>
                    {rootId === "agent.new" && codingLauncherReport && codingLauncherReport.state !== "healthy" && (
                      <Pill
                        tone={codingLauncherReport.state === "all_blocked" ? "red" : "orange"}
                        size="sm"
                        data-coding-launcher-health={codingLauncherReport.state}
                      >
                        {launcherHealthBadgeText(codingLauncherReport, true)}
                      </Pill>
                    )}
                  </div>
                  <div className="whitespace-normal text-submeta text-ink-3">
                    {rootHint(rootId, rolesOwnDispatch)}
                  </div>
                  <div className="truncate text-submeta text-ink-2">
                    {resolvedText || t("settings-modelconfiguration.not_configured")}
                  </div>
                  {originLabel && <div className="truncate text-submeta text-ink-3">{originLabel}</div>}
                </>
              );

              return (
                <div key={rootId} data-testid={slotTestId} className="py-1.5 first:pt-0 last:pb-0">
                  <div className="flex flex-wrap items-center justify-between gap-2">
                    {purpose ? (
                      <button
                        type="button"
                        data-primary-purpose={purpose.id}
                        onClick={() => onOpen(purpose.id)}
                        className="min-w-0 flex-1 rounded-control px-2 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-accent pointer-coarse:min-h-11"
                      >
                        {body}
                      </button>
                    ) : (
                      <div className="min-w-0 flex-1 px-2 py-2">{body}</div>
                    )}
                    {rootId === "agent.new" && rolesOwnDispatch && (
                      <button
                        type="button"
                        data-testid="agent-dispatch-role-link"
                        onClick={scrollToRolesCard}
                        className="shrink-0 whitespace-nowrap rounded-control bg-inset px-2.5 py-1.5 text-submeta font-medium text-accent-ink transition-colors hover:bg-hover focus-visible:outline-accent pointer-coarse:min-h-11"
                      >
                        {defaultRole
                          ? t("settings-modelconfiguration.dispatch_uses_role", { role: defaultRole.label })
                          : t("settings-modelconfiguration.dispatch_uses_roles")}
                      </button>
                    )}
                  </div>

                  {rootId === "assistant" && mainChatPurpose && mainChatStatus && (
                    <div
                      data-testid="overview-main-chat-shortcut"
                      className="mt-1 ml-2 flex flex-col items-stretch gap-1.5 border-l-2 border-line pl-2.5 sm:flex-row sm:items-center sm:justify-between"
                    >
                      <button
                        type="button"
                        data-testid="overview-main-chat-open"
                        onClick={() => onOpen(mainChatPurpose.id)}
                        className="min-w-0 flex-1 rounded-control px-2 py-1.5 text-left transition-colors hover:bg-hover focus-visible:outline-accent pointer-coarse:min-h-11"
                      >
                        <div className="flex flex-wrap items-center gap-x-2 gap-y-0.5 text-submeta">
                          <span className="font-medium text-ink">{mainChatPurpose.name}</span>
                          <span
                            data-testid="main-chat-shortcut-status"
                            className={mainChatStatus.tone === "accent" ? "font-medium text-accent-ink" : "text-ink-3"}
                          >
                            {mainChatStatus.text}
                          </span>
                          {mainChatOverridden && (
                            <span className="truncate text-ink-2">
                              {resolvedPurposeRowSummary(mainChatPurpose, data.providers, effortTitle)}
                            </span>
                          )}
                        </div>
                        {mainChatOverridden && mainChatReset?.compatible !== true && mainChatReset?.reason && (
                          <div data-testid="main-chat-reset-reason" className="mt-0.5 whitespace-normal text-submeta text-orange">
                            {mainChatReset.reason}
                          </div>
                        )}
                      </button>
                      {mainChatOverridden && overrideWrites && (
                        <div className="flex shrink-0 justify-end px-2 sm:p-0">
                          <Button
                            tone="quiet"
                            size="sm"
                            testId="reset-pinned-assistant.main"
                            title={mainChatResetPreview
                              ? t("settings-modelconfiguration.follow_target_preview", { summary: mainChatResetPreview })
                              : undefined}
                            busy={busyResetKey === "purpose:assistant.main"}
                            disabled={anyBusy || (mainChatReset !== undefined && mainChatReset.compatible !== true)}
                            onClick={() => void runOverrideReset(purposeResetScope("assistant.main"), "purpose:assistant.main", mainChatPurpose)}
                          >
                            {t("settings-modelconfiguration.follow_target", { target: inheritanceRootName("assistant") })}
                          </Button>
                        </div>
                      )}
                    </div>
                  )}
                </div>
              );
            })}
          </div>
          {canSwitchAll(data) && data.overrides_revision && (
            <ModelSwitchAllCard manager={manager} revision={data.overrides_revision} onChanged={() => reload()} />
          )}
        </div>
      )}

      {data && !inheritanceMode && (
        <div data-testid="model-effective-overview" className="mb-4 rounded-card bg-surface px-3.5 py-3 shadow-card">
          <h3 className="mb-2 text-label font-semibold text-ink">{t("settings-modelconfiguration.overview_title")}</h3>
          <div className="divide-y divide-line">
            {legacyOverview.map((entry) => {
              const purpose = entry.purpose;
              const pinnedPurpose = entry.pinned ? purpose : undefined;
              const resetMeta = pinnedPurpose ? followMeta(pinnedPurpose) : null;
              const body = (
                <>
                  <div className="flex flex-wrap items-center gap-1.5 text-label font-medium text-ink">
                    <span className="whitespace-nowrap">{t(`settings-modelconfiguration.overview_${entry.slot}`)}</span>
                    {entry.slot === "coding" && codingLauncherReport && codingLauncherReport.state !== "healthy" && (
                      <Pill
                        tone={codingLauncherReport.state === "all_blocked" ? "red" : "orange"}
                        size="sm"
                        data-coding-launcher-health={codingLauncherReport.state}
                      >
                        {launcherHealthBadgeText(codingLauncherReport, true)}
                      </Pill>
                    )}
                    {pinnedPurpose && (
                      <span className="rounded-control bg-inset px-1.5 py-0.5 text-submeta font-medium text-accent-ink">
                        {t("settings-modelconfiguration.pinned_badge")}
                      </span>
                    )}
                  </div>
                  <div className="truncate text-submeta text-ink-3">
                    {t(`settings-modelconfiguration.overview_${entry.slot}_hint`)}
                  </div>
                  <div className="truncate text-submeta text-ink-2">
                    {entry.resolvedText || t("settings-modelconfiguration.not_configured")}
                  </div>
                  {entry.originLabel && <div className="truncate text-submeta text-ink-3">{entry.originLabel}</div>}
                </>
              );
              return (
                <div key={entry.slot} data-testid={`overview-slot-${entry.slot}`} className="flex items-center justify-between gap-2 py-1 first:pt-0 last:pb-0">
                  {purpose ? (
                    <button
                      type="button"
                      data-primary-purpose={purpose.id}
                      onClick={() => onOpen(purpose.id)}
                      className="min-w-0 flex-1 rounded-control px-2 py-2 text-left transition-colors hover:bg-hover focus-visible:outline-accent pointer-coarse:min-h-11"
                    >
                      {body}
                    </button>
                  ) : <div className="min-w-0 flex-1 px-2 py-2">{body}</div>}
                  {pinnedPurpose && (
                    <Button
                      tone="quiet"
                      size="sm"
                      testId={`reset-pinned-${pinnedPurpose.id}`}
                      title={resetMeta?.title}
                      busy={busyResetKey === `purpose:${pinnedPurpose.id}`}
                      disabled={anyBusy}
                      onClick={() => void resetLegacyPinnedPurpose(pinnedPurpose)}
                    >
                      {resetMeta?.label}
                    </Button>
                  )}
                </div>
              );
            })}
          </div>
        </div>
      )}

      {data && rolesEnabled && (
        <CollaborationRoles
          manager={manager}
          providers={data.providers}
          fleetHealth={fleetHealth}
          refresh={rolesRefresh}
          onDispatchSupport={setSupportsRoleDispatch}
          onDefaultRoleChange={setDefaultRole}
          onChanged={() => void reload()}
        />
      )}

      <ModelProfiles
        manager={manager}
        providers={data?.providers}
        purposes={data?.purposes}
        fleetHealth={fleetHealth}
        rolesSupported={rolesEnabled}
        onActiveProfileChange={(profile) => setActiveProfileName(profile?.name || profile?.id)}
        onChanged={() => void reload()}
        onJump={onJump}
      />

      <div className="mb-4 flex items-center gap-2">
        <label className={`flex h-9 min-w-0 flex-1 items-center gap-2 rounded-control bg-surface px-3 shadow-btn ${SEARCH_FOCUS}`}>
          <Icon name="search" size={13} stroke={2} className="text-ink-3" />
          <input
            value={query}
            onChange={(e) => handleQueryChange(e.target.value)}
            placeholder={t("settings-modelconfiguration.search_placeholder")}
            aria-label={t("settings-modelconfiguration.search_label")}
            className="min-w-0 flex-1 bg-transparent text-meta text-ink outline-none placeholder:text-ink-3"
          />
          {query && <IconButton icon="x" label={t("settings-modelconfiguration.clear")} size={22} iconSize={12} onClick={() => setQuery("")} />}
        </label>
        <IconButton icon="retry" label={t("settings-modelconfiguration.refresh")} onClick={() => void reload()} />
      </div>

      <p className="mb-5 px-1 text-submeta leading-relaxed text-ink-3">{t("settings-modelconfiguration.intro")}</p>
      {!data && !error && <Loading />}
      {error && <p role="alert" className="mb-4 text-meta text-red">{error}</p>}
      {(noSearchMatches || noPurposesAtAll) && (
        <p className="py-10 text-center text-meta text-ink-3">
          {noSearchMatches ? t("settings-modelconfiguration.no_match", { query }) : t("settings-modelconfiguration.no_purposes")}
        </p>
      )}

      {data && !noSearchMatches && !noPurposesAtAll && (
        <ModelAdvancedOverrides
          open={advancedOpen}
          onToggle={() => setAdvancedOpen((prev) => !prev)}
          query={query}
          purposes={data.purposes}
          providers={data.providers}
          inheritanceView={inheritanceView}
          overrideWrites={overrideWrites}
          legacyGroups={legacyGroups}
          rolesOwnDispatch={rolesOwnDispatch}
          sourceName={sourceName}
          categoryOf={categoryOf}
          followMeta={followMeta}
          busyResetKey={busyResetKey}
          resetFeedback={resetFeedback}
          resetError={resetError}
          resetConflict={resetConflict}
          onRefresh={() => void reload()}
          onDismissFeedback={() => setResetFeedback(null)}
          onUndoReset={() => void runOverrideUndo()}
          onResetScope={(scope, key, targetPurpose) => void runOverrideReset(scope, key, targetPurpose)}
          onLegacyResetPinned={(p) => void resetLegacyPinnedPurpose(p)}
          onOpen={(id) => onOpen(id)}
        />
      )}

      <a href={BASE + codingAgentPermissionHref(manager)} className="inline-flex min-h-8 items-center gap-2 rounded-control px-2 text-label text-accent-ink hover:bg-hover focus-visible:outline-accent">
        {t("settings-agent-permissions.open_settings")}
      </a>

      <div data-testid="model-config-advanced" className="mt-4 rounded-card bg-surface px-3.5 py-2.5 shadow-card">
        <DisclosureHeader
          open={advancedSectionOpen}
          onToggle={() => setAdvancedSectionOpen((prev) => !prev)}
          className="flex w-full min-w-0 select-none items-center gap-2 text-label font-medium text-ink-2 pointer-coarse:min-h-11"
        >
          {t("settings-modelconfiguration.advanced_section")}
        </DisclosureHeader>
        <DisclosureBody open={advancedSectionOpen} className="pt-2.5">
          {inheritanceView && inheritanceView.independent.length > 0 && (
            <div data-testid="model-config-independent-review" className="mb-3">
              <Group
                title={t("settings-modelconfiguration.independent_review_title")}
                toc={advancedSectionOpen}
                footer={t("settings-modelconfiguration.independent_review_hint")}
              >
                {inheritanceView.independent.map((p) => (
                  <PurposeRow
                    key={p.id}
                    purpose={p}
                    purposes={data?.purposes ?? []}
                    providers={data?.providers ?? []}
                    sourceName={sourceName}
                    inheritanceMode
                    onOpen={() => onOpen(p.id)}
                  />
                ))}
              </Group>
            </div>
          )}
          <Button tone="quiet" onClick={onProviders}>{t("settings-modelconfiguration.manage_providers")}</Button>
        </DisclosureBody>
      </div>

      <PurposeEditor
        manager={manager}
        key={open}
        id={open}
        sourceName={sourceName}
        catalog={data?.purposes}
        inheritanceMode={inheritanceMode}
        overrideWrites={overrideWrites}
        onResetPurpose={overrideWrites
          ? (purpose) => runOverrideReset(purposeResetScope(purpose.id), `purpose:${purpose.id}`, purpose)
          : undefined}
        onOpen={onOpen}
        onProviders={onProviders}
        onJump={onJump}
        onClose={() => onOpen(null)}
        onSaved={() => void reload()}
      />
    </>
  );
}
