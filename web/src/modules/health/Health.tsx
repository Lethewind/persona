// "Health" (docs/assistant/health.md, #2691): the health space, apart from Persona's other conversations like ChatGPT's Health. `/health`
// opens its home immediately (#13273); `/health/new` is an alias for it, the new conversation page
// (what it is, where its data comes from, suggested questions, its past conversations, its memory); `/health/<id>` one of its conversations. Its conversations run in a directory of their own on the assistant's machine,
// so the assistant's other conversations don't see them and its memory is its own (`?space=health`).
import { lazy, Suspense, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, enc, errorText } from "../../lib/api";
import { dropPick, NEW_CONVERSATION, pickedEffort, pickedExecutionRoute, pickedLauncher, pickedModel, pickedServiceTier } from "../../lib/assistant-chat";
import { ASSISTANT_START_SERVICE_TIER_FEATURE } from "../../lib/assistant-models";
import { useHealthWorkspaceLab } from "../../lib/labs-health-workspace";
import { ago } from "../../lib/format";
import { memoryEntries, type MemoryEntry, type MemoryFile } from "../../lib/memory";
import { sendDraft } from "../../lib/drafts";
import { noteSent } from "../../lib/outbox";
import { plainMarkdown } from "../../lib/plain-markdown";
import { href, navigate, onLinkClick } from "../../lib/router";
import type { ModulePageProps } from "../../core/module-host";
import { hubHas, onHubEvent, useStore } from "../../lib/store";
import { chosenManager, noteConversation, onDefaultManager } from "../../lib/manager-choice";
import { HEALTH_TRACK, loadTracks, useTrack } from "../../lib/tracks";
import type { AssistantInfo, Session } from "../../lib/types";
import { Button, Dialog, EASE, IconButton, Loading, Menu, toast, useMenu } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { DisclosureSection } from "../../ui/DisclosureSection";
import { useChatSurface } from "../../views/chat/chat-surface";
import type { Outgoing } from "../../lib/composer-outgoing";
import { AssistantModelPill } from "../../views/chat/ModelPill";
import { lazyOverlay } from "../../views/LazyOverlay";
import { conversationTitle, newestFirst } from "../../views/assistant/conversations";
import { healthRoute } from "./health-route";
import { HealthReports } from "./HealthReports";
import { HealthToday } from "./HealthToday";
import { HealthItemsAsk, HealthItemsEditor } from "./HealthItems";
import { useHealthItems } from "./useHealthItems";
import { REPORT_FILES, startHealthConversation, uploadReports } from "./reports";
import { HEALTH_CHIP, HEALTH_PINK, healthPrompts } from "./health-starter";
import { Empty, SectionTitle } from "../../views/assistant/parts";
import { ChatEmptyHead, ChatEmptyNote, STARTER_CHIPS } from "../../views/chat/ChatEmptyState";
import { t } from "../../i18n";

export const HEALTH_SPACE = "health";

export { healthRoute } from "./health-route";

const HealthWorkspace = lazy(() => import("./HealthWorkspace").then((m) => ({ default: m.HealthWorkspace })));
const HealthDispatchDialog = lazyOverlay(() => import("./HealthDispatchDialog").then((m) => m.HealthDispatchDialog));

const SUGGESTIONS = healthPrompts();

/** The space's conversations, newest first, and the machine they run on (GET /api/v1/assistant?space=health). The
 *  space is the default manager's whichever manager the Persona page shows (`?space=` names none, docs/assistant/managers.md):
 *  its machine is its own answer's, not the shown manager's. */
function useHealthConversations() {
  const [list, setList] = useState<Session[] | null>(null);
  const [mainSid, setMainSid] = useState<string>();
  const [mid, setMid] = useState<string | undefined>(undefined);
  const [error, setError] = useState("");
  const seq = useRef(0);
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
  const merged = useMemo(() => {
    if (!list) return null;
    const by = new Map(list.map((s) => [s.session_id, s]));
    for (const s of live ?? []) if (s.space === HEALTH_SPACE) by.set(s.session_id, { ...by.get(s.session_id), ...s });
    return newestFirst([...by.values()].filter((s) => !s.archived));
  }, [list, live]);
  return { list: merged, mainSid, mid, error, reload: load };
}

