import { assistantEngineId, assistantSwitchNeeded } from "./assistant-execution";
import { executionProviderId, isExecutionProviderId, parseExecutionProviderId } from "./execution-id";
// What a Persona chat's model pill says (#5033, docs/web/web.md "Model pill and model panel"; docs/assistant/model-config.md
// "A conversation's own model"): the launcher, model and effort its next message runs on, and where that comes from.
// A Persona chat switches models freely: its own pick is kept on the hub (`model_pick`, feature `assistant_model_pick`)
// and holds from the next message on every device, for every Persona chat (#9248); without one the main chat, a leader
// and the background supervisor follow Model configuration › Main chat and another chat keeps what it started with. On an older hub a pick lasts for this page and goes with each message
// (lib/assistant-chat.ts), as before; the new-conversation page's pick goes with the conversation's start. First-screen
// code: the panel's own data is lib/assistant-panel.ts, loaded with the panel.
import { agentId, isMarked, providerAgent, sessionAgent } from "./agent-kind";
import { explicitLauncherModel } from "./compatibility";
import { conversationKey, NEW_CONVERSATION, pickedExecutionRoute, pickedEffort, pickedLauncher, pickedModel, pickedServiceTier, type AssistantLauncher } from "./assistant-chat";
import { effortOfModel, LAUNCHER_DEFAULT_MODEL_ID } from "./launcher-model-reads";
import type { LauncherDefault, UnavailableLauncher } from "./launcher-models";
import { modelDisplayName } from "./model-display";
import { resolveAgyEffortVariant } from "./model-variant-groups";
import { providerTitle } from "./provider-titles";
import { AUTO_EFFORT, currentModelRow, defaultRunsName, pillModel, sessionModelHost, type AssistantLaunchers, type ModelList, type PillView } from "./session-models";
import { speedId, startSpeedTier } from "./session-speed";
import type { ModelPick, Session } from "./types";
import type { TrackDispatchDefaults } from "./tracks";

/** The hub keeps a Persona chat's pick (`model_pick`, PUT / DELETE …/conversations/{id}/model). */
export const ASSISTANT_MODEL_PICK_FEATURE = "assistant_model_pick";

/** The hub accepts a native service tier with a conversation's first message. */
export const ASSISTANT_START_SERVICE_TIER_FEATURE = "assistant_start_service_tier";

/** A Persona chat as its pill sees it. */
export interface AssistantChat {
  /** Absent: the new-conversation page. */
  session?: Session;
  isMain: boolean;
  /** Without a pick, the next message runs on Model configuration › Main chat rather than on what the conversation ran
   *  before: the main conversation, a leader and the background supervisor (hub: sendModel). Absent: the main one only. */
  followsDefault?: boolean;
  /** The default it follows when that is not Main chat's: the background supervisor's own model purpose (`assistant.supervise`,
   *  which follows Main chat until it is set apart). Absent: the one `?purpose=assistant` gave. */
  def?: LauncherDefault | null;
  /** The hub keeps picks (ASSISTANT_MODEL_PICK_FEATURE). */
  kept: boolean;
  /** The assistant's own launcher (AssistantInfo.launcher), for when nothing else says. */
  config?: string;
}

/** Where a chat's setup comes from: its own pick; the default (the main chat, the new-conversation page); or what it
 *  started with (another chat). */
export type SetupSource = "pick" | "default" | "own";

/** What the chat's next message runs on: model absent is the launcher's default entry, effort absent the default's. */
export interface AssistantSetup {
  provider: string;
  runtime?: string;
  channel?: string;
  model?: string;
  effort?: string;
  /** Speed selected for this start, or acknowledged on the running native thread. */
  speed?: string;
  source: SetupSource;
}

/** The key of this page's picks for the chat (an older hub's, the new-conversation page's). */
export const assistantPickKey = (c: Pick<AssistantChat, "session">) => (c.session ? conversationKey(c.session.machine_id, c.session.session_id) : NEW_CONVERSATION);

