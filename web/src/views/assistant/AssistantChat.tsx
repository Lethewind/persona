// What a Persona conversation adds to the chat page (the app's AssistantTopBar): the persona's dot in the header,
// moving with the conversation's state; the header menu's "Details" / "Knowledge" / "Back to main chat" / "Copy info"; the
// conversation's "Compact context", the main conversation's "New main chat", and the strip while it compacts (#1727). Its
// model is the composer's model pill (views/chat/ModelPill.tsx AssistantModelPill, #5033).
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { assistantInfoText, conversationKey, effectiveLauncher, shortModel, usePickedLauncher } from "../../lib/assistant-chat";
import { isBackgroundSupervisor, isBackgroundSupervisorInteraction } from "../../lib/background-supervisor";
import { canStartFreshSession, COMPACT_FEATURE, COMPACT_REQUESTED_EVENT, DONE_RECENT_MS, FAILED_RECENT_MS, NEW_MAIN_FEATURE } from "../../lib/compaction";
import { runtimeFallbackText } from "../../lib/runtime-fallback";
import { personaState } from "../../lib/persona";
import { conversationPage } from "../../lib/conversation-page";
import { lazyPage } from "../../lib/lazy-page";
import { CLEAR_MAIN_FEATURE, useMainClearing } from "../../lib/main-clear";
import { shownManager } from "../../lib/manager-choice";
import { executionMachineId } from "../../lib/mesh";
import { navigate } from "../../lib/router";
import { hubHas, useStore } from "../../lib/store";
import type { Item, Session } from "../../lib/types";
import type { HeaderMenuItem } from "../chat/fixed-chat-placements";
import { copyText, Spinner, type MenuItem } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { assistantContextItems, conversationArchiveItem } from "../ConversationMenu";
import { lazyDialog } from "../LazyOverlay";
import { PageBoundary } from "../PageBoundary";
import { PersonaDot, usePersona } from "./Persona";
import { t } from "../../i18n";

const ModelFallbackCard = lazy(() => import("../chat/ModelFallbackCard").then((m) => ({ default: m.ModelFallbackCard })));

// ── the header ──────────────────────────────────────────

/** The persona's dot beside a Persona conversation's title, in the conversation's state; nothing for the page's mark. */
export function AssistantFace({ session, last }: { session?: Session; last?: Pick<Item, "role" | "kind"> }) {
  const persona = usePersona();
  const conn = useStore((s) => s.conn);
  const machineOnline = useStore((s) => s.machines.find((m) => m.id === (session ? executionMachineId(session) : s.assistant?.machine_id))?.online);
  const waiting = useStore((s) => {
    if (!session) return 0;
    const isMainSession = Boolean(s.assistant?.main && s.assistant.main === session.session_id);
    return s.interactions.filter((i) =>
      (i.machine_id === session.machine_id && i.session_id === session.session_id) ||
      (isMainSession && isBackgroundSupervisorInteraction(s.assistant, i, session.manager)),
    ).length;
  });
  if (!persona.info && !persona.mochi) return null;
  const state = personaState({ online: conn === "online", machineOnline, state: session?.state, interactions: waiting, last });
  return <PersonaDot size={30} state={state} fallback={null} className="-my-1" />;
}

/** The header menu's Persona part: "Details" (the profile), "Knowledge", "Back to main chat", an ordinary conversation's
 *  "Archive" (the sidebar row's action), "Compact context", the main conversation's "Clear context" and "New main chat"
 *  (when the hub can), "Copy info"; `dialogs` goes with them. Empty for an agent. The menu draws them in the phone's
 *  sections and order (views/agent-menu-layout.ts groupAssistantMenu). */
const NewSegmentDialog = lazyDialog(() => import("./NewSegmentDialog").then((m) => m.NewSegmentDialog));
const NewMainDialog = lazyDialog(() => import("./NewMainDialog").then((m) => m.NewMainDialog));
const ConversationProjectDialog = lazyDialog(() => import("./ConversationProjectDialog").then((m) => m.ConversationProjectDialog));

