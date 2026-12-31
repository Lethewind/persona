// New Agent's model choice (#5104, after Cindy's new-task composer, which the user asked this part of the web to match;
// docs/web/web.md "New Agent"): the chat's model pill at the right of the first message box's bottom row, opening the
// unified model panel (ui/model-panel) with the chosen computer's launchers as its providers. The user picks a model; the
// launcher and its engine come with it, and the engine's mark stays on the pill and on every row. A "Follow Model
// settings" row on top goes back to the default, the profile's presets are a group of their own, the thinking effort and
// Claude Code's ultracode switch are in the chosen model's flyout. The panel's data is lib/new-agent-panel.ts.
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { startCatalogHost, type PickerTier, type UnavailableLauncher } from "../lib/launcher-models";
import type { ModelBinding } from "../lib/model-config";
import type { PanelConfig } from "../lib/model-panel";
import type { ModelPickerIntent } from "../lib/model-switch";
import { t } from "../i18n";
import { usePanelQuotas } from "../lib/panel-quotas";
import { checkAGYQuota } from "../lib/manual-quota";
import { defaultManager } from "../lib/manager-choice";
import { getState } from "../lib/store";
import { isAgyAccount } from "../lib/agy-account-group";
import type { SpeedOption } from "../lib/session-speed";
import { lazyPage } from "../lib/lazy-page";
import { errorText } from "../lib/api";
import { recommendedPicks, refreshExecutionChannelModels } from "../lib/execution";
import { useExecutionCatalog } from "./execution/hooks";
import { formChoice, newAgentPanel, newAgentPill, type ModelChoice } from "../lib/new-agent-panel";
import { launcherBlock } from "../lib/launcher-health";
import { modelList, readModels, subscribeModelLists, useModelLists, type ModelList } from "../lib/session-models";
import { forgetModel } from "../lib/session-model-more";
import type { Launcher } from "../lib/types";
import { toast } from "../ui/atoms";
import { lazyOverlay } from "./LazyOverlay";

const ModelPanel = lazyOverlay(() => import("../ui/model-panel/ModelPanel").then((m) => m.ModelPanel));
const SpeedSwitch = lazyPage(() => import("../ui/model-panel/Columns").then((m) => m.SpeedSwitch));
import { ModelPill } from "./chat/ModelPill";

const NO_LIST: ModelList = {};

/** One launcher's list as read, drawn again only when that list changes (the pill and the form need one or two lists,
 *  not the panel's every one); "" for either: nothing. Here rather than in lib/session-models.ts, which the first
 *  screen loads: a list's entry is replaced on every change, so it is its own snapshot. */
export function useModelList(mid: string, launcher: string, host?: string): ModelList {
  const read = () => {
    if (!mid || !launcher) return NO_LIST;
    const e = modelList(mid, launcher, undefined, host);
    return e.list !== undefined || e.loading || e.error ? e : NO_LIST;
  };
  return useSyncExternalStore(subscribeModelLists, read, () => NO_LIST);
}