/** The chat's own pick: `model_pick` on a hub that keeps it, else this page's (an older hub, the new-conversation page). */
export function assistantPick(c: AssistantChat): ModelPick | undefined {
  if (c.session && c.kept) {
    const pick = c.session.model_pick;
    return pick && (pick.launcher || pick.runtime || pick.channel) ? pick : undefined;
  }
  const key = assistantPickKey(c);
  const launcher = pickedLauncher(key);
  const route = pickedExecutionRoute(key);
  if (!launcher && !route) return undefined;
  const out: ModelPick = { launcher: launcher ?? "", ...route };
  const model = pickedModel(key);
  const effort = pickedEffort(key);
  if (model) out.model = model;
  if (effort) out.effort = effort;
  return out;
}

export interface MainChatAgentMismatch {
  configuredLauncher: string;
  configuredAgent: string;
  actualLauncher: string;
  actualAgent: string;
}

// Model configuration prefixes launcher providers; a session names the same launcher without that prefix.
export const canonicalLauncher = (name: string) => name.startsWith("launcher.") ? name.slice("launcher.".length) : name;

/** Looks up a launcher in the assistant catalog by exact name or canonical name without the `launcher.` prefix. */
export function findAssistantLauncher(info: AssistantLaunchers | undefined, name: string | undefined): AssistantLauncher | undefined {
  if (!info || !name || isExecutionProviderId(name)) return undefined;
  return info.launchers.find((l) => l.name === name)
    ?? info.launchers.find((l) => canonicalLauncher(l.name) === canonicalLauncher(name));
}

/** Looks up an unavailable entry in the assistant catalog by exact name or canonical name without the `launcher.` prefix. */
export function findAssistantUnavailable(info: AssistantLaunchers | undefined, name: string | undefined): UnavailableLauncher | undefined {
  if (!info?.unavailable?.length || !name || isExecutionProviderId(name)) return undefined;
  return info.unavailable.find((u) => u.name === name)
    ?? info.unavailable.find((u) => canonicalLauncher(u.name) === canonicalLauncher(name));
}

/** The model a chat's default (`def`) names on `launcher`, which a pick of that launcher with no model runs too: the hub
 *  fills in the purpose's model where its launcher is the one picked (assistant/models/model_pick.go ApplyPick). None where the
 *  default is another launcher's or names no model of its own (`model_source` "launcher": that launcher's default). */
export const followedModel = (def: LauncherDefault | null | undefined, launcher: string): string | undefined =>
  def?.provider && def.model_source !== "launcher" && canonicalLauncher(def.provider) === canonicalLauncher(launcher) ? explicitLauncherModel(def.model) : undefined;

/** The launcher a running Persona session actually uses: its reported launcher, else its runtime instance or non-Claude engine. */
export function sessionActualLauncher(s: Session): string | undefined {
  if (s.launcher) return s.launcher;
  if (s.source_kind === "runtime" && s.source_instance_id) return s.source_instance_id;
  if (s.source_kind === "codex_app_server" || s.source_kind === "codex_history") return "codex";
  const agent = agentId(sessionAgent(s).agent);
  return agent !== "claude" ? agent : undefined;
}

/** Shared catalog host key for an assistant launcher on this conversation: the AGY companion host only for that session's own AGY launcher. */
export function assistantModelHost(session: Session | undefined, provider: string): "agy" | undefined {
  if (!session) return undefined;
  const host = sessionModelHost(session);
  if (!host) return undefined;
  const actual = sessionActualLauncher(session);
  return actual && canonicalLauncher(actual) === canonicalLauncher(provider) ? host : undefined;
}

function configuredAgentOf(
  configuredLauncher: string,
  info: AssistantLaunchers | undefined,
): { agent?: string; launcher?: AssistantLauncher; known: boolean } {
  const launcher = findAssistantLauncher(info, configuredLauncher);
  if (launcher) {
    return {
      agent: agentId(providerAgent(launcher.agent_type || launcher.agent, launcher.name)),
      launcher,
      known: true,
    };
  }
  const unavailable = findAssistantUnavailable(info, configuredLauncher);
  if (unavailable) {
    if (unavailable.kind === "api") return { known: false };
    const raw = providerAgent(unavailable.agent, unavailable.name);
    const bare = canonicalLauncher(unavailable.name);
    const guessed = raw ? agentId(raw) : (bare && isMarked(agentId(bare)) ? agentId(bare) : undefined);
    return { agent: guessed, known: Boolean(guessed) };
  }
  const bare = canonicalLauncher(configuredLauncher);
  const id = agentId(bare);
  if (bare && isMarked(id)) return { agent: id, known: true };
  return { known: false };
}

