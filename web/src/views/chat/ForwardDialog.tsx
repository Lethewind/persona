// Forward to (#3899; iOS ForwardSheet.swift): the message being forwarded, then Persona (the main chat, unless that is
// where it comes from) and New agent…, then Persona's chats and the Agents in the sidebar's order and under its headings
// (#28723, lib/forward-targets.ts), with search, which only leaves rows out and also finds ended Agents. A dialog on a wide screen, a sheet from the
// bottom on a phone (ui/atoms Dialog). Picking a target reads the whole message when the chat holds it cut and the
// pictures of your own message, then opens that chat with the forward over its box and a line saying where it comes
// from and goes; nothing is sent until the user sends there. New agent opens New agent with the forward over its first
// message. The lists are the sessions this page holds, read once as it opens: nothing is fetched for them.
// Several at once (#3838): opened for one message of a chat that can pick, its first row is Select messages…, which closes
// it and starts picking there with that message picked (lib/message-pick.ts, views/shell/chat/Picking.tsx: they come with this
// dialog, so the chat draws them at once); opened for the picked ones, it shows them as
// one card, and each goes as a block of its own, in the chat's order, each cut at its share (forward-block.ts forwardLimit).
import { useEffect, useMemo, useState } from "react";
import { t } from "../../i18n";
import { useCanPickMessages } from "../shell/chat/message-action-model";
import { errorText, fullItem, imageURL } from "../../lib/api";
import { fetchWithAuth } from "../../lib/url-sign";
import { imagePayload, MAX_IMAGE } from "../../lib/attachments";
import { imageLimitsFor } from "../../lib/image-limits";
import { sendDraft, type DraftImage } from "../../lib/drafts";
import type { ForwardBatch, ForwardDraft } from "../../lib/forward";
import { forwardDraftOf } from "../../lib/forward-draft";
import { forwardRuns } from "../../lib/forward-group";
import { forwardLimit, forwardRef, forwardRoute } from "../../lib/forward-block";
import { forwardBlocks, keyOf, targetDetail, targetTitle, type TargetBlock, type TargetGroup } from "../../lib/forward-targets";
import { agentRowOrder } from "../../lib/agent-row-order";
import { byUpdated, priorityOrder } from "../../lib/agent-sort";
import { currentAgentSort } from "../../lib/agents-display";
import { groupPreview } from "../../lib/conversation-groups";
import { directionLabel, directionNamesNow } from "../../lib/direction-names";
import { machineSessionOrder } from "../../lib/herdr-tree";
import { shownManager } from "../../lib/manager-choice";
import { selectSidebarMachines } from "../../lib/sidebar-machines";
import { sidebarAgentsOrder } from "../../lib/sidebar-order";
import { recentCount } from "../../lib/sidebar-recent";
import { smartAgentOrder } from "../../lib/smart-agent-sort";
import { stateOf } from "../../lib/format";
import { addContext, type ContextRef } from "../../lib/links";
import { whenComposer } from "../../lib/link-more";
import { agentLabel } from "../../lib/mentions";
import { machineWithHub } from "../../lib/mesh";
import { openNewAgent } from "../../lib/new-agent";
import { navigate } from "../../lib/router";
import { SESSIONS_LIST_FEATURE } from "../../lib/session-list";
import { STATE_LABEL } from "../../lib/state-labels";
import { getState } from "../../lib/store";
import { foldRows } from "../../lib/folded-rows";
import { hasFinePointer, NARROW } from "../../lib/viewport";
import { publicPlacementsReadOnly, publicPlacementsSnapshot } from "../../lib/ui-placements-client";
import type { Item, Machine, Session } from "../../lib/types";
import { SessionMark } from "../../ui/AgentMark";
import { cx, Dialog, Spinner, toast } from "../../ui/atoms";
import { Icon, type IconName } from "../../ui/icons";
import { SearchField } from "../../ui/SearchField";
import { StatusMark } from "../../ui/StatusMark";
import { conversationTitle } from "../assistant/conversations";
import { sidebarConversations } from "../SidebarDirections";
import { personaChatOrder, sidebarLeaders } from "../sidebar-persona-order";
import { personaTargetGroups } from "./forward-persona-targets";
import { projectSidebarConversations } from "../sidebar-placements";
import { ForwardBar } from "./ForwardBar";
import { ForwardGroupBar } from "./ForwardGroup";
import { startPick } from "../shell/chat/Picking";
import { readPhoto } from "./queue-restore";

