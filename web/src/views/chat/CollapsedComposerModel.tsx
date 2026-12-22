// The collapsed Composer capsule's compact model mark (#26163). It resolves the same PillSetup the full
// AgentModelPill / AssistantModelPill use (same store catalogs, pending switch and assistant picks) and renders the
// read-only CollapsedModelSummary. It is mounted only as CollapsibleComposer's `modelSummary`, so it exists solely in
// the collapsed bar; the expanded composer keeps the interactive ModelPill and the model is never duplicated.
import { memo, useEffect } from "react";
import { useStore } from "../../lib/store";
import { usePickedEffort, usePickedLauncher, usePickedModel, usePickedServiceTier, usePickedStartMachine } from "../../lib/assistant-chat";
import { isBackgroundSupervisor } from "../../lib/background-supervisor";
import { executionMachineId } from "../../lib/mesh";
import { launchModelForSession } from "../../lib/new-agent";
import { sessionLauncher } from "../../lib/model-switch";
import {
  ASSISTANT_MODEL_PICK_FEATURE,
  ASSISTANT_START_SERVICE_TIER_FEATURE,
  assistantModelHost,
  assistantPickKey,
  assistantPillView,
  assistantSetup,
  canonicalLauncher,
  findAssistantLauncher,
  type AssistantChat,
} from "../../lib/assistant-models";
import {
  assistantLaunchers,
  mainDefault,
  modelList,
  pendingView,
  pillView,
  readModels,
  sessionModelHost,
  superviseDefault,
  useModelLists,
} from "../../lib/session-models";
import { hubHas } from "../../lib/store";
import { isExecutionProviderId } from "../../lib/execution-id";
import type { AssistantInfo, Session } from "../../lib/types";
import { CollapsedModelSummary } from "./CollapsedModelSummary";

function followsDefaultOf(assistant: AssistantInfo | null, session: Session): boolean {
  return (
    assistant?.main === session.session_id ||
    isBackgroundSupervisor(assistant, session.session_id) ||
    Boolean(assistant?.leaders?.includes(session.session_id)) ||
    session.origin === "task"
  );
}

/**
 * The real node launcher catalog name for an Assistant pill setup, or "" when the resolved launcher is a synthetic
 * passthrough execution-route id (`execution:<channel>:<runtime>`). Those ids are UI picker keys only and must never
 * be sent to a node launcher endpoint or used as a catalog key — the same guard AssistantModelPill applies via
 * `isExecutionProviderId` (#26168 P2 follow-up: an earlier `startsWith("exec:")` check never matched the `execution:`
 * prefix).
 */
export function realAssistantCatalogLauncher(catalogLauncher: string | undefined): string {
  return catalogLauncher && !isExecutionProviderId(catalogLauncher) ? catalogLauncher : "";
}

/** Agent (worker) chat: the same resolution as AgentModelPill without the interactive panel. */
export const CollapsedAgentModel = memo(function CollapsedAgentModel({ session }: { session: Session }) {
  useModelLists();
  const mid = session.machine_id;
  const own = sessionLauncher(session);
  const ownHost = sessionModelHost(session);
  const launchModel = useStore((s) => launchModelForSession(s.launches, session));
  const view = pillView(session, modelList(mid, own, undefined, ownHost), launchModel);
  // Prime the catalog so the compact mark uses the launcher's human model name when the list is available,
  // matching AgentModelPill's first read. Failures stay on the id-based label inside pillView.
  useEffect(() => {
    void readModels(mid, own, { first: true, host: ownHost });
  }, [mid, own, ownHost]);
  // A pending switch is the model the next message runs on; prefer it in the collapsed cue. The session's own launcher
  // is read on its host, as AgentModelPill reads it (a model waiting for the turn is named from that list, #38384).
  const pending = pendingView(session, (name) => (name === own ? modelList(mid, own, undefined, ownHost) : modelList(mid, name)));
  return <CollapsedModelSummary view={pending ?? view} />;
});

/** Assistant (Persona main / manager / leader) chat: the same resolution as AssistantModelPill. */
export const CollapsedAssistantModel = memo(function CollapsedAssistantModel({ session }: { session: Session }) {
  useModelLists();
  const assistant = useStore((s) => s.assistant);
  const kept = useStore((s) => hubHas(s.features, ASSISTANT_MODEL_PICK_FEATURE));
  useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE));
  const startMachine = usePickedStartMachine();
  const mid = (session ? executionMachineId(session) : ((!startMachine && assistant?.machine_id) || "")) || "";
  const isMain = Boolean(assistant && assistant.main === session.session_id);
  const supervisor = Boolean(isBackgroundSupervisor(assistant, session.session_id));
  const followsDefault = Boolean(session && followsDefaultOf(assistant, session));
  const chat: AssistantChat = {
    session,
    isMain,
    followsDefault,
    kept,
    config: assistant?.launcher,
    ...(isMain ? { def: mainDefault(mid) } : supervisor ? { def: superviseDefault(mid) } : {}),
  };
  const key = assistantPickKey(chat);
  usePickedLauncher(key);
  usePickedModel(key);
  usePickedEffort(key);
  usePickedServiceTier();
  const { info } = assistantLaunchers(mid);
  const setup = assistantSetup(chat, info);
  const catalogLauncher = findAssistantLauncher(info, setup.provider)?.name ?? canonicalLauncher(setup.provider);
  // Synthetic passthrough execution-route ids are excluded via the shared helper (see realAssistantCatalogLauncher).
  const realCatalogLauncher = realAssistantCatalogLauncher(catalogLauncher);
  const modelHost = realCatalogLauncher ? assistantModelHost(session, realCatalogLauncher) : undefined;
  const view = assistantPillView(chat, setup, info, realCatalogLauncher ? modelList(mid, realCatalogLauncher, "assistant", modelHost) : {});
  return <CollapsedModelSummary view={view} />;
});

/** Pick the Agent vs Assistant compact summary for a ChatView session. Returns null when the session has no model yet. */
export function CollapsedComposerModel({ session, isAssistantChat }: { session: Session; isAssistantChat: boolean }) {
  if (isAssistantChat) return <CollapsedAssistantModel session={session} />;
  return <CollapsedAgentModel session={session} />;
}