/** A confirmed default mismatch: both launchers are known and their agent kinds differ. An unloaded list,
 *  an unknown default, another launcher of the same kind, or a conversation's own pick changes nothing. */
export function mainChatAgentMismatch(c: AssistantChat, info: AssistantLaunchers | undefined): MainChatAgentMismatch | undefined {
  const s = c.session;
  const actualLauncher = s ? sessionActualLauncher(s) : undefined;
  if (!s || !(c.followsDefault ?? c.isMain) || !actualLauncher || !info || assistantPick(c)) return undefined;
  const configuredLauncher = (c.def === undefined ? info.def : c.def)?.provider || c.config;
  if (!configuredLauncher || canonicalLauncher(configuredLauncher) === canonicalLauncher(actualLauncher)) return undefined;
  const configured = findAssistantLauncher(info, configuredLauncher);
  if (!configured) return undefined;
  const configuredAgent = agentId(providerAgent(configured.agent_type || configured.agent, configured.name));
  const actualAgent = agentId(sessionAgent(s).agent);
  if (assistantEngineId(configuredAgent) === assistantEngineId(actualAgent) && !assistantSwitchNeeded(s, configured, configuredAgent)) return undefined;
  return { configuredLauncher, configuredAgent, actualLauncher, actualAgent };
}

/** Whether a running default-following conversation runs on an engine/runtime that cannot silently follow the configured
 *  default (including before the assistant catalog finishes loading or when the configured engine is unavailable). */
function runningConnectionProvider(c: AssistantChat, info: AssistantLaunchers | undefined, def: LauncherDefault | null | undefined): string | undefined {
  const s = c.session;
  if (!s || !(c.followsDefault ?? c.isMain)) return undefined;
  const actualLauncher = sessionActualLauncher(s);
  const actualAgent = agentId(sessionAgent(s).agent);
  const configuredLauncher = def?.provider || c.config;
  if (!configuredLauncher) return undefined;
  if (actualLauncher && canonicalLauncher(configuredLauncher) === canonicalLauncher(actualLauncher)) return undefined;
  if (!actualLauncher && actualAgent === "claude") return undefined;
  const cfg = configuredAgentOf(configuredLauncher, info);
  if (!cfg.known || !cfg.agent) return undefined;
  if (assistantEngineId(cfg.agent) === assistantEngineId(actualAgent) && (!cfg.launcher || !assistantSwitchNeeded(s, cfg.launcher, cfg.agent))) return undefined;
  return actualLauncher || actualAgent;
}

/** The setup the chat's next message runs on (as the hub decides it, assistant/start.go sendModel). */
/** Whether `s`, on the default's launcher, was started with what `def` runs: the launcher's own default (the purpose names
 *  no model), or the very model `def` names. Then the model its transcript says answered is the one the default runs,
 *  whatever the gateway calls it, and the pill names that, not the configured name. */
function runsDefault(s: Session, def: LauncherDefault | null | undefined): boolean {
  if (!s.model) return false;
  if (!def?.model || def.model_source === "launcher") return s.requested_model === undefined || s.requested_model === "" || !def?.model || sameId(s.requested_model, def.model);
  return s.requested_model !== undefined && sameId(s.requested_model, def.model);
}

function sameId(a: string | undefined, b: string | undefined): boolean {
  return Boolean(a && b && a.trim().toLowerCase() === b.trim().toLowerCase());
}

/** Mirrors proto.IsExternalLauncher / ExternalLauncherSource: external adapters are disallowed in Health dispatch. */
export function isExternalAssistantLauncher(name?: string, source?: string): boolean {
  if (source === "external") return true;
  return Boolean(name && /^persona_ext_[0-9a-f]{32}$/.test(name.trim()));
}

/** Maps a space's dispatch defaults into a LauncherDefault for a new conversation pill.
 *  Returns undefined when no conversation dispatch field is set, so callers fall back to the global default. */
