import { useEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";

// 能力注册表先放在前端，下一步收敛为服务端注册表与聚合接口。

import { t } from "../../i18n";
import { tRich } from "../../i18n/rich";
import { api, credentialOwner, errorText } from "../../lib/api";
import { modelSummary, type ModelProvider, type ModelPurpose } from "../../lib/model-config";
import { draftFor, modelPatch, providersFor, resetPatch, saveModelPurpose, supportsField } from "../../lib/model-config-execution";
import { MANAGER_HEADER, useShownManager } from "../../lib/manager-choice";
import { getAssistantModules, isAssistantModulesUnsupported, isModuleSavedEnabled, setAssistantModuleState, type AssistantModulesView } from "../../lib/settings/manager-modules";
import { patchAssistant } from "../../lib/store";
import { Switch } from "../../ui/atoms";

type AssistantProfile = Record<string, unknown> & {
  auto_supervision_mode?: string;
  auto_supervision_messages?: boolean;
};
type AssistantWriteResult = AssistantProfile & Parameters<typeof patchAssistant>[0];

const GROUPS = ["inbox", "supervision", "memory", "review", "other"] as const;
type GroupId = (typeof GROUPS)[number];

type Cap = {
  id: string;
  group: GroupId;
  purposes: string[];
  switchKey?: string;
  invert?: boolean;
  switchKind?: "bool" | "supervision";
  noMaster?: boolean;
  source?: string;
  usageNote?: boolean;
};

// 这些能力的调用没有可靠归到独立用途，不借用共享用途的数字。
const UNATTRIBUTED = new Set(["inbox_twin", "auto_compact", "memory_dreaming", "weekly_review", "project_review", "fleet_autonomy", "schedules"]);
const USAGE_PURPOSES: Record<string, string[]> = {
  timeline_highlights: ["timeline.importance"],
  agent_follow: ["agent.triage"],
};

const PROFILE_SWITCH_KEYS = new Set([
  "agent_auto_naming",
  "idle_auto_compact",
  "kb_topics",
  "memory_dreaming",
  "timeline_highlights",
  "auto_supervision_mode",
  "auto_supervision_messages",
  "supervision_digest_enabled",
  "agent_auto_naming_max",
  "idle_auto_compact_minutes",
  "idle_auto_compact_tokens",
  "agy_idle_auto_compact",
  "owner_words_triage_enabled",
  "inbox_triage_enabled",
  "inbox_translate_enabled",
  "schedules_paused",
]);

const NEW_GATE_KEYS = new Set(["inbox_triage_enabled", "inbox_translate_enabled", "schedules_paused"]);
const EXTERNAL_SWITCH_KEYS = new Set([
  "inbox_agent_enabled",
  "agents_triage_enabled",
  "project_review_enabled",
  "internal_fleet_autonomy",
]);
const SUPERVISION_MODES = ["all", "outcomes", "off"] as const;
type BoolControl = { key: string };
const BOOLEAN_CONTROLS: Record<string, BoolControl[]> = {
  supervision: [
    { key: "auto_supervision_messages" },
    { key: "supervision_digest_enabled" },
  ],
  auto_compact: [{ key: "agy_idle_auto_compact" }],
  inbox_triage: [{ key: "owner_words_triage_enabled" }],
};

type NumberControl = { key: string; min: number; max: number; unit: "times" | "minutes" | "tokens" };
const NUMBER_CONTROLS: Record<string, NumberControl[]> = {
  auto_naming: [{ key: "agent_auto_naming_max", min: 1, max: 1000, unit: "times" }],
  auto_compact: [
    { key: "idle_auto_compact_minutes", min: 1, max: 1440, unit: "minutes" },
    { key: "idle_auto_compact_tokens", min: 10000, max: 10000000, unit: "tokens" },
  ],
};

// 记忆整理的模型调用尚未确认，不能借用共享的知识库用途。
const UNCONFIRMED_MODEL_CAPS = new Set(["memory_dreaming"]);

const CAPS: Cap[] = [
  { id: "inbox_triage", group: "inbox", purposes: ["inbox.triage", "inbox.judge"], switchKey: "inbox_triage_enabled", usageNote: true },
  { id: "inbox_twin", group: "inbox", purposes: ["inbox.agent"], switchKey: "inbox_agent_enabled", source: "inbox", usageNote: true },
  { id: "supervision", group: "supervision", purposes: ["assistant.supervise"], switchKey: "auto_supervision_mode", switchKind: "supervision" },
  { id: "agent_follow", group: "supervision", purposes: ["agent.triage"], switchKey: "agents_triage_enabled", source: "agent", usageNote: true },
  { id: "auto_naming", group: "supervision", purposes: ["agent.naming", "assistant.title"], switchKey: "agent_auto_naming" },
  { id: "auto_compact", group: "supervision", purposes: [], switchKey: "idle_auto_compact", usageNote: true },
  { id: "memory_dreaming", group: "memory", purposes: ["kb"], switchKey: "memory_dreaming", usageNote: true },
  { id: "kb_topics", group: "memory", purposes: ["kb.topics", "kb"], switchKey: "kb_topics" },
  { id: "weekly_review", group: "review", purposes: [], source: "weekly_review", usageNote: true },
  { id: "project_review", group: "review", purposes: [], switchKey: "project_review_enabled", source: "manager_readonly", usageNote: true },
  { id: "fleet_autonomy", group: "other", purposes: [], switchKey: "internal_fleet_autonomy", source: "manager_owner", usageNote: true },
  { id: "timeline_highlights", group: "other", purposes: ["timeline.importance", "inbox.triage"], switchKey: "timeline_highlights" },
  { id: "translate", group: "other", purposes: ["translate"], switchKey: "inbox_translate_enabled" },
  { id: "meeting_minutes", group: "other", purposes: ["meeting.minutes", "meeting.room"], noMaster: true, usageNote: true },
  { id: "schedules", group: "review", purposes: ["task"], switchKey: "schedules_paused", invert: true, usageNote: true },
];

type UsageLike = {
  calls?: number;
  call_count?: number;
  requests?: number;
  input_tokens?: number;
  inputTokens?: number;
  output_tokens?: number;
  outputTokens?: number;
};

function num(v: unknown): number {
  return typeof v === "number" && Number.isFinite(v) ? v : 0;
}

function usageCalls(u?: UsageLike | null): number {
  if (!u) return 0;
  return num(u.calls ?? u.call_count ?? u.requests);
}

function usageTokens(u?: UsageLike | null): number {
  if (!u) return 0;
  return num(u.input_tokens ?? u.inputTokens) + num(u.output_tokens ?? u.outputTokens);
}

function fmt(n: number): string {
  if (n >= 10000) return t("background-ai.number_wan", { value: (n / 10000).toFixed(1) });
  return String(n);
}

function supervisionModeOf(profile: AssistantProfile): string {
  if (typeof profile.auto_supervision_mode === "string") return profile.auto_supervision_mode;
  if (typeof profile.auto_supervision_messages === "boolean") return profile.auto_supervision_messages ? "all" : "off";
  return "";
}

function capEnabled(cap: Cap, profile: AssistantProfile): boolean {
  if (!cap.switchKey || EXTERNAL_SWITCH_KEYS.has(cap.switchKey)) return false;
  if (cap.switchKind === "supervision") {
    const mode = supervisionModeOf(profile);
    return mode === "all" || mode === "outcomes";
  }
  if (cap.switchKey === "kb_topics") return profile.kb_topics !== false;
  return profile[cap.switchKey] === true;
}

function writableModelPurpose(p: ModelPurpose): boolean {
  if ("disabled" in p && p.disabled === true) return false;
  return supportsField(p, "provider") || supportsField(p, "model");
}

function encodeModelValue(provider: string, model: string): string {
  return JSON.stringify([provider, model]);
}

function PurposeModelSelect({ p, providers, disabled, ariaLabel, onPick }: {
  p: ModelPurpose;
  providers: ModelProvider[];
  disabled: boolean;
  ariaLabel: string;
  onPick: (pick: { provider: string; model: string } | null) => void;
}) {
  const options: { value: string; label: string }[] = [];
  const seen = new Set<string>();
  for (const provider of providersFor(p, providers)) {
    const models = provider.models?.length
      ? provider.models
      : provider.model ? [{ id: provider.model, name: provider.model }] : [];
    for (const model of models) {
      const value = encodeModelValue(provider.id, model.id);
      if (seen.has(value)) continue;
      seen.add(value);
      options.push({ value, label: (provider.name || provider.id) + " / " + (model.name || model.id) });
    }
  }

  const provider = p.override?.provider ?? "";
  const model = p.override?.model ?? "";
  const value = provider || model ? encodeModelValue(provider, model) : "";
  if (value && !seen.has(value)) {
    const providerName = providers.find((item) => item.id === provider)?.name || provider || t("background-ai.provider_unspecified");
    options.unshift({ value, label: t("background-ai.model_current", { provider: providerName, model: model || t("background-ai.model_default") }) });
  }
  const inherited = modelSummary(p, providers);
  const noRevision = !Number.isFinite(p.revision);

  return (
    <select
      aria-label={ariaLabel}
      value={value}
      disabled={disabled || noRevision}
      title={noRevision ? t("background-ai.model_revision_readonly") : undefined}
      className="h-9 max-w-full min-w-0 flex-1 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50 sm:w-60 sm:flex-none"
      onChange={(event) => {
        const raw = event.target.value;
        if (!raw) {
          onPick(null);
          return;
        }
        const [nextProvider, nextModel] = JSON.parse(raw) as [string, string];
        onPick({ provider: nextProvider, model: nextModel });
      }}
    >
      <option value="">{inherited
        ? t("background-ai.model_follow_inherited", { model: inherited })
        : t("background-ai.model_follow_default")}</option>
      {options.map((option) => <option key={option.value} value={option.value}>{option.label}</option>)}
    </select>
  );
}

function NumberSetting({ label, value, min, max, unit, disabled, onCommit }: {
  label: string;
  value: number;
  min: number;
  max: number;
  unit: string;
  disabled: boolean;
  onCommit: (next: number) => Promise<boolean>;
}) {
  const [draft, setDraft] = useState(String(value));
  const [validation, setValidation] = useState("");
  useEffect(() => setDraft(String(value)), [value]);

  const commit = async () => {
    if (disabled) return;
    const next = Number(draft);
    if (draft.trim() === "" || !Number.isInteger(next) || next < min || next > max) {
      setValidation(t("background-ai.number_integer_range", { min, max }));
      setDraft(String(value));
      return;
    }
    setValidation("");
    if (next === value) {
      setDraft(String(value));
      return;
    }
    const saved = await onCommit(next);
    if (!saved) setDraft(String(value));
  };

  return (
    <span className="flex flex-col gap-1">
      <label className="flex items-center gap-2 text-submeta text-ink-3">
        <span>{label}</span>
        <input
          type="number"
          inputMode="numeric"
          min={min}
          max={max}
          step={1}
          value={draft}
          disabled={disabled}
          aria-label={label}
          aria-invalid={!!validation}
          onChange={(event) => { setDraft(event.target.value); setValidation(""); }}
          onBlur={() => void commit()}
          onKeyDown={(event) => {
            if (event.key === "Enter") event.currentTarget.blur();
            if (event.key === "Escape") { setDraft(String(value)); setValidation(""); event.currentTarget.blur(); }
          }}
          className="h-9 w-24 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50"
        />
        <span>{unit}</span>
      </label>
      {validation ? <span className="text-submeta text-red">{validation}</span> : null}
    </span>
  );
}

type LoadState = {
  loading: boolean;
  error: string;
  profileLoaded: boolean;
  purposes: Map<string, ModelPurpose>;
  providers: ModelProvider[];
  profile: AssistantProfile;
};

export function BackgroundAiPage() {
  const manager = useShownManager();
  const [state, setState] = useState<LoadState>({ loading: true, error: "", profileLoaded: false, purposes: new Map(), providers: [], profile: {} });
  const [switchBusy, setSwitchBusy] = useState<Set<string>>(new Set());
  const [switchErrors, setSwitchErrors] = useState<Record<string, string>>({});
  const [modelBusy, setModelBusy] = useState<Set<string>>(new Set());
  const [modelErrors, setModelErrors] = useState<Record<string, string>>({});
  const [modules, setModules] = useState<AssistantModulesView | null>(null);
  const [modulesLoading, setModulesLoading] = useState(true);
  const [moduleLoadError, setModuleLoadError] = useState("");
  const mounted = useRef(true);
  const managerRef = useRef(manager);
  managerRef.current = manager;
  const contextEpochRef = useRef(0);

  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);

  useEffect(() => {
    const ac = new AbortController();
    const epoch = ++contextEpochRef.current;
    const targetManager = manager;
    const startOwner = credentialOwner();
    const headers = targetManager ? { [MANAGER_HEADER]: targetManager } : undefined;
    let alive = true;
    let assistantJson = true;
    setState({ loading: true, error: "", profileLoaded: false, purposes: new Map(), providers: [], profile: {} });
    setSwitchBusy(new Set());
    setSwitchErrors({});
    (async () => {
      try {
        const [mc, as] = await Promise.all([
          api<{ purposes?: ModelPurpose[]; providers?: ModelProvider[]; data?: { purposes?: ModelPurpose[]; providers?: ModelProvider[] } }>("/model-config", {
            signal: ac.signal,
            headers,
            skipManagerSelection: true,
          }),
          api<AssistantProfile>("/assistant", {
            signal: ac.signal,
            headers,
            skipManagerSelection: true,
            onResponse: (resHeaders) => {
              const ct = resHeaders.get("Content-Type");
              if (ct) assistantJson = ct.toLowerCase().includes("json");
            },
          }),
        ]);
        const validProfile = assistantJson && Boolean(as) && typeof as === "object" && !Array.isArray(as) && typeof (as as { error?: unknown }).error !== "string";
        const list: ModelPurpose[] = mc.purposes ?? mc.data?.purposes ?? [];
        const providers: ModelProvider[] = mc.providers ?? mc.data?.providers ?? [];
        if (!alive || ac.signal.aborted || contextEpochRef.current !== epoch || managerRef.current !== targetManager || credentialOwner() !== startOwner) return;
        setState({
          loading: false,
          error: "",
          profileLoaded: validProfile,
          purposes: new Map(list.map((p) => [p.id, p])),
          providers,
          profile: validProfile ? as : {},
        });
      } catch (err) {
        if (!alive || ac.signal.aborted || contextEpochRef.current !== epoch || managerRef.current !== targetManager || credentialOwner() !== startOwner) return;
        setState((s) => ({ ...s, loading: false, profileLoaded: false, error: errorText(err) || t("background-ai.error_load_failed") }));
      }
    })();
    return () => { alive = false; ac.abort(); };
  }, [manager]);

  useEffect(() => {
    const ac = new AbortController();
    let alive = true;
    if (!manager) {
      setModules(null);
      setModulesLoading(false);
      setModuleLoadError("");
      return () => { alive = false; ac.abort(); };
    }
    setModules(null);
    setModulesLoading(true);
    setModuleLoadError("");
    getAssistantModules(manager, { signal: ac.signal, dedupe: false })
      .then((view) => { if (alive) setModules(view); })
      .catch((err) => {
        if (!alive || ac.signal.aborted) return;
        if (!isAssistantModulesUnsupported(err)) setModuleLoadError(errorText(err) || t("background-ai.error_read_failed"));
      })
      .finally(() => { if (alive) setModulesLoading(false); });
    return () => { alive = false; ac.abort(); };
  }, [manager]);

  const totalCalls7d = useMemo(() => {
    const seen = new Set<string>();
    let total = 0;
    for (const [id, p] of state.purposes) {
      if (seen.has(id)) continue;
      seen.add(id);
      total += usageCalls(p.usage);
    }
    return total;
  }, [state.purposes]);

  const enabledCount = CAPS.filter((cap) => capEnabled(cap, state.profile)).length;

  const setBusy = (setter: Dispatch<SetStateAction<Set<string>>>, id: string, busy: boolean) => {
    setter((previous) => {
      const next = new Set(previous);
      if (busy) next.add(id);
      else next.delete(id);
      return next;
    });
  };

  const saveSetting = async (cap: Cap, key: string | undefined, next: boolean | string | number): Promise<boolean> => {
    if (!key || !PROFILE_SWITCH_KEYS.has(key) || !state.profileLoaded || switchBusy.has(cap.id)) return false;
    const startEpoch = contextEpochRef.current;
    const targetManager = manager;
    const startOwner = credentialOwner();
    const isCurrentContext = () => mounted.current && contextEpochRef.current === startEpoch && managerRef.current === targetManager && credentialOwner() === startOwner;
    const headers = targetManager ? { [MANAGER_HEADER]: targetManager } : undefined;
    const legacySupervision = key === "auto_supervision_mode" && typeof state.profile.auto_supervision_mode !== "string";
    const expectedValue = legacySupervision ? next !== "off" : cap.invert && key === "schedules_paused" ? !next : next;
    const targetKey = legacySupervision ? "auto_supervision_messages" : key;
    const isValidAck = (candidate: unknown, isJson: boolean): candidate is AssistantWriteResult =>
      isJson && Boolean(candidate) && typeof candidate === "object" && !Array.isArray(candidate)
      && typeof (candidate as { error?: unknown }).error !== "string"
      && typeof (candidate as AssistantWriteResult)[targetKey] === typeof expectedValue;
    const body = cap.invert && key === "schedules_paused"
      ? { schedules_paused: !next }
      : key === "timeline_highlights"
        ? { timeline_highlights: next, expected_timeline_highlights: state.profile.timeline_highlights === true }
        : legacySupervision
          ? { auto_supervision_messages: next !== "off" }
          : { [key]: next };

    setBusy(setSwitchBusy, cap.id, true);
    setSwitchErrors((errors) => ({ ...errors, [cap.id]: "" }));
    try {
      let responseIsJson = true;
      const result = await api<AssistantWriteResult>("/assistant", {
        method: "PUT",
        json: body,
        headers,
        skipManagerSelection: true,
        isAuthContextCurrent: isCurrentContext,
        onResponse: (resHeaders) => {
          const ct = resHeaders.get("Content-Type");
          if (ct) responseIsJson = ct.toLowerCase().includes("json");
        },
      });
      if (!responseIsJson || !result || typeof result !== "object" || Array.isArray(result) || typeof (result as { error?: unknown }).error === "string") {
        throw new Error(t("background-ai.error_save_failed"));
      }
      let saved: AssistantWriteResult;
      if (isValidAck(result, responseIsJson)) {
        saved = result;
      } else {
        let rereadJson = true;
        const fresh = await api<AssistantWriteResult>("/assistant", {
          dedupe: false,
          headers,
          skipManagerSelection: true,
          isAuthContextCurrent: isCurrentContext,
          onResponse: (resHeaders) => {
            const ct = resHeaders.get("Content-Type");
            if (ct) rereadJson = ct.toLowerCase().includes("json");
          },
        });
        if (!isValidAck(fresh, rereadJson)) {
          throw new Error(t("background-ai.error_save_failed"));
        }
        saved = fresh;
      }
      if (!isCurrentContext()) return false;
      // patchAssistant 只合并本地快照；真实持久化由上面的 PUT 完成。
      patchAssistant(saved);
      setState((current) => ({ ...current, profile: { ...current.profile, ...saved } }));
      return true;
    } catch (err) {
      if (isCurrentContext()) setSwitchErrors((errors) => ({ ...errors, [cap.id]: errorText(err) || t("background-ai.error_save_failed") }));
      return false;
    } finally {
      if (isCurrentContext()) setBusy(setSwitchBusy, cap.id, false);
    }
  };

  const saveRecording = async (on: boolean) => {
    const cardId = "meeting_minutes";
    if (!modules || switchBusy.has(cardId)) return;
    setBusy(setSwitchBusy, cardId, true);
    setSwitchErrors((errors) => ({ ...errors, [cardId]: "" }));
    try {
      const view = await setAssistantModuleState(manager, "recording", on ? "enabled" : "disabled");
      if (mounted.current) setModules(view);
    } catch (err) {
      if (mounted.current) setSwitchErrors((errors) => ({ ...errors, [cardId]: errorText(err) || t("background-ai.error_save_failed") }));
    } finally {
      if (mounted.current) setBusy(setSwitchBusy, cardId, false);
    }
  };

  const saveModel = async (p: ModelPurpose, pick: { provider: string; model: string } | null) => {
    if (modelBusy.has(p.id) || !Number.isFinite(p.revision)) return;
    setBusy(setModelBusy, p.id, true);
    setModelErrors((errors) => ({ ...errors, [p.id]: "" }));
    try {
      const draft = draftFor(p);
      const patch = pick
        ? modelPatch(p, {
            ...draft,
            provider: pick.provider,
            model: pick.model,
            effort: pick.provider === draft.provider ? draft.effort : "",
            orchestrator: pick.provider === draft.provider ? draft.orchestrator : undefined,
          })
        : resetPatch(p, draft.runtime, draft.config_dir);
      const result = await saveModelPurpose(p, patch);
      if (mounted.current) {
        setState((current) => {
          const purposes = new Map(current.purposes);
          purposes.set(result.purpose.id, result.purpose);
          return { ...current, purposes, providers: result.providers ?? current.providers };
        });
      }
    } catch (err) {
      if (mounted.current) setModelErrors((errors) => ({ ...errors, [p.id]: errorText(err) || t("background-ai.error_save_failed") }));
    } finally {
      if (mounted.current) setBusy(setModelBusy, p.id, false);
    }
  };

  return (
    <div className="text-ink">
      <p className="text-meta text-ink-3">{t("background-ai.intro")}</p>
      <div className="mt-5 flex flex-wrap items-center gap-3 rounded-card border border-line bg-surface px-4 py-3 text-meta text-ink-2">
          <span>{tRich("background-ai.stats_enabled", { count: <b className="text-ink">{enabledCount}</b> })}</span>
          <span className="text-line-strong">|</span>
          <span>{tRich("background-ai.stats_calls_7d", { calls: <b className="text-ink">{fmt(totalCalls7d)}</b> })}</span>
          <span className="ml-auto text-submeta text-ink-3">{t("background-ai.usage_attribution_note")}</span>
        </div>

        {state.loading ? <div className="mt-8 text-center text-meta text-ink-3">{t("background-ai.loading_model_state")}</div> : null}
        {state.error ? (
          <div className="mt-6 rounded-card border border-red/30 bg-red-tint px-4 py-3 text-meta text-red">
            {t("background-ai.load_error", { error: state.error })}
          </div>
        ) : null}

        {!state.loading && !state.error
          ? GROUPS.map((group) => {
              const caps = CAPS.filter((c) => c.group === group);
              if (!caps.length) return null;
              return (
                <section key={group} className="mt-7">
                  <div className="mb-2 px-0.5 text-label font-semibold tracking-wide text-ink-3">{t(`background-ai.group_${group}`)}</div>
                  <div className="overflow-hidden rounded-card border border-line bg-surface">
                    {caps.map((cap) => {
                      const purpose = cap.purposes.map((id) => state.purposes.get(id)).find(Boolean);
                      const model = cap.id === "memory_dreaming"
                        ? t("background-ai.model_unconfirmed")
                        : purpose?.effective?.model
                          ? purpose.effective.model.split("/").slice(-1)[0]
                          : cap.purposes.length ? t("background-ai.model_inherited_default") : t("background-ai.model_session_or_unattributed");
                      const unattributed = UNATTRIBUTED.has(cap.id);
                      const usageIds = USAGE_PURPOSES[cap.id] ?? cap.purposes;
                      const calls = usageIds.reduce((n, id) => n + usageCalls(state.purposes.get(id)?.usage), 0);
                      const tokens = usageIds.reduce((n, id) => n + usageTokens(state.purposes.get(id)?.usage), 0);
                      const raw = cap.switchKey ? state.profile[cap.switchKey] : undefined;
                      const externalManaged = !!cap.switchKey && EXTERNAL_SWITCH_KEYS.has(cap.switchKey);
                      const profileManaged = !!cap.switchKey && PROFILE_SWITCH_KEYS.has(cap.switchKey);
                      const supervisionMode = cap.switchKind === "supervision" ? supervisionModeOf(state.profile) : "";
                      const legacySupervision = cap.switchKey === "auto_supervision_mode" && typeof state.profile.auto_supervision_mode !== "string";
                      const known = !state.profileLoaded
                        ? false
                        : cap.switchKey === "kb_topics"
                          ? true
                          : cap.switchKind === "supervision"
                            ? SUPERVISION_MODES.includes(supervisionMode as (typeof SUPERVISION_MODES)[number])
                            : typeof raw === "boolean";
                      const on = cap.switchKind === "supervision"
                        ? supervisionMode === "all" || supervisionMode === "outcomes"
                        : cap.switchKey === "kb_topics" ? raw !== false
                        : cap.invert ? raw !== true : raw === true;
                      const targetIds = UNCONFIRMED_MODEL_CAPS.has(cap.id) ? [] : cap.purposes;
                      const modelPurposes = targetIds
                        .map((id) => state.purposes.get(id))
                        .filter((p): p is ModelPurpose => !!p && writableModelPurpose(p));
                      const saving = switchBusy.has(cap.id) || modelPurposes.some((p) => modelBusy.has(p.id));
                      const visibleModes = legacySupervision ? ["all", "off"] : SUPERVISION_MODES;
                      const extraSwitches = (BOOLEAN_CONTROLS[cap.id] ?? []).filter((field) => typeof state.profile[field.key] === "boolean");
                      const numberFields = (NUMBER_CONTROLS[cap.id] ?? []).flatMap((field) => {
                        const value = state.profile[field.key];
                        return typeof value === "number" && Number.isFinite(value) ? [{ ...field, value }] : [];
                      });
                      const showRecording = cap.id === "meeting_minutes";
                      const recordingPresent = showRecording && !!modules && [...modules.enabled, ...modules.disabled, ...modules.opt_in, ...modules.loaded].includes("recording");
                      const recordingOn = !!modules && isModuleSavedEnabled(modules, "recording");
                      const hasControls = externalManaged || profileManaged || extraSwitches.length > 0 || numberFields.length > 0 || modelPurposes.length > 0 || showRecording;
                      const capTitle = t(`background-ai.cap_${cap.id}_title`);
                      return (
                        <div key={cap.id} className="border-t border-line px-4 py-3.5 first:border-t-0">
                          <div className="flex items-start gap-4">
                            <div className="min-w-0 flex-1">
                              <div className="flex items-center gap-2">
                                <span className="text-card-title font-medium text-ink">{capTitle}</span>
                                <span className={
                                  "rounded-chip px-2 py-0.5 text-submeta " +
                                  (!cap.switchKey
                                    ? "bg-inset text-ink-3"
                                    : externalManaged
                                      ? "bg-inset text-ink-3"
                                      : known && on ? "bg-green-tint text-green" : known ? "bg-inset text-ink-3" : "bg-orange-tint text-orange")
                                }>
                                  {!cap.switchKey ? t("background-ai.badge_no_master") : externalManaged ? t("background-ai.badge_external") : known ? (on ? t("background-ai.badge_on") : t("background-ai.badge_off")) : NEW_GATE_KEYS.has(cap.switchKey ?? "") ? t("background-ai.badge_needs_hub_update") : t("background-ai.badge_pending")}
                                </span>
                                {cap.source ? <span className="text-submeta text-ink-3">{t(`background-ai.source_${cap.source}`)}</span> : null}
                              </div>
                              <div className="mt-0.5 text-meta text-ink-3">{t(`background-ai.cap_${cap.id}_desc`)}</div>
                              <div className="mt-1.5 flex flex-wrap gap-x-4 gap-y-1 text-submeta text-ink-3">
                                <span>{t("background-ai.model_label", { model })}</span>
                                <span>{t("background-ai.frequency_label", { frequency: t(`background-ai.cap_${cap.id}_frequency`) })}</span>
                                <span>
                                  {unattributed
                                    ? t("background-ai.usage_7d_unattributed")
                                    : calls
                                      ? t("background-ai.usage_7d_calls", { calls: fmt(calls) })
                                      : t("background-ai.usage_7d_none")}
                                  {!unattributed && tokens ? t("background-ai.usage_7d_tokens", { tokens: fmt(tokens) }) : ""}
                                </span>
                                {cap.usageNote ? <span>{t(`background-ai.cap_${cap.id}_usage_note`)}</span> : null}
                              </div>
                            </div>
                          </div>

                          {hasControls ? (
                            <div className="mt-2.5 flex flex-wrap items-center gap-x-5 gap-y-2">
                              {externalManaged ? <span className="text-submeta text-ink-3">{t("background-ai.external_managed")}</span> : null}
                              {profileManaged && !known ? <span className="text-submeta text-ink-3">{t("background-ai.no_editable_switch")}</span> : null}
                              {profileManaged && known && cap.switchKind === "supervision" ? (
                                <label className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>{t("background-ai.supervision_mode")}</span>
                                  <select
                                    aria-label={t("background-ai.supervision_mode_aria", { title: capTitle })}
                                    value={supervisionMode}
                                    disabled={saving}
                                    onChange={(event) => void saveSetting(cap, cap.switchKey, event.target.value)}
                                    className="h-9 rounded-control border border-line bg-inset px-2 text-meta text-ink outline-none disabled:opacity-50"
                                  >
                                    {visibleModes.map((mode) => <option key={mode} value={mode}>{t(`background-ai.supervision_mode_${mode}`)}</option>)}
                                  </select>
                                </label>
                              ) : null}
                              {profileManaged && known && cap.switchKind !== "supervision" ? (
                                <div className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>{t("background-ai.enable")}</span>
                                  <Switch
                                    on={on}
                                    disabled={saving}
                                    label={t("background-ai.cap_switch_aria", { title: capTitle })}
                                    onChange={(next) => void saveSetting(cap, cap.switchKey, next)}
                                  />
                                </div>
                              ) : null}

                              {extraSwitches.map((field) => (
                                <div key={field.key} className="flex items-center gap-2 text-submeta text-ink-3">
                                  <span>{t(`background-ai.bool_${field.key}_label`)}</span>
                                  <Switch
                                    on={state.profile[field.key] === true}
                                    disabled={saving}
                                    label={t(`background-ai.bool_${field.key}_label`)}
                                    onChange={(next) => void saveSetting(cap, field.key, next)}
                                  />
                                </div>
                              ))}
                              {numberFields.map((field) => (
                                <NumberSetting
                                  key={field.key}
                                  label={t(`background-ai.number_${field.key}_label`)}
                                  value={field.value}
                                  min={field.min}
                                  max={field.max}
                                  unit={t(`background-ai.unit_${field.unit}`)}
                                  disabled={saving}
                                  onCommit={(next) => saveSetting(cap, field.key, next)}
                                />
                              ))}
                              {showRecording ? (
                                modulesLoading ? <span className="text-submeta text-ink-3">{t("background-ai.recording_loading")}</span>
                                  : recordingPresent ? (
                                    <div className="flex items-center gap-2 text-submeta text-ink-3">
                                      <span>{t("background-ai.recording_module")}</span>
                                      <Switch on={recordingOn} disabled={saving} label={t("background-ai.recording_module")} onChange={(next) => void saveRecording(next)} />
                                    </div>
                                  ) : moduleLoadError ? <span className="text-submeta text-ink-3">{t("background-ai.recording_status_unknown")}</span>
                                    : <span className="text-submeta text-ink-3">{t("background-ai.recording_external_managed")}</span>
                              ) : null}

                              {modelPurposes.map((p) => (
                                <label key={p.id} className="flex min-w-0 flex-1 items-center gap-2 text-submeta text-ink-3 sm:flex-none">
                                  <span className="shrink-0">{modelPurposes.length > 1 ? p.name || p.id : t("background-ai.model_single")}</span>
                                  <PurposeModelSelect
                                    p={p}
                                    providers={state.providers}
                                    disabled={saving}
                                    ariaLabel={t("background-ai.cap_model_aria", { title: capTitle })}
                                    onPick={(pick) => void saveModel(p, pick)}
                                  />
                                </label>
                              ))}
                              {saving ? <span className="text-submeta text-ink-3">{t("background-ai.saving")}</span> : null}
                            </div>
                          ) : null}

                          {switchErrors[cap.id] ? (
                            <p className="mt-2 text-submeta text-red">{t("background-ai.settings_save_failed", { error: switchErrors[cap.id] })}</p>
                          ) : null}
                          {showRecording && moduleLoadError ? (
                            <p className="mt-2 text-submeta text-red">{t("background-ai.recording_load_failed", { error: moduleLoadError })}</p>
                          ) : null}
                          {modelPurposes.map((p) => modelErrors[p.id] ? (
                            <p key={p.id} className="mt-2 text-submeta text-red">{t("background-ai.model_save_failed", { name: p.name || p.id, error: modelErrors[p.id] })}</p>
                          ) : null)}
                        </div>
                      );
                    })}
                  </div>
                </section>
              );
            })
          : null}

        <p className="mt-6 text-submeta text-ink-3">
          {t("background-ai.usage_footer")}
        </p>
    </div>
  );
}