type Target = { kind: "persona" } | { kind: "new" } | { kind: "session"; s: Session };

const targetId = (x: Target) => (x.kind === "session" ? keyOf(x.s) : x.kind);

/** Every chat this page holds: the Agents list's rows and the chats opened here, and Persona's conversations. Send To
 *  (views/settings/DevExportDialog.tsx) lists the same. */
export function heldSessions(): Session[] {
  const st = getState();
  const rows = st.features.includes(SESSIONS_LIST_FEATURE) ? [...st.sessionSummaries, ...Object.values(st.sessions).flat()] : Object.values(st.sessions).flat();
  // a child session is no chat to forward to (#5120): it folds into its parent
  return [...foldRows(rows).filter((s) => !s.assistant), ...(st.assistant?.conversations ?? [])];
}

/** The sidebar's order as it is now, for Forward to and Send To (lib/forward-targets.ts forwardBlocks): its Persona chats
 *  block's (views/sidebar-persona-order.ts; the cap's fold open: a folded group is listed in its place), what its Agents
 *  block draws (lib/sidebar-order.ts), its computers, and its rows' order for the Agents it does not draw: by computer
 *  (lib/agent-row-order.ts). Read once as the list opens, so rows don't move under the pointer. */
export function sidebarOrderNow() {
  const st = getState();
  const a = st.assistant;
  const conversations = sidebarConversations(a?.conversations ?? [], a?.machine_id ? (st.sessions[a.machine_id] ?? []) : [], shownManager());
  const formFactor = typeof window !== "undefined" && typeof window.matchMedia === "function" && window.matchMedia(NARROW).matches ? "compact" : "regular";
  const convPlacement = projectSidebarConversations(publicPlacementsSnapshot(), formFactor, recentCount(), Boolean(publicPlacementsReadOnly()));
  const persona = personaTargetGroups(
    personaChatOrder({ assistant: a, conversations, preview: groupPreview(a), recentCount: convPlacement.recentLimit, mutes: st.mutes, alwaysOpen: true, sections: convPlacement }),
    convPlacement,
  );
  const machines = selectSidebarMachines(st);
  const rowOrder = agentRowOrder(currentAgentSort(), "machine", { structural: machineSessionOrder(machines), updated: byUpdated, priority: priorityOrder(), smart: smartAgentOrder({ pins: st.pins, mutes: st.mutes }) });
  // Only real directions use their direction name; ordinary and pinned chats keep their own titles.
  const names = directionNamesNow();
  const leaderIds = new Set(sidebarLeaders(a));
  const conversationTitleOf = (s: Session) =>
    leaderIds.has(s.session_id) ? directionLabel(names, s.session_id, conversationTitle(s)) : conversationTitle(s);
  return { persona, agents: sidebarAgentsOrder(), machines: machines.map((m) => ({ id: m.id, name: machineWithHub(m.id, st.machines) })), rowOrder, conversationTitle: conversationTitleOf };
}

/** A picture of the transcript as the composer takes it: inline, or read from the hub. */
async function readImage(mid: string, sid: string, item: Item): Promise<DraftImage | null> {
  const name = `${item.id.replace(/[^\w-]+/g, "_")}.${(item.image?.mime ?? "image/png").split("/")[1] ?? "png"}`;
  if (item.image?.data) return { name, mime: item.image.mime, data: item.image.data };
  try {
    const r = await fetchWithAuth(imageURL(mid, sid, item.id));
    const blob = r.ok ? await r.blob() : null;
    if (!blob || !blob.type.startsWith("image/") || blob.size > MAX_IMAGE) return null;
    return { name, ...(await imagePayload(new File([blob], name, { type: blob.type }))) };
  } catch {
    return null;
  }
}

/** The forwards with their whole text and their pictures, as they go: each cut at its share of the budget, the pictures
 *  of all of them up to the pictures a message holds (lib/image-limits.ts; the box sends any it has no room for as files);
 *  `lost`: pictures that could not be read. */