/** The module's page (module.ts): its address' segments after /health, as the router used to read them. A message
 *  link's `at` is read from the current address so the conversation opens at that message. */
export function HealthPage({ path, onToggleSidebar }: ModulePageProps) {
  const enabled = useHealthWorkspaceLab();
  const [starterDraftKey, setStarterDraftKey] = useState("health-new");
  const at = new URLSearchParams(location.search).get("at") ?? undefined;
  const fresh = path[0] === "new" && !path[1];
  const sid = fresh ? undefined : path[0] || undefined;
  const toggleSidebar = onToggleSidebar ?? (() => {});
  if (enabled) {
    return (
      <Suspense fallback={<div className="flex h-full items-center justify-center"><Loading /></div>}>
        <HealthWorkspace sid={sid} fresh={fresh} at={at} onToggleSidebar={toggleSidebar} starterDraftKey={starterDraftKey} onStarterDraftKey={setStarterDraftKey} />
      </Suspense>
    );
  }
  return <Health key={sid ?? (fresh ? "new" : "")} sid={sid} fresh={fresh} at={at} onToggleSidebar={toggleSidebar} starterDraftKey={starterDraftKey} />;
}

function Health({ sid, fresh, at, onToggleSidebar, starterDraftKey }: { sid?: string; fresh: boolean; at?: string; onToggleSidebar: () => void; starterDraftKey: string }) {
  if (sid) return <HealthConversation sid={sid} at={at} onToggleSidebar={onToggleSidebar} />;
  return <HealthHome fresh={fresh} onToggleSidebar={onToggleSidebar} draftKey={starterDraftKey} />;
}

/** A health conversation's header (#13273): New returns to the home, the clock lists the space's past conversations. */
function HealthChatActions({ sid, list, ongoing }: { sid: string; list: Session[] | null; ongoing: boolean }) {
  const menu = useMenu();
  const items = (list ?? []).map((s) => ({
    key: s.session_id,
    label: conversationTitle(s),
    hint: s.updated_at ? ago(s.updated_at) : undefined,
    checked: s.session_id === sid,
    onSelect: () => navigate(healthRoute({ sid: s.session_id })),
  }));
  return (
    <>
      {items.length > 0 && <IconButton icon="clock" label={t("health.history")} onClick={menu.open} active={Boolean(menu.anchor)} />}
      <IconButton icon="compose" label={t("health.new_chat")} onClick={() => navigate(healthRoute({ fresh: ongoing }))} />
      {menu.anchor && <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={320} header={t("health.recent")} items={items} />}
    </>
  );
}

/** One of the space's conversations, on the space's machine (its list says which); a list that could not be read
 *  says why, with Retry. */