export function resolveSpaceDispatchDefault(
  dispatch: TrackDispatchDefaults | null | undefined,
  fallback?: LauncherDefault | null,
): LauncherDefault | undefined {
  if (!dispatch) return undefined;
  const launcher = dispatch.launcher?.trim() || "";
  const runtime = dispatch.runtime?.trim() || "";
  const channel = dispatch.channel?.trim() || "";
  const model = dispatch.model?.trim() || undefined;
  const effort = dispatch.effort?.trim() || undefined;
  if (!launcher && !runtime && !channel && !model && !effort) return undefined;
  if (launcher) {
    return { provider: launcher, ...(model ? { model } : {}), ...(effort ? { effort } : {}) };
  }
  if (runtime && channel) {
    return { provider: executionProviderId(channel, runtime), runtime, ...(model ? { model } : {}), ...(effort ? { effort } : {}) };
  }
  if (runtime) {
    return { provider: runtime, runtime, ...(model ? { model } : {}), ...(effort ? { effort } : {}) };
  }
  return {
    ...(fallback ?? {}),
    ...(model ? { model, model_source: undefined } : {}),
    ...(effort ? { effort } : {}),
  };
}

export function assistantSetup(c: AssistantChat, info: AssistantLaunchers | undefined): AssistantSetup {
  const s = c.session;
  const pick = assistantPick(c);
  const tier = s ? s.service_tier : pickedServiceTier();
  const speed = tier ? { speed: speedId(tier) } : {};
  // An Antigravity variant pick carries its effort in the new model ID.
  const sessionEffort = (model?: string) => s?.agent === "agy" && model && model !== s.model ? undefined : s?.effort;
  if (pick) {
    const isAgyPick = s?.agent === "agy" || pick.runtime === "agy" || pick.launcher === "agy";
    const resolved = isAgyPick ? resolveAgyEffortVariant(pick.model, pick.effort) : undefined;
    const misaligned = Boolean(resolved && pick.model && resolved.toLowerCase() !== pick.model.trim().toLowerCase());
    const model = misaligned ? resolved : pick.model;
    const effort = misaligned ? undefined : (pick.effort ?? sessionEffort(pick.model));
    return { provider: pick.launcher || (pick.runtime && pick.channel ? executionProviderId(pick.channel, pick.runtime) : pick.channel || pick.runtime || ""), ...(pick.runtime ? { runtime: pick.runtime } : {}), ...(pick.channel ? { channel: pick.channel } : {}), model, effort, ...speed, source: "pick" };
  }
  const def = c.def === undefined ? info?.def : c.def;
  const mismatch = mainChatAgentMismatch(c, info);
  if (s && mismatch) return { provider: mismatch.actualLauncher, model: s.model || s.requested_model || undefined, effort: s.effort, ...speed, source: "own" };
  const keepRunning = runningConnectionProvider(c, info, def);
  if (s && keepRunning) return { provider: keepRunning, model: s.model || s.requested_model || undefined, effort: s.effort, ...speed, source: "own" };
  if (!s || (c.followsDefault ?? c.isMain)) {
    const actual = s ? sessionActualLauncher(s) : undefined;
    const provider = def?.provider || c.config || actual || "claude";
    const execRoute = parseExecutionProviderId(provider);
    const sameActual = Boolean(s && (s.launcher === provider || (!s.launcher && actual && canonicalLauncher(actual) === canonicalLauncher(provider))));
    const model = (sameActual && s && runsDefault(s, def) ? s.model : undefined) || def?.model || (sameActual ? s?.model : undefined);
    const effort = sessionEffort(model);
    return {
      provider,
      ...(execRoute ? { runtime: execRoute.runtime, channel: execRoute.channel } : {}),
      model,
      effort: c.isMain ? def?.effort || effort : effort ?? (def?.effort || undefined),
      ...speed,
      source: "default",
    };
  }
  // The catalog lists launchers for new Assistant chats. An existing chat can run an Inbox-only or hidden launcher.
  const actual = sessionActualLauncher(s);
  if (!actual && c.config && canonicalLauncher(c.config) !== "claude") return { provider: c.config, source: "own" };
  return { provider: actual || c.config || "claude", model: s.model || s.requested_model || undefined, effort: s.effort, ...speed, source: "own" };
}

/** What the pill draws: the launcher (its name for people), the model as its list names it (none set: what its default
 *  entry runs, else the model it is configured with), the effort and speed. */