async function complete(drafts: ForwardDraft[]): Promise<{ refs: ContextRef[]; images: DraftImage[]; lost: number }> {
  const limit = forwardLimit(drafts.length);
  const raws = await Promise.all(drafts.map(async (d) => (d.cut ? ((await fullItem(d.source.mid, d.source.sid, d.cut)).text ?? d.raw) : d.raw)));
  const wanted = drafts
    .flatMap((d) => {
      const { mid, sid } = d.source;
      return [...(d.images ?? []).map((i) => () => readImage(mid, sid, i)), ...(d.photos ?? []).map((p) => () => readPhoto(mid, p, d.cwd))];
    })
    .slice(0, imageLimitsFor().per_message);
  const read = await Promise.all(wanted.map((f) => f()));
  const images = read.filter((x): x is DraftImage => Boolean(x));
  return { refs: drafts.map((d, i) => forwardRef(raws[i], d.source, limit)), images, lost: read.length - images.length };
}

/** Puts the forwards over `key`'s box and their pictures in its tray once that box is on screen, and focuses it. */
function place(key: string, refs: ContextRef[], images: DraftImage[], lost: number) {
  for (const ref of refs) addContext(key, ref);
  const missed = (n: number) => n > 0 && toast(t("chat-forwardto.photos_lost", { count: n }), "error");
  whenComposer(
    key,
    (c) =>
      // after the box's own listeners are on (they mount with it, after it registers)
      setTimeout(() => {
        missed(lost + images.filter((image) => !sendDraft(key, { type: "image", image })).length);
        c.focus();
      }, 0),
    () => missed(lost + images.length),
  );
}

/** Goes to the target with the forwards: its chat with them over its box, or New agent with them. */
function deliver(target: Target, refs: ContextRef[], images: DraftImage[], lost: number) {
  const from = refs[0]?.attrs?.machine;
  const routed = (route: string) => refs.map((r) => ({ ...r, route }));
  if (target.kind === "new") {
    if (lost) toast(t("chat-forwardto.photos_lost", { count: lost }), "error");
    openNewAgent({ forwards: refs, images });
    return;
  }
  if (target.kind === "persona") {
    const a = getState().assistant;
    // no main conversation yet: the new one's box (views/shell/overlays/PersonaAssistant.tsx Starter)
    place(a?.main ? `${a.machine_id}/${a.main}` : "persona-new", routed(forwardRoute(from)), images, lost);
    navigate({ name: "persona" });
    return;
  }
  const s = target.s;
  const machine = getState().machines.find((m) => m.id === s.machine_id)?.name;
  place(keyOf(s), routed(s.assistant ? forwardRoute(from) : forwardRoute(from, { agent: agentLabel(s), machine })), images, lost);
  if (s.assistant) navigate({ name: "persona", sid: s.session_id });
  else navigate({ name: "session", mid: s.machine_id, sid: s.session_id, view: "chat" });
}

export function ForwardDialog(props: { batch: ForwardBatch; open: boolean; onClose: () => void }) {
  return props.batch.now ? <StartNow batch={props.batch} onClose={props.onClose} /> : <ForwardPicker {...props} />;
}

/** The message menu's Select messages (#9469): picking starts with that message, the picker never shown. */
function StartNow({ batch, onClose }: { batch: ForwardBatch; onClose: () => void }) {
  const canPick = useCanPickMessages();
  useEffect(() => {
    const s = batch.select;
    if (canPick && s) s.start(startPick(s.first));
    onClose();
  }, [batch, canPick, onClose]);
  return null;
}