export function useAssistantMenu(session: Session | undefined): { items: MenuItem[]; dialogs: React.ReactNode; newSegment?: { disabled: boolean; open: () => void } } {
  const assistant = useStore((s) => s.assistant);
  const runningMachineId = session ? executionMachineId(session) : "";
  const machine = useStore((s) => (runningMachineId ? s.machines.find((m) => m.id === runningMachineId)?.name ?? "" : ""));
  const canCompact = useStore((s) => hubHas(s.features, COMPACT_FEATURE));
  const canNewMain = useStore((s) => hubHas(s.features, NEW_MAIN_FEATURE));
  const canClear = useStore((s) => hubHas(s.features, CLEAR_MAIN_FEATURE));
  const clearing = useMainClearing(session?.session_id);
  const picked = usePickedLauncher(session ? conversationKey(session.machine_id, session.session_id) : "");
  const isMain = Boolean(session && assistant?.main === session.session_id);
  const supportsSegments = useStore((s) => hubHas(s.features, "assistant_new_segment"));
  const canRotate = supportsSegments && canStartFreshSession(assistant, session);
  const segmentBusy = Boolean(session?.starting || session?.status === "working" || session?.status === "blocked" || session?.compaction?.state === "running");
  const mainScope = session ? JSON.stringify([session.machine_id, session.session_id, session.manager ?? "", isMain, canNewMain, canRotate]) : "";
  const [mainScopeState, setMainScopeState] = useState<{ scope: string; epoch: number }>(() => ({ scope: mainScope, epoch: 1 }));
  const mainEpoch = mainScopeState.scope === mainScope ? mainScopeState.epoch : mainScopeState.epoch + 1;
  if (mainScopeState.scope !== mainScope) {
    setMainScopeState({ scope: mainScope, epoch: mainEpoch });
  }
  const [newMainState, setNewMainState] = useState<{ epoch: number; open: boolean }>({ epoch: mainEpoch, open: false });
  const newMain = newMainState.epoch === mainEpoch && newMainState.open;
  const setNewMain = (open: boolean) => setNewMainState({ epoch: mainEpoch, open });
  const [segmentEpoch, setSegmentEpoch] = useState<number | null>(null);
  const [projectOpen, setProjectOpen] = useState(false);
  if (!session) return { items: [], dialogs: null };
  const launcher = effectiveLauncher({ isMain, picked: session.model_pick?.launcher || picked, session: session.launcher, config: assistant?.launcher });
  const cwd = session.cwd || assistant?.cwd || "~/.persona/assistant";
  const title = !isMain && session.title && session.title !== "Claude Code" ? session.title : undefined;
  const items: MenuItem[] = [
    { key: "profile", label: t("assistant-assistantchat.details"), icon: "person", onSelect: () => navigate({ name: "profile" }) } satisfies HeaderMenuItem<"profile">,
    { key: "kb", label: t("assistant-assistantchat.knowledge"), icon: "book", onSelect: () => navigate({ name: "kb" }) },
    ...(assistant?.main && !isMain ? [{ key: "main", label: t("assistant-assistantchat.back_to_main"), icon: "home" as const, onSelect: () => navigate(conversationPage(assistant.main!, assistant.machine_id, shownManager())) } satisfies HeaderMenuItem<"main">] : []),
    ...(!isMain && !isBackgroundSupervisor(assistant, session.session_id) ? [conversationArchiveItem(session)] : []),
    // The knowledge-base project its new tasks go into (#31854); the main chat hands out every kind of work, so it has none.
    ...(!isMain && !isBackgroundSupervisor(assistant, session.session_id) ? [{ key: "conversation-project", label: t("assistant-conversation-project.menu"), icon: "folder" as const, onSelect: () => setProjectOpen(true) } satisfies HeaderMenuItem<"conversation-project">] : []),
    ...assistantContextItems(session, {
      canCompact, canClearMain: isMain && canClear, canNewMain: isMain && canNewMain,
      clearingMain: clearing, onNewMain: () => setNewMain(true),
    }, false),
    {
      key: "copyinfo",
      label: t("assistant-assistantchat.copy_info"),
      icon: "copy",
      onSelect: () => void copyText(assistantInfoText({ title, isMain, sessionId: session.session_id, machine, machineId: runningMachineId, cwd, launcher, model: shortModel(session.model) || undefined })),
    } satisfies HeaderMenuItem<"copyinfo">,
  ];
  const dialogs = (
    <>
      {isMain && canNewMain && <NewMainDialog open={newMain} onClose={() => setNewMain(false)} session={session} scopeKey={`${mainEpoch}:${mainScope}`} />}
      {canRotate && segmentEpoch === mainEpoch && (
        <NewSegmentDialog key={mainEpoch} open session={session} blocked={segmentBusy}
          onClose={() => setSegmentEpoch(null)} />
      )}
      <ConversationProjectDialog open={projectOpen} conversationId={session.session_id} onClose={() => setProjectOpen(false)} />
    </>
  );
  const newSegment = canRotate ? {
    disabled: segmentBusy,
    open: () => { if (!segmentBusy) setSegmentEpoch(mainEpoch); },
  } : undefined;
  return { items, dialogs, newSegment };
}

// ── Compact context ─────────────────────────────────────

/** How long the strip says "Compacting" after asking, before the hub's word on it arrives. */
const REQUEST_GRACE_MS = 15_000;
const CompactionOutcome = lazyPage(() => import("./CompactionOutcome").then((m) => m.CompactionOutcome));

const MainChatAgentNotice = lazyPage(() => import("./MainChatAgentNotice").then((m) => m.MainChatAgentNotice));

