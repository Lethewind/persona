// What an Agent's model pill and panel read (#5032, docs/web/web.md "Model pill and model panel"): the launchers of the
// computer it runs on (the panel's providers), each with the models its agent lists in its own /model menu
// (lib/launcher-models.ts), and what the pill says. The panel's own data and what a pick sends are built from these in
// lib/session-panel.ts, which loads with the panel.
//
// A list read from the agent takes seconds the first time, so what was read is kept per computer, launcher and host for the
// page's life: the pill and a later opening show the last list at once, and an opening reads every list again behind it
// (the session's own first, at most three at a time).
// Forgetting a typed model ID and whether an Agent's engine can switch, which only the model panels use, are in
// lib/session-model-more.ts and load with them.
import { useEffect, useLayoutEffect, useRef, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { ApiError, credentialOwner, errorText, onCredentialChange } from "./api";
import { agentId, sessionAgent } from "./agent-kind";
import { modelDisplayName, withoutContextQualifier } from "./model-display";
import { isExecutionProviderId } from "./execution-id";
import { activityOf, stateOf } from "./format";
import { runsAssistant, type AssistantLauncher } from "./assistant-chat";
import { SUPERVISE_PURPOSE } from "./background-supervisor";
import {
  defaultModel, effortOfModel, effortVariantBase, LAUNCHER_DEFAULT_MODEL_ID, launcherModels, listedModel, machineLaunchers, modelName, withoutCustom, withoutEffortQualifier,
} from "./launcher-model-reads";
import type { AgentModel, LauncherDefault, LauncherModels, UnavailableLauncher } from "./launcher-models";
import { canSwitchModel, isCurrentModel, namesWholeModel, rowModelIds, sameLauncherModel, sessionLauncher, stoppedClaudeModes } from "./model-switch";
import { hasEffortOnly, hasModes } from "./session-actions";
import { speedId } from "./session-speed";
import type { Launcher, Session } from "./types";
import { chosenManager, defaultKnown, defaultManager, onDefaultManager, onManagerChoice } from "./manager-choice";

/** One launcher's list as read: `list` undefined until a read answered, null from an older hub (it has no list). */
export interface ModelList {
  list?: LauncherModels | null;
  /** A read is on its way. */
  loading?: boolean;
  /** The first read or a requested refresh failed. */
  error?: string;
  /** Stable machine-readable code from the failed catalog request (e.g. `claude_missing`). */
  errorCode?: string;
}

// ── what was read, kept for the page's life ──────────────────────────────────

const lists = new Map<string, ModelList>();
const machines = new Map<string, { launchers?: Launcher[]; unavailable?: UnavailableLauncher[]; loading?: boolean }>();
const reads = new Map<string, { promise: Promise<void>; hidden: Set<string> }>();
const machineReads = new Map<string, Promise<void>>();
// Typed IDs belong to the launcher across hosts and purposes. Each read keeps the deletions it overlapped even after they finish.
type ModelForget = { restore: Map<string, (now: LauncherModels) => LauncherModels>; promise: Promise<string> };
const forgetting = new Map<string, Map<string, ModelForget>>();
let version = 0;
const subscribers = new Set<() => void>();
const changed = () => {
  version++;
  for (const f of subscribers) f();
};
let offHealth: (() => void) | undefined;
let healthGeneration = 0;
const subscribe = (f: () => void) => {
  subscribers.add(f);
  if (subscribers.size === 1) {
    const generation = ++healthGeneration;
    // Fire-and-forget health subscription: a missing/renamed export or a
    // module-load failure must never become an unhandled rejection (many test
    // suites mock ../lib/store with only the surface they use).
    void import("./store")
      .then(({ onHubEvent }) => {
        if (generation === healthGeneration && subscribers.size && typeof onHubEvent === "function") {
          offHealth = onHubEvent("launcher_health", refreshHealthModels);
        }
      })
      .catch(() => {
        // The launcher-health push subscription is optional; model lists still
        // refresh through their explicit reads.
      });
  }
  return () => {
    subscribers.delete(f);
    if (!subscribers.size) { healthGeneration++; offHealth?.(); offHealth = undefined; }
  };
};

function refreshHealthModels(msg: unknown): void {
  const record = (msg as { record?: { machine?: string; launcher?: string } }).record;
  if (!record?.machine || !record.launcher) return;
  for (const key of lists.keys()) {
    const [owner, manager, mid, name, purpose, host] = JSON.parse(key) as string[];
    if (mid !== record.machine || name !== record.launcher) continue;
    const p = purpose === "assistant" ? "assistant" : undefined;
    const scope = catalogScope(p);
    if (owner !== scope.owner || manager !== (scope.manager ?? "")) continue;
    const refresh = () => key === listKey(mid, name, p, undefined, host) ? readModels(mid, name, { purpose: p, host, again: true }) : Promise.resolve();
    const pending = reads.get(key)?.promise;
    // A GET started before the event may return stale quota metadata; refresh after it settles.
    void (pending ? pending.then(refresh) : refresh());
  }
}
type CatalogScope = { owner: string; manager?: string };
const catalogScope = (purpose?: "assistant", defaultManagerOnly = false): CatalogScope => ({
  owner: credentialOwner(),
  manager: (purpose === "assistant" && !defaultManagerOnly ? chosenManager() : null) ?? (defaultKnown() ? defaultManager() : undefined),
});
const launcherKeyParts = (mid: string, launcher: string, scope: CatalogScope) =>
  [scope.owner, scope.manager ?? "", mid, launcher];
const listKey = (mid: string, launcher: string, purpose?: "assistant", scope = catalogScope(purpose), host = "") =>
  JSON.stringify([...launcherKeyParts(mid, launcher, scope), purpose ?? "", host]);
const machineKey = (mid: string, scope = catalogScope()) => JSON.stringify([scope.owner, scope.manager ?? "", mid]);

/** The assistant's catalog scope, once a manager is picked or the roster has settled (including the old-hub fallback). */
export function assistantCatalogScope(defaultManagerOnly = false): string | undefined {
  const scope = catalogScope("assistant", defaultManagerOnly);
  return scope.manager ? JSON.stringify(scope) : undefined;
}
export const agentCatalogScope = (): string => JSON.stringify(catalogScope());
onManagerChoice(changed);
onDefaultManager(changed);
onCredentialChange(changed);

/** Draws again whenever a list or a computer's launchers change. */
export function useModelLists(): number {
  return useSyncExternalStore(subscribe, () => version, () => version);
}

export const modelList = (mid: string, launcher: string, purpose?: "assistant", host?: string, defaultManagerOnly = false): ModelList =>
  !launcher || isExecutionProviderId(launcher) ? {} : (lists.get(listKey(mid, launcher, purpose, catalogScope(purpose, defaultManagerOnly), host)) ?? {});

/** The launchers of `mid` as last read; undefined before the first answer. */
export const machineLauncherList = (mid: string): Launcher[] | undefined => machines.get(machineKey(mid))?.launchers;
/** The ones left out of that list, such as one whose quota is used up: a session may still run on it. */
export const machineUnavailableLaunchers = (mid: string) => machines.get(machineKey(mid))?.unavailable;

/** What a Persona chat's pill and panel read of its computer (`?purpose=assistant`, #5033): the launchers that can run
 *  assistant chats, the main chat's default (Model configuration › Main chat), and what can't run them, with why. */
export interface AssistantLaunchers {
  launchers: AssistantLauncher[];
  def?: LauncherDefault | null;
  unavailable: UnavailableLauncher[];
}

const assistantMachines = new Map<string, { info?: AssistantLaunchers; loading?: boolean; error?: string }>();
const assistantReads = new Map<string, Promise<void>>();

/** The Persona chats' launchers of `mid` as last read (`info` undefined before the first answer), plus the in-flight
 *  read's identity for a caller that must know whether its refresh joined that exact request. */
export const assistantLaunchers = (mid: string, defaultManagerOnly = false): { info?: AssistantLaunchers; loading?: boolean; error?: string; read?: Promise<void> } => ({
  ...(assistantMachines.get(machineKey(mid, catalogScope("assistant", defaultManagerOnly))) ?? {}),
  read: assistantReads.get(machineKey(mid, catalogScope("assistant", defaultManagerOnly))),
});

const mainDefaults = new Map<string, LauncherDefault | null>();
const mainReads = new Map<string, Promise<void>>();
const mergedMain = new Set<string>();
const superviseDefaults = new Map<string, LauncherDefault | null>();
const superviseReads = new Map<string, Promise<void>>();

/** What the background supervisor's own model purpose resolves to on `mid` (`?purpose=assistant.supervise`: Main chat's
 *  default until it is set apart); undefined before the first answer, null when the hub gave none. */
export const superviseDefault = (mid: string): LauncherDefault | null | undefined => superviseDefaults.get(machineKey(mid, catalogScope("assistant")));

/** Reads it: once, or `again` (a push changed the conversation, an opening of the panel). */
export function readSuperviseDefault(mid: string, o: { again?: boolean; priority?: "high" | "low" | "auto" } = {}): Promise<void> {
  return readPurposeDefault(mid, SUPERVISE_PURPOSE, superviseDefaults, superviseReads, o);
}

/** Main-only settings are separate from the new-conversation catalog's default. */
export const mainDefault = (mid: string): LauncherDefault | null | undefined => mainDefaults.get(machineKey(mid, catalogScope("assistant"))) ?? undefined;
export function readMainDefault(mid: string, o: { again?: boolean; priority?: "high" | "low" | "auto" } = {}): Promise<void> {
  const key = machineKey(mid, catalogScope("assistant"));
  const fallback = () => readPurposeDefault(mid, "assistant.main", mainDefaults, mainReads, o);
  const reading = assistantReads.get(key) ?? (mergedMain.has(key) && o.again ? readAssistantLaunchers(mid, { again: true, priority: o.priority }) : undefined);
  if (!reading) return mergedMain.has(key) ? Promise.resolve() : fallback();
  return reading.catch(() => undefined).then(() => {
    if (mergedMain.has(key) || key !== machineKey(mid, catalogScope("assistant"))) return;
    return fallback();
  });
}

function readPurposeDefault(mid: string, purpose: string, defaults: Map<string, LauncherDefault | null>, pending: Map<string, Promise<void>>, o: { again?: boolean; priority?: "high" | "low" | "auto" }): Promise<void> {
  const scope = catalogScope("assistant");
  const key = machineKey(mid, scope);
  const reading = pending.get(key);
  if (reading) return reading;
  if (defaults.has(key) && !o.again) return Promise.resolve();
  const read = machineLaunchers(mid, { purpose, manager: scope.manager, priority: o.priority }).then(
    (r) => void defaults.set(key, r.default ?? null),
    () => undefined, // An older hub has no main purpose: retain the shared default.
  ).finally(() => {
    pending.delete(key);
    changed();
  });
  pending.set(key, read);
  return read;
}

/** Reads them: once (a pill that needs the default), or `again` behind the ones shown (an opening of the panel). */
export function readAssistantLaunchers(mid: string, o: { again?: boolean; defaultManagerOnly?: boolean; priority?: "high" | "low" | "auto" } = {}): Promise<void> {
  const scope = catalogScope("assistant", Boolean(o.defaultManagerOnly));
  const key = machineKey(mid, scope);
  const reading = assistantReads.get(key);
  if (reading) return reading;
  const had = assistantMachines.get(key);
  if (had?.info && !o.again) return Promise.resolve();
  assistantMachines.set(key, { info: had?.info, loading: true });
  changed();
  const read = machineLaunchers(mid, { purpose: "assistant", manager: scope.manager, priority: o.priority }).then(
    (r) => {
      if ("main_default" in r) {
        mainDefaults.set(key, r.main_default ?? null);
        mergedMain.add(key);
      } else {
        mergedMain.delete(key);
      }
      assistantMachines.set(key, { info: { launchers: (r.launchers ?? []).filter(runsAssistant), def: r.default, unavailable: r.unavailable ?? [] } });
    },
    // the ones shown stay; with none, say why
    (e) => void assistantMachines.set(key, had?.info ? { info: had.info } : { error: errorText(e) }),
  ).finally(() => {
    assistantReads.delete(key);
    changed();
  });
  assistantReads.set(key, read);
  return read;
}

/** Calls `read` after a push moved conversation `s`'s revision (#6542), once per turn instead of once per write: `rev`
 *  moves whenever the transcript does (proto Session.Rev), many times a minute while a turn streams, and what these
 *  reads show (the computer's launchers, Main chat's default) only matters for the next message. A move while the
 *  conversation works waits until it stops; a move while it doesn't reads at once. A move while `enabled` is false
 *  (no computer yet) is kept and read once it turns true. Another conversation (machine and session id) starts afresh:
 *  its revision is not a move, and nothing owed carries over. `read` may return a cleanup, run before the next read,
 *  when the conversation changes or `enabled` turns false, and on unmount, not when the conversation starts working: a
 *  turn starting must not drop what the last read left pending (a trailing read, #12778 review). */
export function useRevisionReread(s: Session | undefined, enabled: boolean, read: () => void | (() => void)): void {
  const rev = s?.rev;
  const who = `${s?.machine_id ?? ""}/${s?.session_id ?? ""}`;
  const working = Boolean(s && stateOf(s) === "working" && !s.background_working);
  const seen = useRef({ who, rev });
  const owed = useRef(false);
  const latest = useRef(read);
  const cleanup = useRef<(() => void) | undefined>(undefined);
  useLayoutEffect(() => {
    latest.current = read;
  });
  useEffect(() => {
    const done = () => {
      cleanup.current?.();
      cleanup.current = undefined;
    };
    if (seen.current.who !== who) {
      seen.current = { who, rev };
      owed.current = false;
      done();
      return;
    }
    if (rev !== undefined && rev !== seen.current.rev) {
      seen.current.rev = rev;
      owed.current = true;
    }
    if (!enabled) done();
    if (!owed.current || working || !enabled) return;
    owed.current = false;
    done();
    cleanup.current = latest.current() || undefined;
  }, [who, rev, working, enabled]);
  useEffect(() => () => {
    cleanup.current?.();
    cleanup.current = undefined;
  }, []);
}

// at most three lists are read at a time (each may start the agent's CLI on the computer); `first` jumps the queue
const MAX_READS = 3;
const queue: (() => void)[] = [];
let running = 0;
function slot(first: boolean): Promise<() => void> {
  return new Promise((go) => {
    const start = () => {
      running++;
      go(() => {
        running--;
        queue.shift()?.();
      });
    };
    if (running < MAX_READS) start();
    else if (first) queue.unshift(start);
    else queue.push(start);
  });
}

/** Reads a launcher's list once, `again` on opening, or with `refresh` to skip the computer's cache. */
export function readModels(mid: string, launcher: string, o: { again?: boolean; first?: boolean; purpose?: "assistant"; host?: string; refresh?: boolean; defaultManagerOnly?: boolean } = {}): Promise<void> {
  if (!launcher || isExecutionProviderId(launcher)) return Promise.resolve();
  const scope = catalogScope(o.purpose, Boolean(o.defaultManagerOnly));
  const key = listKey(mid, launcher, o.purpose, scope, o.host);
  const reading = reads.get(key);
  if (reading) return reading.promise;
  const had = lists.get(key);
  if (had?.list !== undefined && !o.again && !o.refresh) return Promise.resolve();
  lists.set(key, { list: had?.list, loading: true });
  changed();
  const sharedKey = JSON.stringify(launcherKeyParts(mid, launcher, scope));
  const hidden = new Set(forgetting.get(sharedKey)?.keys());
  const read = slot(Boolean(o.first)).then(async (done) => {
    try {
      if (scope.owner !== credentialOwner()) return;
      // This read owns a queued generation; the per-key cache above, not an older GET, coalesces its callers.
      const r = await launcherModels(mid, launcher, {
        purpose: o.purpose, host: o.host, manager: scope.manager, refresh: o.refresh, dedupe: false,
      });
      for (const id of hidden) {
        if (r?.models.some((m) => m.id === id && m.custom)) {
          forgetting.get(sharedKey)?.get(id)?.restore.set(key, withoutCustom(r, id).restore);
        }
      }
      lists.set(key, { list: r && hidden.size ? { ...r, models: r.models.filter((m) => !(m.custom && hidden.has(m.id))) } : r });
    } catch (e) {
      // Keep the catalog on a failed refresh. A new omp start still needs the node to confirm its capability.
      const list = lists.get(key)?.list;
      const error = list === undefined || o.refresh ? errorText(e) : undefined;
      const errorCode = error && e instanceof ApiError ? e.code : undefined;
      lists.set(key, {
        ...(list !== undefined && { list: list?.supports_start_model ? { ...list, supports_start_model: false } : list }),
        ...(error && { error }),
        ...(errorCode && { errorCode }),
      });
    } finally {
      done();
      reads.delete(key);
      changed();
    }
  });
  reads.set(key, { promise: read, hidden });
  return read;
}

/** Reads the computer's launchers (the providers), the last ones shown meanwhile. */
function readLaunchers(mid: string): Promise<void> {
  const scope = catalogScope();
  const key = machineKey(mid, scope);
  const reading = machineReads.get(key);
  if (reading) return reading;
  const had = machines.get(key);
  machines.set(key, { ...had, loading: true });
  changed();
  const read = machineLaunchers(mid, { purpose: "agent.new", manager: scope.manager }).then(
    (r) => void machines.set(key, { launchers: r.launchers ?? [], unavailable: r.unavailable }),
    () => void machines.set(key, had ?? {}),
  ).finally(() => {
    machineReads.delete(key);
    changed();
  });
  machineReads.set(key, read);
  return read;
}

/** Reuse this computer's catalog for the pill's launcher titles. Opening the panel refreshes it. */
export function readAgentLauncherNames(mid: string): Promise<void> {
  return machineLauncherList(mid) ? Promise.resolve() : readLaunchers(mid);
}

/** Read the panel's lists again behind the ones shown, starting with the session's own launcher in its catalog host. */
export function readForPanel(mid: string, own: string, host?: string): void {
  void readModels(mid, own, { again: true, first: true, host });
  void readLaunchers(mid).then(() => {
    for (const l of machineLauncherList(mid) ?? []) if (l.name !== own) void readModels(mid, l.name, { again: true });
  });
}

// ── the session's model, from what was read ──────────────────────────────────

/** The catalog host for a session owned by an AGY companion runtime. Its session has no terminal host. */
export function sessionModelHost(s: Session): "agy" | undefined {
  return s.source_kind === "runtime" && !s.host && (s.source_instance_id === "agy" || s.agent === "agy") ? "agy" : undefined;
}

/** The engine a session runs (AgentMark ids: claude, codex, agy…; one of Paseo's providers is that provider, grok…). */
export const sessionEngine = (s: Session): string => agentId(sessionAgent(s).agent);

/** What the pill and the panel can change on the session now: its model (Claude Code in a terminal, a runtime that says
 *  so), its effort (the composer's chips used to; a Codex thread on its app-server too). Neither: the pill is a label. */
export function sessionSwitches(s: Session): { model: boolean; effort: boolean } {
  const live = activityOf(s) !== "offline";
  if (stoppedClaudeModes(s)) {
    return { model: canSwitchModel(s), effort: s.capabilities?.modes !== false };
  }
  return { model: canSwitchModel(s), effort: live && (hasModes(s) || hasEffortOnly(s)) };
}

/** The model an Agent's pill and panel name: the one picked, never what a gateway's replies report (#26534; those go on
 *  each reply, ReplyModel). `requested_model` is authoritative when the node sends it: the model the session was last
 *  asked to run (started with, or picked in the app since), "" for the launcher default. Undefined means an older node
 *  or an observed session: the transcript's model, else this browser's optimistic launch value. Never substitutes the
 *  catalog default for a value that is simply unknown. */
export function sessionDisplayModel(s: Pick<Session, "model" | "requested_model">, displayModel?: string): string | undefined {
  if (s.requested_model !== undefined) return s.requested_model;
  return s.model || displayModel;
}

/** The row of `models` a setup names (an alias or what an alias stands for; the default entry only when no other row
 *  names it); an empty id or no id at all selects the default entry. An exact match (any case) is preferred; a gateway's
 *  routed echo or other 1M spelling folds to its row only when nothing exact does (isCurrentModel). */
export function currentModelRow(models: AgentModel[], model: string | undefined): AgentModel | undefined {
  if (!model) return defaultModel(models);
  const c = model.toLowerCase();
  const exact = models.filter((m) => rowModelIds(m).some((v) => v?.toLowerCase() === c));
  const hits = exact.length ? exact : models.filter((m) => isCurrentModel(m, model));
  return hits.find((m) => !m.default) ?? hits[0];
}

/** Whether `model` is one of `row`'s effort variants, read with the fold that picks the row (currentModelRow): a routed
 *  echo or the other 1M spelling of an effort ID still names that effort. */
const namesRowEffort = (row: Pick<AgentModel, "effort_models" | "effort_options">, model: string | undefined): boolean =>
  [...(row.effort_options ?? []).map((o) => o.model), ...Object.values(row.effort_models ?? {})].some((id) => sameLauncherModel(model, id));

/** The IDs of the row the catalog lists for the request, not its label or any effort variants folded into the picker:
 *  the row's own ID alone when it declares no other. None for an ID the catalog does not list (typed or unknown). */
export function replyAliases(models: AgentModel[] | undefined, asked: string | undefined): string[] | undefined {
  if (!asked || !models) return undefined;
  const row = currentModelRow(models, asked);
  if (!row || row.default || row.custom || namesRowEffort(row, asked)) return undefined;
  return rowModelIds(row).filter((id): id is string => Boolean(id) && !namesRowEffort(row, id));
}

/** A model ID by its name for people where no list names it (#26534, lib/model-display.ts): "Opus 5.5", "GPT-6.2 Sol",
 *  "Seed Ultrafast", without a gateway's route or a context-window marker. The ID itself is in the model's details
 *  (the panel's row, the reply's model label, Session info), never the label. */
export function modelLabel(id: string): string {
  const trimmed = id.trim();
  return modelDisplayName(trimmed) || trimmed;
}

/** A model by the name its list gives it on a row of its own ("Opus 5.5"; never Claude Code's `default` entry, which
 *  resolves to it too), else a short form of its id. */
const listedName = (list: LauncherModels | null | undefined, id: string): string => {
  const m = currentModelRow((list?.models ?? []).filter((x) => x.id !== LAUNCHER_DEFAULT_MODEL_ID), id);
  return m ? modelName(m) : modelLabel(id);
};

/** What a launcher runs when no model is given, by name ("" when nothing says): `followed` where Model settings name
 *  that model on it (New Agent's, a Persona chat's: the hub sends it); else its own `--model` where it fixes one
 *  (`fixed`, the launcher's model; a locked list, which takes neither); else the model of the row its list marks
 *  default, else `fixed`. The row marked is Claude Code's `default` entry or, where a launcher's own settings fix a
 *  model, that model's row (the node marks it and the entry keeps only what it resolves to); a model is named as
 *  listedName names it, never "Default (recommended)". The pills and a provider's Default row (lib/model-panel.ts
 *  followDefaultRow) say it. */
export function defaultRunsName(list: LauncherModels | null | undefined, fixed?: string, followed?: string): string {
  if (list?.locked) return fixed ? modelLabel(fixed) : "";
  if (followed) return listedName(list, followed);
  const d = list ? defaultModel(list.models) : undefined;
  if (!d) return fixed ? modelLabel(fixed) : "";
  if (d.resolved) return listedName(list, d.resolved);
  return d.id === LAUNCHER_DEFAULT_MODEL_ID ? "" : modelName(d);
}

/** The effort a session reports when none is set for its model: the model decides (#26534). The pill and the panel
 *  say it as no effort, the same as before one was ever set. */
export const AUTO_EFFORT = "auto";

export function pillModel(row: AgentModel | undefined, active: string | undefined, fallback = active): Pick<PillSetup, "model" | "effort"> {
  if (!row || !namesWholeModel(row, active)) return { model: fallback ? modelLabel(fallback) : undefined };
  // a suffixed id the hub folded into its model's row: the model's own name, at the effort the id carries
  const variant = effortOfModel(row, active);
  if (variant) return { model: modelName(row), effort: variant };
  const base = effortVariantBase(row.id, row.default_effort);
  if (!base) return { model: modelName(row) };
  const name = row.name?.trim() || row.id;
  return { model: name === row.id ? modelLabel(base) : withoutContextQualifier(withoutEffortQualifier(name))[0], effort: row.default_effort };
}

/** One setup as the pill draws it. */
export interface PillSetup {
  /** The engine (AgentMark ids: claude, codex…). */
  engine: string;
  /** What the engine is called when the app has no name of its own for it: a runtime provider's label ("Grok", the
   *  row's agent_label, #8142); its mark and its name in the tooltip. */
  engineLabel?: string;
  /** The provider (launcher) name: its tile, and the tooltip. */
  provider: string;
  /** Explicit Agent launcher name, matching its panel row; absent when only an inferred engine is known. */
  launcherName?: string;
  /** The model's name; absent while not known (no reply yet and no list to say what the launcher runs by default). */
  model?: string;
  effort?: string;
  speed?: string;
  /** A pending setup that waits for the session's turn to end (pending_model, #38181), not for its next message. */
  queued?: boolean;
}

/** What the pill says: the engine, the launcher and the model the session runs (its list's name for it once read), the
 *  effort and speed; `loading` while the list is read the first time, `failed` when that failed. */
export interface PillView extends PillSetup {
  loading: boolean;
  failed: boolean;
}

/** A message refused because the switch to another launcher it was to carry out first could not be (#5035,
 *  docs/protocol/protocol.md "Switching a running Agent to another provider": `switch_launcher_missing`,
 *  `switch_failed`…): nothing was typed and the switch was dropped. */
export const switchRefused = (e: unknown): boolean => e instanceof ApiError && e.status === 409 && Boolean(e.code?.startsWith("switch_"));

/** The engine the waiting switch moves the conversation to (#5054): `pending_switch.agent`, "" when none waits or it
 *  stays on its engine (another launcher of it, #5035). */
export function pendingEngine(s: Session): string {
  const ps = s.pending_switch;
  if (!ps?.launcher || ps.launcher === sessionLauncher(s) || !ps.agent) return "";
  const to = agentId(ps.agent);
  return to === sessionEngine(s) ? "" : to;
}

/** The switch to another launcher waiting for the next message (#5035), as the pill draws it: that launcher, the model
 *  picked (its list's name for it once read; none picked: what the launcher runs by default, defaultRunsName), the
 *  effort picked or the one it runs with now. A switch to the other engine (#5054) draws that engine, and no effort of
 *  the engine it leaves: the one picked, else the model's own default. null: none waits. */
export function pendingView(s: Session, listOf: (launcher: string) => ModelList): PillSetup | null {
  const ps = s.pending_switch;
  const queued = s.pending_model;
  if (queued && !queued.error && !ps?.launcher) {
    const own = sessionLauncher(s);
    // the model's name and the effort its id carries (an Antigravity variant), as the pill draws the one it runs
    const shown = pillModel(currentModelRow(listOf(own).list?.models ?? [], queued.model), queued.model);
    const out: PillSetup = { engine: sessionEngine(s), provider: own, model: queued.model === "default" ? t("chat-modelpill.default_model") : shown.model, queued: s.agent !== "codex" };
    if (s.agent_label) out.engineLabel = s.agent_label; // named as the pill names the one it runs ("Antigravity", not "agy")
    const effort = queued.effort || shown.effort;
    if (effort && effort !== AUTO_EFFORT) out.effort = effort;
    return out;
  }
  if (!ps?.launcher || ps.launcher === sessionLauncher(s)) return null;
  const list = listOf(ps.launcher).list;
  const models = list?.models ?? [];
  const row = ps.model ? listedModel(models, ps.model) : defaultModel(models);
  const to = pendingEngine(s);
  const model = (!ps.model && defaultRunsName(list)) || (row ? modelName(row) : ps.model ? modelLabel(ps.model) : t("chat-modelpill.default_model"));
  const out: PillSetup = { engine: to || sessionEngine(s), provider: ps.launcher, model };
  const effort = ps.effort || (to ? row?.default_effort : s.effort);
  if (effort) out.effort = effort;
  return out;
}

export function pillView(s: Session, e: ModelList, displayModel?: string): PillView {
  const active = sessionDisplayModel(s, displayModel);
  // undefined means unknown, not the catalog default; "" is an explicit request for the launcher default.
  const row = active === undefined ? undefined : currentModelRow(e.list?.models ?? [], active);
  // an explicitly requested empty id means the launcher default: name the model its default entry resolves to. Unknown
  // stays unknown instead of claiming that default for this particular Agent.
  const runs = active === "" && row?.id === LAUNCHER_DEFAULT_MODEL_ID && defaultRunsName(e.list);
  // the launcher's default while no list names its model (not read yet, or none): the model its replies name
  const shown = runs ? { model: runs } : active === "" && !row && s.model ? { model: modelLabel(s.model) } : pillModel(row, active);
  const out: PillView = { ...shown, engine: sessionEngine(s), provider: sessionLauncher(s), loading: e.list === undefined && Boolean(e.loading), failed: e.list === undefined && Boolean(e.error) };
  if (s.agent_label) out.engineLabel = s.agent_label;
  // a suffixed id says its effort itself; "auto" is no effort of its own (the model decides), as before one was set
  if (s.effort && s.effort !== AUTO_EFFORT && !effortOfModel(row, active)) out.effort = s.effort;
  if (s.service_tier) out.speed = speedId(s.service_tier);
  return out;
}

/** Forgets every list and read kept (tests: each starts with nothing read). */
export function resetModelListsForTests(): void {
  lists.clear();
  machines.clear();
  reads.clear();
  machineReads.clear();
  forgetting.clear();
  queue.length = 0;
  running = 0;
  changed();
}

/** Subscribes to every change of what was read (views/NewAgentModel.tsx useModelList follows one list with it). */
export const subscribeModelLists = subscribe;

// For lib/session-model-more.ts only: the model panels' half, which loads with the panels rather than with the first
// screen.
export { lists, reads, type ModelForget, forgetting, changed, catalogScope, launcherKeyParts, listKey };
