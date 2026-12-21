// Side-question drafts and saved conversations share one right-hand tab strip.
import { useEffect, useId, useMemo, useState } from "react";
import { currentLanguage, t } from "../../i18n";
import { credentialOwner, errorText } from "../../lib/api";
import { sendDraft } from "../../lib/drafts";
import { sessionTitle } from "../../lib/format";
import { askOnTheSide, canAskOnTheSide, isAside, openSideQuestion } from "../../lib/side-chat";
import { sidesAmong } from "../../lib/side-fold";
import { showSide } from "../../lib/side-panel";
import { closeSideQuestion, rememberSideQuestion, replaceSideQuestion, sideDraftKey, sideQuestionDrafts, useSideQuestionTabs } from "../../lib/side-question-tabs";
import { getSession, useStore } from "../../lib/store";
import type { Session } from "../../lib/types";
import { useChildSessions } from "../../lib/use-child-sessions";
import { Button, Loading, Pill, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { PanelHeader } from "../../ui/PanelHeader";
import { TabPanel, Tabs, type TabItem } from "../../ui/Tabs";
import { ChatView } from "../shell/chat/ChatView";
import { Composer, type Outgoing } from "../shell/chat/Composer";

export function SidesPanel({ mid, sid, side, at, onClose }: { mid: string; sid: string; side?: string; at?: string; onClose: () => void }) {
  const parent = useStore(() => getSession(mid, sid));
  const features = useStore((s) => s.features);
  const assistant = useStore((s) => s.assistant);
  // Minimal Assistant rows can omit child totals; opening this panel explicitly asks for its saved questions.
  const kids = useChildSessions(mid, sid, true);
  const sides = useMemo(() => sidesAmong(kids.rows), [kids.rows]);
  const tabs = useSideQuestionTabs(mid, sid);
  const savedDrafts = sideQuestionDrafts(mid, sid);
  const [history, setHistory] = useState(false);
  const body = useId();
  const selected = side === "empty" ? undefined : side ?? tabs.at(-1)?.id;
  const draft = tabs.find((r) => r.id === selected && r.draft);
  const shown = sides.find((s) => s.session_id === selected) ?? (selected ? getSession(mid, selected) : undefined);
  const canCreate = canAskOnTheSide(parent, features, assistant);
  useEffect(() => {
    if (side && side !== "empty" && !side.startsWith("draft:")) rememberSideQuestion(mid, sid, side);
    else if (!side && !tabs.length && sides.length) {
      rememberSideQuestion(mid, sid, sides[0]!.session_id);
      showSide(mid, sid, sides[0]!.session_id);
    }
  }, [mid, sid, side, tabs.length, sides]);
  const close = (id: string) => {
    const next = closeSideQuestion(mid, sid, id);
    if (id === selected) showSide(mid, sid, next ?? "empty");
  };
  const pick = (id: string) => { const draft = savedDrafts.find((r) => r.id === id); rememberSideQuestion(mid, sid, id, draft?.draft, draft?.source); showSide(mid, sid, id); setHistory(false); };
  // the open side questions: the shared in-page tabs (ui/Tabs.tsx), closable; a draft is "New Side Question" until sent
  const items: TabItem<string>[] = tabs.map((tab) => ({
    id: tab.id,
    label: tab.draft ? t("side-question.new") : (sides.find((s) => s.session_id === tab.id) ?? getSession(mid, tab.id))?.title || t("side-question.action"),
  }));
  return <div className="flex min-h-0 flex-1 flex-col" data-side-questions>
    <PanelHeader icon="sideSessions" title={t("side-question.action")} onClose={onClose} />
    <Tabs items={items} value={selected ?? ""} onChange={(id) => showSide(mid, sid, id)} label={t("side-question.tabs")} idBase={body}
      onClose={close} closeLabel={t("side-question.close_tab")} className="shrink-0 px-3"
      end={<div className="flex items-center gap-1">
        {canCreate && <button type="button" aria-label={t("side-question.new")} title={t("side-question.new")} onClick={() => parent && void openSideQuestion(parent)} className="flex size-8 shrink-0 items-center justify-center rounded-control text-ink-2 hover:bg-hover"><Icon name="plus" size={16} /></button>}
        <button type="button" aria-label={t("side-question.history")} title={t("side-question.history")} aria-expanded={history} onClick={() => setHistory(!history)} className="flex size-8 shrink-0 items-center justify-center rounded-control text-ink-2 hover:bg-hover"><Icon name="list" size={16} /></button>
      </div>} />
    {history && <div className="max-h-64 shrink-0 overflow-y-auto border-b border-line p-2" aria-label={t("side-question.history")}>
      {savedDrafts.map((draft) => <button key={draft.id} type="button" onClick={() => pick(draft.id)} className="block w-full truncate rounded-control px-2 py-1.5 text-left text-meta text-ink-2 hover:bg-hover">{t("side-question.new")}</button>)}
      {sides.map((s) => <button key={s.session_id} type="button" onClick={() => pick(s.session_id)} className="block w-full truncate rounded-control px-2 py-1.5 text-left text-meta text-ink-2 hover:bg-hover">{sessionTitle(s)}</button>)}
      {!sides.length && !savedDrafts.length && <p className="p-2 text-meta text-ink-3">{t("chat-teampanel.no_sides")}</p>}
    </div>}
    {selected ? <TabPanel idBase={body} id={selected} className="flex min-h-0 flex-1 flex-col">
      {draft && parent ? <SideQuestionDraft key={draft.id} parent={getSession(mid, draft.source ?? sid) ?? parent} root={sid} id={draft.id} /> : shown ? <>
        {isAside(shown) && <div className="px-3 py-1.5" title={t("chat-teampanel.read_only_hint")}><Pill size="sm">{t("chat-teampanel.read_only")}</Pill></div>}
        {/* a box of its own under the read-only note, so the chat fits the height left and keeps its composer in view (#32531) */}
        <div className="flex min-h-0 flex-1 flex-col">
          <ChatView key={`${mid}/${shown.session_id}`} mid={mid} sid={shown.session_id} embedded embeddedPanel="sides" assistant={shown.assistant || undefined} landAt={shown.session_id === side ? at : undefined} />
        </div>
      </> : <div className="flex flex-1 items-center justify-center"><Loading /></div>}
    </TabPanel> : <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 p-6 text-center text-meta text-ink-3">
      <p>{t("side-question.empty")}</p>{canCreate && <Button tone="quiet" onClick={() => parent && void openSideQuestion(parent)}>{t("side-question.new")}</Button>}
    </div>}
  </div>;
}

function SideQuestionDraft({ parent, root, id }: { parent: Session; root: string; id: string }) {
  const [busy, setBusy] = useState(false);
  const key = sideDraftKey(parent.machine_id, root, id);
  const send = async (out: Outgoing): Promise<boolean> => {
    if (busy || !out.text.trim()) return false;
    if (out.images.length) { toast(t("side-question.text_only"), "error"); return false; }
    const owner = credentialOwner();
    setBusy(true);
    try {
      const result = await askOnTheSide(parent, out.text, currentLanguage(), id);
      if (credentialOwner() !== owner) return false;
      replaceSideQuestion(parent.machine_id, root, id, result.session_id);
      showSide(parent.machine_id, root, result.session_id);
      if (result.send_error) {
        sendDraft(`${parent.machine_id}/${result.session_id}`, { type: "replace", text: out.text });
        toast(t("chat-sessiondialogs.side_not_sent", { error: result.send_error }), "error");
      }
      return true;
    } catch (error) {
      toast(t("chat-sessiondialogs.side_failed", { error: errorText(error) }), "error");
      return false;
    } finally { setBusy(false); }
  };
  return <div className="flex min-h-0 flex-1 flex-col" data-side-question-draft>
    <div className="flex flex-1 items-center justify-center p-6 text-center text-meta text-ink-3">{t("side-question.hint")}</div>
    <div className="p-3"><Composer draftKey={key} autoFocus placeholder={t("chat-sessiondialogs.side_placeholder")} disabled={busy} commands={[]} onSend={send} /></div>
  </div>;
}
