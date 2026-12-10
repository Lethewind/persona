// The model panel of a Persona chat (#5033, docs/web/web.md "Model pill and model panel"), loaded on its pill's first tap
// (ModelPill.tsx AssistantModelPill). Opens by launcher in a 3-column layout, with model-first and advanced Engine × Channel views available.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { agentName, providerAgent, sessionAgent } from "../../lib/agent-kind";
import { api, ApiError, errorText, sessionPath } from "../../lib/api";
import { queryAGYQuota } from "../../lib/manual-quota";
import { assistantModelHost, assistantPickKey, assistantSetup, ASSISTANT_START_SERVICE_TIER_FEATURE, canonicalLauncher, findAssistantLauncher, isExternalAssistantLauncher, type AssistantChat, type AssistantSetup } from "../../lib/assistant-models";
import { assistantPanel, assistantPickOf } from "../../lib/assistant-panel";
import { routeSupervisionPolicy } from "../../lib/launcher-supervision";
import { pickExecutionRoute, pickEffort, pickLauncher, pickModel, pickServiceTier, pickStartMachine } from "../../lib/assistant-chat";
import { conversationModelBody, conversationModelPath, dropConversationPick } from "../../lib/assistant-pick";
import { chosenManager, useChosenManager } from "../../lib/manager-choice";
import type { PanelConfig, PanelOverride } from "../../lib/model-panel";
import { resolveAgyEffortVariant } from "../../lib/model-variant-groups";
import { usePanelQuotas } from "../../lib/panel-quotas";
import { TYPED_MODELS_FEATURE } from "../../lib/model-id";
import { providerTitle } from "../../lib/provider-names";
import { executionMachineId } from "../../lib/mesh";
import type { LauncherQuotaAnswer } from "../../lib/quota";
import { speedOptions, startSpeedTier } from "../../lib/session-speed";
import { speedStep } from "../../lib/session-panel";
import { assistantLaunchers, forgetModel, modelList, readModels, useModelLists, type AssistantLaunchers, type ModelList } from "../../lib/session-models";
import { getSession, hubHas, refreshAssistant, upsertSession, useStore } from "../../lib/store";
import type { Machine, ModelPick, Session } from "../../lib/types";
import { Button, Dialog, toast } from "../../ui/atoms";
import { ModelPanel, type ModelPanelProps } from "../../ui/model-panel/ModelPanel";
import { ASSISTANT_SEGMENTS_FEATURE, assistantEngineId, assistantSpecSwitchNeeded, conversationSwitchState, prepareConversationSwitch, submitConversationSwitch, type ConversationSwitchRequest, type ConversationSwitchState } from "../../lib/conversation-switch";
import { setServiceTier } from "./SessionDialogs";
import {
  channelLabel,
  executionProviderId,
  isExecutionProviderId,
  parseExecutionProviderId,
  pickOfSpec,
  passthroughModelProviders,
  refreshExecutionChannelModels,
  runtimeLabel,
  cleanSpec,
  conversationLastGood,
  recommendedPicks,
  restoreConversationLastGood,
  sameSpec,
  type ExecutionCatalog,
  type ExecutionSpec,
  type LastGoodSpec,
} from "../../lib/execution";
import { useExecutionCatalog, useVerdict } from "../execution/hooks";
import { specText, VerdictNote } from "../execution/VerdictNote";

export type AssistantModelNoticeTone = "info" | "ok" | "error";
export type AssistantModelNotice = (text: string, tone?: AssistantModelNoticeTone) => void;

/** PUT …/model {launcher, model?, effort?, machine_id}: kept for the conversation. Drawn at once; put back, with the hub's
 *  words (out of the computer's scope, gone, another engine than the chat runs, can't run assistant chats…), if it says
 *  no. */