export function assistantPillView(c: AssistantChat, setup: AssistantSetup, info: AssistantLaunchers | undefined, e: ModelList): PillView {
  const execRoute = parseExecutionProviderId(setup.provider);
  const launcher = findAssistantLauncher(info, setup.provider);
  const unavailable = launcher ? undefined : findAssistantUnavailable(info, setup.provider);
  const actual = c.session ? sessionActualLauncher(c.session) : undefined;
  const providerBare = execRoute ? execRoute.channel : canonicalLauncher(setup.provider);
  const matchesSession = Boolean(
    !execRoute &&
    c.session && (
      (actual && canonicalLauncher(actual) === providerBare) ||
      (!actual && !launcher && !unavailable && !isMarked(agentId(providerBare)))
    ),
  );
  const launcherEngine = launcher ? providerAgent(launcher.agent_type || launcher.agent, launcher.name) : "";
  const unavailableEngine = unavailable
    ? (unavailable.kind === "api" ? "api" : providerAgent(unavailable.agent, unavailable.name))
    : "";
  const providerMarked = !execRoute && providerBare && isMarked(agentId(providerBare)) ? agentId(providerBare) : "";
  const sessionEng = c.session ? sessionAgent(c.session).agent : "";
  const engine = agentId(
    execRoute?.runtime ||
    launcherEngine ||
    unavailableEngine ||
    e.list?.agent ||
    providerMarked ||
    (matchesSession ? sessionEng : "") ||
    sessionEng,
  );
  // The pill names the model asked for, never what a gateway echoed answering it (#26534): a pick, the default's model,
  // else the model the conversation was started or switched with (`requested_model`, "" for its launcher's default
  // entry, which the list names). Use the transcript only for older nodes or an unresolved default.
  // The setup itself (what the panel ticks and a pick sends) stays as assistantSetup says.
  const s = c.session;
  const rawAsked = s?.requested_model;
  const asked =
    rawAsked &&
    s?.model_pick?.model &&
    s.model_pick.effort &&
    sameId(rawAsked, s.model_pick.model) &&
    (s.agent === "agy" || s.launcher === "agy" || s.model_pick.runtime === "agy" || s.model_pick.launcher === "agy")
      ? (resolveAgyEffortVariant(rawAsked, s.model_pick.effort) ?? rawAsked)
      : rawAsked;
  const shownSetupModel = setup.model && s?.model && setup.model === s.model && asked !== undefined ? asked || undefined : setup.model;
  const sessionModel = setup.source !== "pick" && matchesSession ? (asked !== undefined ? asked || undefined : s?.model) : undefined;
  // a pick with no model runs the model the chat's default names on its launcher, if any
  const activeModel = shownSetupModel || sessionModel || (setup.source === "pick" ? followedModel(c.def === undefined ? info?.def : c.def, setup.provider) : undefined);
  const id = activeModel || explicitLauncherModel(launcher?.model);
  const models = e.list?.models ?? [];
  const row = currentModelRow(models, activeModel) ?? (id !== activeModel ? currentModelRow(models, id) : undefined);
  // no model named (a default that names none, a pick of the default entry): the model that entry runs, never its
  // "Default (recommended)"
  const runs = !activeModel && row?.id === LAUNCHER_DEFAULT_MODEL_ID && defaultRunsName(e.list, id);
  // An empty request follows the launcher default. Only the matching session can fill in an unknown default.
  const fallback = !id && !row && asked === "" && setup.source !== "pick" && matchesSession
    ? explicitLauncherModel(s?.model?.trim()) : undefined;
  const running = fallback && fallback !== LAUNCHER_DEFAULT_MODEL_ID && modelDisplayName(fallback) ? fallback : undefined;
  const shownRow = running ? currentModelRow(models, running) : row;
  const shownModel = activeModel || running;
  const out: PillView = {
    ...(runs ? { model: runs } : pillModel(shownRow, shownModel, id || running)),
    engine,
    provider: providerTitle(launcher ?? unavailable ?? { name: providerBare }),
    loading: e.list === undefined && Boolean(e.loading),
    failed: e.list === undefined && Boolean(e.error),
  };
  if (c.session?.agent_label && matchesSession && engine === agentId(sessionEng)) out.engineLabel = c.session.agent_label;
  // a suffixed id says its effort itself (the runtime is passed none of its own): that is what the next message runs at
  if (setup.effort && setup.effort !== AUTO_EFFORT && !effortOfModel(shownRow, shownModel)) out.effort = setup.effort;
  if (setup.speed && (c.session || startSpeedTier(row, setup.speed))) out.speed = setup.speed;
  return out;
}