export interface NewAgentModelProps {
  intent?: ModelPickerIntent;
  exhaustedLauncher?: string;
  onManageAccounts?: () => void;
  mid: string;
  host?: string;
  startHost: string;
  launchers: Launcher[];
  /** This computer's launchers are read (the panel opens only then). */
  ready: boolean;
  /** They couldn't be read (#10952): the pill shows its failed state instead of the spinner, and a click reads again. */
  onRetry?: () => void;
  choice: ModelChoice;
  /** The launcher the start runs on: the one picked, else the one Model settings › New agent runs; "": none known. */
  runs: string;
  /** The launcher expected to run while `runs` is not known yet: its engine's mark on the pill. */
  expected?: string;
  /** Model settings › New agent as it applies now; null: not followed. */
  configured: ModelBinding | null;
  tiers: PickerTier[];
  /** Persona-managed providers left out on this computer, with why (#8109): listed off in the panel. */
  unavailable?: UnavailableLauncher[];
  /** The "Follow Model settings" row; absent without model settings to follow (an older hub). */
  follow?: { active: boolean; detail?: string; warning?: string; label: string };
  /** What the pill says while no launcher is known to run (the model settings run something else, or none is read). */
  fallback: string;
  /** A speed choice for the current Codex model for this start only. */
  speed?: { options: SpeedOption[]; value?: string; onChange: (value: string) => void };
  /** Claude Code's ultracode switch for this start (#3428): in the chosen model's flyout. */
  ultracode?: ReactNode;
  /** The workflow mark on the pill: ultracode is on. */
  ultracodeOn?: boolean;
  onChoice: (choice: ModelChoice) => void;
  onAccountChoice?: (choice: ModelChoice) => void;
  onPreset: (name: string) => void;
  onFollow: () => void;
  /** "How to fix" of a launcher that failed its check here (#1643), or of a provider in `unavailable`. */
  onHelp: (launcher: string) => void;
  /** "Configure models": the dialog closes, Settings › Model providers opens. */
  onConfigure: () => void;
  /** The form says why the start is blocked: the pill doesn't warn of the list that can't be read for the same reason. */
  quiet?: boolean;
  /** Called when the anchored ModelPanel opens or closes so the host modal can avoid mid-interaction layout shifts. */
  onOpenChange?: (open: boolean) => void;
}

export function NewAgentModel(props: NewAgentModelProps) {
  const { mid, host, startHost, launchers, ready, onRetry, choice, runs, expected, configured, fallback, ultracodeOn, quiet, onOpenChange } = props;
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  const button = useRef<HTMLButtonElement>(null);
  const close = useCallback(() => setAnchor(null), []);
  const panelOpen = Boolean(anchor && ready);
  useEffect(() => {
    onOpenChange?.(panelOpen);
    return () => {
      if (panelOpen) onOpenChange?.(false);
    };
  }, [onOpenChange, panelOpen]);
  // a different computer closes it (its providers are another computer's)
  const opened = useRef(mid);
  useEffect(() => {
    if (opened.current !== mid) setAnchor(null);
    opened.current = mid;
  }, [mid]);
  useEffect(() => {
    if (ready && props.intent) setAnchor(button.current);
  }, [ready, props.intent, mid]);
  // the pill follows the one list it names; the panel, mounted only while open, follows every launcher's
  const catalogHost = startCatalogHost(launchers.find((l) => l.name === runs), host, startHost);
  const pill = newAgentPill({ launchers, runs, list: useModelList(mid, runs, catalogHost), choice, configured, fallback, expected, startHost });
  // no launchers read: no model to name, only that it failed ("Model loading failed" after the warning)
  return (
    <>
      <ModelPill
        buttonRef={button}
        current={onRetry ? { ...pill, model: undefined } : { ...pill, speed: props.speed?.value }}
        loading={!onRetry && (pill.loading || !ready)}
        failed={Boolean(onRetry) || pill.failed && !quiet}
        open={Boolean(anchor)}
        disabled={!ready && !onRetry}
        onOpen={onRetry ? () => onRetry() : (el) => setAnchor((a) => (a ? null : el))}
        workflow={ultracodeOn ? {} : undefined}
      />
      {anchor && ready && <NewAgentPanel key={mid} {...props} anchor={anchor} onClose={close} />}
    </>
  );
}

/** The panel while it is open: the computer's launchers with their lists, read again behind the ones shown once per
 *  opening (the one that runs first; not the ones that can't start here, whose rows are off anyway; at most three at a
 *  time, as each may start its agent's CLI on the computer). */
