import { useId, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { collaborationAgentName } from "../../lib/agent-kind";
import { codingAgentPermissionHref, ROLE_PERMISSIONS_ANCHOR } from "../../lib/agent-permission-copy";
import { BASE } from "../../lib/base";
import { fallbackDiversityIssue, roleDelegationMode, roleFallbackPolicy, rolePipelineDefaults } from "../../lib/collaboration-roles";
import { sameManager } from "../../lib/manager-choice";
import { useStore } from "../../lib/store";
import { launcherBindingState, useCanonicalLauncherBinding } from "../../lib/launcher-model-binding";
import { takesEffort } from "../../lib/launcher-models";
import type { ModelProvider } from "../../lib/model-config";
import { permissionModesForLauncher, resolvedEffortFallback } from "../../lib/model-config-execution";
import { profileLauncherAgent, profileLauncherEfforts } from "../../lib/model-profile-editor";
import { groupRoleSources, launcherId, modelProviderAgent, roleLauncherSources, roleSourceLabels } from "../../lib/model-provider-labels";
import {
  MAX_ROLE_DISPLAY_NAME, MAX_ROLE_PROMPT, MAX_TIER_CANDIDATES, MAX_TIER_DESCRIPTION, TIER_NAME_RE, TIER_SPEEDS, modelRoleKind,
  type ModelProfileTierCandidate, type ModelRole, type ModelRoleSaveInput,
} from "../../lib/model-profiles";
import type { RoleStageContract, RoleStageKind } from "../../lib/role-pipeline";
import { Button, Dialog, Switch } from "../../ui/atoms";
import { DisclosureBody, DisclosureHeader } from "../../ui/DisclosureSection";
import { LauncherModelSelect, pickerInputClass, ProfileEffortSelect, useLauncherModels } from "./ModelBindingPickers";
import { settingsInputClass } from "./SettingsParts";

type Binding = { key: number; fields: ModelProfileTierCandidate };
type Props = {
  manager: string;
  id: string;
  role?: ModelRole;
  configuredDefault?: boolean;
  handles: string[];
  providers: ModelProvider[];
  busy: boolean;
  error: string;
  onClose: () => void;
  onSave: (id: string, fields: Omit<ModelRoleSaveInput, "revision">) => void;
  onDelete?: () => void;
};

const fieldTitle = "mb-1 block text-label font-medium text-ink-2";
const groupTitle = "mb-1 block text-label font-semibold text-ink";
const proseClass = "block w-full resize-y rounded-control bg-field px-3 py-2 text-meta text-ink shadow-inset-field outline-none focus-visible:outline-accent";
const runeLength = (value: string) => Array.from(value).length;
const PIPELINE_KINDS: RoleStageKind[] = ["investigate", "design", "implement", "verify", "review", "custom"];
const PIPELINE_CONTRACTS: (keyof RoleStageContract)[] = ["artifact", "commit", "verdict", "summary"];
type PipelineTouched = Partial<Record<"kind" | "worktree" | "contract", boolean>>;

function primaryFields(role?: ModelRole): ModelProfileTierCandidate {
  return {
    launcher: role?.launcher ?? "",
    runtime: role?.runtime,
    channel: role?.channel,
    model: role?.model,
    effort: role?.effort,
    speed: role?.speed,
    permission_mode: role?.permission_mode,
    orchestrator: role?.orchestrator,
  };
}

export function CollaborationRoleEditor({ manager, id, role, configuredDefault, handles, providers, busy, error, onClose, onSave, onDelete }: Props) {
  const [handle, setHandle] = useState(id);
  const [displayName, setDisplayName] = useState(role?.display_name ?? "");
  const [description, setDescription] = useState(role?.description ?? "");
  const [prompt, setPrompt] = useState(role?.prompt ?? "");
  const [makeDefault, setMakeDefault] = useState(configuredDefault ?? false);
  const [inherit, setInherit] = useState(Boolean(role?.inherited));
  const [candidatePolicy, setCandidatePolicy] = useState<"pace" | "ordered">(roleFallbackPolicy(role));
  const [delegationMode, setDelegationMode] = useState<"prefer" | "always">(roleDelegationMode(role));
  const [readonly, setReadonly] = useState(Boolean(role?.readonly));
  const labsOn = useStore((state) => state.assistant?.collaboration_roles === true);
  const [pipelineKind, setPipelineKind] = useState<RoleStageKind | "" | undefined>(role?.pipeline_kind);
  const [pipelineWorktree, setPipelineWorktree] = useState<boolean | undefined>(role?.pipeline_worktree);
  const [pipelineContract, setPipelineContract] = useState<RoleStageContract | undefined>(role?.pipeline_contract);
  const [pipelineTouched, setPipelineTouched] = useState<PipelineTouched>({});
  const [pipelineOpen, setPipelineOpen] = useState(false);
  const pipelineId = useId();
  const [bindings, setBindings] = useState<Binding[]>(() =>
    (role?.candidates?.length ? role.candidates : [primaryFields(role)]).map((fields, key) => ({ fields, key })));
  const nextKey = useRef(bindings.length);
  const [fallbacksOpen, setFallbacksOpen] = useState(false);
  const fallbackId = useId();
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const [validation, setValidation] = useState("");
  const cleanHandle = handle.trim().replace(/^@/, "");
  const system = modelRoleKind(id, role) === "system";
  const canSetDefault = configuredDefault !== undefined && !system && cleanHandle !== "supervise";
  const machines = useStore((state) => state.machines);
  const provider = providers.find((item) => item.id === `launcher.${bindings[0].fields.launcher}`);
  const availableOn = provider?.machines;
  const primaryAgent = provider ? modelProviderAgent(provider) : "";
  const permissionOptions = useMemo(() => permissionModesForLauncher(provider, primaryAgent || "claude"), [provider, primaryAgent]);
  const readonlyPermission = permissionOptions.some((mode) => mode.id === "plan") ? "plan" : "";
  const diversity = useMemo(
    () => fallbackDiversityIssue(bindings.length > 1 ? bindings.map(({ fields }) => fields) : []),
    [bindings],
  );
  const uncovered = !system && !inherit && availableOn !== undefined && machines.some((machine) =>
    machine.online && sameManager(machine.manager, manager) && !availableOn.includes(machine.id));

  const pipelineDefaults = rolePipelineDefaults(cleanHandle || id, { pipeline_kind: pipelineKind, pipeline_worktree: pipelineWorktree, readonly });
  const worktreeLocked = pipelineDefaults.readonly || pipelineDefaults.kind === "review" || pipelineDefaults.kind === "verify";
  const patchBinding = (key: number, patch: Partial<ModelProfileTierCandidate>) => {
    setBindings((current) => current.map((binding) => binding.key === key ? { ...binding, fields: { ...binding.fields, ...patch } } : binding));
  };
  const moveFallback = (index: number, direction: number) => {
    setBindings((current) => {
      const next = [...current];
      [next[index], next[index + direction]] = [next[index + direction], next[index]];
      return next;
    });
  };
  const addFallback = () => {
    const key = nextKey.current++;
    setBindings((current) => [...current, { key, fields: { launcher: "" } }]);
    setFallbacksOpen(true);
  };
  const save = () => {
    const name = displayName.trim();
    const about = description.trim();
    const instruction = prompt.trim();
    let candidates = bindings.map(({ fields }) => ({
      ...fields,
      model: fields.model?.trim() || undefined,
      speed: fields.speed === "standard" ? undefined : fields.speed,
    }));
    if (readonly) {
      // A read-only role may only carry a read-only permission. Keep an explicit Plan, clear anything else rather
      // than letting a hidden fallback conflict with the role.
      candidates = candidates.map((candidate) => ({
        ...candidate,
        permission_mode: candidate.permission_mode === "plan" || candidate.permission_mode === "readonly"
          ? candidate.permission_mode : undefined,
      }));
      candidates[0] = { ...candidates[0], permission_mode: readonlyPermission || undefined };
    }
    const invalid = !TIER_NAME_RE.test(cleanHandle) ? t("settings-collaborationroles.invalid_handle")
      : cleanHandle !== id && handles.includes(cleanHandle) ? t("settings-collaborationroles.duplicate_handle")
      : runeLength(name) > MAX_ROLE_DISPLAY_NAME ? t("settings-collaborationroles.invalid_display_name", { max: MAX_ROLE_DISPLAY_NAME })
      : runeLength(about) > MAX_TIER_DESCRIPTION || /[\r\n]/.test(about) ? t("settings-collaborationroles.invalid_description", { max: MAX_TIER_DESCRIPTION })
      : runeLength(instruction) > MAX_ROLE_PROMPT ? t("settings-collaborationroles.invalid_prompt", { max: MAX_ROLE_PROMPT })
      : !inherit && candidates.some((candidate) => !candidate.launcher && !candidate.runtime && !candidate.channel)
        ? t("settings-collaborationroles.invalid_launcher")
        : "";
    setValidation(invalid);
    if (invalid) return;
    onSave(cleanHandle, {
      ...(inherit ? { launcher: "", inherit: true } : candidates[0]),
      ...(id && id !== cleanHandle ? { previous_id: id } : {}),
      ...(!inherit && candidates.length > 1 ? { candidates } : {}),
      display_name: name || undefined,
      description: about || undefined,
      prompt: instruction || undefined,
      ...(canSetDefault && makeDefault !== configuredDefault ? { default: makeDefault } : {}),
      aliases: role?.aliases,
      host: role?.host,
      ...(!inherit && !system ? {
        delegation_mode: delegationMode,
        readonly,
        ...(candidates.length > 1 ? { candidate_policy: candidatePolicy } : {}),
      } : {}),
      // Only a field the owner actually changed is sent, so opening an older role and saving it keeps the
      // server's inferred stage defaults instead of freezing them.
      ...(labsOn && !system ? {
        ...(pipelineTouched.kind ? { pipeline_kind: pipelineKind ?? "" } : {}),
        ...(pipelineTouched.worktree ? { pipeline_worktree: pipelineDefaults.worktree } : {}),
        ...(pipelineTouched.contract ? { pipeline_contract: pipelineContract ?? {} } : {}),
      } : {}),
    });
  };

  const pipelineContractNow = pipelineContract ?? {};
  const commitBlocked = readonly && !["review", "verify"].includes(pipelineKind ?? "");
  const togglePipelineContract = (key: keyof RoleStageContract) => {
    if (key === "commit" && commitBlocked) return;
    setPipelineTouched((current) => ({ ...current, contract: true }));
    setPipelineContract({ ...pipelineContractNow, [key]: !pipelineContractNow[key] });
  };

  return (
    <Dialog open onClose={onClose} width={520}
      title={t(confirmingDelete ? "settings-collaborationroles.delete" : id ? "settings-collaborationroles.edit" : "settings-collaborationroles.add")}
      footer={<>
        {!system && onDelete && !confirmingDelete && <Button tone="quiet" className="mr-auto text-red pointer-coarse:min-h-11" disabled={busy} onClick={() => { setValidation(""); setConfirmingDelete(true); }}>{t("settings-collaborationroles.delete")}</Button>}
        <Button tone="quiet" className="pointer-coarse:min-h-11" disabled={busy} onClick={confirmingDelete ? () => setConfirmingDelete(false) : onClose}>{t("common.cancel")}</Button>
        {confirmingDelete
          ? <Button tone="danger" className="pointer-coarse:min-h-11" busy={busy} onClick={onDelete}>{t("settings-collaborationroles.delete")}</Button>
          : <Button tone="accent" className="pointer-coarse:min-h-11" testId="save-collaboration-role" busy={busy} onClick={save}>{t("common.save")}</Button>}
      </>}
    >
      {confirmingDelete ? (
        <p className="break-words text-label text-ink-2">{t("settings-collaborationroles.delete_confirm", { role: `@${role?.display_name || id}` })}</p>
      ) : (
        <div data-testid="collaboration-role-editor" className="flex flex-col gap-4">
          {system && <p className="rounded-control bg-inset px-3 py-2 text-meta text-ink-2">{t("settings-collaborationroles.system_notice")}</p>}
          <div className="grid grid-cols-2 gap-3">
            <label className="min-w-0">
              <span className={groupTitle}>{t("settings-collaborationroles.handle")}</span>
              <input className={`${settingsInputClass} pointer-coarse:min-h-11`} spellCheck={false} autoComplete="off" autoCapitalize="none"
                value={handle} disabled={busy || system || role?.built_in} onChange={(event) => setHandle(event.target.value)} />
            </label>
            <label className="min-w-0">
              <span className={groupTitle}>{t("settings-collaborationroles.display_name")}</span>
              <input className={`${settingsInputClass} pointer-coarse:min-h-11`} value={displayName} disabled={busy} onChange={(event) => setDisplayName(event.target.value)} />
            </label>
          </div>
          <label>
            <span className={groupTitle}>{t("settings-collaborationroles.description")}</span>
            <textarea className={`${proseClass} pointer-coarse:min-h-11`} rows={2} value={description} disabled={busy} onChange={(event) => setDescription(event.target.value)} />
          </label>
          {canSetDefault && (
            <label className="flex items-center gap-2 text-label text-ink-2 pointer-coarse:min-h-11">
              <input type="checkbox" className="shrink-0 accent-accent focus-visible:outline-accent" checked={makeDefault} disabled={busy} onChange={(event) => setMakeDefault(event.target.checked)} />
              {t("settings-collaborationroles.set_default")}
            </label>
          )}
          <fieldset className="min-w-0" disabled={busy}>
            <legend className={groupTitle}>{t("settings-collaborationroles.execution")}</legend>
            <div className="rounded-control bg-inset px-3 pt-2 pb-2.5">
              {system && (
                <div className="mb-2 flex items-center justify-between gap-2">
                  <span className="text-label text-ink-2">{t("settings-collaborationroles.inherit")}</span>
                  <Switch label={t("settings-collaborationroles.inherit")} on={inherit} onChange={setInherit} disabled={busy} />
                </div>
              )}
              {!inherit && <>
                {uncovered && <p className="mb-2 text-label text-ink-2" data-role-fallback-hint>{t(bindings.length === 1 ? "settings-collaborationroles.fallback_hint" : "settings-collaborationroles.fallback_hint_ordered")}</p>}
                {bindings.length > 1 && <p className={groupTitle}>{t("settings-collaborationroles.primary_setup")}</p>}
                <RoleBinding manager={manager} role={role} binding={bindings[0]} providers={providers} busy={busy}
                  onChange={(patch) => patchBinding(bindings[0].key, patch)} />
                {bindings.length > 1 && (
                  <div className="mt-2">
                    <DisclosureHeader open={fallbacksOpen} onToggle={() => setFallbacksOpen(!fallbacksOpen)} controls={fallbackId}
                      className="flex w-full items-center gap-2 text-label text-ink-2 pointer-coarse:min-h-11">
                      {t("settings-collaborationroles.fallbacks", { count: bindings.length - 1 })}
                    </DisclosureHeader>
                    <DisclosureBody id={fallbackId} open={fallbacksOpen} lazy>
                      {bindings.slice(1).map((binding, offset) => {
                        const index = offset + 1;
                        return <div className="mt-2 rounded-control bg-surface p-2" key={binding.key}>
                          <div className="mb-1 flex flex-wrap items-center justify-between gap-1">
                            <span className="text-submeta text-ink-2">{t("settings-collaborationroles.fallback", { index })}</span>
                            <div className="flex flex-wrap">
                              <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" disabled={busy || index === 1}
                                aria-label={t("settings-modelprofiles.candidate_move_up_aria", { index })} onClick={() => moveFallback(index, -1)}>{t("settings-modelprofiles.candidate_move_up")}</Button>
                              <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" disabled={busy || index === bindings.length - 1}
                                aria-label={t("settings-modelprofiles.candidate_move_down_aria", { index })} onClick={() => moveFallback(index, 1)}>{t("settings-modelprofiles.candidate_move_down")}</Button>
                              <Button size="sm" tone="quiet" className="pointer-coarse:min-h-11" disabled={busy}
                                aria-label={t("settings-modelprofiles.candidate_remove_aria", { index })}
                                onClick={() => setBindings((current) => current.filter((item) => item.key !== binding.key))}>{t("settings-modelprofiles.remove")}</Button>
                            </div>
                          </div>
                          <RoleBinding manager={manager} binding={binding} providers={providers} busy={busy} onChange={(patch) => patchBinding(binding.key, patch)} />
                        </div>;
                      })}
                    </DisclosureBody>
                  </div>
                )}
                {diversity && (
                  <p data-role-fallback-diversity className="mt-2 rounded-control bg-inset px-3 py-2 text-submeta text-ink-2">
                    {t(diversity === "source" ? "settings-collaborationroles.fallback_diversity_source" : "settings-collaborationroles.fallback_diversity_model")}
                  </p>
                )}
                <Button tone="quiet" size="sm" icon="plus" className="mt-1 pointer-coarse:min-h-11" disabled={busy || bindings.length >= MAX_TIER_CANDIDATES} onClick={addFallback}>{t("settings-collaborationroles.add_fallback")}</Button>
              </>}
            </div>
          </fieldset>
          {!system && !inherit && (
            <fieldset className="min-w-0" disabled={busy}>
              <legend className={groupTitle}>{t("settings-collaborationroles.policy")}</legend>
              <div className="flex flex-col gap-3 rounded-control bg-inset px-3 pt-2 pb-2.5">
                {bindings.length > 1 && (
                  <label className="min-w-0">
                    <span className={fieldTitle}>{t("settings-collaborationroles.fallback_strategy")}</span>
                    <select className={`${pickerInputClass} pointer-coarse:min-h-11`} value={candidatePolicy}
                      onChange={(event) => setCandidatePolicy(event.target.value === "ordered" ? "ordered" : "pace")}>
                      <option value="pace">{t("settings-collaborationroles.fallback_strategy_pace")}</option>
                      <option value="ordered">{t("settings-collaborationroles.fallback_strategy_ordered")}</option>
                    </select>
                    <span className="mt-1 block text-submeta text-ink-2">
                      {t(candidatePolicy === "pace" ? "settings-collaborationroles.fallback_strategy_pace_hint" : "settings-collaborationroles.fallback_strategy_ordered_hint")}
                    </span>
                  </label>
                )}
                <label className="min-w-0">
                  <span className={fieldTitle}>{t("settings-collaborationroles.delegation")}</span>
                  <select className={`${pickerInputClass} pointer-coarse:min-h-11`} value={delegationMode}
                    onChange={(event) => setDelegationMode(event.target.value === "always" ? "always" : "prefer")}>
                    <option value="prefer">{t("settings-collaborationroles.delegation_prefer")}</option>
                    <option value="always">{t("settings-collaborationroles.delegation_always")}</option>
                  </select>
                  {delegationMode === "always" && (
                    <span className="mt-1 block text-submeta text-ink-2">{t("settings-collaborationroles.delegation_always_hint")}</span>
                  )}
                </label>
                <div className="flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <span className="block text-label text-ink">{t("settings-collaborationroles.readonly")}</span>
                    <span className="block text-submeta text-ink-2">{t("settings-collaborationroles.readonly_hint")}</span>
                  </div>
                  <Switch label={t("settings-collaborationroles.readonly")} on={readonly} onChange={setReadonly} disabled={busy} />
                </div>
                {!readonly && (
                  <a href={BASE + codingAgentPermissionHref(manager, ROLE_PERMISSIONS_ANCHOR)} className="self-start rounded-control text-label text-accent-ink hover:underline focus-visible:outline-accent">
                    {t("settings-agent-permissions.open_settings")}
                  </a>
                )}
              </div>
            </fieldset>
          )}
          {labsOn && !system && (
            <div className="rounded-control bg-inset px-3 pt-2 pb-2.5">
              <DisclosureHeader open={pipelineOpen} onToggle={() => setPipelineOpen(!pipelineOpen)} controls={pipelineId}
                className="flex w-full items-center gap-2 text-label font-semibold text-ink pointer-coarse:min-h-11">
                {t("settings-collaborationroles.pipeline_defaults")}
              </DisclosureHeader>
              <DisclosureBody id={pipelineId} open={pipelineOpen} lazy>
                <p className="mt-1 text-submeta leading-snug text-ink-2">{t("settings-collaborationroles.pipeline_defaults_hint")}</p>
                <label className="mt-2 block min-w-0">
                  <span className={fieldTitle}>{t("settings-collaborationroles.pipeline_kind")}</span>
                  <select className={`${pickerInputClass} pointer-coarse:min-h-11`} value={pipelineKind ?? ""} disabled={busy}
                    onChange={(event) => {
                      setPipelineTouched((current) => ({ ...current, kind: true }));
                      setPipelineKind(event.target.value as RoleStageKind | "");
                    }}>
                    <option value="">{t("settings-collaborationroles.pipeline_kind_default")}</option>
                    {PIPELINE_KINDS.map((kind) => <option key={kind} value={kind}>{t(`role-pipeline.kind_${kind}`)}</option>)}
                  </select>
                </label>
                <div className="mt-2 flex items-start justify-between gap-3">
                  <div className="min-w-0">
                    <span className="block text-label text-ink">{t("settings-collaborationroles.pipeline_worktree")}</span>
                    <span className="block text-submeta text-ink-2">{t("settings-collaborationroles.pipeline_worktree_hint")}</span>
                  </div>
                  <Switch label={t("settings-collaborationroles.pipeline_worktree")} on={pipelineDefaults.worktree}
                    onChange={(on) => {
                      setPipelineTouched((current) => ({ ...current, worktree: true }));
                      setPipelineWorktree(on);
                    }} disabled={busy || worktreeLocked} />
                </div>
                <div className="mt-2">
                  <span className={fieldTitle}>{t("settings-collaborationroles.pipeline_contract")}</span>
                  <div className="flex flex-wrap gap-1.5">
                    {PIPELINE_CONTRACTS.map((key) => {
                      const blocked = key === "commit" && commitBlocked;
                      return (
                        <button key={key} type="button" aria-pressed={Boolean(pipelineContractNow[key])} disabled={busy || blocked}
                          onClick={() => togglePipelineContract(key)}
                          className={`rounded-full border px-2 py-0.5 text-xs transition-colors disabled:opacity-40 ${
                            pipelineContractNow[key] ? "border-accent/40 bg-accent-tint/50 text-ink" : "border-line bg-field text-ink-3"}`}>
                          {t(`role-pipeline.contract_${key}`)}
                        </button>
                      );
                    })}
                  </div>
                  <span className="mt-1 block text-submeta text-ink-2">{t("settings-collaborationroles.pipeline_contract_hint")}</span>
                </div>
              </DisclosureBody>
            </div>
          )}
          <label>
            <span className={groupTitle}>{t("settings-collaborationroles.prompt")}</span>
            <textarea className={`${proseClass} pointer-coarse:min-h-11`} rows={2} value={prompt} disabled={busy} onChange={(event) => setPrompt(event.target.value)} />
          </label>
        </div>
      )}
      {(validation || error) && <p role="alert" className="mt-2 break-words text-label text-red">{validation || error}</p>}
    </Dialog>
  );
}

function RoleBinding({ manager, role, binding, providers, busy, onChange }: {
  manager: string;
  role?: ModelRole;
  binding: Binding;
  providers: ModelProvider[];
  busy: boolean;
  onChange: (patch: Partial<ModelProfileTierCandidate>) => void;
}) {
  const candidate = binding.fields;
  const providerId = candidate.launcher ? `launcher.${candidate.launcher}` : "";
  const options = useMemo(() => roleLauncherSources(providers, providerId), [providers, providerId]);
  const provider = options.find((item) => item.id === providerId);
  const selectedAgent = provider ? modelProviderAgent(provider) : "";
  const groups = useMemo(() => groupRoleSources(options), [options]);
  const sources = groups.get(selectedAgent);
  const sourceLabels = useMemo(() => roleSourceLabels(sources ?? []), [sources]);
  const changeSource = (nextId: string) => onChange({
    launcher: launcherId(nextId), runtime: undefined, channel: undefined, model: undefined, effort: undefined,
    orchestrator: undefined, speed: undefined, permission_mode: undefined,
  });
  const { list, reload, hasPicker } = useLauncherModels(providerId, { manager });
  const agent = profileLauncherAgent(providerId, list.list?.agent || provider?.agent);
  const resolved = role?.effective_resolved?.provider === providerId ? role?.effective_resolved : undefined;
  const followed = { model: provider?.model || resolved?.model, effort: provider?.effort || resolved?.effort };
  const modelBinding = launcherBindingState(list.list, { model: candidate.model ?? "", effort: candidate.effort ?? "" }, followed, {
    allowed: profileLauncherEfforts(agent), allowUnknown: takesEffort(agent ?? "claude", provider),
  });
  useCanonicalLauncherBinding(modelBinding.legacy, onChange);

  return <div className="flex flex-col gap-2 pointer-coarse:[&_:is(input,select,button[aria-expanded])]:min-h-11">
    <div className="grid gap-2 sm:grid-cols-[minmax(0,2fr)_minmax(0,3fr)]">
      <label className="min-w-0">
        <span className={fieldTitle}>{t("settings-collaborationroles.agent")}</span>
        <select className={pickerInputClass} value={selectedAgent} disabled={busy || !groups.size} onChange={(event) => {
          const next = groups.get(event.target.value)?.[0];
          if (next) changeSource(next.id);
        }}>
          <option value="" disabled>{t("settings-collaborationroles.choose_agent")}</option>
          {[...groups.keys()].map((item) => <option key={item} value={item}>{collaborationAgentName(item)}</option>)}
        </select>
      </label>
      <label className="min-w-0">
        <span className={fieldTitle}>{t("settings-collaborationroles.source")}</span>
        <select className={pickerInputClass} value={providerId} disabled={busy || !selectedAgent} onChange={(event) => changeSource(event.target.value)}>
          {!selectedAgent && <option value="">{t("settings-collaborationroles.choose_agent")}</option>}
          {sources?.map((item) => <option key={item.id} value={item.id}>{sourceLabels.get(item.id)}</option>)}
        </select>
      </label>
    </div>
    <div>
      <span className={fieldTitle}>{t("settings-modelconfiguration.specific_model")}</span>
      <LauncherModelSelect models={list} hasPicker={hasPicker} onReload={reload} model={modelBinding.model} followed={followed}
        defaultLabel={t("settings-modelconfiguration.follow_launcher_default")} disabled={busy || !providerId}
        ariaLabel={t("settings-modelconfiguration.specific_model")}
        onChange={(model) => onChange({ ...modelBinding.pickModel(model), orchestrator: undefined })} />
    </div>
    <div className="grid grid-cols-2 gap-2">
      <ProfileEffortSelect chosen={provider} launcherBinding={modelBinding} model={candidate.model ?? ""} followed={followed}
        defaultEffort={resolvedEffortFallback(followed.effort, resolved, list.list?.local_default)} value={candidate.effort ?? ""}
        disabled={busy || !providerId || list.status === "loading"} onChange={(effort) => onChange(modelBinding.pickEffort(effort))} />
      <label className="min-w-0">
        <span className={fieldTitle}>{t("settings-modelprofiles.tier_speed")}</span>
        <select className={`${pickerInputClass} pointer-coarse:min-h-11`} value={candidate.speed === "standard" ? "" : candidate.speed ?? ""}
          disabled={busy || (agent !== "claude" && agent !== "codex" && !candidate.speed)} onChange={(event) => onChange({ speed: event.target.value || undefined })}>
          {TIER_SPEEDS.map((speed) => <option key={speed} value={speed}>{t(`settings-modelprofiles.tier_speed_${speed || "default"}`)}</option>)}
        </select>
      </label>
    </div>
  </div>;
}