function ForwardPicker({ batch, open, onClose }: { batch: ForwardBatch; open: boolean; onClose: () => void }) {
  const [query, setQuery] = useState("");
  const [busy, setBusy] = useState("");
  const [error, setError] = useState("");
  const drafts = useMemo(() => batch.drafts ?? batch.from?.picks.map((p) => forwardDraftOf(batch.from!.chat, p)) ?? [], [batch]);
  const draft = drafts[0];
  // what the page holds as it opens (iOS reads the list once): rows don't move under the pointer while it is open
  const held = useMemo(() => ({ sessions: heldSessions(), machines: getState().machines, assistant: getState().assistant, order: sidebarOrderNow() }), [batch]);
  const from = `${draft.source.mid}/${draft.source.sid}`;
  const a = held.assistant;
  const main = a?.main ? `${a.machine_id}/${a.main}` : undefined;
  const preview = useMemo(() => {
    const refs = drafts.map((d) => forwardRef(d.raw, d.source, forwardLimit(drafts.length)));
    return forwardRuns(refs).map((run) => run.map((i) => refs[i]));
  }, [drafts]);
  // Select messages… (#3838): one message of a chat that can pick more
  const canPick = useCanPickMessages();
  const select = drafts.length === 1 && canPick ? batch.select : undefined;
  const blocks = useMemo(
    () =>
      forwardBlocks({
        all: held.sessions,
        from,
        main,
        ...held.order,
        query,
        online: (mid) => held.machines.find((m) => m.id === mid)?.online === true,
      }),
    [held, from, main, query],
  );
  const machineOf = rowMachine(held.machines);

  const pick = async (target: Target) => {
    if (busy) return;
    setBusy(targetId(target));
    setError("");
    let done: Awaited<ReturnType<typeof complete>>;
    try {
      done = await complete(drafts);
    } catch (e) {
      setBusy("");
      setError(t("chat-forwardto.failed", { error: errorText(e) }));
      return;
    }
    onClose();
    deliver(target, done.refs, done.images, done.lost);
    batch.sent?.();
  };

  // Enter in the search field: the first row
  const top = blocks[0]?.groups[0]?.sessions[0];
  const first: Target | undefined = !query.trim() ? (from !== main ? { kind: "persona" } : { kind: "new" }) : top ? { kind: "session", s: top } : undefined;

  return (
    <Dialog open={open} onClose={onClose} title={t("chat-forwardto.title")} width={480}>
      <div className="flex flex-col gap-2.5" data-forward-dialog aria-busy={Boolean(busy) || undefined}>
        <SearchField
          autoFocus={hasFinePointer()}
          value={query}
          onChange={setQuery}
          placeholder={t("chat-forwardto.search")}
          tone="inset"
          onKeyDown={(e) => {
            if (e.key !== "Enter" || e.nativeEvent.isComposing || !first) return;
            e.preventDefault();
            void pick(first);
          }}
        />
        <div aria-label={t("chat-forwardto.preview")} role="group" className="flex flex-col gap-1.5">
          {preview.map((g) => (g.length > 1 ? <ForwardGroupBar key={g[0].id} forwards={g} /> : <ForwardBar key={g[0].id} forward={g[0]} />))}
        </div>
        <div className="-mx-1.5 flex flex-col">
          {!query.trim() && (
            <>
              {select && (
                <button
                  type="button"
                  className={ROW}
                  disabled={Boolean(busy)}
                  onClick={() => {
                    onClose();
                    // what the chat draws while it picks comes with this dialog: handed over before it starts
                    select.start(startPick(select.first));
                  }}
                  data-forward-select
                >
                  <span aria-hidden className="flex size-7 shrink-0 items-center justify-center rounded-control bg-field text-ink-2 shadow-hairline">
                    <Icon name="check" size={14} />
                  </span>
                  <span className="min-w-0 flex-1 truncate text-meta font-medium text-ink">{t("chat-forwardto.select_messages")}</span>
                </button>
              )}
              {select && <hr aria-hidden className="mx-2.5 my-1 border-line" />}
              {from !== main && <FixedRow icon="spark" title="Persona" detail={t("chat-forwardto.main_chat")} busy={busy === "persona"} disabled={Boolean(busy)} onClick={() => void pick({ kind: "persona" })} id="persona" />}
              <FixedRow icon="plus" title={t("chat-forwardto.new_agent")} detail={t("chat-forwardto.new_agent_detail")} busy={busy === "new"} disabled={Boolean(busy)} onClick={() => void pick({ kind: "new" })} id="new" />
            </>
          )}
          {blocks.map((block) => (
            <Block key={block.id} block={block}>
              {(group) => group.sessions.map((s) => (
                <TargetRow
                  key={keyOf(s)}
                  s={s}
                  title={targetTitle(s, held.order.conversationTitle)}
                  machine={machineOf(s, group)}
                  busy={busy === targetId({ kind: "session", s })}
                  disabled={Boolean(busy)}
                  onClick={() => void pick({ kind: "session", s })}
                />
              ))}
            </Block>
          ))}
          {query.trim() && !blocks.length && (
            <p className="px-2.5 py-6 text-center text-meta text-ink-3" data-forward-none>
              {t("chat-forwardto.no_match")}
            </p>
          )}
        </div>
        {error && (
          <p role="alert" className="text-meta text-red">
            {error}
          </p>
        )}
      </div>
    </Dialog>
  );
}