function NewAgentPanel({ mid, host, startHost, launchers, choice, runs, configured, tiers, unavailable, follow, speed, ultracode, onChoice, onAccountChoice, onPreset, onFollow, onHelp, onConfigure, anchor, onClose, intent, onManageAccounts, exhaustedLauncher }: NewAgentModelProps & { anchor: HTMLElement; onClose: () => void }) {
  const version = useModelLists();
  const active = useRef(false);
  useLayoutEffect(() => {
    active.current = true;
    return () => { active.current = false; };
  }, [mid]);
  const owner = () => getState().machines.find(machine => machine.id === mid)?.manager || defaultManager();
  const omp = launchers.find((l) => l.name === "omp");
  const catalogHost = (name: string) => name === "omp" ? startCatalogHost(omp, host, startHost) : host;
  useEffect(() => {
    for (const l of launchers) if (l.name === runs || !launcherBlock(l)) void readModels(mid, l.name, { again: true, first: l.name === runs, host: catalogHost(l.name) });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- refresh on opening or when the selected host changes
  }, [mid, host, startHost]);
  const { catalog, reload: reloadExecution } = useExecutionCatalog(mid || undefined);
  const { providers, state, presets } = useMemo(
    () => newAgentPanel({ catalog, machine: mid, launchers, listOf: (name) => modelList(mid, name, undefined, catalogHost(name)), choice, configured, runs, tiers, unavailable, startHost }),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `version` stands for what was read
    [launchers, mid, host, choice.launcher, choice.model, choice.effort, configured, runs, tiers, unavailable, version, startHost, catalog, choice.runtime, choice.channel],
  );

  // The optional model-first view uses the hub's recommended routes.
  const recommended = useMemo(() => recommendedPicks(catalog), [catalog]);
  const quotas = usePanelQuotas(mid, providers, launchers, state.current);
  const choices = useMemo(() => exhaustedLauncher && intent ? providers.map(item =>
    item.id === exhaustedLauncher ? { ...item, unavailable: t("ui-modelpanel.quota_exhausted") } : item) : providers,
  [exhaustedLauncher, intent, providers]);
  const target = providers.find(provider => provider.id === intent?.launcher) ?? providers.find(provider => isAgyAccount(provider.id));
  const onPick = async (config: PanelConfig) => {
    onChoice(formChoice(config));
    return true;
  };
  const onApplyCurrent = async (patch: { effort?: string; fast?: boolean }) => {
    if (patch.effort !== undefined) onChoice({ ...choice, effort: patch.effort });
    return true;
  };
  const onForget = (provider: string, model: string) => {
    if (provider === choice.launcher && model === choice.model) onChoice({ ...choice, model: "" });
    void forgetModel(mid, provider, model, undefined, catalogHost(provider)).then((error) => error && toast(error, "error"));
  };

  return (
    <ModelPanel
      machineId={mid}
      intent={intent && target ? { ...intent, launcher: target.id } : undefined}
      onManageAccounts={onManageAccounts}
      quotas={quotas}
      onCheckQuota={async provider => {
        const manager = owner();
        await checkAGYQuota(mid, provider, manager);
        if (!active.current || owner() !== manager) throw new DOMException("Superseded", "AbortError");
        await readModels(mid, provider, { again: true, host: catalogHost(provider) });
        if (!active.current || owner() !== manager) throw new DOMException("Superseded", "AbortError");
      }}
      anchor={anchor}
      onClose={onClose}
      providers={choices}
      state={state}
      scope="agent"
      onPick={onPick}
      onPickAccount={async config => {
        const selected = formChoice(config);
        if (!active.current || !isAgyAccount(selected.launcher) || !launchers.some(item => item.name === selected.launcher)) return false;
        (onAccountChoice ?? onChoice)(selected);
        return true;
      }}
      onApplyCurrent={intent ? undefined : onApplyCurrent}
      onReload={(provider) => {
        const route = providers.find((p) => p.id === provider);
        if (route?.channel) void refreshExecutionChannelModels(route.channel).then(reloadExecution).catch((e) => toast(errorText(e), "error"));
        else void readModels(mid, provider, { refresh: true, first: provider === runs, host: catalogHost(provider) });
      }}
      onForget={onForget}
      currentExtra={speed ? <SpeedSwitch options={speed.options} speed={speed.value} disabled={false} onSpeed={speed.onChange} /> : ultracode}
      currentExtraReset={speed?.value && speed.value !== "standard" ? () => speed.onChange("standard") : undefined}
      follow={!intent && follow ? { ...follow, onFollow: () => (onFollow(), true) } : undefined}
      presets={intent ? undefined : presets}
      onPreset={(key) => (onPreset(key), true)}
      engines
      onHelp={(launcher) => {
        onClose();
        onHelp(launcher);
      }}
      onConfigure={onConfigure}
      initialView="routes"
      recommended={recommended}
    />
  );
}
