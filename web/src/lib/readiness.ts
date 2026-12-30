// What the main conversation still needs (docs/assistant/onboarding.md 4.4, 5.1; docs/protocol/protocol.md "Main chat readiness"): the hub works
// it out (GET /api/v1/assistant/readiness) and every client draws the same thing from it: in `setup` a card above the
// composer with the first missing step, the send button saying what to do first, and example questions that open local
// help. A coded refusal of a start or a send (5.2) becomes a card too, not a toast. On a hub without the feature
// (`assistant_readiness`) nothing here shows and the page behaves as before.
import { useEffect, useRef, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { api, ApiError, credentialOwner, errorText, invalidateInFlightGets, isAbort, onCredentialChange, pastHub, subscribeCredentialOwner } from "./api";
import { isMainFirstScreenPending, whenStartupSidebar } from "./first-screen-gate";
import { onManagerChoice, shownManager } from "./manager-choice";
import { navigate } from "./router";
import { getState, hubHas, useStore } from "./store";
import type * as Help from "./turn-error-help";

export const READINESS_FEATURE = "assistant_readiness";
export const READINESS_PATH = "/assistant/readiness";

export type ReadinessMode = "full" | "setup" | "chat_only";
export type StepState = "ok" | "todo" | "problem" | "checking" | "unknown" | "skipped";
export type StepId = "computer" | "claude" | "model" | "first_message";

export interface ReadinessAction {
  id: string;
}

export interface ReadinessStep {
  id: StepId | string;
  state: StepState | string;
  code?: string;
  machine?: string;
  launcher?: string;
  version?: string;
  title?: string;
  detail?: string;
  action?: ReadinessAction;
  alt_actions?: ReadinessAction[];
}

export interface ReadinessSuggestion {
  id: string;
  title: string;
  prompt?: string;
  local?: boolean;
  needs?: string[];
}

export interface Readiness {
  version: number;
  mode: ReadinessMode | string;
  ready: boolean;
  next: string | null;
  machine: { id: string; name: string } | null;
  launcher: string;
  steps: ReadinessStep[];
  suggestions?: ReadinessSuggestion[];
  probe?: { ok: boolean; agent?: string; model?: string; answer?: string; millis?: number; error?: string };
  dismissed: boolean;
  checked_at: string;
}

// ── the steps ───────────────────────────────────────────

/** The steps that decide the mode, in order; "Try it" never blocks (5.1). */
const BLOCKING: string[] = ["computer", "claude", "model"];

/**
 * The step the card shows: in `setup`, the first of computer / claude / model that is todo or a problem. A rate limit
 * passes by itself and never turns the send button (the hub keeps `full` for it too); a step in a state this page does
 * not know counts as "One more step" with its title (5, general rules).
 */
export function blockingStep(r: Readiness | null | undefined): ReadinessStep | null {
  if (!r || r.mode !== "setup") return null;
  for (const id of BLOCKING) {
    const s = r.steps.find((x) => x.id === id);
    if (!s || s.state === "ok" || s.state === "skipped" || s.state === "unknown" || s.state === "checking") continue;
    if (s.code === "rate_limited") continue;
    return s;
  }
  // `setup` with no step this page reads as missing (a newer hub's step): the one `next` names
  if (!r.next || [...BLOCKING, "first_message"].includes(r.next)) return null;
  const next = r.steps.find((x) => x.id === r.next);
  return next && next.state !== "ok" && next.state !== "skipped" ? next : null;
}

/** What the send button says while the main conversation cannot answer (4.4: "Connect a model first" / "Add a computer first");
 *  a model it can't run, what its button does (`main`, stepActions). */
export function sendLabel(step: ReadinessStep, main?: string): string {
  if (step.id === "computer") {
    if (step.code === "node_unreachable") return t("lib-readiness.send_wake_computer");
    if (step.code === "machine_pending") return t("lib-readiness.send_confirm_computer");
    if (step.code === "node_outdated") return t("lib-readiness.send_update_computer");
    return t("lib-readiness.send_add_computer");
  }
  return main && step.code === "model_route" ? actionLabel(main) : t("lib-readiness.send_connect_model");
}

// ── actions ─────────────────────────────────────────────

/** The help a button or a local example question opens in place (no page of its own on the web yet). */
export type HelpTopic = "add_computer" | "wake_computer" | "install_claude" | "login_claude" | "what_can_you_do" | "how_to_connect_model";

const HELP_TOPICS: string[] = ["add_computer", "wake_computer", "install_claude", "login_claude", "what_can_you_do", "how_to_connect_model"];

/** The help a local example question opens: its own when this page has it, else what Persona does (never sent). */
export function helpTopic(id: string): HelpTopic {
  return (HELP_TOPICS.includes(id) ? id : "what_can_you_do") as HelpTopic;
}

/** The action ids a card can draw a button for (5.1); an id this page does not know is text only (5, general rules). */
const ACTIONS = new Set(["add_computer", "confirm_computer", "wake_computer", "install_claude", "login_claude", "connect_model", "edit_provider", "test_assistant", "main_chat_model", "pick_model", "enable_tls", "open_admin"]);

export function knownAction(id: string | undefined): boolean {
  return Boolean(id && ACTIONS.has(id));
}

/**
 * A step's buttons here: the main one (none: undefined) and the others, the ones this page knows. A model the main chat
 * can't run (model_route) is picked again in the chat's own panel (`pick_model`, as its model error's Fix it), not added
 * as a new provider: the hub says connect_model, which the other clients follow. Once another model is picked
 * (`picked`), "Try it" comes first: only a try of it clears the failed turn and lets the chat send again.
 */
export function stepActions(step: ReadinessStep, picked?: boolean): [string | undefined, string[]] {
  const ids = [step.action?.id ?? "", ...(step.alt_actions ?? []).map((a) => a.id)].map((id) => (id === "connect_model" && step.code === "model_route" ? "pick_model" : id));
  if (picked) ids.sort((a, b) => +(b === "test_assistant") - +(a === "test_assistant"));
  const main = knownAction(ids[0]) ? ids[0] : undefined;
  return [main, ids.slice(1).filter((id) => knownAction(id) && id !== main)];
}

export function actionLabel(id: string): string {
  switch (id) {
    case "add_computer":
      return t("lib-readiness.action_add_computer");
    case "confirm_computer":
      return t("lib-readiness.action_confirm_computer");
    case "wake_computer":
      return t("lib-readiness.action_wake_computer");
    case "install_claude":
      return t("lib-readiness.action_install_claude");
    case "login_claude":
      return t("lib-readiness.action_login_claude");
    case "connect_model":
      return t("lib-readiness.action_connect_model");
    case "edit_provider":
      return t("lib-readiness.action_edit_provider");
    case "test_assistant":
      return t("lib-readiness.action_test_assistant");
    case "main_chat_model":
      return t("lib-readiness.action_main_chat_model");
    case "pick_model":
      return t("lib-readiness.action_pick_model");
    case "enable_tls":
    case "open_admin":
      return t("lib-readiness.action_open_admin");
  }
  return id;
}

/** Settings › Model providers with the wizard open (`add=1`), or one provider's details (`launcher=`). */
export function providersPath(launcher?: string): string {
  return launcher ? `/settings?tab=models&launcher=${encodeURIComponent(launcher)}` : "/settings?tab=models&add=1";
}

// Settings › Models is pages (views/settings/models-pages.ts): a link says which section it means, so it opens the
// page that holds it, on a hub with execution pools (whose first page is Pools) as on one without.
/** Settings › Models › Connections, at the model providers. */
export const PROVIDERS_PATH = "/settings?tab=models#settings-providers";
/** Settings › Models › By use, at the model configuration (the main chat's use is its first row). */
export const MODEL_CONFIG_PATH = "/settings?tab=models#settings-model-config";

/** Whether `launcher` names a custom/configured provider rather than the built-in default `claude` CLI. */
function customProviderLauncher(launcher?: string): string | undefined {
  const trimmed = launcher?.trim();
  return trimmed && trimmed.toLowerCase() !== "claude" ? trimmed : undefined;
}

/**
 * What a button does: a help topic to open in place (add_computer too: the page that owns `onHelp` opens the add flow
 * instead where the hub has it), or done here (a page opened, a check run). `launcher` is the step's, for "Change the key"
 * or fixing an existing custom provider; `code` drops the launcher when the step itself says it is missing (`claude_missing`,
 * `launcher_missing`) so "Connect a model" opens the Add Provider wizard instead of a 404 detail dialog.
 * `onConfirm` opens the confirm screen of a computer waiting to be confirmed (without it: the machines page);
 * `onPickModel` opens the chat's own model panel for `pick_model`, false when it has none.
 */
export function runAction(id: string, o: { launcher?: string; code?: string; onHelp: (topic: HelpTopic) => void; onConfirm?: () => void; onPickModel?: () => boolean }): void {
  switch (id) {
    case "add_computer":
    case "wake_computer":
    case "install_claude":
    case "login_claude":
      return o.onHelp(id);
    case "confirm_computer":
      return o.onConfirm ? o.onConfirm() : navigate("/machines");
    case "connect_model": {
      // Built-in `claude` has no editable API key (and returns 404 when uninstalled), and missing-launcher steps
      // explicitly mean the launcher is absent; both open the Add Provider wizard (`?add=1`).
      const target = o.code === "claude_missing" || o.code === "launcher_missing" ? undefined : customProviderLauncher(o.launcher);
      return navigate(providersPath(target));
    }
    case "edit_provider":
      return navigate(o.launcher?.trim() ? providersPath(o.launcher.trim()) : PROVIDERS_PATH);
    case "main_chat_model": // the Main chat purpose of the model configuration: pick one of the machine's launchers
      return navigate(MODEL_CONFIG_PATH);
    case "pick_model": // a model the chat can't run (turnErrorFix): another one in its own panel, never a new provider
      if (!o.onPickModel?.()) navigate(MODEL_CONFIG_PATH);
      return;
    case "test_assistant":
      void refreshReadiness({ probe: true });
      return;
    case "enable_tls":
    case "open_admin":
      window.open("/admin", "_blank", "noopener,noreferrer");
      return;
  }
}

// ── coded failures (5.2) ────────────────────────────────

/** A start or a send the hub refused with a code: what the card shows. */
export interface CodedFailure {
  code: string;
  /** The hub's words, in the page's language. */
  error: string;
  /** The original text (a shell's error…): only under "Details". */
  detail?: string;
  action?: string;
  machine?: string;
  launcher?: string;
  requestId?: string;
  /**
   * The code is one the client already retried quietly (`passesBySelf`, a few seconds for an assistant restart or a
   * node link reconnect): once those attempts are exhausted the card offers an explicit Retry instead of leaving the
   * user with only the hub's sentence and the draft in the box (#19177 web follow-up to #19253).
   */
  retryable?: boolean;
}

/** The codes a failure card is drawn for; anything else is the hub's words with no code. */
const CODED = new Set(["no_machine", "machine_pending", "claude_missing", "launcher_missing", "node_unreachable", "assistant_offline", "node_outdated", "node_reconnecting"]);

/** Codes whose quiet self-retries are exhausted before the card is shown; the card adds a manual Retry. */
const RETRYABLE_CODES = new Set(["assistant_offline", "node_reconnecting"]);

/** The card for a failed start or send: every failure is one (4.4), with the hub's words, and a button for its code. */
export function codedFailure(e: unknown): CodedFailure {
  if (!(e instanceof ApiError)) return { code: "", error: errorText(e) };
  const b = e.body;
  const str = (k: string) => (typeof b[k] === "string" && b[k] ? (b[k] as string) : undefined);
  const code = e.code && CODED.has(e.code) ? e.code : "";
  let action = str("action");
  if (!action && code === "node_unreachable") action = "wake_computer";
  if (!action && code === "no_machine") action = "add_computer";
  return { code, error: e.message, detail: str("detail"), action, machine: str("machine_name"), launcher: str("launcher"), requestId: str("request_id") ?? e.requestId, retryable: RETRYABLE_CODES.has(code) };
}

// ── turn errors (turn_error_code) ───────────────────────

/** A turn error's card: its words and what "Fix it" does (runAction; `retry`: the card offers Retry instead). A Persona
 *  chat adds its own model panel for `pick_model` and, while it keeps a pick, the way back to the default
 *  (views/chat/ModelPill.tsx useAssistantTurnFix). The launcher names and scopes the affected connection. */
export interface TurnFix {
  title: string;
  detail: string;
  action: string;
  launcher?: string;
  /** The action button's own words, where "Fix it" would say too little (switching a chat's model after one refusal). */
  label?: string;
  /** Retry stays offered beside the action: the error may pass on another try as well as on another model. */
  retry?: boolean;
  /** Retry sends the failed message again, not "continue": the refused turn is cut from the conversation. */
  resend?: boolean;
  onPickModel?: () => boolean;
  back?: { label: string; run: () => void };
  /** Back to the last setup the chat finished a turn on (…/model/restore): a Persona chat whose pick the hub keeps. */
  restore?: { label: string; run: () => void };
}

/** The codes with a fix. Until its words are in, a card with one of them offers no Retry, so that its button never changes
 *  under the pointer. */
export const TURN_FIX_CODES: ReadonlySet<string> = new Set(["not_logged_in", "auth_failed", "model_route", "tool_search_unsupported", "safeguards", "upstream_invalid_argument"]);

/** A turn that ended on a model error the user must fix: the card's words and its button (4.4 "Model error"). A model
 *  the chat can't run is fixed by picking another one for it (`pick_model`), not by adding a provider; a gateway that
 *  refused on-demand tool loading gets a retry. `help` has the words (lib/turn-error-help.ts), which come after the first
 *  screen (views/after-paint.tsx turnErrorHelp): no fix without them. */
export function turnErrorFix(code: string | undefined, launcher: string | undefined, help: typeof Help | undefined): TurnFix | null {
  const name = launcher?.trim() || undefined;
  const words = help?.turnErrorWords(code, name);
  if (!words) return null;
  switch (code) {
    case "not_logged_in":
      return { ...words, action: "connect_model", launcher: name };
    case "auth_failed":
      return { ...words, action: "edit_provider", launcher: name };
    case "model_route":
      return { ...words, action: "pick_model", launcher: name };
    case "tool_search_unsupported":
      return { ...words, action: "retry" };
    case "safeguards":
    case "upstream_invalid_argument":
      // The model service refused one request with its bare generic 400: nothing to set up, and no tier continues it by
      // itself. Another model for this chat (its own panel), or simply another try; never model_route's card.
      // A safeguards refusal (#38992) is the same choice, but its other try sends the message again.
      return { ...words, action: "pick_model", launcher: name, retry: true, resend: code === "safeguards" };
  }
  return null;
}

// ── the store ───────────────────────────────────────────

interface ReadinessState {
  readiness: Readiness | null;
  /** The hub answered 404: an older hub, the page as before. */
  unsupported: boolean;
  probing: boolean;
  /** "Try it" got no answer (the hub took too long, the network dropped, an error): what to say instead of a result; "" none. */
  probeError: string;
  at: number;
  /** A request has finished (answered or failed): before it, "no readiness" means "not known yet". */
  tried: boolean;
}

let rs: ReadinessState = { readiness: null, unsupported: false, probing: false, probeError: "", at: 0, tried: false };
const listeners = new Set<() => void>();
let inflight: Promise<void> | null = null;
// Every request's number: an answer lands only if no later request has answered first (a forced ask after a change
// must not be overwritten by one sent before it).
let asked = 0;
let answered = 0;
// Bumped on scope changes (assistant manager / credential) and resets so superseded in-flight answers never land.
let epoch = 0;
// Tracks the latest active "Try it" probe within the current epoch so overlapping probes cannot clobber each other.
let probeSeq = 0;
let activeProbe = 0;
// true until this tick ends after a request is made: what a forced ask may still share
let issuing = false;
let watchingScope = false;
let activeScope = "";

const currentOwner = () => {
  try {
    return typeof credentialOwner === "function" ? credentialOwner() : "";
  } catch {
    return "";
  }
};
const currentManager = () => {
  try {
    return typeof shownManager === "function" ? shownManager() : "";
  } catch {
    return "";
  }
};
const currentScope = () => `${currentOwner()}\u0000${currentManager()}`;

function clearReadiness() {
  epoch++;
  answered = asked;
  activeProbe = 0;
  issuing = false;
  invalidateInFlightGets(READINESS_PATH);
  inflight = null;
  if (!rs.readiness && !rs.unsupported && !rs.probing && !rs.probeError && rs.at === 0 && !rs.tried) return;
  rs = { readiness: null, unsupported: false, probing: false, probeError: "", at: 0, tried: false };
  listeners.forEach((l) => l());
}

function syncScope() {
  const next = currentScope();
  if (next === activeScope) return;
  activeScope = next;
  clearReadiness();
}

function watchScope() {
  if (watchingScope) return;
  activeScope = currentScope();
  watchingScope = true;
  try {
    if (typeof onCredentialChange === "function") onCredentialChange(syncScope);
  } catch {
    // partial ./api mocks in unit tests omit credential hooks
  }
  try {
    if (typeof onManagerChoice === "function") onManagerChoice(syncScope);
  } catch {
    // partial ./manager-choice mocks in unit tests
  }
}

function subscribeOwner(l: () => void) {
  try {
    if (typeof subscribeCredentialOwner === "function") return subscribeCredentialOwner(l);
    if (typeof onCredentialChange === "function") return onCredentialChange(l);
  } catch {
    // partial ./api mocks in unit tests omit credential hooks
  }
  return () => {};
}

function subscribeManager(l: () => void) {
  try {
    if (typeof onManagerChoice === "function") return onManagerChoice(l);
  } catch {
    // partial ./manager-choice mocks in unit tests
  }
  return () => {};
}

function set(patch: Partial<ReadinessState>) {
  rs = { ...rs, ...patch };
  listeners.forEach((l) => l());
}

/** How long a fetched answer is good for before a visit asks again. */
const FRESH_MS = 5_000;
const BLOCKED_RETRY_MS = 2_000;
const BLOCKED_RETRY_MAX_MS = 60_000;

/** The hub's own limit for "Try it": working out what the chat's next turn runs (readinessTargetWait, 20 s), the
 *  one-word check (healthCheckTimeout, 170 s; the node's own bound is 150 s) and then the node's self-check
 *  (readinessWaitGet, 12 s). The read waits past it (`pastHub`), so a slow check still ends in its result (#1892). */
export const PROBE_HUB_MS = 202_000;

/**
 * Asks the hub again (a visit, a machine coming or going, after a failure, "Try it"'s probe). `force` asks even with a
 * fresh answer and shares only a request made in this same tick (every gate on the page asking at once); `changed` always
 * asks anew. An answer already in flight may have been worked out before the change, so neither takes it. The rest share
 * the one in flight (each can hold a node self-check for seconds).
 */
export function refreshReadiness(o: { force?: boolean; probe?: boolean; changed?: boolean } = {}): Promise<void> {
  watchScope();
  syncScope();
  if (!o.probe && !o.force && !o.changed && Date.now() - rs.at < FRESH_MS) return Promise.resolve();
  if (inflight && !o.probe && !o.changed && (!o.force || issuing)) return inflight;
  const myEpoch = epoch;
  const myScope = activeScope;
  const myProbe = o.probe ? ++probeSeq : 0;
  if (o.probe) {
    activeProbe = myProbe;
    set({ probing: true, probeError: "" });
  }
  if (!o.probe) {
    issuing = true;
    queueMicrotask(() => {
      if (epoch === myEpoch) issuing = false;
    });
  }
  const mine = ++asked;
  const stillCurrent = () => myEpoch === epoch && myScope === currentScope();
  // a probe lands while it remains the active probe in the current scope/epoch, even if a plain refresh answered meanwhile
  const lands = () => stillCurrent() && (o.probe ? myProbe === activeProbe : mine > answered) && ((answered = Math.max(answered, mine)), true);
  const p = (o.probe ? api<Readiness>(`${READINESS_PATH}?probe=1`, { timeout: pastHub(PROBE_HUB_MS), dedupe: false }) : api<Readiness>(READINESS_PATH, { dedupe: !o.force && !o.changed }))
    .then((r) => {
      // a newer answer replaces a failed try's words, as it replaces a try's result
      if (!lands()) return;
      set({ readiness: r, unsupported: false, probeError: "", at: Date.now() });
    })
    .catch((e) => {
      // 404: an older hub; 503 assistant_offline and the rest: keep what was there, ask again next time
      if (e instanceof ApiError && e.status === 404 && lands()) set({ unsupported: true, readiness: null, at: Date.now() });
      // "Try it" ends in words either way: a try that got no answer says why, and an earlier try's result is not shown for it
      else if (o.probe && stillCurrent() && myProbe === activeProbe && !isAbort(e)) set({ probeError: errorText(e) || t("lib-api.hub_no_response") });
    })
    .finally(() => {
      if (o.probe && stillCurrent() && myProbe === activeProbe) set({ probing: false });
      if (stillCurrent() && !rs.tried) set({ tried: true });
      if (inflight === p) inflight = null;
    });
  if (!o.probe) inflight = p;
  return p;
}

/** The send button stands in for a missing step: asks the hub again at growing intervals (2 s up to a minute), so an old
 *  answer does not hold it after the step is done; an unanswered ask keeps the last value and is tried again. Hidden
 *  pages skip the ask. Returns the stop. */
export function retryWhileBlocked(): () => void {
  let n = 0;
  let timer: ReturnType<typeof setTimeout>;
  let stopped = false;
  const schedule = () => {
    timer = setTimeout(() => {
      n++;
      const ask = document.visibilityState === "hidden" ? Promise.resolve() : refreshReadiness();
      void ask.finally(() => {
        if (!stopped) schedule();
      });
    }, Math.min(BLOCKED_RETRY_MAX_MS, BLOCKED_RETRY_MS * 2 ** n));
  };
  schedule();
  return () => {
    stopped = true;
    clearTimeout(timer);
  };
}

function subscribe(l: () => void) {
  watchScope();
  listeners.add(l);
  return () => {
    listeners.delete(l);
  };
}

/**
 * Something the readiness depends on changed here (a computer added, confirmed or removed, a provider saved or given to
 * the main conversation): ask again now so the card follows without a reload (5.1 "When the client refetches"). Nothing on a
 * hub without readiness.
 */
export function readinessChanged(): Promise<void> {
  if (!hubHas(getState().features, READINESS_FEATURE)) return Promise.resolve();
  return refreshReadiness({ changed: true });
}

/** The first answer is still on its way (a hub with readiness that has not answered or failed yet). */
export function readinessPending(): boolean {
  watchScope();
  syncScope();
  return hubHas(getState().features, READINESS_FEATURE) && !rs.unsupported && !rs.readiness && !rs.tried;
}

/** Waits for the request in flight, if any (asks once if none is), so a decision can read the answer. */
export function readinessSettled(): Promise<void> {
  if (!readinessPending()) return Promise.resolve();
  return inflight ?? refreshReadiness({ force: true });
}

/** The readiness this page has now (null before the first answer or on a hub without it). */
export function currentReadiness(): Readiness | null {
  watchScope();
  syncScope();
  return rs.unsupported ? null : rs.readiness;
}

/** For tests: forget everything. */
export function resetReadiness(r: Readiness | null = null) {
  watchScope();
  activeScope = currentScope();
  epoch++;
  answered = asked;
  activeProbe = 0;
  issuing = false;
  invalidateInFlightGets(READINESS_PATH);
  rs = { readiness: r, unsupported: false, probing: false, probeError: "", at: r ? Date.now() : 0, tried: !!r };
  inflight = null;
  listeners.forEach((l) => l());
}

/**
 * The main conversation's readiness, or null on a hub without it (and until the first answer). Asked on a visit, when
 * the machines change (one added or confirmed, one going offline or coming back) and when the window comes back into view.
 */
export function useReadiness(enabled = true): { readiness: Readiness | null; probing: boolean; probeError: string; pending: boolean } {
  // a page that never shows the card (an agent session, a side panel) does not ask
  const supported = useStore((s) => hubHas(s.features, READINESS_FEATURE)) && enabled;
  // a computer confirmed (trust pending → omitted) changes the computer step as much as one coming online
  const machines = useStore((s) => s.machines.map((m) => `${m.id}:${m.online ? 1 : 0}:${m.trust ?? ""}`).join(","));
  const manager = useSyncExternalStore(subscribeManager, currentManager, currentManager);
  const owner = useSyncExternalStore(subscribeOwner, currentOwner, currentOwner);
  const scope = `${owner}\u0000${manager}`;
  const s = useSyncExternalStore(subscribe, () => rs, () => rs);
  const prev = useRef({ scope, machines, mounted: false });
  useEffect(() => {
    const scopeOnly = prev.current.mounted && prev.current.scope !== scope && prev.current.machines === machines;
    prev.current = { scope, machines, mounted: true };
    if (!supported) return;
    return whenStartupSidebar(() => { void refreshReadiness(scopeOnly ? {} : { force: true }); });
  }, [supported, machines, scope]);
  useEffect(() => {
    if (!supported) return;
    const on = () => {
      if (isMainFirstScreenPending()) return;
      if (document.visibilityState === "visible") void refreshReadiness();
    };
    document.addEventListener("visibilitychange", on);
    window.addEventListener("focus", on);
    return () => {
      document.removeEventListener("visibilitychange", on);
      window.removeEventListener("focus", on);
    };
  }, [supported]);
  if (!supported || s.unsupported) return { readiness: null, probing: false, probeError: "", pending: false };
  return { readiness: s.readiness, probing: s.probing, probeError: s.probeError, pending: !s.readiness && !s.tried };
}
