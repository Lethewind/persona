import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { t } from "../../i18n";
import { api, errorText } from "../../lib/api";
import { dropPick, NEW_CONVERSATION, pickedEffort, pickedExecutionRoute, pickedLauncher, pickedModel, pickedServiceTier } from "../../lib/assistant-chat";
import { ASSISTANT_START_SERVICE_TIER_FEATURE } from "../../lib/assistant-models";
import { COMPOSER_INPUT } from "../../lib/dock-focus";
import { sendDraft } from "../../lib/drafts";
import { ago } from "../../lib/format";
import { chosenManager, defaultManager, noteConversation, onDefaultManager } from "../../lib/manager-choice";
import { noteSent } from "../../lib/outbox";
import { navigate } from "../../lib/router";
import { hubHas, onHubEvent, useStore } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { HEALTH_TRACK, listTracks, loadTracks, useTrack, type Track } from "../../lib/tracks";
import type { AssistantInfo, Session } from "../../lib/types";
import { Button, Dialog, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { ChatEmptyHead, ChatEmptyNote, STARTER_CHIPS } from "../../views/chat/ChatEmptyState";
import { HEALTH_STARTER_PROMPTS, HEALTH_STARTER_RETRY, projectHealthStarter } from "../../views/health-starter-placements";
import { useEscapeClose, useModalFocus } from "../../ui/overlay";
import { conversationTitle, newestFirst } from "../../views/assistant/conversations";
import { useChatSurface } from "../../views/chat/chat-surface";
import { EXPAND_COMPOSER_EVENT, type ExpandComposerEventDetail } from "../../core/ui-contracts";
import type { Outgoing } from "../../lib/composer-outgoing";
import { AssistantModelPill } from "../../views/chat/ModelPill";
import { useHealthDashboardLab } from "../../lib/labs-health-dashboard";
import { healthRoute } from "./health-route";
import { HealthDashboard } from "./HealthDashboard";
import { HEALTH_CHIP, HEALTH_PINK, healthPrompts } from "./health-starter";
import { HealthSummary } from "./HealthToday";
import { REPORT_FILES, startHealthConversation, uploadReports } from "./reports";
import { useHealthIntake } from "./useHealthIntake";
import { useHealthItems } from "./useHealthItems";
import "./health-workspace.css";

const HEALTH_SPACE = "health";

/** The space's conversations, newest first, and the machine they run on (GET /api/v1/assistant?space=health). The
 *  space is the default manager's whichever manager the Persona page shows (`?space=` names none, docs/assistant/managers.md):
 *  its machine is its own answer's, not the shown manager's. */
function useHealthConversations() {
  const [list, setList] = useState<Session[] | null>(null);
  const [mainSid, setMainSid] = useState<string>();
  const [mid, setMid] = useState<string | undefined>(undefined);
  const [created, setCreated] = useState<Session | null>(null);
  const [error, setError] = useState("");
  const seq = useRef(0);
  const lookedUp = useRef(new Set<string>());
  const load = useCallback(async () => {
    const n = ++seq.current;
    try {
      const a = await api<Partial<Pick<AssistantInfo, "machine_id" | "conversations" | "main_session_id">>>(`/assistant?space=${HEALTH_SPACE}`);
      if (n !== seq.current) return;
      for (const c of a.conversations ?? []) noteConversation(c.session_id, undefined);
      setList(a.conversations ?? []);
      setMid(a.machine_id || undefined);
      setMainSid(a.main_session_id);
      setError("");
    } catch (e) {
      if (n !== seq.current) return;
      setError(errorText(e));
    }
  }, []);
  useEffect(() => {
    void load();
    // read again on every hello or settled default-manager move: one that failed while the hub was away, or the space moved meanwhile
    const stops = [
      onHubEvent("hello", () => void load()),
      onDefaultManager((was) => {
        if (!was.settled) return;
        seq.current++;
        lookedUp.current.clear();
        setCreated(null);
        setList(null);
        setMid(undefined);
        setMainSid(undefined);
        setError("");
        void load();
      }),
    ];
    return () => {
      seq.current++;
      stops.forEach((stop) => stop());
    };
  }, [load]);
  // the live sessions of the space's machine bring their titles and last lines
  const live = useStore((s) => (mid ? s.sessions[mid] : undefined));
  const manager = defaultManager();
  useEffect(() => {
    if (!list) return;
    // Older hubs omit the owner on pushed rows. Refresh the authoritative list once
    // per new row instead of treating a same-machine row as proof of ownership.
    const known = new Set(list.map((s) => s.session_id));
    const unknown = live?.filter((s) => s.space === HEALTH_SPACE && !s.manager && !known.has(s.session_id) && !lookedUp.current.has(s.session_id));
    if (!unknown?.length) return;
    for (const s of unknown) lookedUp.current.add(s.session_id);
    void load();
  }, [list, live, load]);
  const merged = useMemo(() => {
    if (!list && !created) return null;
    const by = new Map((list ?? []).map((s) => [s.session_id, s]));
    if (created && !by.has(created.session_id)) by.set(created.session_id, created);
    for (const s of live ?? []) {
      if (s.space === HEALTH_SPACE && (s.manager ? s.manager === manager : by.has(s.session_id))) {
        by.set(s.session_id, { ...by.get(s.session_id), ...s });
      }
    }
    return newestFirst([...by.values()]);
  }, [list, live, manager, created]);
  return { list: merged, mainSid, mid: mid ?? created?.machine_id, error, reload: load, setCreated };
}

export function HealthWorkspace({ sid, fresh, at, onToggleSidebar, starterDraftKey, onStarterDraftKey }: {
  sid?: string;
  fresh?: boolean;
  at?: string;
  onToggleSidebar: () => void;
  starterDraftKey?: string;
  onStarterDraftKey?: (key: string) => void;
}) {
  const { ChatView, Composer, ChatHeaderContribution } = useChatSurface();
  const { list, mainSid, mid, error, reload, setCreated } = useHealthConversations();
  const items = useHealthItems();
  const intake = useHealthIntake();
  const cachedTrack = useTrack(HEALTH_TRACK);
  const assistantMid = useStore((s) => s.assistant?.machine_id);
  const startServiceTier = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE));
  const pillMid = mid || (!chosenManager() ? assistantMid : undefined);
  const valid = useMemo(() => list?.filter((s) => !s.archived && !s.deleted), [list]);
  const entryResolved = useRef(false);
  const [autoReady, setAutoReady] = useState(false);
  const [scope, setScope] = useState(0);
  const generation = useRef(0);
  const [scopedTrack, setScopedTrack] = useState<Track>();
  const healthTrack = scope ? scopedTrack : cachedTrack;
  const readScopedTrack = useCallback(() => {
    const current = generation.current;
    void listTracks().then((tracks) => {
      if (mounted.current && current === generation.current) setScopedTrack(tracks.find((track) => track.slug === HEALTH_TRACK));
    }).catch(() => {});
  }, []);
  const mounted = useRef(false);
  useLayoutEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  useEffect(() => {
    if (sid || fresh) {
      entryResolved.current = false;
      setAutoReady(false);
    } else if (!entryResolved.current && valid) {
      entryResolved.current = true;
      const target = valid.find((row) => row.session_id === mainSid) ?? valid[0];
      if (target && mid) navigate(healthRoute({ sid: target.session_id }), true);
      else setAutoReady(true);
    }
  }, [fresh, mainSid, mid, sid, valid]);

  const [dashboard, setDashboard] = useState<boolean | null>(() => {
    const saved = history.state?.healthDashboard;
    return typeof saved === "boolean" ? saved : null;
  });
  const setDashboardOpen = (open: boolean) => {
    setDashboard(open);
    history.replaceState({ ...history.state, healthDashboard: open }, "");
  };
  useEffect(() => {
    // Put the view state on each Health entry so a detail page can return to the same dashboard.
    if (dashboard !== null) history.replaceState({ ...history.state, healthDashboard: dashboard }, "");
  }, [sid, fresh, dashboard]);

  const workspace = useRef<HTMLDivElement>(null);
  const [width, setWidth] = useState(1024);
  useLayoutEffect(() => {
    const el = workspace.current;
    if (!el) return;
    const measure = () => { if (el.clientWidth) setWidth(el.clientWidth); };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(el);
    return () => observer.disconnect();
  }, []);
  const phone = width < 768;
  // the starter's prompts, upload and Retry are placements (#36574): shown by default while this trial is on
  const placements = usePublicUIPlacements();
  const placed = useMemo(() => projectHealthStarter(placements, phone ? "compact" : "regular"), [placements, phone]);
  const trial = useHealthDashboardLab();
  const [strengthSummary, setStrengthSummary] = useState<string | null>(null);
  const showTrial = trial && intake.enabled && items.shown?.includes("strength") === true;
  const enhanced = showTrial && strengthSummary !== null;
  const focusAfterOverlay = useRef(false);
  const dashboardOpen = dashboard ?? (width >= 1024);
  const overlay = dashboardOpen && width < 1024;
  const panel = useRef<HTMLElement>(null);
  useModalFocus(panel, overlay);
  useEscapeClose(overlay, () => setDashboardOpen(false));
  const focusComposer = useCallback(() => {
    const targetContainer = workspace.current;
    if (!targetContainer) return;
    if (targetContainer.querySelector('[data-composer-collapsed="true"]')) {
      window.dispatchEvent(new CustomEvent<ExpandComposerEventDetail>(EXPAND_COMPOSER_EVENT, { detail: { targetContainer } }));
    } else {
      targetContainer.querySelector<HTMLElement>(COMPOSER_INPUT)?.focus({ preventScroll: true });
    }
  }, []);
  useEffect(() => {
    if (overlay || !focusAfterOverlay.current) return;
    // Hand off focus after the overlay returns it to its opener and releases the chat.
    focusAfterOverlay.current = false;
    focusComposer();
  }, [overlay, focusComposer]);

  function focusCoach() {
    if (overlay) {
      focusAfterOverlay.current = true;
      setDashboardOpen(false);
    } else {
      focusComposer();
    }
  }

  function closeDashboard() {
    if (enhanced && !overlay && panel.current?.contains(document.activeElement)) focusComposer();
    setDashboardOpen(false);
  }

  const inFlight = useRef(false);
  const [starting, setStarting] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [reportsVersion, setReportsVersion] = useState(0);
  const [retrying, setRetrying] = useState(false);
  const currentSid = useRef(sid);
  currentSid.current = sid;
  useEffect(() => onDefaultManager((was) => {
    if (!was.settled) return;
    generation.current++;
    onStarterDraftKey?.(`health-new:${defaultManager()}`);
    inFlight.current = false;
    entryResolved.current = false;
    setAutoReady(false);
    setStarting(false);
    setUploading(false);
    setRetrying(false);
    setScope((n) => n + 1);
    setScopedTrack(undefined);
    setDashboard(null);
    if (currentSid.current) navigate(healthRoute(), true, {});
    else history.replaceState({ ...history.state, healthDashboard: null }, "");
    readScopedTrack();
  }), [readScopedTrack, onStarterDraftKey]);

  const send = async (outgoing: Outgoing | File[]): Promise<boolean> => {
    if (inFlight.current) return false;
    const upload = Array.isArray(outgoing);
    if (upload && (!mid || outgoing.length === 0)) return false;
    const origin = location.pathname + location.search;
    const generationAtSend = generation.current;
    const managerAtSend = defaultManager();
    const sameScope = () => generation.current === generationAtSend && defaultManager() === managerAtSend;
    const current = () => mounted.current && sameScope();
    inFlight.current = true;
    setStarting(true);
    setUploading(upload);
    const launcher = pickedLauncher(NEW_CONVERSATION);
    const route = pickedExecutionRoute(NEW_CONVERSATION);
    const model = launcher || route ? pickedModel(NEW_CONVERSATION) : undefined;
    const effort = pickedEffort(NEW_CONVERSATION);
    const serviceTier = startServiceTier ? pickedServiceTier() : undefined;
    try {
      const out = upload ? { text: await uploadReports(mid!, outgoing, HEALTH_SPACE), images: [] } : outgoing;
      if (!sameScope()) return false;
      const { session } = await startHealthConversation({
        ...route,
        prompt: out.text,
        images: out.images.length ? out.images : undefined,
        launcher,
        model,
        effort,
        service_tier: serviceTier,
      });
      // The hub accepted this send even if the user switched layouts while it was starting.
      if (!sameScope()) return true;
      noteConversation(session.session_id, undefined);
      noteSent(session.machine_id, session.session_id, out);
      if (mounted.current) setCreated(session);
      dropPick(NEW_CONVERSATION);
      if (upload && mounted.current) setReportsVersion((n) => n + 1);
      if (location.pathname + location.search === origin) {
        navigate(healthRoute({ sid: session.session_id }));
        if (upload && mounted.current && width < 1024) setDashboardOpen(false);
      }
      return true;
    } catch (e) {
      if (sameScope()) toast(t(upload ? "health.report_failed" : "health.start_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (current()) {
        inFlight.current = false;
        setStarting(false);
        setUploading(false);
      }
    }
  };

  const picker = useRef<HTMLInputElement>(null);
  const uploadButton = (
    <Button icon="upload" disabled={!mid || starting} busy={uploading} onClick={() => picker.current?.click()}>
      {t(uploading ? "health.report_uploading" : "health.report_upload")}
    </Button>
  );
  const actions = <HealthChatActions key={scope} sid={sid} list={valid ?? []} phone={phone} open={dashboardOpen} toggle={() => setDashboardOpen(!dashboardOpen)} />;
  const ready = fresh || autoReady;
  const draftKey = starterDraftKey ?? (scope ? `health-new:${defaultManager()}` : "health-new");
  // a prompt fills the box, as the main chat's do, and is not sent: its example (a weight) is the user's to change
  const pick = (prompt: string) => {
    sendDraft(draftKey, { type: "replace", text: prompt });
    focusComposer();
  };
  const unavailable = Boolean(sid && list && !valid?.some((s) => s.session_id === sid));
  const chatMid = valid?.find((row) => row.session_id === sid)?.machine_id || mid;
  const showChat = sid && chatMid && !unavailable;
  const retry = () => {
    setRetrying(true);
    const atRetry = generation.current;
    void reload().finally(() => { if (atRetry === generation.current) setRetrying(false); });
  };

  return (
    <div ref={workspace} className="health-workspace" data-enhanced={enhanced || undefined} data-dashboard={dashboard === null ? "default" : dashboard ? "open" : "closed"}>
      <div className="health-workspace-layout">
        <div className="health-chat" inert={overlay || undefined}>
          <HealthSummary intake={intake} items={items} strength={enhanced ? strengthSummary : null} open={dashboardOpen} onOpen={() => setDashboardOpen(true)} />
          <div className="health-chat-content">
            {showChat ? (
              <ChatView key={JSON.stringify([chatMid, sid])} mid={chatMid} sid={sid} assistant placeholder={t("health.ask_placeholder")} onToggleSidebar={onToggleSidebar} headerActions={<ChatHeaderContribution source="module-actions">{actions}</ChatHeaderContribution>} landAt={at} />
            ) : (
              <div className="flex h-full flex-col" key={scope}>
                <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
                  <IconButton icon="sidebar" label={t("health.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
                  <h1 className="min-w-0 flex-1 truncate text-sm font-semibold text-ink">{t("health.title")}</h1>
                  {actions}
                </header>
                {ready ? (
                  <div className="health-starter">
                    {/* the starter (health-starter.ts), where the main chat's new-conversation screen is (#36574) */}
                    <div className="min-h-0 shrink overflow-y-auto pt-7">
                      <div className="flex flex-col items-center py-14 text-center" data-testid="health-starter">
                        <ChatEmptyHead icon="heart" iconColor={HEALTH_PINK} title={t("health.starter_title")} subtitle={t("health.starter_body")} />
                        {placed.prompts && (
                          <div className={STARTER_CHIPS}>
                            {healthPrompts().map((prompt) => placed.prompts && (
                              <button key={prompt} type="button" data-ui-placement={HEALTH_STARTER_PROMPTS} onClick={() => pick(prompt)} className={HEALTH_CHIP}>
                                {prompt}
                              </button>
                            ))}
                            {placed.prompts && (
                              <button type="button" data-ui-placement={HEALTH_STARTER_PROMPTS} data-testid="health-starter-upload" disabled={!mid || starting}
                                onClick={() => picker.current?.click()} className={`${HEALTH_CHIP} inline-flex items-center gap-1.5`}>
                                <Icon name="upload" size={13} className="shrink-0" style={{ color: HEALTH_PINK }} />
                                {t(uploading ? "health.report_uploading" : "health.report_upload")}
                              </button>
                            )}
                          </div>
                        )}
                        <ChatEmptyNote icon="smartphone">{t("health.starter_phone")}</ChatEmptyNote>
                        {error && !valid && (
                          <div role="alert" className="mt-3 flex items-center justify-center gap-2 text-xs text-ink-2">
                            <Icon name="info" size={13} className="shrink-0 text-red" />
                            {t("health.history_load_failed")}
                            {placed.retry && (
                              <Button size="sm" tone="quiet" icon="retry" data-ui-placement={HEALTH_STARTER_RETRY} busy={retrying} onClick={retry}>{t("health.retry")}</Button>
                            )}
                          </div>
                        )}
                      </div>
                    </div>
                    <Composer
                      draftKey={draftKey}
                      placeholder={t("health.ask_placeholder")}
                      machineId={mid}
                      uploadDest={HEALTH_SPACE}
                      onSend={send}
                      disabled={starting || overlay}
                      commands={[]}
                      trailing={pillMid && !starting ? (
                        <AssistantModelPill machineId={pillMid} defaultDispatch={healthTrack?.config?.dispatch ?? null} fixedMachine useDefaultManager excludeExternal />
                      ) : undefined}
                    />
                  </div>
                ) : (
                  <div className="min-h-0 flex-1 overflow-y-auto pt-7" role={error || unavailable ? "alert" : "status"}>
                    <div className="flex flex-col items-center py-14 text-center">
                      {unavailable ? (
                        <>
                          <ChatEmptyHead icon="info" title={t("health.conversation_unavailable")} subtitle={t("health.unavailable_body")} />
                          <Button className="mt-4" onClick={() => navigate(healthRoute())}>{t("health.back_to_health")}</Button>
                        </>
                      ) : error ? (
                        <>
                          <ChatEmptyHead icon="info" iconColor="var(--red)" title={t("health.list_load_failed")} subtitle={error} />
                          <Button className="mt-4" onClick={retry} busy={retrying} icon="retry">{t("health.retry")}</Button>
                        </>
                      ) : (
                        <>
                          <Loading />
                          <p className="mt-2.5 text-xs text-ink-3">{t("health.restoring_chat")}</p>
                        </>
                      )}
                    </div>
                  </div>
                )}
              </div>
            )}
          </div>
        </div>
        <HealthDashboard
          key={scope}
          panel={panel}
          overlay={overlay}
          onClose={closeDashboard}
          trial={showTrial}
          enhanced={enhanced}
          onSummary={setStrengthSummary}
          onCoach={focusCoach}
          items={items}
          intake={intake}
          mid={mid}
          error={error}
          reportsVersion={reportsVersion}
          uploadButton={uploadButton}
          healthTrack={healthTrack}
          onTrackChange={scope ? setScopedTrack : undefined}
          pillMid={pillMid}
          reload={() => {
            void reload();
            intake.reload();
            items.reload();
            if (scope) readScopedTrack();
            else void loadTracks();
          }}
        />
        <input ref={picker} type="file" multiple hidden accept={REPORT_FILES} data-testid="health-report-input" onChange={(e) => {
          void send(Array.from(e.currentTarget.files ?? []));
          e.currentTarget.value = "";
        }} />
      </div>
    </div>
  );
}

function HealthChatActions({ sid, list, phone, open, toggle }: { sid?: string; list: Session[]; phone: boolean; open: boolean; toggle: () => void }) {
  const menu = useMenu();
  const [historyOpen, setHistoryOpen] = useState(false);
  const select = (session: Session) => {
    setHistoryOpen(false);
    navigate(healthRoute({ sid: session.session_id }));
  };
  const entries = list.map((s) => ({
    key: s.session_id,
    label: conversationTitle(s),
    hint: s.updated_at ? ago(s.updated_at) : undefined,
    checked: s.session_id === sid,
    onSelect: () => select(s),
  }));
  return (
    <>
      {entries.length > 0 && (
        <IconButton icon="clock" label={t("health.history")} onClick={phone ? () => setHistoryOpen(true) : menu.open} active={Boolean(menu.anchor) || historyOpen} />
      )}
      <IconButton icon="compose" label={t("health.new_chat")} onClick={() => navigate(healthRoute({ fresh: true }))} />
      <button type="button" className="health-dashboard-toggle" aria-label={t("health.dashboard")} aria-controls="health-dashboard" aria-expanded={open} onClick={toggle}>
        <Icon name="gauge" size={15} />
      </button>
      {!phone && menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={320} header={t("health.recent")} items={entries} />}
      <Dialog open={phone && historyOpen} onClose={() => setHistoryOpen(false)} title={t("health.recent")}>
        {entries.map((entry) => (
          <button type="button" className="health-history-row" key={entry.key} onClick={entry.onSelect} aria-current={entry.checked || undefined}>
            <span>{entry.label}</span>
            {entry.hint && <small>{entry.hint}</small>}
            {entry.checked && <Icon name="check" size={14} />}
          </button>
        ))}
      </Dialog>
    </>
  );
}
