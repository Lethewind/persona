import { useEffect, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { t } from "../../i18n";
import { agentApprovalModeTitle, CODING_AGENT_PERMISSION_ANCHOR } from "../../lib/agent-permission-copy";
import { api, ApiError, credentialOwner, errorText, invalidateInFlightGets, subscribeCredentialOwner } from "../../lib/api";
import { MANAGER_HEADER, onDefaultManager, onManagerChoice, sameManager, useShownManager } from "../../lib/manager-choice";
import { modelPurpose, providerAgent, type ModelConfigurationBody, type ModelProvider, type ModelPurpose } from "../../lib/model-config";
import { modelInheritanceConfiguration, permissionModesForLauncher, permissionModesForProvider, saveModelPurpose, supportsField } from "../../lib/model-config-execution";
import { BYPASS_MODE, bypassWarning, listedModeOption, permissionModes } from "../../lib/session-actions";
import { Button, Dialog, Loading, Switch, toast } from "../../ui/atoms";
import { onDemand } from "../../lib/on-demand";
import { getState, onHubEvent, patchAssistant, useStore } from "../../lib/store";
import { CodingAgentPermission } from "./CodingAgentPermission";
import { RolePermissionSettings } from "./RolePermissionSettings";
import { MODEL_ROLES_FEATURE } from "../../lib/model-profiles";
import { Group, Row } from "./SettingsParts";
import { DisclosureSection } from "../../ui/DisclosureSection";

let managerGeneration = 0;
const twinNotice = onDemand(() => import("../inbox/InboxTwinNotice"));
onManagerChoice(() => { managerGeneration++; });
onDefaultManager(() => { managerGeneration++; });
const profileContext = () => JSON.stringify([credentialOwner(), managerGeneration]);
const subscribeProfileContext = (listener: () => void) => {
  const stops = [subscribeCredentialOwner(listener), onManagerChoice(listener), onDefaultManager(listener)];
  return () => stops.forEach((stop) => stop());
};

/** Independent safety settings, isolated by manager and credential context. */
export function SafetyApprovalsSettings({ manager, approvalRouting }: { manager?: string; approvalRouting?: ReactNode }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const context = useSyncExternalStore(subscribeProfileContext, profileContext, profileContext);
  return <SafetyApprovalsForContext key={JSON.stringify([manager, context, owner])} manager={manager} owner={owner} context={context} approvalRouting={approvalRouting} />;
}

function permissionModeInEffect(p: ModelPurpose): string | undefined {
  // Inbox never inherits Agents' bypass: only its own override replaces the safe default.
  if (p.id === "inbox.agent") {
    const mode = p.override?.permission_mode || "default";
    return mode === "plan" ? "default" : mode;
  }
  return p.effective?.permission_mode;
}

function permissionModesForSafety(p: ModelPurpose, chosen: ModelProvider | undefined, agent: string) {
  if (p.kind !== "launcher" || !supportsField(p, "permission_mode")) return [];
  // Match the hub: Claude always has all five; a narrowed advertised list does not remove any of them.
  if (agent === "claude") return permissionModesForLauncher(undefined, agent);
  if (agent === "traex") return permissionModesForProvider(p, chosen, agent);
  // The generic picker hides a one-item list because no choice is needed there. This dedicated editor still offers
  // that sole mode, plus Use default, so a new explicit choice can be saved and an old one cleared.
  if (chosen?.permission_modes?.length === 1) return chosen.permission_modes.map(listedModeOption);
  return permissionModesForLauncher(chosen, agent);
}

/** Independent safety settings in the existing lazy module. The initial catalog GET coalesces with the model page's. */
function SafetyApprovalsForContext({ manager, owner, context, approvalRouting }: { manager?: string; owner: string; context: string; approvalRouting?: ReactNode }) {
  const [data, setData] = useState<ModelConfigurationBody | null>(null);
  const [error, setError] = useState("");
  const [openId, setOpenId] = useState<string | null>(null);
  const [globalBusy, setGlobalBusy] = useState(false);
  const [codingBusy, setCodingBusy] = useState(false);
  const rolesEnabled = useStore(({ features, assistant }) => Boolean(manager) && features.includes(MODEL_ROLES_FEATURE)
    && assistant?.collaboration_roles === true && sameManager(assistant.manager, manager));
  const loads = useRef(0);
  const current = () => credentialOwner() === owner && profileContext() === context;
  const load = async (fresh = false) => {
    const at = ++loads.current;
    if (fresh) invalidateInFlightGets("/model-config");
    if (!current()) return false;
    try {
      const next = await modelInheritanceConfiguration(manager);
      if (!current() || at !== loads.current) return false;
      setData(next);
      setError("");
      return true;
    } catch (e) {
      if (current() && at === loads.current) setError(errorText(e));
      return false;
    }
  };
  useEffect(() => { void load(true); }, [manager]);
  const saveGlobalDefault = async (mode: string) => {
    if (globalBusy || !mode || !manager) return;
    setGlobalBusy(true);
    setError("");
    try {
      const r = await api<{ manager?: string; default_permission_mode?: string }>("/assistant", {
        method: "PUT",
        json: { default_permission_mode: mode },
        headers: { [MANAGER_HEADER]: manager },
      });
      if (!current()) return;
      if (r.manager !== manager || r.default_permission_mode !== mode) {
        throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      }
      toast(t("settings-modelconfiguration.global_default_saved"), "ok");
      await load(true);
    } catch (e) {
      if (current()) setError(errorText(e));
    } finally {
      setGlobalBusy(false);
    }
  };
  const openPurpose = async (p: ModelPurpose) => {
    const at = ++loads.current;
    invalidateInFlightGets("/model-config/purposes");
    setError("");
    if (!current()) return;
    try {
      // A model save or another device may have advanced the revision since the catalog row was drawn.
      const [latest, latestParent] = await Promise.all([
        modelPurpose(p.id, manager),
        p.parent ? modelPurpose(p.parent, manager) : Promise.resolve(undefined),
      ]);
      if (!current() || at !== loads.current) return;
      const replacements = new Map([[latest.purpose.id, latest.purpose], ...(latestParent ? [[latestParent.purpose.id, latestParent.purpose] as const] : [])]);
      setData((previous) => previous ? {
        purposes: previous.purposes.map((item) => replacements.get(item.id) ?? item),
        providers: latest.providers,
        default_permission_mode: latest.default_permission_mode ?? previous.default_permission_mode,
      } : { purposes: [latest.purpose], providers: latest.providers, default_permission_mode: latest.default_permission_mode });
      setOpenId(p.id);
    } catch (e) {
      if (current() && at === loads.current) setError(errorText(e));
    }
  };
  const purposes = data?.purposes ?? [];
  const providers = data?.providers ?? [];
  const editable = purposes.filter((p) => p.kind === "launcher" && p.id !== "meeting.room" && supportsField(p, "permission_mode"));
  const coding = editable.find((p) => p.id === "agent.new");
  const codingProvider = providers.find((provider) => provider.id === coding?.effective?.provider);
  const selected = editable.find((p) => p.id === openId);
  const globalMode = data?.default_permission_mode ?? "";
  const saveCodingDefault = async (purpose: ModelPurpose, mode: string) => {
    if (codingBusy || !manager || !current()) return;
    setCodingBusy(true);
    setError("");
    try {
      const result = await saveModelPurpose(purpose, { revision: purpose.revision, permission_mode: mode }, manager);
      if (!current()) return;
      if (result.purpose.id !== purpose.id || result.purpose.override?.permission_mode !== mode) {
        throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      }
      setData((previous) => previous && {
        ...previous,
        purposes: previous.purposes.map((item) => item.id === purpose.id ? result.purpose : item),
      });
      toast(t("settings-modelconfiguration.safety_approvals_saved"), "ok");
      await load(true);
    } catch (e) {
      if (!current()) return;
      if (e instanceof ApiError && e.status === 409) {
        await load(true);
        if (current()) setError(t("settings-modelconfiguration.conflict"));
      } else {
        setError(errorText(e));
      }
    } finally {
      setCodingBusy(false);
    }
  };

  return (
    <div data-testid="safety-approvals" className="mb-5">
      {(coding || (!data && !error)) && (
        <Group anchor={CODING_AGENT_PERMISSION_ANCHOR} title={t("settings-agent-permissions.manual_title")}>
          {coding ? <CodingAgentPermission
            key={coding.revision}
            purpose={coding}
            modeOptions={permissionModesForSafety(coding, codingProvider, providerAgent(codingProvider, coding.effective?.provider))}
            busy={codingBusy || !manager}
            onSave={(mode) => void saveCodingDefault(coding, mode)}
            onMore={() => void openPurpose(coding)}
          /> : <Loading />}
        </Group>
      )}
      {approvalRouting}
      {rolesEnabled && data && manager && <RolePermissionSettings manager={manager} owner={owner} providers={providers} isCurrent={current}
        defaultMode={coding ? (coding.effective_permission ? coding.effective_permission.mode : coding.effective?.permission_mode) || undefined : undefined} />}
      <Group title={t("settings-modelconfiguration.safety_approvals_title")} footer={t("settings-modelconfiguration.safety_approvals_hint")} anchor="safety-approvals">
        {error && (
          <div className="px-4 py-3">
            <p role="alert" className="mb-2 text-label text-red">{error}</p>
            <Button tone="secondary" size="sm" onClick={() => void load(true)}>{t("settings-modelconfiguration.retry")}</Button>
          </div>
        )}
        {data && (
          // Persona's own default sits folded under its current mode, so the page leads with the one Agent default;
          // it opens by itself while unset, so the warning is never hidden.
          <DisclosureSection
            testId="safety-global-default"
            headerTestId="safety-global-default-toggle"
            defaultOpen={!globalMode}
            bodyId="safety-global-default-body"
            chevron="end"
            chevronClassName="text-ink-3"
            headerClassName="flex w-full min-w-0 items-center gap-3 px-4 py-2.5 text-left transition-colors hover:bg-hover pointer-coarse:min-h-11"
            header={<>
              <span className="min-w-0 flex-1">
                <span className="block truncate text-meta text-ink">{t("settings-modelconfiguration.global_default_title")}</span>
                <span className="mt-0.5 block whitespace-normal break-words text-submeta leading-snug text-ink-3">{t("settings-modelconfiguration.global_default_hint")}</span>
              </span>
              <span data-safety-global-default-summary className="shrink-0 text-submeta text-ink-2">
                {globalMode ? agentApprovalModeTitle(globalMode) : t("settings-modelconfiguration.global_default_unset")}
              </span>
            </>}
          >
            <Row
              label={t("settings-modelconfiguration.global_default_title")}
              hint={
                !globalMode ? (
                  <span data-testid="safety-global-default-warning" className="text-red">
                    {t("settings-modelconfiguration.global_default_unset_warning")}
                  </span>
                ) : undefined
              }
              wrapHint
              stackOnNarrow
              indented
            >
              <select
                data-testid="safety-global-default-select"
                aria-label={t("settings-modelconfiguration.global_default_title")}
                className="min-w-0 max-w-full rounded-control bg-field px-3 py-1.5 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60"
                value={globalMode}
                disabled={globalBusy || !manager}
                onChange={(event) => void saveGlobalDefault(event.target.value)}
              >
                <option value="" disabled>{t("settings-modelconfiguration.global_default_unset")}</option>
                {permissionModes().map((mode) => (
                  <option key={mode.id} value={mode.id}>{agentApprovalModeTitle(mode.id)}</option>
                ))}
              </select>
            </Row>
          </DisclosureSection>
        )}
        {manager && <>
          <ApprovalSwitch manager={manager} isCurrent={current} field="approval_plain_explain"
            label={t("approval-action.setting_title")} hint={t("approval-action.setting_hint")} />
          <ApprovalSwitch manager={manager} isCurrent={current} field="auto_approve_reversible_settings"
            label={t("settings-modelconfiguration.reversible_settings_title")} hint={t("settings-modelconfiguration.reversible_settings_hint")} />
        </>}
        {data && editable.length === 0 && (
          <p className="px-4 py-3 text-label text-ink-3">{t("settings-modelconfiguration.safety_approvals_empty")}</p>
        )}
        {editable.filter((p) => p.id !== "agent.new").map((p) => {
          const ep = p.effective_permission;
          const currentMode = ep ? ep.mode : permissionModeInEffect(p);
          const displayText = currentMode ? agentApprovalModeTitle(currentMode) : (ep?.source_label || t("settings-modelconfiguration.follow_default"));
          const label = p.id === "assistant" ? t("settings-modelconfiguration.overview_assistant_default") : p.name;
          const showSource = ep && (Boolean(currentMode) || ep.implicit_bypass || displayText !== ep.source_label);
          const showParentBroken = ep && ep.source_kind !== "explicit" && ep.parent_broken && ep.broken_parent_name;
          const hint = (showSource || showParentBroken) ? (
            <>
              {showSource && <span data-safety-source className={ep.implicit_bypass ? "text-red" : undefined}>{ep.source_label}</span>}
              {showParentBroken && (
                <span data-safety-parent-broken className="mt-0.5 block text-orange">
                  {t("settings-modelconfiguration.safety_parent_broken", { parent: ep.broken_parent_name! })}
                </span>
              )}
            </>
          ) : undefined;
          return (
            <div key={p.id} data-safety-purpose={p.id}>
              <Row label={label} hint={hint} wrapHint onClick={() => void openPurpose(p)} wrapValue>
                <span data-safety-current-mode className={currentMode === BYPASS_MODE ? "font-medium text-red" : undefined}>
                  {displayText}
                </span>
              </Row>
            </div>
          );
        })}
      </Group>
      {selected && data && (
        <SafetyPurposeEditor
          key={selected.id}
          manager={manager}
          purpose={selected}
          purposes={purposes}
          providers={data.providers}
          defaultPermissionMode={globalMode}
          onChanged={() => { if (current()) void load(true); }}
          isCurrent={current}
          onClose={() => setOpenId(null)}
        />
      )}
    </div>
  );
}

type ApprovalField = "approval_plain_explain" | "auto_approve_reversible_settings";
type ApprovalPreference = { manager?: string } & Partial<Record<ApprovalField, boolean>>;

function ApprovalSwitch({ manager, isCurrent, field, label, hint }: {
  manager: string; isCurrent: () => boolean; field: ApprovalField; label: string; hint: string;
}) {
  const [on, setOn] = useState<boolean>();
  const [draft, setDraft] = useState<boolean>();
  const headers = { [MANAGER_HEADER]: manager };
  const confirmed = (value: boolean) => {
    setOn(value);
    if (getState().assistant?.manager === manager) patchAssistant({ [field]: value });
  };
  useEffect(() => {
    let controller: AbortController | undefined;
    const load = () => {
      controller?.abort();
      const request = new AbortController();
      controller = request;
      void api<ApprovalPreference>("/assistant", { headers, signal: request.signal }).then(profile => {
        const value = profile[field];
        if (!request.signal.aborted && isCurrent() && profile.manager === manager && typeof value === "boolean") {
          confirmed(value);
        }
      }).catch(() => {});
    };
    load();
    const stop = onHubEvent("assistant_settings", (event) => {
      if (event.manager === manager) load();
    });
    return () => { stop(); controller?.abort(); };
  }, [manager, field]);
  if (on === undefined) return null;
  const save = async (value: boolean) => {
    if (draft !== undefined || !isCurrent()) return;
    setDraft(value);
    try {
      const result = await api<ApprovalPreference>("/assistant", { method: "PUT", headers, json: { [field]: value } });
      if (!isCurrent()) return;
      if (result.manager !== manager || result[field] !== value) {
        throw new Error(t("settings-assistantsettings.default_permissions_unconfirmed"));
      }
      confirmed(value);
    } catch (error) {
      if (isCurrent()) toast(errorText(error), "error");
    } finally {
      setDraft(undefined);
    }
  };
  return <Row label={label} hint={hint} wrapHint>
    <Switch on={draft ?? on} onChange={value => void save(value)} disabled={draft !== undefined} label={label} />
  </Row>;
}

function SafetyPurposeEditor({ manager, purpose: p, purposes, providers, defaultPermissionMode, onChanged, isCurrent, onClose }: {
  manager?: string;
  purpose: ModelPurpose;
  purposes: ModelPurpose[];
  providers: ModelProvider[];
  defaultPermissionMode?: string;
  onChanged: () => void;
  isCurrent: () => boolean;
  onClose: () => void;
}) {
  const shown = useShownManager();
  const Notice = twinNotice.useModule(p.id === "inbox.agent")?.InboxTwinNotice;
  const [draft, setDraft] = useState(() => {
    const saved = p.override?.permission_mode ?? "";
    return p.id === "inbox.agent" && saved === "plan" ? "" : saved;
  });
  const [busy, setBusy] = useState(false);
  const [openedRevision] = useState(p.revision);
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const chosen = providers.find((provider) => provider.id === p.effective?.provider);
  const chosenAgent = providerAgent(chosen, p.effective?.provider);
  const modes = permissionModesForSafety(p, chosen, chosenAgent).filter((mode) => p.id !== "inbox.agent" || mode.id !== "plan");
  const parent = purposes.find((candidate) => candidate.id === p.parent);
  const ep = p.effective_permission;
  const inherited = p.id === "inbox.agent"
    ? "default"
    : !p.override?.provider || p.override.provider === parent?.effective?.provider
      ? parent?.effective?.permission_mode
      : undefined;
  const hasFallback = Boolean(ep?.fallback_source_kind);
  const unpinnedResolvedMode = p.id === "inbox.agent"
    ? "default"
    : ep
      ? (hasFallback ? ep.fallback_mode : ep.mode)
      : (inherited || defaultPermissionMode || undefined);
  const unpinnedSourceLabel = ep
    ? (hasFallback ? ep.fallback_source_label : ep.source_label)
    : (defaultPermissionMode && !inherited ? t("settings-modelconfiguration.global_default_title") : undefined);
  const unpinnedImplicitBypass = ep
    ? (hasFallback ? Boolean(ep.fallback_implicit_bypass) : Boolean(ep.implicit_bypass))
    : false;
  const defaultOptionLabel = unpinnedResolvedMode && unpinnedSourceLabel && p.id !== "inbox.agent"
    ? t("settings-modelconfiguration.safety_follow_resolved", { mode: agentApprovalModeTitle(unpinnedResolvedMode), source: unpinnedSourceLabel })
    : unpinnedResolvedMode
      ? t("settings-modelconfiguration.permission_mode_inherit", { mode: agentApprovalModeTitle(unpinnedResolvedMode) })
      : unpinnedSourceLabel && p.id !== "inbox.agent"
        ? t("settings-modelconfiguration.permission_mode_inherit", { mode: unpinnedSourceLabel })
        : t("settings-modelconfiguration.follow_default");
  const effectiveIsBypass = draft === BYPASS_MODE || (draft === "" && (unpinnedResolvedMode === BYPASS_MODE || unpinnedImplicitBypass));
  const canSave = modes.length > 0 || Boolean(p.override?.permission_mode);

  const save = async () => {
    if (busy || !canSave) return;
    setBusy(true);
    setError("");
    try {
      await saveModelPurpose(p, { revision: openedRevision, permission_mode: draft.trim() || null }, manager);
      if (!isCurrent()) return;
      toast(t("settings-modelconfiguration.safety_approvals_saved"), "ok");
      onChanged();
      onClose();
    } catch (e) {
      const changed = e instanceof ApiError && e.status === 409;
      setConflict(changed);
      setError(changed ? t("settings-modelconfiguration.conflict") : errorText(e));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open onClose={() => { if (!busy) onClose(); }} width={480} title={p.name} footer={<>
      <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
      <span className="flex-1" />
      <Button tone="primary" busy={busy} disabled={!canSave} onClick={() => void save()}>{t("common.save")}</Button>
    </>}>
      {p.id === "inbox.agent" && Notice && <Notice manager={manager ?? shown} onNavigate={onClose} className="mb-3" />}
      <label className="block">
        <span className="mb-1 block text-label font-medium text-ink-2">{t("settings-modelconfiguration.permission_mode")}</span>
        <select
          data-permission-mode-select
          aria-label={t("settings-modelconfiguration.permission_mode")}
          className="h-9 w-full rounded-control bg-field px-3 text-meta text-ink shadow-inset-field outline-none focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60"
          value={draft}
          disabled={busy}
          onChange={(event) => { setDraft(event.target.value); setConflict(false); }}
        >
          <option value="">{defaultOptionLabel}</option>
          {draft && !modes.some((mode) => mode.id === draft) && <option value={draft}>{agentApprovalModeTitle(draft)}</option>}
          {modes.map((mode) => <option key={mode.id} value={mode.id}>{agentApprovalModeTitle(mode.id)}</option>)}
        </select>
        <span className={`mt-1 block text-submeta ${effectiveIsBypass ? "text-red" : "text-ink-3"}`}>
          {effectiveIsBypass
            ? bypassWarning()
            : modes.find((mode) => mode.id === draft)?.detail ?? t(p.id === "inbox.agent" ? "settings-modelconfiguration.permission_mode_hint_inbox" : "settings-modelconfiguration.permission_mode_hint")}
        </span>
      </label>
      {draft === "" && ep?.parent_broken && ep.broken_parent_name && (
        <p data-safety-editor-parent-broken className="mt-2 text-submeta text-orange">
          {t("settings-modelconfiguration.safety_parent_broken", { parent: ep.broken_parent_name })}
        </p>
      )}
      {error && <p role="alert" className="mt-3 text-label text-red">{error}</p>}
      {conflict && <p className="mt-2 text-submeta text-ink-3">{t("settings-modelconfiguration.safety_approvals_conflict")}</p>}
    </Dialog>
  );
}