function HealthConversation({ sid, at, onToggleSidebar }: { sid: string; at?: string; onToggleSidebar: () => void }) {
  const { ChatView, ChatHeaderContribution } = useChatSurface();
  const { list, mainSid, mid: spaceMid, error, reload } = useHealthConversations();
  const mid = list?.find((row) => row.session_id === sid)?.machine_id || spaceMid;
  const [retrying, setRetrying] = useState(false);
  if (!mid && error) {
    const retry = () => {
      setRetrying(true);
      void reload().finally(() => setRetrying(false));
    };
    return (
      <div className="flex h-full flex-col">
        <header className="flex h-14 shrink-0 items-center gap-2 px-3 sm:px-4">
          <IconButton icon="sidebar" label={t("health.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        </header>
        <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-5 text-center" role="alert">
          <p className="max-w-[420px] text-[13px] break-words text-ink-2">{t("health.conversation_load_failed", { error })}</p>
          <Button onClick={retry} busy={retrying} icon="retry">{t("health.retry")}</Button>
        </div>
      </div>
    );
  }
  if (!mid) return <div className="flex h-full items-center justify-center"><Loading /></div>;
  return <ChatView key={sid} mid={mid} sid={sid} assistant placeholder={t("health.ask_placeholder")} onToggleSidebar={onToggleSidebar} headerActions={<ChatHeaderContribution source="module-actions"><HealthChatActions sid={sid} list={list} ongoing={Boolean(mainSid)} /></ChatHeaderContribution>} landAt={at} />;
}

function HealthHome({ fresh, onToggleSidebar, draftKey }: { fresh: boolean; onToggleSidebar: () => void; draftKey: string }) {
  const { Composer } = useChatSurface();
  // a report picked in the box goes to the space's machine, into its reports/
  const { list, mainSid, mid, error, reload } = useHealthConversations();
  const main = list?.find((row) => row.session_id === mainSid && !row.deleted);
  useEffect(() => {
    if (!fresh && main) navigate(healthRoute({ sid: main.session_id }), true);
  }, [fresh, main]);
  const assistant = useStore((s) => s.assistant);
  const startServiceTier = useStore((s) => hubHas(s.features, ASSISTANT_START_SERVICE_TIER_FEATURE));
  const healthTrack = useTrack(HEALTH_TRACK);
  const dispatchEditable = healthTrack?.dispatch_editable === true;
  const healthDispatch = healthTrack?.config?.dispatch ?? null;
  // what Health tracks (#14716): only on a hub that keeps the list; without it Today is drawn as it always was
  const items = useHealthItems();
  const [editing, setEditing] = useState(false);
  const [editingDispatch, setEditingDispatch] = useState(false);
  // the list went (the default manager moved): an open edit of it ends rather than coming back by itself on the new one
  useEffect(() => {
    if (!items.state) setEditing(false);
  }, [items.state]);
  useEffect(() => {
    if (!dispatchEditable) setEditingDispatch(false);
  }, [dispatchEditable]);
  useEffect(() => onDefaultManager((was) => {
    if (!was.settled) return;
    setEditingDispatch(false);
    void loadTracks();
  }), []);
  const pillMid = mid || (!chosenManager() ? assistant?.machine_id : undefined);

  // one conversation per message: the box empties at once (Composer), so a second send would start a second one
  const [starting, setStarting] = useState(false);
  const start = async (out: Outgoing): Promise<boolean> => {
    setStarting(true);
    const launcher = pickedLauncher(NEW_CONVERSATION);
    const route = pickedExecutionRoute(NEW_CONVERSATION);
    try {
      const r = await startHealthConversation({
        ...route,
        prompt: out.text,
        images: out.images.length ? out.images : undefined,
        launcher,
        model: launcher || route ? pickedModel(NEW_CONVERSATION) : undefined,
        effort: pickedEffort(NEW_CONVERSATION),
        service_tier: startServiceTier ? pickedServiceTier() : undefined,
      });
      noteConversation(r.session.session_id, undefined);
      noteSent(r.session.machine_id, r.session.session_id, out);
      dropPick(NEW_CONVERSATION);
      navigate(healthRoute({ sid: r.session.session_id }));
      return true;
    } catch (e) {
      toast(t("health.start_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      setStarting(false);
    }
  };
  // "Upload a checkup report": picked files go to reports/ and their conversation starts by itself
  const picker = useRef<HTMLInputElement>(null);
  const [uploading, setUploading] = useState(false);
  const upload = async (files: File[]) => {
    if (!mid || !files.length) return;
    setUploading(true);
    try {
      await start({ text: await uploadReports(mid, files, HEALTH_SPACE), images: [] });
    } catch (e) {
      toast(t("health.report_failed", { error: errorText(e) }), "error");
    } finally {
      setUploading(false);
    }
  };
  // a prompt fills the box, as the main chat's do, and is not sent: its example (a weight) is the user's to change
  const fill = (text: string) => sendDraft(draftKey, { type: "replace", text });

  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("health.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        <h1 className="flex min-w-0 flex-1 items-center gap-2 truncate text-[14px] font-semibold text-ink">
          <Icon name="heart" size={14} style={{ color: HEALTH_PINK }} />
          {t("health.title")}
        </h1>
        {dispatchEditable && (
          <IconButton
            icon="gear"
            label={t("health.dispatch_edit")}
            onClick={() => setEditingDispatch(true)}
            active={editingDispatch}
            testId="health-dispatch-trigger"
          />
        )}
        {items.enabled && <IconButton icon="sliders" label={t("health.items_edit")} onClick={() => setEditing(true)} disabled={!items.state} active={editing} />}
        <IconButton icon="retry" label={t("health.refresh")} onClick={() => void reload()} />
      </header>
      {items.enabled && <HealthItemsEditor items={items} open={editing && Boolean(items.state)} onClose={() => setEditing(false)} />}
      {dispatchEditable && editingDispatch && healthTrack && (
        <HealthDispatchDialog open={editingDispatch} track={healthTrack} mid={pillMid} onClose={() => setEditingDispatch(false)} />
      )}
      <div className="min-h-0 flex-1 overflow-y-auto">
        <div className="mx-auto max-w-[760px] px-4 py-6 sm:px-8" style={{ animation: `fade-up 320ms ${EASE} backwards` }}>
          {items.enabled && items.ask && <HealthItemsAsk items={items} />}
          <HealthToday items={items.enabled ? { kinds: items.shown, error: items.error, reload: items.reload } : undefined} />
          {/* the starter (health-starter.ts): the main chat's head, Health's prompts and its upload, where the data comes from */}
          <div className="mb-5 flex flex-col items-center text-center" data-testid="health-starter">
            <ChatEmptyHead icon="heart" iconColor={HEALTH_PINK} title={t("health.starter_title")} subtitle={t("health.starter_body")} />
            <div className={STARTER_CHIPS}>
              {SUGGESTIONS.map((s) => (
                <button key={s} type="button" onClick={() => fill(s)} className={HEALTH_CHIP}>{s}</button>
              ))}
              <button type="button" disabled={uploading || !mid} onClick={() => picker.current?.click()} data-testid="health-starter-upload" className={`${HEALTH_CHIP} inline-flex items-center gap-1.5`}>
                <Icon name="upload" size={13} className="shrink-0" style={{ color: HEALTH_PINK }} />
                {uploading ? t("health.report_uploading") : t("health.report_upload")}
              </button>
            </div>
            <ChatEmptyNote icon="smartphone">{t("health.starter_phone")}</ChatEmptyNote>
          </div>

          <Composer
            draftKey={draftKey}
            placeholder={t("health.ask_placeholder")}
            machineId={mid}
            uploadDest={HEALTH_SPACE}
            onSend={start}
            disabled={starting}
            autoFocus
            commands={[]}
            trailing={pillMid && !starting ? (
              <AssistantModelPill
                machineId={pillMid}
                defaultDispatch={healthDispatch}
                fixedMachine
                useDefaultManager
                excludeExternal
              />
            ) : undefined}
          />
          <input ref={picker} type="file" multiple hidden accept={REPORT_FILES} data-testid="health-report-input" onChange={(e) => void upload(Array.from(e.target.files ?? [])).finally(() => (e.target.value = ""))} />

          {/* reports, chats and memory show once they have something (or failed to load); nothing yet is not three empty cards */}
          <HealthReports mid={mid} unavailable={error} version={0} quiet />

          {(list ? list.length > 0 : Boolean(error)) && (
            <section className="mt-7">
              <SectionTitle>{t("health.recent")}</SectionTitle>
              {error && list === null && <Empty icon="info" title={t("health.load_failed")}>{error}</Empty>}
              {list && list.length > 0 && (
                <div className="divide-y divide-line overflow-hidden rounded-card bg-surface shadow-card">
                  {list.map((s) => <HealthRow key={s.session_id} s={s} />)}
                </div>
              )}
            </section>
          )}

          <HealthMemory />

          <section className="mt-7 mb-4 overflow-hidden rounded-card bg-surface shadow-card">
            <DisclosureSection lazy chevron="end" bodyId="health-sources-privacy" headerClassName="flex min-h-11 w-full min-w-0 items-center gap-2 px-4 text-left transition-colors hover:bg-hover" bodyClassName="px-4 pb-4"
              header={<span className="min-w-0 flex-1 text-meta font-medium text-ink">{t("health.sources_privacy")}</span>}>
              <dl className="text-[12px] leading-relaxed text-ink-3">
                <dt className="mt-2 text-[13px] font-medium text-ink">{t("health.source_phone")}</dt><dd>{t("health.source_phone_body")}</dd>
                <dt className="mt-2 text-[13px] font-medium text-ink">{t("health.source_write")}</dt><dd>{t("health.source_write_body")}</dd>
                <dt className="mt-2 text-[13px] font-medium text-ink">{t("health.source_upload")}</dt><dd>{t("health.source_upload_body")}</dd>
              </dl>
              <ul className="mt-3 list-disc space-y-1 pl-5 text-[12.5px] leading-relaxed text-ink-2">
                <li>{t("health.privacy_separate")}</li>
                <li>{t("health.privacy_memory")}</li>
                <li>{t("health.privacy_where")}</li>
                <li>{t("health.privacy_doctor")}</li>
              </ul>
            </DisclosureSection>
          </section>
        </div>
      </div>
    </div>
  );
}

function HealthRow({ s }: { s: Session }) {
  const route = healthRoute({ sid: s.session_id });
  const last = plainMarkdown(s.last_text);
  return (
    <a href={href(route)} onClick={(e) => onLinkClick(e, route)} className="flex min-w-0 items-center gap-3 px-4 py-2.5 transition-colors hover:bg-hover">
      <span className="flex size-8 shrink-0 items-center justify-center rounded-full bg-inset text-accent-ink"><Icon name="heart" size={13} /></span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-[13.5px] font-medium text-ink">{conversationTitle(s)}</span>
        {last && <span className="block truncate text-[12px] text-ink-3">{last}</span>}
      </span>
      {s.updated_at && <span className="shrink-0 text-[11.5px] text-ink-3 tabular-nums">{ago(s.updated_at)}</span>}
    </a>
  );
}

/** The health space's own memory: what it remembers about you, apart from Persona's (view and delete). */
function HealthMemory() {
  const [files, setFiles] = useState<MemoryFile[] | null>(null);
  const [error, setError] = useState("");
  const [open, setOpen] = useState<MemoryEntry | null>(null);
  const [busy, setBusy] = useState(false);
  const seq = useRef(0);
  const load = useCallback(async () => {
    const n = ++seq.current;
    try {
      const r = await api<{ files: MemoryFile[] }>(`/assistant/memory?space=${HEALTH_SPACE}`);
      if (n !== seq.current) return;
      setFiles(r.files ?? []);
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
        setFiles(null);
        setError("");
        setOpen(null);
        void load();
      }),
    ];
    return () => {
      seq.current++;
      stops.forEach((stop) => stop());
    };
  }, [load]);
  const entries = useMemo(() => memoryEntries(files ?? []), [files]);

  const remove = async (e: MemoryEntry) => {
    setBusy(true);
    try {
      await api(`/assistant/memory/${enc(e.file.name)}?space=${HEALTH_SPACE}`, { method: "DELETE" });
      toast(t("health.memory_deleted", { title: e.title }), "ok");
      setOpen(null);
      await load();
    } catch (err) {
      toast(errorText(err), "error");
    } finally {
      setBusy(false);
    }
  };

  // nothing yet (or still reading) is not drawn on the home (#36574); a failed read is
  if (!error && entries.length === 0) return null;
  return (
    <section className="mt-7">
      <SectionTitle right={entries.length > 0 ? <span className="text-[11.5px] text-ink-3 tabular-nums">{t("health.memory_count", { count: entries.length })}</span> : undefined}>{t("health.memory")}</SectionTitle>
      <div className="overflow-hidden rounded-card bg-surface shadow-card">
        {files === null && !error ? (
          <div className="flex justify-center py-6"><Loading /></div>
        ) : entries.length === 0 ? (
          <p className="px-4 py-4 text-[12.5px] leading-relaxed text-ink-3">{error ? t("health.memory_load_failed", { error }) : t("health.memory_empty")}</p>
        ) : (
          <div className="divide-y divide-line">
            {entries.map((e) => (
              <button key={e.file.name} type="button" onClick={() => setOpen(e)} className="flex w-full min-w-0 flex-col items-start px-4 py-2.5 text-left transition-colors hover:bg-hover">
                <span className="w-full truncate text-[13px] font-medium text-ink">{e.title}</span>
                {e.detail && <span className="w-full truncate text-[12px] text-ink-3">{e.detail}</span>}
              </button>
            ))}
          </div>
        )}
      </div>
      <Dialog
        open={open !== null}
        onClose={() => setOpen(null)}
        title={open?.title}
        footer={open && (
          <>
            <Button tone="quiet" onClick={() => setOpen(null)}>{t("health.close")}</Button>
            <Button tone="danger" icon="trash" busy={busy} onClick={() => void remove(open)}>{t("health.memory_delete")}</Button>
          </>
        )}
      >
        <p className="whitespace-pre-wrap text-[13px] leading-relaxed text-ink-2">{open?.body}</p>
      </Dialog>
    </section>
  );
}