/** Only the main conversation loads the mismatch check; the existing New-main dialog is shared with the header menu. */
function MainChatAgentNoticeHost({ session }: { session: Session }) {
  const isMain = useStore((s) => s.assistant?.main === session.session_id);
  const canNewMain = useStore((s) => hubHas(s.features, NEW_MAIN_FEATURE));
  const [open, setOpen] = useState(false);
  return (
    <>
      {isMain && <Suspense fallback={null}><MainChatAgentNotice session={session} isMain onNewMain={canNewMain ? () => setOpen(true) : undefined} /></Suspense>}
      {isMain && canNewMain && <NewMainDialog open={open} onClose={() => setOpen(false)} session={session} />}
    </>
  );
}

/** Above the composer of an assistant conversation: its runtime fallback (#2455), then the compaction strip. */
export function CompactionStrip({ session, showAssistantNotices = true }: { session: Session; showAssistantNotices?: boolean }) {
  return (
    <>
      {showAssistantNotices && <>
        <MainChatAgentNoticeHost session={session} />
        {session.runtime_fallback && <RuntimeFallbackNote reason={session.runtime_fallback} />}
        {session.model_fallback && <AssistantModelFallback session={session} />}
      </>}
      <Compaction session={session} />
    </>
  );
}

/** The refusal fallback's card in a Persona conversation (#2528): "Back to the configured model", and in the main
 *  conversation the existing "New main chat" too (the same dialog as the menu's). */
function AssistantModelFallback({ session }: { session: Session }) {
  const isMain = useStore((s) => s.assistant?.main === session.session_id);
  const canNewMain = useStore((s) => hubHas(s.features, NEW_MAIN_FEATURE));
  const [open, setOpen] = useState(false);
  const offer = isMain && canNewMain;
  return (
    <>
      <Suspense fallback={null}><ModelFallbackCard session={session} headless onNewMain={offer ? () => setOpen(true) : undefined} /></Suspense>
      {offer && <NewMainDialog open={open} onClose={() => setOpen(false)} session={session} />}
    </>
  );
}

/** The conversation asked for the Agent SDK and runs on the CLI: why (no Node.js 22+, no bridge, no claude). */
export function RuntimeFallbackNote({ reason }: { reason: string }) {
  const text = runtimeFallbackText(reason);
  return (
    <div role="status" title={text} className="flex min-h-8 items-center gap-2 rounded-[12px] bg-orange-tint px-3 py-1 text-[12px] text-orange">
      <Icon name="warning" size={12} stroke={2.2} className="shrink-0" />
      <span className="min-w-0 flex-1 truncate">{text}</span>
    </div>
  );
}

/** Keep progress available immediately. Completion and failure are loaded when the hub reports an outcome. */
function Compaction({ session }: { session: Session }) {
  const mid = session.machine_id;
  const sid = session.session_id;
  const compaction = session.compaction;
  const running = compaction?.state === "running";
  const sessionKey = `${mid}/${sid}`;
  const runKey = compaction ? `${sessionKey}|${compaction.started_at}` : sessionKey;
  const revision = compaction ? `${runKey}|${compaction.state}|${compaction.finished_at ?? ""}|${compaction.error ?? ""}` : runKey;
  const observedRun = useRef<string>(undefined);
  const [requested, setRequested] = useState(false);
  const observedRunning = observedRun.current === runKey;
  const recentlyFinished = compaction && Date.now() - Date.parse(compaction.finished_at ?? "") <=
    (compaction.state === "done" ? DONE_RECENT_MS : FAILED_RECENT_MS);

  useEffect(() => {
    if (running) observedRun.current = runKey;
    let timer: ReturnType<typeof setTimeout> | undefined;
    setRequested(false);
    const on = (e: Event) => {
      const d = (e as CustomEvent<{ mid: string; sid: string }>).detail;
      if (d.mid !== mid || d.sid !== sid) return;
      setRequested(true);
      clearTimeout(timer);
      timer = setTimeout(() => setRequested(false), REQUEST_GRACE_MS);
    };
    window.addEventListener(COMPACT_REQUESTED_EVENT, on);
    return () => {
      window.removeEventListener(COMPACT_REQUESTED_EVENT, on);
      clearTimeout(timer);
    };
  }, [mid, sid, revision, runKey, running]);
  return (
    <>
      {(requested || running) && (
        <div role="status" className="flex items-center gap-2 px-3 py-1 text-xs text-ink-2">
          <Spinner size={12} />
          <span>{t("assistant-assistantchat.compacting")}</span>
        </div>
      )}
      {compaction && !running && (observedRunning || recentlyFinished) && (
        <PageBoundary page="compaction-outcome">
          <Suspense fallback={null}>
            <CompactionOutcome key={revision} sessionKey={sessionKey} compaction={compaction}
              observedRunning={observedRunning} hidden={requested} />
          </Suspense>
        </PageBoundary>
      )}
    </>
  );
}
