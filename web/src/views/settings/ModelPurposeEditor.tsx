import { Suspense, useEffect, useId, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, ApiError, enc, errorText, invalidateInFlightGets } from "../../lib/api";
import { ASSISTANT_MODEL_PICK_FEATURE, mainChatAgentMismatch } from "../../lib/assistant-models";
import { extRoot } from "../../lib/extension-api";
import { launcherBindingState } from "../../lib/launcher-model-binding";
import { ALL_EFFORTS } from "../../lib/launcher-models";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { candidateDraft, candidateProblem, candidateProviders, candidateUpdate, type CandidateDraft } from "../../lib/model-candidates";
import {
  modelPurpose, providerAgent, providerName, runtimeLabel,
  type ModelBinding, type ModelDraft, type ModelProvider, type ModelPurpose, type ModelPurposeBody, type PurposeModelHealth,
} from "../../lib/model-config";
import {
  agentsOverride, chooseProvider, claudeCodeOnly, configDirChoices, configDirLabel, draftFor, effortOffered, executionForm,
  followedCategory, formatResetResolved, inheritanceParentName, isModelRunLauncher, modelPatch, ownRecord, parentCategory,
  parseJumpTarget, primaryInheritanceStatus, providersFor, resetPatch, resolvedEffortFallback, resolvedModelDisplay,
  resolvedProviderDisplay, runtimeChoices, saveModelPurpose, supportsField,
} from "../../lib/model-config-execution";
import { typedModelProblem } from "../../lib/model-id-input";
import { modelProviderOptionLabels } from "../../lib/model-provider-labels";
import { hidesUnverified, suggestsLowerEffort } from "../../lib/model-purpose-health";
import { onDemand } from "../../lib/on-demand";
import { isOrchestratorModelId, resolveOrchestratorRoleDefaults, roleDisplayName, validateRoleModelInput } from "../../lib/orchestrator-models";
import { CODEX_EFFORT_IDS, effortTitle } from "../../lib/session-actions";
import type { AssistantLaunchers } from "../../lib/session-models";
import { useStore } from "../../lib/store";
import { Button, Dialog, Loading, Pill, toast } from "../../ui/atoms";
import { LauncherEffortSelect } from "../../ui/LauncherEffortSelect";
import { Segmented } from "../assistant/parts";
import { ApiModelSelect, ModelIdValidation } from "./ApiModelSelect";
import { ClaudeAPIWarning, useClaudeAPIWarning } from "./ClaudeAPIWarning";
import { DirectAPIEditor, DirectEffortSelect, directEffortState } from "./DirectAPIEditor";
import { ExtensionCandidates } from "./ExtensionCandidates";
import { ModelPicker, useDiscoveredApiModels, useLauncherModels } from "./ModelBindingPickers";
import { OrchestratorPickers } from "./OrchestratorPickers";
import { Group, Row, settingsInputClass } from "./SettingsParts";

export const UNVERIFIED_STATUS = "未验证"; // i18n-ignore: stable wire sentinel, not user-facing text.

export function agentsOverrideStatus(binding: ModelBinding): string {
  return binding.provider || binding.model || binding.effort || binding.orchestrator?.planner || binding.orchestrator?.executor
    ? t("settings-modelconfiguration.separately_configured")
    : t("settings-modelconfiguration.follow_agents");
}

export function categoryStatus(binding: ModelBinding, category: ModelPurpose): string {
  return binding.provider || binding.model || binding.effort || binding.orchestrator?.planner || binding.orchestrator?.executor
    ? t("settings-modelconfiguration.separately_configured")
    : t("settings-modelconfiguration.follows", { name: category.name });
}

function jumpActionLabel(target?: string): string {
  const parsed = parseJumpTarget(target);
  if (!parsed) return "";
  if (parsed.kind === "purpose") return t("settings-modelconfiguration.jump_purpose");
  if (parsed.kind === "providers") return t("settings-modelconfiguration.jump_providers");
  const names: Record<string, string> = { codex: "Codex", claude: "Claude Code", agy: "Antigravity", omp: "omp" };
  return t("settings-modelconfiguration.jump_agent", { agent: names[parsed.tab] ?? parsed.tab });
}

const twinNotice = onDemand(() => import("../inbox/InboxTwinNotice"));

/** A purpose's last failed call (#20353): what it ran into, as the hub tells it, the hub's one-line reason, and a lower
 *  effort when the highest one ran out of time or output. Nothing without a failure since the hub started. */
export function LastFailure({ circuit, effort, className }: { circuit?: PurposeModelHealth; effort?: string; className?: string }) {
  const reason = circuit?.last_failure?.trim();
  if (!reason) return null;
  const kind = circuit?.last_failure_kind;
  return (
    <div data-testid="purpose-last-failure" className={`text-submeta leading-relaxed text-ink-2 ${className ?? ""}`}>
      <p className="font-medium">{t("settings-modelconfiguration.last_failure")}</p>
      {kind && <p data-testid="purpose-last-failure-kind">{t(`settings-modelconfiguration.failure_${kind}`)}</p>}
      <p className="break-all font-mono text-ink-3">{reason}</p>
      {suggestsLowerEffort(kind, effort) && (
        <p data-testid="purpose-last-failure-hint" className="mt-1">{t("settings-modelconfiguration.failure_effort_hint")}</p>
      )}
    </div>
  );
}