/** The computer a row names: where rows of several computers share a group (not one computer's own group). */
export function rowMachine(machines: Machine[]) {
  const several = machines.length > 1;
  return (s: Session, group: TargetGroup) => {
    if (s.assistant || !several) return undefined;
    const name = machineWithHub(s.machine_id, machines);
    return group.title === name ? undefined : name;
  };
}

/** One of the sidebar's blocks, under the sidebar's words: Persona chats, Agents, and the Persona chats the sidebar does
 *  not show; its groups under their headings, a step under the block's, as the sidebar's subgroups are. */
export function Block({ block, children }: { block: TargetBlock; children: (group: TargetGroup) => React.ReactNode }) {
  const heading = block.id === "persona" ? t("sidebar.persona_chats") : block.id === "agents" ? "Agents" : t("chat-forwardto.other_persona_chats");
  return (
    <div role="group" aria-label={heading} data-forward-block={block.id}>
      <div className="truncate px-2.5 pt-2.5 pb-1 text-[10.5px] font-medium tracking-[0.06em] text-ink-3 uppercase">{heading}</div>
      {block.groups.map((group) => (
        <div key={group.id} role={group.title ? "group" : undefined} aria-label={group.title || undefined} data-forward-group={group.id}>
          {group.title && <div className="truncate px-2.5 pt-1.5 pb-0.5 text-submeta font-semibold text-ink-3">{group.title}</div>}
          {children(group)}
        </div>
      ))}
    </div>
  );
}

const ROW = "flex w-full min-w-0 items-center gap-3 rounded-control px-2.5 py-2 text-left transition-colors duration-100 enabled:hover:bg-hover disabled:opacity-60";

/** Persona and New agent: a mark in the accent, the name and what it is. */
export function FixedRow({ icon, title, detail, busy, disabled, onClick, id }: { icon: IconName; title: string; detail: string; busy: boolean; disabled: boolean; onClick: () => void; id: string }) {
  return (
    <button type="button" className={ROW} disabled={disabled && !busy} onClick={onClick} data-forward-target={id}>
      <span aria-hidden className="flex size-7 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
        <Icon name={icon} size={14} />
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta font-medium text-ink">{title}</span>
        <span className="block truncate text-submeta text-ink-3">{detail}</span>
      </span>
      {busy && <Spinner size={13} />}
    </button>
  );
}

/** A chat to forward to: the Agent's mark (Persona's for its conversations), its title, who answers there and its
 *  project (and computer where rows mix them), and its state, as the palette's rows show them. */
export function TargetRow({ s, title, machine, busy, disabled, onClick }: { s: Session; title?: string; machine?: string; busy: boolean; disabled: boolean; onClick: () => void }) {
  const st = stateOf(s);
  return (
    <button type="button" className={ROW} disabled={disabled && !busy} onClick={onClick} data-forward-target={keyOf(s)}>
      <span aria-hidden className={cx("flex size-7 shrink-0 items-center justify-center rounded-control", s.assistant ? "bg-accent-tint text-accent-ink" : "bg-field shadow-hairline")}>
        {s.assistant ? <Icon name="spark" size={14} /> : <SessionMark s={s} size={14} decorative />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta font-medium text-ink">{title ?? targetTitle(s, (x) => conversationTitle(x))}</span>
        <span className="block truncate text-submeta text-ink-3">{targetDetail(s, machine)}</span>
      </span>
      {busy ? (
        <Spinner size={13} />
      ) : (
        !s.assistant && (
          <span className="flex shrink-0 items-center gap-1.5 text-submeta whitespace-nowrap text-ink-3">
            <StatusMark state={st} size="sm" label={false} />
            {STATE_LABEL[st]}
          </span>
        )
      )}
    </button>
  );
}