async function keepPick(s: Session, pick: ModelPick, notify: AssistantModelNotice): Promise<boolean> {
  const before = s.model_pick;
  upsertSession({ ...s, model_pick: pick });
  try {
    await api(conversationModelPath(s), { method: "PUT", json: conversationModelBody(s, pick) });
    return true;
  } catch (e) {
    upsertSession({ ...(getSession(s.machine_id, s.session_id) ?? s), model_pick: before });
    notify(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

/** POST …/modes {effort} on an older hub (what the effort chip did): drawn at once, put back if it fails. */
async function setEffort(s: Session, effort: string, notify: AssistantModelNotice): Promise<boolean> {
  const before = s.effort;
  upsertSession({ ...s, effort });
  try {
    await api(`${sessionPath(s.machine_id, s.session_id)}/modes`, { method: "POST", json: { effort } });
    return true;
  } catch (e) {
    upsertSession({ ...(getSession(s.machine_id, s.session_id) ?? s), effort: before });
    notify(t("chat-sessiondialogs.change_failed", { error: errorText(e) }), "error");
    return false;
  }
}

export interface PickStripProps {
  chat: AssistantChat;
  setup: AssistantSetup;
  named: string;
  onBack?: () => void;
}

/** The strip on top: where the setup comes from and, for a pick, the way back. */
export function PickStrip({ chat, setup, named, onBack }: PickStripProps) {
  const text = !chat.session
    ? t("chat-modelpill.header_new", { setup: named })
    : setup.source === "pick"
      ? t(chat.kept ? "chat-modelpill.header_picked" : "chat-modelpill.header_picked_page", { setup: named })
      : setup.source === "default"
        ? t("chat-modelpill.header_default", { setup: named })
        : t("chat-modelpill.header_own", { setup: named });
  // the main chat and the new one go back to the default; another chat's pick is undone (it then keeps what it runs)
  const back = chat.session && !(chat.followsDefault ?? chat.isMain) ? t("chat-modelpill.undo_pick") : t("chat-modelpill.follow_default");
  return (
    <div data-pick-strip={setup.source} className="flex min-w-0 items-baseline gap-2 border-b border-line px-3.5 py-2 text-[12px] leading-[1.45] text-ink-2">
      <span className="min-w-0 flex-1 break-words">{text}</span>
      {setup.source === "pick" && onBack && (
        <button type="button" onClick={onBack} className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline">
          {back}
        </button>
      )}
    </div>
  );
}

export interface AssistantModelPanelProps {
  chat: AssistantChat;
  mid: string;
  anchor: HTMLElement;
  onClose: () => void;
  /** Controlled assistant launcher catalog (`null` when unloaded) skips `assistantLaunchers` lookup. */
  launchersInfo?: AssistantLaunchers | null;
  /** Controlled provider model-list reader skips `modelList` cache reads. */
  getModelList?: (provider: string) => ModelList;
  /** Controlled current setup skips `assistantSetup` (and its page-local pick reads). */
  setup?: AssistantSetup;
  /** Controlled hub capabilities skip `useStore` and `useChosenManager`. */
  canSwitch?: boolean;
  typed?: boolean;
  startServiceTier?: boolean;
  /** Controlled supervision requirement skips `conversationSwitchState` fetch. */
  supervisionRequired?: boolean;
  /** Custom switch-state loader replacing `conversationSwitchState` when `supervisionRequired` is omitted. */
  onLoadSwitchState?: (session: Pick<Session, "machine_id" | "session_id">) => Promise<ConversationSwitchState>;
  /** Controlled provider quotas skip `usePanelQuotas`. */
  quotas?: Readonly<Record<string, LauncherQuotaAnswer>>;
  /** Controlled latest-session reader skips `getSession` store lookup. */
  getLatestSession?: () => Session | undefined;
  /** Controlled persisted-pick writer replacing `PUT .../model` + `upsertSession`. */
  onKeepPick?: (session: Session, pick: ModelPick) => boolean | Promise<boolean>;
  /** Controlled pick reset replacing `dropConversationPick` and page-local pick reset. */
  onDropPick?: (session?: Session) => boolean | void | Promise<boolean | void>;
  /** Controlled page-local/draft pick writer replacing `pickLauncher` / `pickModel` / `pickEffort`. */
  onPickDraft?: (pick: ModelPick) => void;
  /** Controlled new-conversation service-tier writer replacing `pickServiceTier`. */
  onPickServiceTier?: (tier: string | undefined) => void;
  /** Controlled older-hub effort writer replacing `POST .../modes { effort }` + `upsertSession`. */
  onSetEffort?: (session: Session, effort: string) => boolean | Promise<boolean>;
  /** Controlled service-tier writer replacing `setServiceTier`. */
  onSetServiceTier?: (session: Session, tier: string) => boolean | Promise<boolean>;
  /** Controlled provider reload handler replacing `readModels`. */
  onReload?: (provider: string) => void;
  /** Controlled typed-model forget handler replacing `forgetModel`. */
  onForget?: (provider: string, model: string) => void;
  /** Controlled explicit conversation switch hooks replacing `prepareConversationSwitch`, `submitConversationSwitch`, and `refreshAssistant`. */
  onPrepareSwitch?: (session: Session, pick: ModelPick, targetMachineId?: string) => Promise<ConversationSwitchRequest>;
  onSubmitSwitch?: (session: Session, request: ConversationSwitchRequest) => Promise<void>;
  onRefreshAssistant?: () => void | Promise<unknown>;
  /** Controlled known computers list skips `useStore(s => s.machines)`. */
  machines?: readonly Machine[];
  /** Assistant's default computer id when starting a new conversation on another computer. */
  defaultMachineId?: string;
  /** Controlled target-computer writer for a new side conversation replacing `pickStartMachine`. */
  onPickMachine?: (machineId: string | undefined) => void;
  /** Controlled notification handler replacing global `toast`. */
  onNotice?: AssistantModelNotice;
  /** Controlled "Configure models" handler forwarded to `ModelPanel`. */
  onConfigure?: () => void;
  /** Controlled execution catalog (`null`: none, the launcher panel only) skips GET /execution/catalog. */
  execution?: ExecutionCatalog | null;
  /** Disables the target-computer picker for spaces bound to one machine. */
  fixedMachine?: boolean;
  /** Anchors catalog reads to the default manager rather than the chosen manager. */
  useDefaultManager?: boolean;
  /** Filters external adapters from offered launchers (Health space disallows external adapters). */
  excludeExternal?: boolean;
}

interface ResolvedCapabilitiesProps extends Omit<AssistantModelPanelProps, "canSwitch" | "typed" | "startServiceTier" | "machines"> {
  canSwitch: boolean;
  typed: boolean;
  startServiceTier: boolean;
  machines: readonly Machine[];
}

interface ResolvedCatalogProps extends ResolvedCapabilitiesProps {
  info: AssistantLaunchers | undefined;
  listOf: (provider: string) => ModelList;
  catalogVersion: number;
}

export function AssistantModelPanel(props: AssistantModelPanelProps) {
  if (props.canSwitch !== undefined && props.typed !== undefined && props.startServiceTier !== undefined) {
    return (
      <AssistantModelCatalog
        {...props}
        canSwitch={props.canSwitch}
        typed={props.typed}
        startServiceTier={props.startServiceTier}
        machines={props.machines ?? []}
      />
    );
  }
  return <DefaultCapabilitiesPanel {...props} />;
}

function DefaultCapabilitiesPanel(props: AssistantModelPanelProps) {
  const storeCanSwitch = useStore((s) => hubHas(s.features, ASSISTANT_SEGMENTS_FEATURE));
  const storeTyped = useStore((s) => hubHas(s.features, TYPED_MODELS_FEATURE));
  const storeStartServiceTier = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE));
  const storeMachines = useStore((s) => s.machines ?? []);
  const canSwitch = props.canSwitch ?? storeCanSwitch;
  const typed = props.typed ?? storeTyped;
  const machines = props.machines ?? storeMachines;
  if (props.startServiceTier !== undefined) {
    return <AssistantModelCatalog {...props} canSwitch={canSwitch} typed={typed} startServiceTier={props.startServiceTier} machines={machines} />;
  }
  return <DefaultStartServiceTierPanel {...props} canSwitch={canSwitch} typed={typed} machines={machines} hubStartServiceTier={storeStartServiceTier} />;
}

function DefaultStartServiceTierPanel({
  hubStartServiceTier,
  ...props
}: Omit<ResolvedCapabilitiesProps, "startServiceTier"> & { hubStartServiceTier: boolean }) {
  const chosen = useChosenManager();
  return <AssistantModelCatalog {...props} startServiceTier={hubStartServiceTier && (Boolean(props.useDefaultManager) || !chosen)} />;
}

function AssistantModelCatalog(props: ResolvedCapabilitiesProps) {
  if (props.launchersInfo !== undefined && props.getModelList !== undefined) {
    return <AssistantModelPanelView {...props} info={props.launchersInfo ?? undefined} listOf={props.getModelList} catalogVersion={0} />;
  }
  return <DefaultModelCatalogPanel {...props} />;
}

function engineDisplayName(raw: string, label?: string): string {
  const id = assistantEngineId(raw);
  const named = agentName(id, label);
  return named === id ? (runtimeLabel(id) || named) : named;
}

function DefaultModelCatalogPanel(props: ResolvedCapabilitiesProps) {
  const catalogVersion = useModelLists();
  const session = props.chat.session;
  const defaultManagerOnly = Boolean(props.useDefaultManager);
  const defaultListOf = useCallback((name: string) => {
    if (!name || isExecutionProviderId(name)) return {};
    const host = assistantModelHost(session, name);
    if (defaultManagerOnly) return modelList(props.mid, name, "assistant", host, true);
    return host ? modelList(props.mid, name, "assistant", host) : modelList(props.mid, name, "assistant");
  }, [props.mid, session, defaultManagerOnly]);
  const rawInfo = props.launchersInfo !== undefined
    ? (props.launchersInfo ?? undefined)
    : (defaultManagerOnly ? assistantLaunchers(props.mid, true).info : assistantLaunchers(props.mid).info);
  const info = rawInfo && props.excludeExternal
    ? { ...rawInfo, launchers: rawInfo.launchers.filter((l) => !isExternalAssistantLauncher(l.name, l.source)) }
    : rawInfo;
  const listOf = props.getModelList ?? defaultListOf;
  return <AssistantModelPanelView {...props} info={info} listOf={listOf} catalogVersion={catalogVersion} />;
}

function DefaultQuotasModelPanel({
  mid,
  launchers,
  ...panelProps
}: ModelPanelProps & { mid: string; launchers?: AssistantLaunchers["launchers"] }) {
  const quotas = usePanelQuotas(mid, panelProps.providers, launchers);
  return <ModelPanel {...panelProps} quotas={quotas} />;
}

function AssistantModelPanelView({
  chat,
  mid,
  anchor,
  onClose,
  info,
  listOf,
  catalogVersion,
  setup: controlledSetup,
  canSwitch,
  typed,
  startServiceTier,
  supervisionRequired: controlledSupervision,
  onLoadSwitchState,
  quotas: controlledQuotas,
  getLatestSession,
  onKeepPick,
  onDropPick,
  onPickDraft,
  onPickServiceTier,
  onSetEffort,
  onSetServiceTier,
  onReload: controlledReload,
  onForget: controlledForget,
  onPrepareSwitch,
  onSubmitSwitch,
  onRefreshAssistant,
  onNotice,
  onConfigure,
  execution,
  launchersInfo,
  machines,
  defaultMachineId,
  onPickMachine,
  fixedMachine = false,
  useDefaultManager = false,
}: ResolvedCatalogProps) {
  // the four dimensions' catalog: read with the panel unless the caller controls the launcher catalog (or gives one)
  const exec = useExecutionCatalog(mid, launchersInfo === undefined, execution, "assistant");
  const runningMachineId = chat.session ? executionMachineId(chat.session) : mid;
  const [switchPick, setSwitchPick] = useState<ModelPick | null>(null);
  const [switchLabel, setSwitchLabel] = useState("");
  const [targetMachineId, setTargetMachineId] = useState<string>(() => runningMachineId);
  const [switchError, setSwitchError] = useState("");
  const [switching, setSwitching] = useState(false);
  const [switchUncertain, setSwitchUncertain] = useState(false);
  const [restoring, setRestoring] = useState(false);
  const [lastGood, setLastGood] = useState<LastGoodSpec | null>(null);
  const [inspected, setInspected] = useState<{ config: PanelConfig | null; view: "models" | "routes" }>({ config: null, view: "routes" });
  const switchFlight = useRef(false);
  const switchRequest = useRef<ConversationSwitchRequest | null>(null);
  const setup = controlledSetup ?? assistantSetup(chat, info);
  const engine = (chat.session ? sessionAgent(chat.session).agent : "") || "claude";
  const runs = assistantEngineId(engine);
  const [loadedSupervision, setLoadedSupervision] = useState(false);
  const roleMachine = chat.session?.machine_id;
  const roleSession = chat.session?.session_id;
  const loadSwitchStateRef = useRef(onLoadSwitchState);
  loadSwitchStateRef.current = onLoadSwitchState;
  useEffect(() => {
    if (controlledSupervision !== undefined) return;
    if (!canSwitch || !roleMachine || !roleSession) {
      setLoadedSupervision(false);
      return;
    }
    let current = true;
    setLoadedSupervision(false);
    void (loadSwitchStateRef.current ?? conversationSwitchState)({ machine_id: roleMachine, session_id: roleSession }).then((snapshot) => {
      if (current) setLoadedSupervision(Boolean(snapshot.supervision_required));
    }).catch(() => {});
    return () => { current = false; };
  }, [controlledSupervision, canSwitch, roleMachine, roleSession]);
  const supervisionRequired = controlledSupervision ?? loadedSupervision;
  // a chat that runs keeps its engine; one whose agent isn't known is refused nothing on a guess, as on the hub
  const running = Boolean(chat.session?.agent);
  const tiers = chat.session?.service_tiers;
  const switchingMode = Boolean(canSwitch && chat.kept && chat.session);
  const eligibleMachines = useMemo(() => {
    const currentId = runningMachineId;
    const currentMachine = machines.find((m) => m.id === currentId) ?? machines.find((m) => m.id === chat.session?.machine_id);
    const manager = currentMachine?.manager ?? "";
    const filtered = machines.filter((m) => (m.manager ?? "") === manager);
    return filtered.length > 0 ? filtered : machines;
  }, [machines, runningMachineId, chat.session?.machine_id]);
  const canChooseMachine = Boolean(switchingMode && chat.session && !chat.session.guest && eligibleMachines.length > 1);
  const canChooseStartMachine = Boolean(!chat.session && !chat.isMain && !fixedMachine && eligibleMachines.length > 1);
  const handlePickStartMachine = (nextId: string) => {
    const fallbackDefault = defaultMachineId || mid;
    const chosen = nextId === fallbackDefault ? undefined : nextId;
    if (onPickMachine) {
      onPickMachine(chosen);
      return;
    }
    pickStartMachine(chosen);
  };
  useEffect(() => {
    setTargetMachineId(runningMachineId);
  }, [runningMachineId, chat.session?.session_id]);
  const startingMode = !chat.session && startServiceTier;
  const { providers, state } = useMemo(
    () => {
      const projection = assistantPanel(setup, info, listOf, { typed, engine, running, switching: switchingMode, supervision: supervisionRequired, starting: startingMode, speeds: speedOptions({ service_tiers: tiers }), def: chat.def });
      const routeProviders = passthroughModelProviders(exec.catalog, mid);
      projection.providers = projection.providers.filter((p) => !routeProviders.some((route) => route.id === p.id));
      projection.providers.push(...routeProviders.map((p) => {
        const routeEngine = assistantEngineId(p.engine);
        return {
          ...p,
          // A supervised conversation may only move to a route that attests the supervision policy. The hub runs a
          // passthrough route on its (runtime, channel) launcher alias; the node attests supervision for such an alias
          // only when its runtime's agent is claude or codex (`routeSupervisionPolicy`), the same rule the launcher
          // picker uses. So a claude/codex route is allowed; any other one, and the route the conversation already runs
          // on if it is one of those (a leader started there keeps it, as assistant-panel.ts keeps its own launcher), is
          // refused with the reason rather than blanket-refused as before. The hub re-attests at the switch.
          ...((supervisionRequired && !routeSupervisionPolicy(p.runtime) && p.id !== setup.provider) ? { unavailable: t("chat-modelpanel.supervision_unavailable") }
            : running && !switchingMode && routeEngine !== runs && p.id !== setup.provider
              ? { unavailable: t("chat-modelpanel.other_engine", { from: engineDisplayName(runs, chat.session?.agent_label), to: engineDisplayName(routeEngine) }) }
              : {}),
        };
      }));
      if (isExecutionProviderId(setup.provider)) {
        const own = projection.providers.find((p) => p.id === setup.provider);
        if (own && !own.unavailable) projection.state.recommended = [setup.provider];
      }
      return projection;
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `catalogVersion` stands for what was read from the default cache
    [setup.provider, setup.runtime, setup.channel, setup.model, setup.effort, setup.speed, info, listOf, typed, engine, runs, chat.session?.agent_label, chat.def, running, tiers, switchingMode, startingMode, supervisionRequired, catalogVersion, exec.catalog, mid],
  );
  const latest = () => (getLatestSession ? getLatestSession() : chat.session ? (getSession(chat.session.machine_id, chat.session.session_id) ?? chat.session) : undefined);
  const key = assistantPickKey(chat);
  const notify: AssistantModelNotice = (text, tone) => {
    if (onNotice) onNotice(text, tone);
    else toast(text, tone);
  };

  // the page's own pick (an older hub, the new-conversation page): launcher, then its model, then the effort
  const keepHere = (pick: ModelPick) => {
    if (onPickDraft) {
      onPickDraft(pick);
      return;
    }
    pickLauncher(key, pick.launcher);
    pickExecutionRoute(key, pick);
    pickModel(key, pick.model);
    if (!chat.session) pickEffort(key, pick.effort);
  };
  const setDraftServiceTier = onPickServiceTier ?? pickServiceTier;
  const apply = async (pick: ModelPick, providerId?: string): Promise<boolean> => {
    const s = latest();
    const provider =
      (providerId ? providers.find((p) => p.id === providerId) : undefined) ??
      (pick.launcher ? providers.find((p) => p.id === pick.launcher) : undefined) ??
      (pick.channel && pick.runtime
        ? providers.find(
            (p) =>
              p.id === executionProviderId(pick.channel!, pick.runtime!) ||
              (p.channel === pick.channel && assistantEngineId(p.runtime || p.engine) === assistantEngineId(pick.runtime)),
          )
        : undefined);
    if (provider?.unavailable) {
      notify(provider.unavailable, "error");
      return false;
    }
    const candidateLauncher = pick.launcher || (providerId && !isExecutionProviderId(providerId) ? providerId : "");
    const target = candidateLauncher ? findAssistantLauncher(info, candidateLauncher) : undefined;
    const targetEngine =
      provider?.engine ??
      (target ? providerAgent(target.agent_type || target.agent || "claude", target.name) : undefined) ??
      pick.runtime ??
      "";
    if (s && running && !switchingMode && targetEngine && assistantEngineId(targetEngine) !== runs) {
      notify(
        t("chat-modelpanel.other_engine", {
          from: engineDisplayName(runs, s.agent_label),
          to: engineDisplayName(targetEngine),
        }),
        "error",
      );
      return false;
    }
    if (s && chat.kept && canSwitch && assistantSpecSwitchNeeded(s, pick, target, targetEngine)) {
      const switchTarget: ModelPick = !pick.launcher && target ? { ...pick, launcher: target.name } : pick;
      const destination =
        provider?.name ||
        (target ? providerTitle(target) : "") ||
        (pick.channel
          ? [channelLabel(exec.catalog, pick.channel), runtimeLabel(pick.runtime)].filter(Boolean).join(" · ")
          : runtimeLabel(pick.runtime)) ||
        switchTarget.launcher;
      setSwitchPick(switchTarget);
      setSwitchLabel(destination);
      setTargetMachineId(executionMachineId(s));
      switchRequest.current = null;
      setSwitchError("");
      setSwitchUncertain(false);
      return false; // Confirmation, not a model pick, owns the explicit operation.
    }
    if (s && chat.kept) return onKeepPick ? Boolean(await onKeepPick(s, pick)) : keepPick(s, pick, notify);
    keepHere(pick);
    // an older hub keeps the effort on the session (what the effort chip did)
    if (s && pick.effort && pick.effort !== s.effort) return onSetEffort ? Boolean(await onSetEffort(s, pick.effort)) : setEffort(s, pick.effort, notify);
    return true;
  };
  const pickForConfig = (config: PanelConfig, current: PanelConfig | null) => {
    const route = parseExecutionProviderId(config.provider);
    const runtime = config.runtime ?? route?.runtime;
    const channel = config.channel ?? route?.channel;
    if (runtime || channel) return pickOfSpec({ runtime, channel, model: config.model === "default" ? undefined : config.model, effort: config.effort });
    return assistantPickOf(config, listOf(config.provider).list, current);
  };
  const onPick = async (config: PanelConfig) => {
    const list = isExecutionProviderId(config.provider) ? undefined : listOf(config.provider).list;
    // On a new draft, state.current is the displayed setup rather than a saved pick: picking it still pins every option.
    const pinMainDefault = chat.isMain && chat.kept && setup.source === "default";
    const pick = pickForConfig(config, chat.session && !pinMainDefault ? state.current : null);
    if (pick) {
      if (!(await apply(pick, config.provider))) return false;
    } else if (!chat.session || config.provider !== state.current?.provider || config.model !== state.current.model) {
      return false;
    }
    if (!chat.session) {
      const row = list?.models.find((m) => m.id === config.model);
      setDraftServiceTier(startServiceTier ? startSpeedTier(row, config.speed) : undefined);
    }
    return true;
  };
  const onApplyCurrent = async (patch: PanelOverride) => {
    const s = latest();
    const now = state.current;
    if (!now || (patch.effort === undefined && patch.speed === undefined)) return false;
    let effortApplied = false;
    const nowList = isExecutionProviderId(now.provider) ? undefined : listOf(now.provider).list;
    if (patch.speed !== undefined) {
      if (!s) {
        const row = nowList?.models.find((m) => m.id === now.model);
        const tier = startServiceTier ? startSpeedTier(row, patch.speed) : undefined;
        if (patch.speed !== "standard" && !tier) return false;
        if (tier) {
          // Pin every displayed start option: a cleared main must not revive its carried launcher, model or effort.
          const pick = pickForConfig({ ...now, effort: patch.effort ?? now.effort }, null);
          if (!pick) return false;
          keepHere(pick);
          effortApplied = patch.effort !== undefined;
        }
        setDraftServiceTier(tier);
      } else {
        const speed = speedStep(s, patch.speed, true);
        if (!(speed && "service_tier" in speed)) return false;
        const ok = onSetServiceTier ? Boolean(await onSetServiceTier(s, speed.service_tier)) : await setServiceTier(s, speed.service_tier);
        if (!ok) return false;
      }
    }
    if (patch.effort === undefined || effortApplied) return true;
    const nowProvider = providers.find((p) => p.id === now.provider);
    const resolvedVariant =
      nowProvider?.engine === "agy" ? resolveAgyEffortVariant(now.model, patch.effort) : undefined;
    const listedVariant = resolvedVariant && nowList?.models.some((m) => m.id.toLowerCase() === resolvedVariant.toLowerCase());
    const nextConfig: PanelConfig =
      listedVariant || (resolvedVariant && !nowList?.models.length)
        ? { ...now, model: resolvedVariant, effort: undefined }
        : { ...now, effort: patch.effort };
    const pick = pickForConfig(nextConfig, null);
    return pick ? apply(pick, now.provider) : false;
  };
  const back = () => {
    const s = latest();
    if (onDropPick) {
      try {
        void Promise.resolve(onDropPick(s)).catch(() => {});
      } catch {
        // Controlled callback owns its own failure handling.
      }
      return;
    }
    if (s && chat.kept) void dropConversationPick(s);
    else {
      pickLauncher(key, undefined);
      pickEffort(key, undefined);
      setDraftServiceTier(undefined);
    }
  };
  const reloadLegacy = controlledReload ?? ((provider: string) => {
    if (!provider || isExecutionProviderId(provider)) return;
    const host = assistantModelHost(chat.session, provider);
    void readModels(mid, provider, {
      purpose: "assistant",
      refresh: true,
      first: canonicalLauncher(provider) === canonicalLauncher(setup.provider),
      ...(useDefaultManager ? { defaultManagerOnly: true } : {}),
      ...(host ? { host } : {}),
    });
  });
  const onReload = (provider: string) => {
    const route = providers.find((p) => p.id === provider);
    if (route?.channel) void refreshExecutionChannelModels(route.channel).then(exec.reload).catch((e) => notify(errorText(e), "error"));
    else if (!isExecutionProviderId(provider)) reloadLegacy(provider);
  };
  const onForget = controlledForget ?? ((provider: string, model: string) => {
    if (!provider || isExecutionProviderId(provider)) return;
    const host = assistantModelHost(chat.session, provider);
    void (host ? forgetModel(mid, provider, model, "assistant", host) : forgetModel(mid, provider, model, "assistant"))
      .then((error) => error && notify(error, "error"));
  });
  const launcher = findAssistantLauncher(info, setup.provider);
  const activeProvider = providers.find((p) => p.id === (launcher?.name ?? setup.provider));
  const row = activeProvider?.models?.find((m) => m.id === state.current?.model);
  // following a default, a provider's Default row is named by the model it runs, as the pill names it; a pick of that row
  // keeps its name (it follows the launcher's default from then on)
  const rowName = row?.providerDefault && setup.source !== "pick" ? row.runs || row.name : row?.name;
  const named = [launcher ? providerTitle(launcher) : (activeProvider?.name ?? canonicalLauncher(setup.provider)), rowName].filter(Boolean).join(" · ");

  const confirmSwitch = async () => {
    const session = latest();
    if (!session || !switchPick || switchFlight.current) return;
    switchFlight.current = true;
    setSwitching(true);
    setSwitchError("");
    let submitted = false;
    try {
      const currentMachine = executionMachineId(session);
      const destinationMachine = targetMachineId && targetMachineId !== currentMachine ? targetMachineId : undefined;
      switchRequest.current ??= destinationMachine
        ? await (onPrepareSwitch ?? prepareConversationSwitch)(session, switchPick, destinationMachine)
        : await (onPrepareSwitch ?? prepareConversationSwitch)(session, switchPick);
      submitted = true;
      await (onSubmitSwitch ?? submitConversationSwitch)(session, switchRequest.current);
      setSwitchPick(null);
      setSwitchLabel("");
      setTargetMachineId(currentMachine);
      switchRequest.current = null;
      notify(t("chat-modelpanel.switch_requested"));
      try {
        void Promise.resolve((onRefreshAssistant ?? refreshAssistant)()).catch(() => {});
      } catch {
        // Switch already succeeded; refresh failure does not reopen confirmation.
      }
      onClose();
    } catch (error) {
      const uncertain = submitted && !(error instanceof ApiError && error.body.delivered === "none");
      setSwitchUncertain(uncertain);
      setSwitchError(uncertain ? t("chat-modelpanel.switch_unconfirmed", { error: errorText(error) }) : errorText(error));
    }
    finally { switchFlight.current = false; setSwitching(false); }
  };
  const cancelSwitch = () => {
    if (!switchFlight.current) {
      setSwitchPick(null);
      setSwitchLabel("");
      setTargetMachineId(runningMachineId);
      switchRequest.current = null;
    }
  };
  const startMachineSwitch = (nextMachineId: string) => {
    const s = latest();
    if (!s || !nextMachineId || nextMachineId === executionMachineId(s)) return;
    const rawModel = s.model_pick?.model || (state.current?.model && state.current.model !== "default" ? state.current.model : undefined);
    const rawEffort = s.model_pick?.effort || state.current?.effort;
    const isAgyTarget = s.agent === "agy" || s.model_pick?.runtime === "agy" || s.model_pick?.launcher === "agy" || launcher?.agent === "agy";
    const resolvedModel = isAgyTarget ? resolveAgyEffortVariant(rawModel, rawEffort) : undefined;
    const switchModel = resolvedModel ?? rawModel;
    const switchEffort = resolvedModel ? undefined : rawEffort;
    const pick: ModelPick = {
      launcher: s.model_pick?.launcher || launcher?.name || s.launcher || setup.provider || "claude",
      ...(s.model_pick?.runtime ? { runtime: s.model_pick.runtime } : {}),
      ...(s.model_pick?.channel ? { channel: s.model_pick.channel } : {}),
      ...(switchModel ? { model: switchModel } : {}),
      ...(switchEffort ? { effort: switchEffort } : {}),
    };
    setTargetMachineId(nextMachineId);
    setSwitchPick(pick);
    setSwitchLabel(named || pick.launcher);
    switchRequest.current = null;
    setSwitchError("");
    setSwitchUncertain(false);
  };
  const targetMachine = eligibleMachines.find((m) => m.id === targetMachineId);
  const targetMachineName = targetMachine?.name || targetMachineId;
  const crossMachineSwitch = Boolean(chat.session && targetMachineId && targetMachineId !== runningMachineId);
  const machineOptionLabel = (m: Machine) => {
    const label = m.name || m.id;
    if (chat.session && m.id === runningMachineId) return t("chat-modelpanel.switch_computer_current", { name: label });
    if (!m.online) return t("chat-modelpanel.switch_computer_offline", { name: label });
    return label;
  };

  const keptSession = chat.kept && chat.session ? chat.session : undefined;
  const skipUncontrolledFetch = launchersInfo !== undefined && execution === undefined;
  useEffect(() => {
    if (!keptSession || skipUncontrolledFetch) {
      setLastGood(null);
      return;
    }
    let live = true;
    conversationLastGood(keptSession)
      .then((g) => live && setLastGood(g))
      .catch(() => {});
    return () => {
      live = false;
    };
  }, [keptSession, skipUncontrolledFetch]);

  const restoreLastGood = async () => {
    if (!keptSession || restoring) return;
    setRestoring(true);
    try {
      const r = await restoreConversationLastGood(keptSession);
      if (!r) {
        setLastGood(null);
        notify(t("execution.restore_none"), "info");
        return;
      }
      if (r.model_pick) {
        const s = latest();
        if (s) upsertSession({ ...s, model_pick: r.model_pick });
      }
      notify(t("execution.restored"), "ok");
      onClose();
    } catch (e) {
      notify(t("execution.restore_failed", { error: errorText(e) }), "error");
    } finally {
      setRestoring(false);
    }
  };

  const activeLauncher = launcher?.name ?? setup.provider;
  const activeModel = state.current?.model ?? setup.model;
  const activeEffort = state.current?.effort ?? setup.effort;
  const activeRoute = chat.session?.model_pick;
  const matchesLastGood = Boolean(
    lastGood &&
    (!activeRoute?.runtime || lastGood.spec.runtime === activeRoute.runtime) &&
    (!activeRoute?.channel || lastGood.spec.channel === activeRoute.channel) &&
    (lastGood.spec.model || "") === (activeModel || "") &&
    (lastGood.spec.effort || "") === (activeEffort || ""),
  );
  const lastGoodText = useMemo(
    () => (lastGood ? specText(exec.catalog, { model: lastGood.spec.model, effort: lastGood.spec.effort }) : ""),
    [lastGood, exec.catalog],
  );
  const lastGoodBanner = keptSession && lastGood && (Boolean(keptSession.turn_error_code) || !matchesLastGood) ? (
    <div data-testid="panel-last-good" className="flex items-center gap-2 border-b border-line bg-inset/70 px-3.5 py-2 text-label leading-[1.4] text-ink-2">
      <span className="min-w-0 flex-1 truncate">{t("execution.last_good", { setup: lastGoodText || t("execution.model_default") })}</span>
      <button
        type="button"
        data-testid="panel-restore"
        disabled={restoring}
        onClick={() => void restoreLastGood()}
        className="shrink-0 font-medium whitespace-nowrap text-accent-ink hover:underline disabled:opacity-50"
      >
        {t("execution.restore")}
      </button>
    </div>
  ) : undefined;

  const picks = useMemo(
    () => recommendedPicks(exec.catalog),
    [exec.catalog],
  );
  const handleInspect = useCallback((config: PanelConfig | null, view: "models" | "routes") => {
    setInspected({ config, view });
  }, []);
  const inspectedProvider = inspected.config?.provider ?? "";
  const inspectedSpec = useMemo(() => {
    const config = inspected.config;
    if (!config) return null;
    const provider = providers.find((p) => p.id === config.provider);
    const saved = config.provider === activeLauncher ? chat.session?.model_pick : undefined;
    const runtime = config.runtime ?? saved?.runtime ?? provider?.runtime ?? provider?.engine;
    const channel = config.channel ?? saved?.channel ?? provider?.channel;
    if (!runtime && !channel) return null;
    return cleanSpec({ runtime, channel, model: config.model === "default" ? undefined : config.model, effort: config.effort });
  }, [inspected.config, providers, activeLauncher, chat.session?.model_pick]);
  const catalogVerdict = useMemo(() => {
    if (!exec.catalog?.verdicts || !inspectedSpec) return null;
    return exec.catalog.verdicts.find((c) => sameSpec(c.spec, inspectedSpec)) ?? null;
  }, [exec.catalog, inspectedSpec]);
  const shouldValidateLive = Boolean(exec.catalog && inspectedSpec && !catalogVerdict && inspected.view === "routes");
  const { verdict: liveVerdict } = useVerdict(shouldValidateLive ? inspectedSpec : null, mid, catalogVerdict, "assistant");
  const activeVerdict = catalogVerdict ?? liveVerdict;
  const inspectedSideProvider = providers.find((p) => p.id === inspectedProvider);
  const showVerdictNote = Boolean(
    activeVerdict &&
    activeVerdict.level !== "allowed" &&
    (!inspectedSideProvider?.unavailable || (activeVerdict.alternatives?.length ?? 0) > 0),
  );
  const handleAlternative = (alt: ExecutionSpec) => {
    const nextPick = pickOfSpec(alt);
    void apply(nextPick).then((ok) => {
      if (ok) onClose();
    });
  };
  const routeNote = showVerdictNote && activeVerdict ? (
    <VerdictNote verdict={activeVerdict} catalog={exec.catalog} busy={switching || restoring} onReplace={handleAlternative} />
  ) : undefined;

  const panelProps: ModelPanelProps = {
    anchor,
    held: Boolean(switchPick),
    onClose,
    providers,
    state,
    scope: "assistant",
    initialView: "routes",
    recommended: picks,
    onPick,
    onApplyCurrent,
    onReload,
    onCheckQuota: async (provider) => {
      const manager = chosenManager();
      await queryAGYQuota(mid, provider, manager ?? undefined);
      if (chosenManager() !== manager) throw new DOMException("Superseded", "AbortError");
      await readModels(mid, provider, { purpose: "assistant", again: true, host: assistantModelHost(chat.session, provider) });
    },
    onForget,
    onConfigure,
    onInspect: handleInspect,
    routeChannelLabel: (channel) => channelLabel(exec.catalog, channel),
    header: (
      <>
        <PickStrip chat={chat} setup={setup} named={named} onBack={back} />
        {canChooseMachine && chat.session && (
          <div data-testid="switch-computer-bar" className="flex items-center justify-between gap-2 border-b border-line px-3.5 py-1.5 text-xs text-ink-2">
            <label htmlFor="assistant-panel-computer" className="shrink-0">{t("chat-modelpanel.switch_computer")}</label>
            <select
              id="assistant-panel-computer"
              data-testid="panel-computer-select"
              value={runningMachineId}
              onChange={(e) => startMachineSwitch(e.target.value)}
              className="min-w-0 max-w-[65%] truncate rounded border border-line bg-surface px-2 py-0.5 text-xs text-ink"
            >
              {eligibleMachines.map((m) => (
                <option key={m.id} value={m.id} disabled={!m.online && m.id !== runningMachineId}>
                  {machineOptionLabel(m)}
                </option>
              ))}
            </select>
          </div>
        )}
        {canChooseStartMachine && (
          <div data-testid="start-computer-bar" className="flex items-center justify-between gap-2 border-b border-line px-3.5 py-1.5 text-xs text-ink-2">
            <label htmlFor="assistant-start-computer" className="shrink-0">{t("chat-modelpanel.switch_computer")}</label>
            <select
              id="assistant-start-computer"
              data-testid="panel-computer-select"
              value={mid}
              onChange={(e) => handlePickStartMachine(e.target.value)}
              className="min-w-0 max-w-[65%] truncate rounded border border-line bg-surface px-2 py-0.5 text-xs text-ink"
            >
              {eligibleMachines.map((m) => (
                <option key={m.id} value={m.id} disabled={!m.online && m.id !== mid}>
                  {machineOptionLabel(m)}
                </option>
              ))}
            </select>
          </div>
        )}
      </>
    ),
    banner: lastGoodBanner,
    routeNote,
  };

  const switchDisplayName = switchLabel || providers.find((p) => p.id === switchPick?.launcher)?.name || switchPick?.launcher || "";

  return ( <>
    {controlledQuotas !== undefined ? (
      <ModelPanel {...panelProps} quotas={controlledQuotas} />
    ) : (
      <DefaultQuotasModelPanel {...panelProps} mid={mid} launchers={info?.launchers} />
    )}
    <Dialog open={Boolean(switchPick)} title={t("chat-modelpanel.switch_title")} onClose={cancelSwitch}
      footer={<><Button disabled={switching} onClick={cancelSwitch}>{t(switchUncertain ? "common.close" : "common.cancel")}</Button><Button disabled={switching} busy={switching} onClick={() => void confirmSwitch()}>{t("chat-modelpanel.switch_confirm")}</Button></>}>
      <p>
        {crossMachineSwitch
          ? t("chat-modelpanel.switch_computer_explanation", { name: switchDisplayName, computer: targetMachineName })
          : t("chat-modelpanel.switch_explanation", { name: switchDisplayName })}
      </p>
      {canChooseMachine && (
        <div className="mt-3 flex items-center justify-between gap-2 text-sm">
          <label htmlFor="assistant-switch-computer" className="shrink-0 text-ink-2">{t("chat-modelpanel.switch_computer")}</label>
          <select
            id="assistant-switch-computer"
            data-testid="switch-computer-select"
            disabled={switching}
            value={targetMachineId}
            onChange={(e) => {
              setTargetMachineId(e.target.value);
              switchRequest.current = null;
              setSwitchError("");
              setSwitchUncertain(false);
            }}
            className="min-w-0 flex-1 rounded border border-line bg-surface px-2.5 py-1.5 text-sm text-ink"
          >
            {eligibleMachines.map((m) => (
              <option key={m.id} value={m.id} disabled={!m.online && m.id !== runningMachineId}>
                {machineOptionLabel(m)}
              </option>
            ))}
          </select>
        </div>
      )}
      {switchError && <p role="alert" className="text-red">{switchError}</p>}
    </Dialog>
  </> );
}