function PurposeApiModelSelect({ manager, provider, ...props }: {
  manager: string;
  provider: ModelProvider;
  value: string;
  emptyLabel: string;
  placeholder?: string;
  disabled: boolean;
  onChange: (model: string) => void;
}) {
  const { models, listing, error, reload } = useDiscoveredApiModels(provider, manager);
  return (
    <ApiModelSelect
      {...props}
      models={models}
      listing={listing}
      error={error}
      onReload={reload}
      hint={t("settings-modelconfiguration.api_model_hint")}
    />
  );
}

export function PurposeEditor({
  manager,
  id,
  sourceName,
  catalog,
  inheritanceMode = false,
  overrideWrites = false,
  onResetPurpose,
  onOpen,
  onProviders,
  onJump,
  onClose,
  onSaved,
}: {
  manager: string;
  id: string | null;
  sourceName: (id?: string) => string | undefined;
  /** The page's catalog, when it loaded: the category a use follows, its name and its binding. */
  catalog?: ModelPurpose[];
  inheritanceMode?: boolean;
  overrideWrites?: boolean;
  /** Runs the atomic server reset command for a child/plugin purpose; returns true when closed/handled. */
  onResetPurpose?: (purpose: ModelPurpose) => Promise<boolean>;
  onOpen: (id: string | null) => void;
  onProviders: () => void;
  onJump?: (target: string) => void;
  onClose: () => void;
  onSaved: () => void;
}) {
  const alive = useRef(true);
  const loads = useRef(0);
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  const [data, setData] = useState<ModelPurposeBody | null>(null);
  const [linkedParent, setLinkedParent] = useState<ModelPurpose>();
  const [draft, setDraft] = useState<ModelDraft>({ provider: "", model: "", effort: "", runtime: "" });
  const [candidateEdits, setCandidateEdits] = useState<CandidateDraft>();
  const [error, setError] = useState("");
  const [conflict, setConflict] = useState(false);
  const [busy, setBusy] = useState(false);
  const [models, setModels] = useState<{ id: string; name?: string }[]>([]);
  const [modelsError, setModelsError] = useState("");
  const [picking, setPicking] = useState(false);
  const [query, setQuery] = useState("");
  const search = useRef<HTMLInputElement>(null);
  const machines = useStore((s) => s.machines);
  const mainSession = useStore((s) => {
    const a = s.assistant;
    if (!a?.main) return undefined;
    return (s.sessions[a.machine_id] ?? []).find((row) => row.session_id === a.main)
      ?? a.conversations.find((row) => row.machine_id === a.machine_id && row.session_id === a.main);
  });
  const kept = useStore((s) => s.features.includes(ASSISTANT_MODEL_PICK_FEATURE));

  const load = async (fresh = false) => {
    if (!id) return;
    const at = ++loads.current;
    if (fresh) invalidateInFlightGets("/model-config/purposes");
    try {
      const r = await modelPurpose(id, manager);
      if (!alive.current || at !== loads.current) return;
      // A direct link can outlive the catalog request. A saved model override hides the parent model that clearing it
      // will inherit, so load that parent before offering model-specific efforts; failure keeps the retry visible.
      const parentId = r.purpose.inheritance?.parent_id ?? r.purpose.parent;
      const parent = !catalog && r.purpose.override.model && parentId
        ? (await modelPurpose(parentId, manager)).purpose : undefined;
      if (!alive.current || at !== loads.current) return;
      setLinkedParent(parent);
      setData(r);
      setDraft(draftFor(r.purpose));
      setCandidateEdits(candidateDraft(r.purpose));
      setError("");
      setConflict(false);
    } catch (e) {
      if (!alive.current || at !== loads.current) return;
      setError(errorText(e));
    }
  };
  useEffect(() => { void load(); }, [id]);
  useEffect(() => {
    if (!id?.startsWith("plugin.")) return;
    const controller = new AbortController();
    api<{ models: { id: string; name?: string }[] }>(`${extRoot()}/${enc(id.slice("plugin.".length))}/models`, { signal: controller.signal, headers: { [MANAGER_HEADER]: manager } })
      .then((r) => setModels(r.models ?? []))
      .catch((e) => { if (!controller.signal.aborted) setModelsError(errorText(e)); });
    return () => controller.abort();
  }, [id]);

  const p = data?.purpose;
  const useInheritance = Boolean(inheritanceMode || p?.inheritance);
  const Notice = twinNotice.useModule(p?.id === "inbox.agent")?.InboxTwinNotice;
  const candidates = p ? providersFor(p, data.providers) : [];
  const providerLabels = modelProviderOptionLabels(candidates);
  const directCandidates = p && candidateEdits ? candidateProviders(p, data.providers) : [];
  const candidateChange = p?.candidates && candidateEdits && candidateUpdate(p.candidates, candidateEdits);
  const candidateError = p?.candidates && candidateEdits ? candidateProblem(p.candidates, candidateEdits, directCandidates) : "";

  const directParentId = p?.inheritance?.parent_id ?? p?.parent;
  const parent = (p && catalog
    ? (directParentId ? catalog.find((c) => c.id === directParentId) : parentCategory(p, catalog))
    : undefined)
    ?? (linkedParent && linkedParent.id === directParentId ? linkedParent : undefined);
  const hasOverride = Boolean(p && (p.inheritance ? p.inheritance.overridden_fields.length > 0 : (p.override.provider || p.override.model || p.override.effort || p.override.orchestrator?.planner || p.override.orchestrator?.executor)));
  const following = !!p && hasOverride && !!parent;
  const runsOn = draft.provider || (following ? parent?.effective?.provider : p?.effective?.provider);
  const chosen = data?.providers.find((v) => v.id === runsOn);
  const apiRisk = useClaudeAPIWarning(p?.kind === "api" ? { purpose: p.id, binding: { provider: runsOn, model: draft.model || chosen?.model || p.effective.model } } : null, manager);

  const followsAgents = !!p && !useInheritance && agentsOverride(p);
  const category = p && !useInheritance && !followsAgents && catalog ? followedCategory(p, catalog) : undefined;
  const inheritanceParentLabel = p && useInheritance ? inheritanceParentName(p, catalog ?? []) : undefined;
  const follow = useInheritance
    ? (p?.kind === "plugin"
      ? t("settings-modelconfiguration.reset_plugin_default")
      : inheritanceParentLabel
        ? t("settings-modelconfiguration.follow_target", { target: inheritanceParentLabel })
        : "")
    : followsAgents ? t("settings-modelconfiguration.follow_agents")
      : (p?.id === "lark.agent" || p?.id === "larkx.guest") && p.parent === "assistant" ? t("settings-modelconfiguration.follow_conversation_defaults")
      : category ? t("settings-modelconfiguration.follow_category", { name: category.name }) : "";

  const onlyClaudeID = useId();
  const writable = p && (["provider", "model", "effort"] as const).some((field) => supportsField(p, field));
  const directAPI = !!p && p.kind === "api" && !ownRecord(p) && chosen?.kind === "api" && writable;
  const effectiveProvider = data?.providers.find((v) => v.id === p?.effective?.provider);
  const effortAllowed = !!p && effortOffered(p, chosen, effectiveProvider, followsAgents,
    !!data?.providers.some((provider) => provider.chat_effort === true));
  const isHeadlessOverride = Boolean(p && (p.id === "inbox.agent" || p.id === "lark.agent" || p.id === "larkx.guest"));
  const sameEffective = Boolean(runsOn && runsOn === p?.effective?.provider);
  const clearingOverride = Boolean(
    p
    && hasOverride
    && !draft.provider
    && !draft.model.trim()
    && !draft.effort,
  );
  const listedUnavailable = Boolean(runsOn && chosen && p?.provider_ids && !p.provider_ids.includes(runsOn));
  const unavailableHeadlessProvider = Boolean(
    p
    && isHeadlessOverride
    && (sameEffective
      ? (p.provider_incompatible || (p.id === "inbox.agent" && listedUnavailable))
      : listedUnavailable),
  );
  const incompatibleProviderStatus = !unavailableHeadlessProvider
    ? ""
    : sameEffective && p?.provider_incompatible && p.status && p.status !== UNVERIFIED_STATUS
      ? p.status
      : !sameEffective
        ? t("settings-modelconfiguration.inherited_provider_incompatible", {
          provider: providerName(runsOn, data?.providers) ?? runsOn ?? "",
        })
        : "";
  const blockIncompatibleSave = unavailableHeadlessProvider && !clearingOverride;
  const editableModel = !!p && !directAPI && !unavailableHeadlessProvider && supportsField(p, "model");
  const apiModelProvider = p?.kind !== "plugin" && chosen?.kind === "api" ? chosen : undefined;
  const listProvider = editableModel && p.kind !== "plugin" && chosen?.kind === "launcher" ? chosen.id : "";
  const { list: launcherList, reload: reloadList, hasPicker: picker } = useLauncherModels(listProvider, {
    manager,
    machine: p?.machine_id,
    onProviderChange: () => { setPicking(false); setQuery(""); },
  });

  const sameParentProvider = !draft.provider || draft.provider === parent?.effective?.provider;
  const sameEffectiveProvider = !draft.provider || draft.provider === p?.effective?.provider;
  const inheritsModelFromParent = Boolean((parent || p?.inherited_from || followsAgents || category) && sameParentProvider);
  const modelDefaultLabel = t(
    inheritsModelFromParent
      ? "settings-modelconfiguration.follow_inherited_default"
      : "settings-modelconfiguration.follow_launcher_default",
  );
  const inheritedModel = following
    ? sameParentProvider ? parent?.effective?.model : undefined
    : sameEffectiveProvider && !p?.override?.model ? p?.effective?.model : undefined;
  const changeModel = (model: string) => {
    const nextIsOrch = isOrchestratorModelId(model || (!draft.provider ? inheritedModel : ""));
    setDraft((d) => ({ ...d, model, ...(nextIsOrch ? { effort: "" } : { orchestrator: undefined }) }));
  };
  const effortModel = draft.model.trim() || inheritedModel || chosen?.model || p?.effective?.model || "";
  const inheritedEffort = following
    ? sameParentProvider ? parent?.effective?.effort : undefined
    : sameEffectiveProvider && !p?.override.effort ? p?.effective?.effort : undefined;
  const inherited: ModelBinding = { model: inheritedModel || (listProvider ? chosen?.model : undefined), effort: inheritedEffort };
  const apiEffort = !directAPI && chosen?.kind === "api" && (chosen.api === "chat" || chosen.api === "responses")
    ? directEffortState(chosen, [], effortModel) : undefined;
  const effectiveAgent = providerAgent(effectiveProvider, p?.effective?.provider);
  const chosenAgent = (launcherList.provider === listProvider && launcherList.list?.agent) || providerAgent(chosen, runsOn);
  const codexRunLauncher = p?.kind === "api" && isModelRunLauncher(chosen) && chosenAgent === "codex";
  const allowed = codexRunLauncher ? ["off", ...CODEX_EFFORT_IDS]
    : chosenAgent === "traex" ? CODEX_EFFORT_IDS
    : p?.kind === "api" ? ["off", ...ALL_EFFORTS] : ALL_EFFORTS;
  const launcherBinding = launcherBindingState(launcherList.list, draft, inherited, { allowed });
  const targetOrchModel = (launcherBinding.model || effortModel || "").trim();
  const isOrchestratorModel =
    !directAPI &&
    !unavailableHeadlessProvider &&
    p?.kind !== "plugin" &&
    (isOrchestratorModelId(targetOrchModel) || Boolean(launcherList.list?.models?.find((m) => m.id === targetOrchModel)?.orchestrator));
  const inheritedOrch = following
    ? (sameParentProvider ? parent?.effective?.orchestrator : undefined)
    : (sameEffectiveProvider && !p?.override?.model ? p?.effective_resolved?.orchestrator : undefined);
  const orchDefaults = isOrchestratorModel
    ? resolveOrchestratorRoleDefaults({
        models: launcherList.list?.models ?? [],
        selectedModel: targetOrchModel,
        inherited: inheritedOrch,
        localDefault: sameEffectiveProvider || Boolean(draft.provider) ? launcherList.list?.local_default : undefined,
      })
    : undefined;
  const orchProblem =
    isOrchestratorModel
      ? [draft.orchestrator?.planner, draft.orchestrator?.executor].some(
          (val) => val && validateRoleModelInput(val, launcherList.list?.models ?? []).problem !== undefined,
        )
      : false;
  const mainDefaultProvider = draft.provider || p?.effective?.provider;
  const mainInfo: AssistantLaunchers = {
    launchers: (data?.providers ?? []).map((v) => ({ name: v.id, display_name: v.name, agent: providerAgent(v) })),
    def: mainDefaultProvider ? { provider: mainDefaultProvider } : undefined,
    unavailable: [],
  };
  const mainMismatch = p?.id === "assistant"
    ? mainChatAgentMismatch({ session: mainSession, isMain: true, kept, config: mainDefaultProvider }, mainInfo)
    : undefined;
  const mainLauncherName = (launcher: string) => {
    const all = data?.providers ?? [];
    return (all.find((v) => v.id === launcher) ?? all.find((v) => v.id === `launcher.${launcher}`))?.name ?? launcher;
  };
  const configuredMainName = mainMismatch ? mainLauncherName(mainMismatch.configuredLauncher) : "";
  const actualMainName = mainMismatch ? mainLauncherName(mainMismatch.actualLauncher) : "";
  const runtimes = p ? runtimeChoices(p, chosenAgent) : [];
  const configDirs = p ? configDirChoices(p, chosenAgent) : [];
  const previewForm = p ? executionForm({ ...p, effective: { ...p.effective, provider: runsOn, runtime: draft.runtime || p.effective?.runtime } }, data?.providers, machines) : undefined;
  const listMachine = machines.find((m) => m.id === launcherList.machine)?.name ?? launcherList.machine;
  const modelProblem = p && supportsField(p, "model") ? typedModelProblem(draft.model) : "";
  const canSave = !!(writable || candidateChange) && !blockIncompatibleSave && !conflict && !(candidateChange && candidateError) && !modelProblem && !orchProblem;

  const canAtomicReset = Boolean(
    useInheritance
    && overrideWrites
    && onResetPurpose
    && p
    && (p.inheritance?.kind === "child" || p.kind === "plugin")
    && (p.inheritance?.overridden_fields.length ?? 0) > 0,
  );
  const resetPreview = p?.inheritance?.reset;
  const resetBlockedByCompat = Boolean(canAtomicReset && resetPreview && resetPreview.compatible !== true);
  // The binding reset saves immediately. Keep a pending candidate draft until Save or Cancel.
  const canReset = writable && !conflict && !candidateChange && !resetBlockedByCompat && (!useInheritance || hasOverride || p?.inheritance?.kind === "root");

  const save = async (restore = false) => {
    if (!p || busy || !(restore ? canReset : canSave)) return;
    if (restore && canAtomicReset && onResetPurpose) {
      setBusy(true);
      setError("");
      try {
        const closed = await onResetPurpose(p);
        if (alive.current && closed) onClose();
      } finally {
        if (alive.current) setBusy(false);
      }
      return;
    }
    setBusy(true);
    setError("");
    try {
      const savedDraft = { ...draft, ...launcherBinding.legacy };
      const patch = restore || (clearingOverride && ownRecord(p))
        ? resetPatch(p, draft.runtime, draft.config_dir)
        : modelPatch(p, savedDraft, effortAllowed);
      const bindingUnchanged = !restore && candidateChange &&
        JSON.stringify(modelPatch(p, draft, effortAllowed)) === JSON.stringify(modelPatch(p, draftFor(p), effortAllowed));
      const changes = !restore && candidateChange ? { ...(bindingUnchanged ? { revision: p.revision } : patch), candidates: candidateChange } : patch;
      const r = await saveModelPurpose(p, changes, manager);
      if (!alive.current) return;
      setData(r);
      setDraft(draftFor(r.purpose));
      toast(restore ? t("settings-modelconfiguration.restored") : t("settings-modelconfiguration.saved"), "ok");
      onSaved();
      onClose();
    } catch (e) {
      const changed = e instanceof ApiError && e.status === 409;
      setConflict(changed);
      setError(changed ? t("settings-modelconfiguration.conflict") : errorText(e));
    } finally {
      setBusy(false);
    }
  };

  const resetPreviewText = resetPreview
    ? formatResetResolved(resetPreview.effective_resolved, data?.providers, effortTitle)
    : "";
  const resetButtonTitle = resetPreviewText
    ? t("settings-modelconfiguration.follow_target_preview", { summary: resetPreviewText })
    : undefined;
  const showResetFooterStacked = Boolean(category || (useInheritance && follow));
  const reset = (
    <Button tone="quiet" disabled={busy || !canReset} title={resetButtonTitle} onClick={() => void save(true)}>
      {follow || t("settings-modelconfiguration.restore")}
    </Button>
  );
  const actions = (
    <>
      <Button tone="quiet" disabled={busy} onClick={onClose}>{t("common.cancel")}</Button>
      <Button tone="primary" busy={busy} disabled={!canSave} onClick={() => void save()}>{t("common.save")}</Button>
    </>
  );
  const resolved = p?.effective_resolved;
  const localDefault = launcherList.list?.local_default;
  const sameResolvedProvider = !!p && (!draft.provider || draft.provider === p.effective?.provider);
  const resolvedDefaultEffort = resolvedEffortFallback(
    inheritedEffort,
    sameResolvedProvider ? resolved : undefined,
    localDefault,
  );
  const canOpenTarget = (target?: string) => {
    const parsed = parseJumpTarget(target);
    if (!parsed) return false;
    return parsed.kind === "purpose" || parsed.kind === "providers" || !!onJump;
  };
  const triggerTarget = (target?: string) => {
    const parsed = parseJumpTarget(target);
    if (!parsed) return;
    if (parsed.kind === "purpose") { onOpen(parsed.id); return; }
    if (parsed.kind === "providers") { onClose(); onProviders(); return; }
    if (target && onJump) { onClose(); onJump(target); }
  };
  const draftModelTyped = !!draft.model.trim();
  const activeWarning = (!draftModelTyped && localDefault?.warning)
    || (sameResolvedProvider && !(draftModelTyped && resolved?.ignored_model) && resolved?.warning)
    || "";
  const activeWarningTarget = (!draftModelTyped && localDefault?.warning && localDefault.settings_target ? `agent:${localDefault.settings_target}` : "")
    || (sameResolvedProvider ? (resolved?.warning_target || resolved?.jump_target) : "")
    || (localDefault?.settings_target ? `agent:${localDefault.settings_target}` : "");

  const primaryStatus = p && useInheritance ? primaryInheritanceStatus(p, catalog ?? []) : undefined;
  const effectiveFooter = useInheritance
    ? (inheritanceParentLabel
      ? t("settings-modelconfiguration.inherited_from", { name: inheritanceParentLabel })
      : t("settings-modelconfiguration.effective_footer"))
    : (p?.inherited_from
      ? t("settings-modelconfiguration.inherited_from", { name: sourceName(p.inherited_from) ?? "" })
      : t("settings-modelconfiguration.effective_footer"));

  return (
    <Dialog
      open={id !== null}
      onClose={() => { if (!busy) onClose(); }}
      width={480}
      title={p?.name ?? t("settings-modelconfiguration.dialog_title")}
      footer={showResetFooterStacked
        ? <div data-editor-footer className="flex min-w-0 flex-1 flex-wrap items-center gap-2">{reset}<div className="ml-auto flex gap-2">{actions}</div></div>
        : <>{reset}<span className="flex-1" />{actions}</>}
    >
      {!p && !error && <Loading />}
      {p && (
        <div className="flex flex-col gap-4">
          {useInheritance && primaryStatus ? (
            <p data-testid="editor-primary-status" className="text-label text-ink-2">{primaryStatus.text}</p>
          ) : (
            <>
              {followsAgents && <p className="text-submeta text-ink-3">{agentsOverrideStatus(p.override)}</p>}
              {category && <p className="text-label text-ink-3">{categoryStatus(p.override, category)}</p>}
            </>
          )}
          {useInheritance && resetPreview?.reason && (
            <p
              data-testid="editor-reset-reason"
              role={resetPreview.compatible === false ? "alert" : undefined}
              className={`rounded-control bg-inset px-3 py-2 text-submeta leading-relaxed ${resetPreview.compatible === false ? "text-red" : "text-ink-2"}`}
            >
              {resetPreview.reason}
            </p>
          )}
          {p.id === "inbox.agent" && Notice && <Notice manager={manager} />}
          {p.candidates && candidateEdits && (
            <ExtensionCandidates
              setting={p.candidates}
              draft={candidateEdits}
              providers={directCandidates}
              busy={busy}
              problem={candidateError}
              onChange={setCandidateEdits}
            />
          )}
          <Group
            title={resolved?.orchestrator && p.launch === "headless"
              ? t("settings-modelconfiguration.orchestrator_configured")
              : t("settings-modelconfiguration.effective")}
            footer={effectiveFooter}
          >
            <Row label={t("settings-modelconfiguration.provider")} mono>
              <span className="max-w-[220px] truncate">{resolvedProviderDisplay(resolved, data?.providers) || (providerName(p.effective?.provider, data?.providers) ?? t("settings-modelconfiguration.not_configured"))}</span>
            </Row>
            <Row label={t("settings-modelconfiguration.model")} mono>
              <span data-testid="effective-resolved-model" className="max-w-[220px] truncate">{resolvedModelDisplay(resolved) || p.effective?.model || t("settings-modelconfiguration.provider_default")}</span>
            </Row>
            {resolved?.orchestrator?.planner && (
              <Row label={t("settings-modelconfiguration.orchestrator_planner")} mono>
                <span data-testid="effective-resolved-planner" className="max-w-[220px] truncate">
                  {roleDisplayName(launcherList.list?.models ?? [], resolved.orchestrator.planner)}
                </span>
              </Row>
            )}
            {resolved?.orchestrator?.executor && (
              <Row label={t("settings-modelconfiguration.orchestrator_executor")} mono>
                <span data-testid="effective-resolved-executor" className="max-w-[220px] truncate">
                  {roleDisplayName(launcherList.list?.models ?? [], resolved.orchestrator.executor)}
                </span>
              </Row>
            )}
            {!isOrchestratorModelId(resolved?.model ?? p.effective?.model) && (resolved?.effort || p.effective?.effort) && (
              <Row label={t("settings-modelconfiguration.effort")}>
                <span data-testid="effective-resolved-effort">{effortTitle((resolved?.effort || p.effective?.effort) ?? "")}</span>
              </Row>
            )}
            {resolved?.origin_label && (
              <Row label={t("settings-modelconfiguration.origin")} wrapHint>
                <div className="flex flex-wrap items-center justify-end gap-2">
                  <span data-testid="effective-resolved-origin" className="text-right text-ink-2">{resolved.origin_label}</span>
                  {canOpenTarget(resolved.jump_target) && (
                    <button
                      type="button"
                      data-testid="purpose-origin-jump"
                      onClick={() => triggerTarget(resolved.jump_target)}
                      className="shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline"
                    >
                      {jumpActionLabel(resolved.jump_target)}
                    </button>
                  )}
                </div>
              </Row>
            )}
            {runtimes.length > 0 && <Row label={t("settings-modelconfiguration.runtime")}><span>{runtimeLabel(p.effective?.runtime, effectiveAgent)}</span></Row>}
            {configDirChoices(p, effectiveAgent).length > 0 && <Row label={t("settings-modelconfiguration.config_dir")}><span>{configDirLabel(p.effective?.config_dir)}</span></Row>}
            {p.status && !(p.status === UNVERIFIED_STATUS && (directAPI || hidesUnverified(p, effectiveProvider))) && (
              <Row label={t("settings-modelconfiguration.status")} stackOnNarrow={Boolean(p.provider_incompatible)}>
                <span className={p.provider_incompatible ? "min-w-0 max-w-[220px]" : undefined}>
                  <Pill wrap={Boolean(p.provider_incompatible)} tone={p.provider_incompatible || p.circuit?.state === "open" ? "red" : p.circuit?.state === "half_open" ? "orange" : undefined}>
                    {p.status}
                  </Pill>
                </span>
              </Row>
            )}
          </Group>
          <LastFailure circuit={p.circuit} effort={resolved?.effort || p.effective?.effort} className="rounded-control bg-inset px-3 py-2.5" />
          {activeWarning && (
            <div role="alert" data-testid="purpose-local-warning" className="flex flex-col gap-2 rounded-control bg-inset px-3 py-2.5 text-label">
              <div className="font-medium text-red">{t("settings-modelconfiguration.local_config_warning_title")}</div>
              <p className="leading-relaxed text-ink-2">{activeWarning}</p>
              {canOpenTarget(activeWarningTarget) && (
                <div>
                  <Button tone="secondary" size="sm" testId="purpose-warning-jump" onClick={() => triggerTarget(activeWarningTarget)}>
                    <span className="whitespace-nowrap">{jumpActionLabel(activeWarningTarget)}</span>
                  </Button>
                </div>
              )}
            </div>
          )}
          {supportsField(p, "provider") && (
            <div>
              <label className="block">
                <span className="mb-1 block text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.model_provider")}</span>
                <select
                  className={`model-provider-select ${settingsInputClass}`}
                  value={draft.provider}
                  disabled={busy}
                  onChange={(e) => setDraft((d) => chooseProvider(d, e.target.value))}
                  aria-describedby={claudeCodeOnly(p) ? onlyClaudeID : undefined}
                >
                  <option value="">{follow || t("settings-modelconfiguration.follow_default")}</option>
                  {draft.provider && !candidates.some((v) => v.id === draft.provider) && (
                    <option value={draft.provider} disabled={unavailableHeadlessProvider}>
                      {draft.provider.startsWith("legacy.")
                        ? t("settings-modelconfiguration.not_configured")
                        : t("settings-modelconfiguration.provider_unavailable", { id: providerName(draft.provider, data?.providers) ?? draft.provider })}
                    </option>
                  )}
                  {candidates.map((v) => <option key={v.id} value={v.id}>{providerLabels.get(v.id)}</option>)}
                </select>
              </label>
              {incompatibleProviderStatus && (
                <p role="alert" data-incompatible-provider-status className="mt-1.5 rounded-control bg-inset px-3 py-2 text-xs leading-relaxed text-red">
                  {incompatibleProviderStatus}
                </p>
              )}
              {claudeCodeOnly(p) && (
                <span id={onlyClaudeID} data-testid="claude-code-only" className="mt-1 block text-submeta text-ink-3">
                  {t("settings-modelconfiguration.claude_code_only")}
                </span>
              )}
            </div>
          )}
          {previewForm && <div data-execution-preview><Pill wrap>{previewForm.label} · {previewForm.backend}</Pill></div>}
          <ClaudeAPIWarning warning={apiRisk.ready ? apiRisk.warning : (runsOn === p.effective.provider ? p.api_warning : "")} />
          {apiRisk.loaded && directAPI && (
            <DirectAPIEditor
              key={`${manager}:${chosen.id}:${draft.provider}`}
              manager={manager}
              purpose={p}
              provider={chosen}
              draft={draft}
              disabled={busy}
              effortAllowed={effortAllowed}
              onChange={(patch) => setDraft((value) => ({ ...value, ...patch }))}
            />
          )}
          {apiRisk.loaded && editableModel && apiModelProvider && (
            <PurposeApiModelSelect
              key={apiModelProvider.id}
              manager={manager}
              provider={apiModelProvider}
              value={draft.model}
              disabled={busy}
              emptyLabel={inheritsModelFromParent ? modelDefaultLabel : t("settings-modelconfiguration.provider_default")}
              placeholder={inheritedModel || apiModelProvider.model}
              onChange={changeModel}
            />
          )}
          {editableModel && !apiModelProvider && (
            <div className="block">
              <span className="mb-1 block text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.specific_model")}</span>
              {p.kind === "plugin" ? (
                <select
                  aria-label={t("settings-modelconfiguration.specific_model")}
                  className={settingsInputClass}
                  value={draft.model}
                  disabled={busy || (!!modelsError && models.length === 0)}
                  onChange={(e) => setDraft((d) => ({ ...d, model: e.target.value }))}
                >
                  <option value="">{t("settings-modelconfiguration.follow_extension_default")}</option>
                  {draft.model && !models.some((m) => m.id === draft.model) && (
                    <option value={draft.model}>{t("settings-modelconfiguration.model_current", { id: draft.model })}</option>
                  )}
                  {models.map((m) => <option key={m.id} value={m.id}>{m.name || m.id}</option>)}
                </select>
              ) : picker ? (
                <div inert={busy}>
                  <Suspense fallback={<Loading />}>
                    <ModelPicker
                      models={launcherList}
                      model={launcherBinding.model}
                      followed={!draft.provider && resolved?.model ? { ...inherited, model: inherited.model || resolved.model, effort: inherited.effort || resolved.effort } : inherited}
                      defaultLabel={modelDefaultLabel}
                      ariaLabel={t("settings-modelconfiguration.specific_model")}
                      open={picking}
                      onToggle={() => setPicking((o) => !o)}
                      query={query}
                      onQuery={setQuery}
                      search={search}
                      onPick={(pickedId) => {
                        const patch = launcherBinding.pickModel(pickedId);
                        const nextModel = patch.model ?? "";
                        const nextIsOrch = isOrchestratorModelId(nextModel || (!draft.provider ? inheritedModel : ""));
                        setDraft((d) => ({
                          ...d,
                          ...patch,
                          ...(nextIsOrch ? { effort: "" } : { orchestrator: undefined }),
                        }));
                        setPicking(false);
                        setQuery("");
                      }}
                      onReload={reloadList}
                      custom
                      failedNote={t("settings-modelconfiguration.list_failed")}
                    />
                  </Suspense>
                </div>
              ) : (
                <>
                  <input
                    aria-label={t("settings-modelconfiguration.specific_model")}
                    className={`${settingsInputClass} font-mono`}
                    value={draft.model}
                    disabled={busy}
                    placeholder={(!draft.provider && resolvedModelDisplay(resolved)) || (following && inherited.model) || chosen?.model || p.effective?.model || modelDefaultLabel}
                    spellCheck={false}
                    autoComplete="off"
                    onChange={(e) => changeModel(e.target.value)}
                  />
                  <ModelIdValidation value={draft.model} disabled={busy} onFix={changeModel} />
                </>
              )}
              <span className="mt-1 block text-submeta text-ink-3">
                {!picker ? t("settings-modelconfiguration.field_hint")
                  : listMachine ? (inheritsModelFromParent ? t("settings-modelconfiguration.picker_hint_inherit_machine", { machine: listMachine }) : t("settings-modelconfiguration.picker_hint_provider_machine", { machine: listMachine }))
                  : inheritsModelFromParent ? t("settings-modelconfiguration.picker_hint_inherit") : t("settings-modelconfiguration.picker_hint_provider")}
              </span>
              {modelsError && <span role="alert" className="mt-1 block text-submeta text-red">{t("settings-modelconfiguration.extension_list_error", { error: modelsError })}</span>}
              {launcherList.status === "error" && (
                <span role="alert" className="mt-1 flex items-center gap-2 text-submeta text-ink-3">
                  <span className="min-w-0 truncate" title={launcherList.error}>{t("settings-modelconfiguration.list_error", { error: launcherList.error ?? "" })}</span>
                  <button type="button" onClick={reloadList} className="shrink-0 whitespace-nowrap font-medium text-accent-ink hover:underline">{t("settings-modelconfiguration.retry")}</button>
                </span>
              )}
            </div>
          )}
          {isOrchestratorModel && supportsField(p, "model") && (
            <OrchestratorPickers
              models={launcherList.list?.models ?? []}
              value={draft.orchestrator}
              defaults={orchDefaults}
              headless={p.launch === "headless"}
              disabled={busy}
              onChange={(orchestrator) => setDraft((d) => ({ ...d, orchestrator }))}
            />
          )}
          {!directAPI && !unavailableHeadlessProvider && effortAllowed && !isOrchestratorModel && (
            apiEffort && (chosen?.api === "chat" || apiEffort.known) ? (
              <DirectEffortSelect
                state={apiEffort}
                value={draft.effort}
                inherited={resolvedDefaultEffort}
                disabled={busy}
                onChange={(effort) => setDraft((d) => ({ ...d, effort }))}
              />
            ) : (
              <LauncherEffortSelect
                {...launcherBinding}
                defaultEffort={launcherBinding.defaultEffort || resolvedDefaultEffort}
                className={settingsInputClass}
                disabled={busy || launcherList.status === "loading"}
                onChange={(effort) => setDraft((d) => ({ ...d, ...launcherBinding.pickEffort(effort) }))}
              />
            )
          )}
          {runtimes.length > 0 && (
            <div className="block">
              <span className="mb-1 block text-submeta font-medium text-ink-2">{t("settings-modelconfiguration.runtime")}</span>
              <Segmented
                label={t("settings-modelconfiguration.runtime")}
                value={chosenAgent === "claude" ? draft.runtime : "cli"}
                options={runtimes.map((r) => ({ v: r.id, label: r.label }))}
                onChange={(runtime) => { if (!busy && chosenAgent === "claude") setDraft((d) => ({ ...d, runtime })); }}
              />
              {chosenAgent === "claude" && <span className="mt-1 block text-submeta text-ink-3">{t("settings-modelconfiguration.runtime_hint")}</span>}
            </div>
          )}
          {mainMismatch && (
            <p data-main-chat-agent-setting className="rounded-control bg-inset px-3 py-2 text-xs leading-relaxed text-ink-2">
              {t("settings-modelconfiguration.main_other_kind", { configured: configuredMainName, actual: actualMainName })}
            </p>
          )}
          {configDirs.length > 0 && (
            <div className="block">
              <span className="mb-1 block text-label font-medium text-ink-2">{t("settings-modelconfiguration.config_dir")}</span>
              <Segmented
                label={t("settings-modelconfiguration.config_dir")}
                value={draft.config_dir ?? "private"}
                options={configDirs.map((c) => ({ v: c.id, label: c.label }))}
                onChange={(config_dir) => { if (!busy) setDraft((d) => ({ ...d, config_dir })); }}
              />
              <span className="mt-1 block text-submeta text-ink-3">{t("settings-modelconfiguration.config_dir_hint")}</span>
            </div>
          )}
          <p className="text-submeta leading-relaxed text-ink-3">
            {p.kind === "plugin" ? t("settings-modelconfiguration.save_note_plugin") : t("settings-modelconfiguration.save_note")}
          </p>
        </div>
      )}
      {error && <p role="alert" className="mt-3 text-submeta text-red">{error}</p>}
      {(conflict || (!p && error)) && (
        <Button tone="secondary" disabled={busy} onClick={() => void load(true)}>
          {conflict ? t("settings-modelconfiguration.reload_discard") : t("settings-modelconfiguration.retry")}
        </Button>
      )}
    </Dialog>
  );
}
