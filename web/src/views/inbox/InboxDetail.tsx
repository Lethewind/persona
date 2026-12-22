// One item opened: what it is and where from, with "Add to to-dos ⌄", "Done" and ⋯ on the right (the rest of what was
// an icon there is in ⋯); the AI's summary and its "Trail" (InboxLine); then
// the thing itself — the chat at its first new message, the mail, the document's rows, the Moments post. An item without
// event fields can instead have its body drawn by the extension whose connector brought it in (inbox_item).
// An event (a hub that sends this phase's fields, lib/inbox-events.ts) opens on its event body instead (InboxEvent.tsx:
// summary, recap, the suggestion, the handling chain); "Original" and the chain's source entries open the thing itself,
// "Handling" goes back, and browser Back follows the same step. A chat item's event sits above its chat and a mail event
// above its message instead. A chat original starts collapsed and unmounted so merely opening the event cannot report it
// read; a mail original fetches read-only (BODY.PEEK) without mutating IMAP \Seen, so it expands inline by default and
// can still be collapsed on demand (#3262, #5471, #36556). An item
// from a chat the knowledge base has opens that chat's page too ("Knowledge page", InboxKBChat.tsx, #15356).
// Along the bottom, Hand to AI's bar (InboxHandOff.tsx): one-tap asks and Draft reply, where it goes, one's own words. The
// page's single keys (lib/inbox-keys.ts): E Done, T Add to to-dos, B Look into it, R Draft reply, A the bar's field.
import { useEffect, useMemo, useRef, useState, type MouseEvent as ReactMouseEvent } from "react";
import { ItemManager, useKnownDefault } from "../../lib/manager-choice";
import { hasEvent, itemAtUid } from "../../lib/inbox-events";
import { isDone, itemKey, itemRoute, sameItem, useInbox, type InboxItem } from "../../lib/inbox";
import { agentDraft, setDone, useUnsentReply } from "../../lib/inbox-more";
import { muteItem, setAllDone } from "../../lib/inbox-writes";
import { kindLabel } from "../../lib/inbox-list";
import type { InboxChatStack } from "../../lib/inbox-groups";
import { lineSummary } from "../../lib/inbox-markdown";
import { agentWorking, canDraft, labelIsUrgent, muteShortName, muteTitle, openTitle, openURL, policyMenuTitle, sourceLine } from "../../lib/inbox-page";
import { rowMeta } from "../../lib/inbox-now";
import { dueMenu, openTodoDialog } from "./InboxTodoDialog";
import { openLinkTaskDialog, preloadInboxTaskDialogs, taskActionMenu } from "./InboxTaskDialogsHost";
import { openFolderDialog, useFoldersShown } from "./InboxFolders";
import { openPolicyDialog } from "./PolicyDialog";
import { useInboxItemPlace } from "../../lib/extension-slots";
import { PHONE, useMedia } from "../../lib/viewport";
import { backToInboxList, openedItemState, openFromInbox } from "../../lib/inbox-nav";
import { canAddInboxTodo, canLinkInboxTask, readPersonalTodoSections, useInboxWorkScope } from "../../lib/inbox-work";
import { useCloseOnBack } from "../../lib/back-close";
import { useInboxView } from "../../lib/inbox-view-memory";
import { hubTranslation, useTranslatePrefs } from "../../lib/translate";
import { t } from "../../i18n";
import { when } from "../../lib/format";
import { When } from "../../ui/When";
import { Button, cx, IconButton, Loading, Menu, useMenu, type MenuItem } from "../../ui/atoms";
import { useSidewaysRow } from "../../ui/use-sideways-row";
import { Icon } from "../../ui/icons";
import { ConnectorBody, openSystem, safeSystemURL } from "./ConnectorThread";
import { DocBody, MailBody, MomentBody } from "./InboxBodies";
import { DraftDialog, HandOffDialog, InboxExternalSourceDialog } from "./InboxDialogs";
import { markFromRow } from "./InboxList";
import { AgentWorking, ItemAvatar, Spark, Tag } from "./InboxParts";
import { InboxExtensionBody } from "./InboxExtensionBody";
import { InboxLine } from "./InboxLine";
import { InboxTaskLinks } from "./InboxTaskLinks";
import { useKBChatPath } from "./InboxKBChat";
import { backgroundPreset, InboxHandOffBar, withKey, type BarControl } from "./InboxHandOff";
import { useItemPage } from "./item-page";
import { openInboxShortcuts } from "./InboxShortcuts";
import { inboxKey } from "../../lib/inbox-keys";
import { handOffPresets } from "../../lib/inbox-handoff";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import { EventBody, type SourceAt } from "./InboxEvent";
import { hideInboxChat, showInboxChat } from "./chat-panel";
import { chatOfItem, LarkThread } from "./LarkThread";
import { useItemReadOnly } from "./item-write-gate";
import { usePanel } from "../../lib/panel";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { lazyDialog } from "../LazyOverlay";
import type { ExternalSourceBindingEditorProps } from "../../features/external-sources/ExternalSourceBindingEditor";
import {
  INBOX_CREATE_TODO,
  INBOX_HAND_OFF,
  INBOX_LINK_TASK,
  INBOX_OPEN_SOURCE,
  projectInboxDetailToolbar,
  type InboxDetailHeaderEntryID,
} from "./inbox-detail-toolbar-placements";

const SameMatterDialog = lazyDialog(() => import("./InboxSameMatter").then((m) => m.InboxSameMatter));

function openTaskLinkFromInbox(event: ReactMouseEvent, route: Route) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.button !== 0) return;
  event.preventDefault();
  openFromInbox(route);
}

export function InboxDetail({ item, loaded, keys = true, chatStack }: { item?: InboxItem; loaded: boolean; /** its single keys listen (not while selecting) */ keys?: boolean; chatStack?: InboxChatStack }) {
  // Whether an item's requests name its manager goes by the roster's default (docs/assistant/managers.md "Clients"): the page
  // waits for it, and is drawn anew when it moves, so nothing it asks goes by a default it was not.
  const known = useKnownDefault();
  if (item && !known) {
    return (
      <div className="flex h-full items-center justify-center p-6">
        <Loading />
      </div>
    );
  }
  const stack = item && !isDone(item) && chatStack && chatStack.items.length > 1 && chatStack.items.some((member) => sameItem(member, item)) ? chatStack : undefined;
  return (
    <>
      {item && stack && <ChatItemSwitcher key={stack.key} items={stack.items} current={item} />}
      <ItemDetail key={`${known}\u0000${item ? itemKey(item) : ""}`} item={item} loaded={loaded} keys={keys} />
    </>
  );
}

/** Kept outside the keyed item body so choosing an item keeps the switcher's focus and scroll position. */
function ChatItemSwitcher({ items, current }: { items: InboxItem[]; current: InboxItem }) {
  const strip = useSidewaysRow<HTMLElement>({ chosen: itemKey(current) });
  return (
    <div className="shrink-0 border-b border-line px-4 sm:px-6" data-inbox-chat-switcher>
      <div className="mx-auto flex max-w-[760px] items-center gap-2">
        <nav ref={strip} aria-label={t("inbox-inboxdetail.chat_items")} className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto scrollbar-none">
          {items.map((item) => {
            const active = sameItem(item, current);
            const to = itemRoute(item);
            const sender = item.sender?.trim();
            const chatNames = [item.where, item.connector?.channel?.name];
            const subject = [item.title, lineSummary(item)].map((text) => text?.trim()).find((text) =>
              text && text !== sender && !chatNames.some((name) => name &&
                (text === name || text.startsWith(`${name}：`) || text.startsWith(`${name}:`)))); // i18n-ignore: matches the connector's legacy title separator
            return (
              <a key={itemKey(item)} href={href(to)} onClick={(event) => onLinkClick(event, to, openedItemState())} aria-current={active ? "page" : undefined}
                className="group flex min-h-11 max-w-full shrink-0 items-center rounded-control focus-visible:-outline-offset-2">
                <span className={cx("flex min-w-0 max-w-48 items-center gap-1 rounded-control px-2 py-1 text-tree-row whitespace-nowrap",
                  active ? "bg-accent/10 font-semibold text-ink" : "text-ink-2 group-hover:bg-hover group-hover:text-ink")}>
                  {sender && <span className="max-w-24 shrink-0 truncate" title={sender}>{sender}</span>}
                  {sender && <span aria-hidden>·</span>}
                  {subject ? <span className="min-w-0 truncate" title={subject}>{subject}</span> : <When at={item.updated_at} className="min-w-0 truncate" />}
                </span>
              </a>
            );
          })}
        </nav>
        {/* completes all stacked messages in the active chat switcher */}
        <Button tone="quiet" size="sm" className="min-h-11" onClick={() => {
          void setAllDone(items, "done");
          backToInboxList();
        }}>
          {t("inbox-inboxdetail.chat_mark_all_done")}
        </Button>
      </div>
    </div>
  );
}

function ItemDetail({ item, loaded, keys }: { item?: InboxItem; loaded: boolean; keys: boolean }) {
  const [dialog, setDialog] = useState<"" | "draft" | "handoff" | "same">("");
  const [bindingSource, setBindingSource] = useState<ExternalSourceBindingEditorProps["source"]>();
  const [pins, setPins] = useState(false);
  // an event's own page (the chat, the mail) when "Original" or a source entry opened it; null: the event body
  const [source, setSource] = useState<SourceAt | null>(null);
  const view = useInboxView();
  const originalKey = item ? itemKey(item) : "";
  const revision = view.revision;
  const defaultOriginalOpen = Boolean(item && (item.now || hasEvent(item)) && item.mail && !item.lark && !item.doc && !item.moment && !item.connector);
  const readOriginalOpen = (key: string, fallback: boolean) =>
    view.originalOpenState ? (view.originalOpenState(key) ?? fallback) : (fallback || view.originalOpen(key));
  const [originalOpen, setOriginalOpen] = useState(() => (item ? readOriginalOpen(originalKey, defaultOriginalOpen) : false));
  const [originalSeen, setOriginalSeen] = useState({ key: originalKey, revision, defaultOpen: defaultOriginalOpen });
  if (originalSeen.key !== originalKey || originalSeen.revision !== revision || originalSeen.defaultOpen !== defaultOriginalOpen) {
    setOriginalSeen({ key: originalKey, revision, defaultOpen: defaultOriginalOpen });
    setOriginalOpen(item ? readOriginalOpen(originalKey, defaultOriginalOpen) : false);
  }
  const persistOriginalOpen = (open: boolean) => {
    setOriginalOpen(open);
    if (originalKey) view.setOriginalOpen(originalKey, open);
  };
  useEffect(() => {
    setPins(false);
    setSource(null);
  }, [item?.id]);
  const prefs = useTranslatePrefs();
  const allItems = useInbox((s) => s.items);
  const foldersShown = useFoldersShown(allItems);
  // the item's manager's extensions draw it (each manager has its own)
  const place = useInboxItemPlace(item?.source, item?.manager);
  const [ownShown, setOwnShown] = useState(false); // under an extension's page: it fell back to the item's own body
  const moreMenu = useMenu();
  const todoMenu = useMenu();
  const taskMenu = useMenu();
  const todoButton = useRef<HTMLButtonElement>(null);
  const taskButton = useRef<HTMLButtonElement>(null);
  const field = useRef<HTMLTextAreaElement>(null);
  const bar = useRef<BarControl | null>(null);
  // the item's own read: what its manager offers for handing it off (#19151); not for the assistant's own rows
  const handOff = item?.source !== "assistant";
  const page = useItemPage(item, !handOff);
  const kbPath = useKBChatPath(item);
  // on a phone the title comes first: Pin, Mute, Folder and Same matter fold into one ⋯ menu
  const phone = useMedia(PHONE);
  const publicPlacements = usePublicUIPlacements();
  const detailPlacement = useMemo(
    () => projectInboxDetailToolbar(publicPlacements, phone ? "compact" : "regular"),
    [publicPlacements, phone],
  );
  const event = Boolean(item && (item.now || hasEvent(item)));
  // A chat item's event sits above its chat (#3262), and a mail event above its message (#5471), whether an extension
  // offers a page for the source or not. A chain entry focuses the chat or mail in place instead of switching the page.
  const embed = event && Boolean(item?.lark || item?.mail);
  const readOnly = useItemReadOnly(item);
  const workScope = useInboxWorkScope()(item?.manager);
  const unsentDraft = useUnsentReply(originalKey);
  // A Lark chat's conversation opens in the side panel beside the item, not under it (the owner, 2026-12-01,
  // views/inbox/chat-panel.ts), with its own reply box; a mail's message stays under its event. "Original" open is
  // still kept per item: the panel opens with the item when it was open last time.
  const chatAside = embed && Boolean(item?.lark);
  const panel = usePanel();
  const chatShown = chatAside && panel?.kind === "inbox-chat" && panel.key === originalKey;
  const focusAt = source?.position;
  const chat = useMemo(() => (chatAside && item ? (focusAt ? { ...chatOfItem(item), focus: focusAt } : chatOfItem(item)) : undefined), [chatAside, item, focusAt]);
  useEffect(() => {
    if (chat && originalOpen) showInboxChat(originalKey, { chat, pins, onPins: setPins });
  }, [chat, originalOpen, originalKey, pins]);
  // the panel closed (its ×, Esc): the item keeps it closed; another panel taking its place (a link opened in the chat)
  // leaves it open, so Back there brings it back
  const asideShown = useRef(false);
  useEffect(() => {
    if (!chatAside) return;
    if (chatShown) asideShown.current = true;
    else if (asideShown.current && !panel) {
      asideShown.current = false;
      persistOriginalOpen(false);
    }
  }, [chatAside, chatShown, panel]);
  // the page moving on (another item, another page) takes the item's chat with it
  useEffect(() => () => hideInboxChat(originalKey), [originalKey]);
  // Other events replace their body with the original. Give that page its own same-address entry so Back returns to
  // the event; "Handling" closes it and takes the entry back off. Item navigation takes the entry with it instead.
  useCloseOnBack(event && !embed && source !== null, () => setSource(null));
  // the page's single keys, read through a ref so the listener is added once
  const keyActions = useRef<Partial<Record<"done" | "todo" | "background" | "draft" | "ask", () => void>>>({});
  useEffect(() => {
    if (!keys) return;
    const onKey = (e: KeyboardEvent) => {
      const does = inboxKey(e);
      const run = does && does !== "next" && does !== "previous" && does !== "help" ? keyActions.current[does] : undefined;
      if (!run) return;
      e.preventDefault();
      run();
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [keys]);
  if (!item) {
    return (
      <div className="flex h-full items-center justify-center p-6">
        {loaded ? <p className="text-meta text-ink-3">{t("inbox-inboxdetail.gone")}</p> : <Loading />}
      </div>
    );
  }
  const done = isDone(item);
  const offerTodo = !done && canAddInboxTodo(workScope);
  const offerTaskLink = canLinkInboxTask(workScope);
  const openTodoDropdown = (anchor: HTMLElement | null) => {
    if (anchor && workScope.personalTodos) void readPersonalTodoSections(workScope.manager);
    todoMenu.openAt(anchor);
  };
  const openTaskDropdown = (anchor: HTMLElement | null) => {
    if (anchor) preloadInboxTaskDialogs();
    taskMenu.openAt(anchor);
  };
  const ref = item.external_path?.[0];
  const connectSource = () => { if (ref) setBindingSource({ ref, label: item.where || item.title }); };
  const label = kindLabel(item);
  const showEvent = event && (embed || !source);
  // a suggestion takes the AI twin's draft's place (the hub mirrors a reply suggestion into the draft for older apps)
  const draft = item.suggestion ? undefined : agentDraft(item);
  const hasDraft = Boolean((draft && !done) || unsentDraft);
  const translated = hubTranslation(item, prefs);
  const detailMeta = item.where ? rowMeta(item) : sourceLine(item);
  const canPin = Boolean(item.lark) && (chatAside || ((!embed || originalOpen) && (embed || !place || ownShown) && (!showEvent || embed)));
  const toggleOriginal = () => {
    if (chatAside) {
      if (chatShown) {
        persistOriginalOpen(false);
        hideInboxChat(originalKey);
      } else if (originalOpen && chat) showInboxChat(originalKey, { chat, pins, onPins: setPins });
      else persistOriginalOpen(true);
      return;
    }
    persistOriginalOpen(!originalOpen);
    if (originalOpen) setSource(null);
  };
  // whether the item's own page shows: under the event, or beside it in the panel
  const ownOpen = chatAside ? chatShown : originalOpen;
  const viewOwn = chatAside ? t("inbox-inboxdetail.view_chat") : t("inbox-inboxdetail.view_source");
  const sourceToggle = event ? (
    // toggles between the Inbox event summary and original thread/message body
    <Button tone="quiet" size="sm" className="-my-1 ml-auto shrink-0" testId="inbox-original-toggle" expanded={embed ? ownOpen : undefined}
      icon={embed ? (ownOpen && !chatAside ? "list" : item.mail ? "mail" : "chat") : showEvent ? (item.mail ? "mail" : "chat") : "list"}
      onClick={embed ? toggleOriginal : () => setSource(showEvent ? {} : null)}>
      {embed ? (ownOpen ? t(chatAside ? "inbox-inboxdetail.hide_chat" : "inbox-inboxdetail.hide_source") : viewOwn) : t(showEvent ? "inbox-inboxdetail.view_source" : "inbox-inboxdetail.view_event")}
    </Button>
  ) : null;
  const muteRows: MenuItem[] = [
    ...(item.mutes ?? []).map((m): MenuItem => ({ key: `${m.tag}:${m.value}`, label: muteTitle(m), detail: muteShortName(m), icon: "bellOff", onSelect: () => void muteItem(item, m) })),
    // and a rule for each (docs/assistant/inbox.md "Policies"), under a divider
    ...(item.mutes ?? []).map((m, i): MenuItem => ({ key: `policy:${m.tag}:${m.value}`, label: policyMenuTitle(m), detail: muteShortName(m), icon: "target", divider: i === 0, onSelect: () => openPolicyDialog({ item, option: m, source: item.source }) })),
  ];
  const markDone = () => {
    // the page leaves the item at once, so say so with "Undo" on any screen (#4162), as a row does on touch
    void markFromRow(item, true, true);
    backToInboxList();
  };
  // Draft reply: as the item's manager offers it (can_draft), else this client's rule (canDraft); a page that can't
  // write still shows a draft already there
  const draftChip = canDraft(item) && (!readOnly || hasDraft) ? { label: draft && !done ? t("inbox-inboxdetail.view_draft") : t("inbox-quick.draft_reply"), open: () => setDialog("draft") } : undefined;
  const openTarget = safeSystemURL(openURL(item));
  const larkOpen = item.source === "larkcli" && openTarget ? openTarget : undefined;
  const openSourceLabel = larkOpen
    ? (larkOpen.href.startsWith("https://applink.larksuite.com/") ? t("inbox-inboxdetail.open_in_lark") : t("inbox-inboxdetail.open_in_feishu"))
    : openTitle(item);
  const moreRowFor = (entryId: InboxDetailHeaderEntryID): MenuItem | null => {
    switch (entryId) {
      case INBOX_LINK_TASK:
        return offerTaskLink
          ? // projected overflow entry for core/inbox.link-task
            { key: "task-link", label: t("inbox-task-link.action_short"), icon: "link" as const, children: taskActionMenu([item]), onSelect: () => openLinkTaskDialog([item]) }
          : null;
      case INBOX_CREATE_TODO:
        return offerTodo
          ? // projected overflow entry for core/inbox.create-todo
            { key: "todo", label: t("inbox-inboxlist.todo_add_short"), icon: "todo" as const, children: dueMenu([item], { personalTodos: workScope.personalTodos }), onSelect: () => openTodoDialog([item]) }
          : null;
      case INBOX_OPEN_SOURCE:
        // answered in the source's own app (a CI run has nothing to answer)
        return openTarget
          ? // projected overflow entry for core/inbox.open-source
            { key: "open", label: openSourceLabel, icon: "external" as const, onSelect: () => openSystem(openTarget.href) }
          : null;
      case INBOX_HAND_OFF:
        return handOff
          ? // projected overflow entry for core/inbox.hand-off
            { key: "handoff", label: t("inbox-quick.hand_to_ai_more"), icon: "spark" as const, onSelect: () => setDialog("handoff") }
          : null;
    }
  };
  // ⋯: projected overflow actions first, followed by module and item-local controls.
  const moreRows: MenuItem[] = [
    ...detailPlacement.moreHeader.map(moreRowFor).filter((row): row is MenuItem => row !== null),
    ...(kbPath ? [
      // module-owned knowledge chat link (core/inbox.knowledge pending in module phase)
      { key: "kb", label: t("inbox-inboxdetail.open_kb_chat"), icon: "book" as const, onSelect: () => navigate(kbPath) },
    ] : []),
    ...(ref ? [
      // binds the item's external source
      { key: "connect-source", label: t("external-sources.inbox_action"), icon: "target" as const, onSelect: connectSource },
    ] : []),
    ...(canPin ? [
      // opens pinned messages in the Lark chat body
      { key: "pins", label: t("inbox-inboxdetail.pin_messages"), icon: "pin" as const, divider: true, onSelect: () => { setPins(true); if (chatAside) persistOriginalOpen(true); } },
    ] : []),
    ...muteRows.map((r, i) => (i === 0 ? { ...r, divider: true } : r)),
    ...(foldersShown ? [
      // moves this Inbox item to a folder
      { key: "folder", label: item.folder ? t("inbox-folders.move_from", { folder: item.folder }) : t("inbox-folders.move_menu"), icon: "folder" as const, divider: true, onSelect: () => openFolderDialog(item) },
    ] : []),
    // shows related items for the same matter
    { key: "same", label: t("inbox-inboxline.same"), icon: "link" as const, divider: !foldersShown, onSelect: () => setDialog("same") },
    ...(!phone ? [
      // opens the Inbox keyboard shortcuts dialog
      { key: "keys", label: t("inbox-quick.keys_title"), hint: "?", icon: "keyboard" as const, divider: true, onSelect: openInboxShortcuts },
    ] : []),
  ];
  const presets = handOff ? handOffPresets(page?.handoff) : [];
  keyActions.current = {
    done: done ? undefined : markDone,
    todo: offerTodo && detailPlacement.visibility[INBOX_CREATE_TODO] !== "hidden" ? () => (todoButton.current ? openTodoDropdown(todoButton.current) : openTodoDialog([item])) : undefined,
    background: handOff ? () => {
      const p = backgroundPreset(presets);
      if (p) bar.current?.ask(p);
    } : undefined,
    draft: draftChip?.open,
    ask: handOff ? () => field.current?.focus() : undefined,
  };
  // the item's own body: the chat, the mail, the document's rows, the post, a connector's thread
  // (a chain entry opens the chat at its message, the mail at its uid)
  const at = source ?? {};
  const openSource = (at: SourceAt) => {
    if (embed && !originalOpen) persistOriginalOpen(true);
    setSource(at);
  };
  const own = () => (
    <div className={cx("min-h-0 flex-1", item.lark || item.connector ? "flex flex-col overflow-hidden" : "overflow-y-auto")}>
      {item.doc ? <DocBody item={item} /> : item.moment ? <MomentBody item={item} /> : item.lark ? <LarkThread chat={at.position ? { ...chatOfItem(item), focus: at.position } : chatOfItem(item)} pinsOpen={pins} onPinsOpen={setPins} /> : item.connector ? <ConnectorBody item={item} /> : item.mail ? <MailBody key={at.uid ?? ""} item={itemAtUid(item, at.uid)} onLatest={at.uid !== undefined && at.uid !== item.mail.uids[item.mail.uids.length - 1] ? () => setSource(null) : undefined} /> : (
        <div className="mx-auto max-w-[760px] px-6 py-5 text-[13.5px] whitespace-pre-wrap text-ink">{item.preview}</div>
      )}
    </div>
  );
  // its chat, mail or connector thread is its manager's (a merged list's stamp, docs/assistant/managers.md "Clients"): every
  // request the bodies below make names it, so one still going out after the next item opened keeps its own
  return (
    <ItemManager.Provider value={item.manager}>
      <div className="flex h-full min-h-0 flex-col" key={item.id}>
        <div className="@container/detail-head shrink-0 border-b border-line px-4 pt-4 pb-3 sm:px-6">
          <div className="mx-auto max-w-[760px]">
            <div className="flex flex-wrap items-start gap-x-3 gap-y-2">
              <ItemAvatar it={item} size={36} />
              <div className="min-w-0 flex-1 basis-44">
                {/* where a narrow page puts the keyboard when the item opens (Inbox.tsx), so its ring shows there. A phone
                    wraps the title in full whatever its source, not cut to a few letters beside Done */}
                <h2 tabIndex={-1} data-item-title className={cx("flex min-w-0 items-center gap-2 rounded-chip text-[15px] font-semibold text-ink outline-none focus-visible:outline-solid focus-visible:outline-2 focus-visible:outline-offset-1 focus-visible:outline-accent", phone && "flex-wrap gap-y-1")}>
                  <span className={phone ? "min-w-0 break-words" : "truncate"} title={translated?.subject ? item.title : undefined}>{translated?.subject || item.title}</span>
                  {label && <Tag urgent={labelIsUrgent(item)}>{label}</Tag>}
                </h2>
                {/* with a place, the small line gives way to Original / Handling (at its end); an older item keeps its
                    time right after where it came from, "Lark · DM · 3 hours ago": the words take only their width, so the
                    time no longer sits at the far end as a stray " · 3 hours ago" (audit item 60), and on a narrow screen the
                    words are cut before it, which stays whole */}
                <p className="mt-0.5 flex min-w-0 items-center text-label text-ink-3" data-detail-meta>
                  <span className="min-w-0 truncate">{detailMeta}</span>
                  {!item.where && when(item.updated_at) && <span className="shrink-0 whitespace-pre">{detailMeta && " · "}<When at={item.updated_at} /></span>}
                  {sourceToggle}
                </p>
              </div>
              <div className="ml-auto flex shrink-0 items-center gap-1.5" data-testid="inbox-detail-actions">
                {detailPlacement.pinnedHeader.map((entryId) => {
                  if (entryId === INBOX_LINK_TASK && offerTaskLink) {
                    return (
                      <span key={entryId} data-ui-placement={INBOX_LINK_TASK} className="inline-flex">
                        {/* renders projected core/inbox.link-task button */}
                        <Button
                          ref={taskButton}
                          tone="secondary"
                          icon="link"
                          expanded={Boolean(taskMenu.anchor)}
                          testId="inbox-link-task-trigger"
                          onClick={() => openTaskDropdown(taskMenu.anchor ? null : taskButton.current)}
                        >
                          {t("inbox-task-link.action_short")}
                          <Icon name="chevron" size={11} className="-mr-0.5 text-ink-3" />
                        </Button>
                      </span>
                    );
                  }
                  if (entryId === INBOX_CREATE_TODO && offerTodo) {
                    return (
                      <span key={entryId} data-ui-placement={INBOX_CREATE_TODO} className="inline-flex">
                        {/* renders projected core/inbox.create-todo button */}
                        <Button ref={todoButton} tone="secondary" icon="todo" expanded={Boolean(todoMenu.anchor)} testId="inbox-add-todo-trigger" title={withKey(t("inbox-inboxlist.todo_add_short"), "T")} onClick={() => openTodoDropdown(todoMenu.anchor ? null : todoButton.current)}>
                          {t("inbox-inboxlist.todo_add_short")}
                          <Icon name="chevron" size={11} className="-mr-0.5 text-ink-3" />
                        </Button>
                      </span>
                    );
                  }
                  if (entryId === INBOX_OPEN_SOURCE && openTarget) {
                    return (
                      <span key={entryId} data-ui-placement={INBOX_OPEN_SOURCE} className="inline-flex">
                        {/* renders projected core/inbox.open-source button */}
                        <Button tone="secondary" icon="external" testId="inbox-open-source-trigger" onClick={() => openSystem(openTarget.href)}>
                          {openSourceLabel}
                        </Button>
                      </span>
                    );
                  }
                  if (entryId === INBOX_HAND_OFF && handOff) {
                    return (
                      <span key={entryId} data-ui-placement={INBOX_HAND_OFF} className="inline-flex">
                        {/* renders projected core/inbox.hand-off button */}
                        <Button tone="secondary" icon="spark" testId="inbox-hand-off-trigger" onClick={() => setDialog("handoff")}>
                          {t("inbox-quick.hand_to_ai_more")}
                        </Button>
                      </span>
                    );
                  }
                  return null;
                })}
                {offerTaskLink && taskMenu.anchor && (
                  // task linking choices for the projected core/inbox.link-task button
                  <Menu anchor={taskMenu.anchor} onClose={taskMenu.close} align="right" width={200} items={taskActionMenu([item])} />
                )}
                {offerTodo && todoMenu.anchor &&
                  // due date choices for the projected core/inbox.create-todo button
                  <Menu anchor={todoMenu.anchor} onClose={todoMenu.close} align="right" width={216} items={dueMenu([item], { personalTodos: workScope.personalTodos })} />}
                <span className="inline-flex items-center gap-1.5" data-ui-protected="true" data-inbox-detail-protected>
                  {done ? (
                    // host-protected primary Inbox item reopen action
                    <Button tone="secondary" icon="inbox" onClick={() => void setDone(item, false)}>{t("inbox-inboxdetail.move_back")}</Button>
                  ) : (
                    // host-protected primary Inbox item completion action
                    <Button tone="primary" icon="check" title={withKey(t("inbox-inboxdetail.done"), "E")} onClick={markDone}>
                      {t("inbox-inboxdetail.done")}
                    </Button>
                  )}
                  {/* host-protected overflow trigger holding tucked Inbox detail actions */}
                  <IconButton icon="more" label={t("inbox-inboxdetail.more")} onClick={moreMenu.open} active={Boolean(moreMenu.anchor)} size={32} />
                </span>
                {moreMenu.anchor &&
                  // overflow menu rendering projected tucked actions and item-local controls
                  <Menu anchor={moreMenu.anchor} onClose={moreMenu.close} align="right" width={240} items={moreRows} />}
              </div>
            </div>
            <InboxTaskLinks item={item} scope={workScope} onRouteClick={openTaskLinkFromInbox} />
            {item.summary && !showEvent && (
              <p className="mt-3 text-meta leading-relaxed text-ink">
                <Spark />
                {lineSummary(item)}
              </p>
            )}
            {!showEvent && <InboxLine item={item} />}
            {!done && !item.handling && agentWorking(item) && <div className="mt-2"><AgentWorking it={item} /></div>}
          </div>
        </div>
        {embed ? (
          <>
            <EventBody item={item} onSource={openSource} embedded={originalOpen && !chatAside} />
            {!ownOpen && (
              <div className="shrink-0 border-b border-line px-4 py-1 sm:px-6">
                <div className="mx-auto max-w-[760px]">
                  {/* expands the embedded original chat or mail body */}
                  <Button tone="quiet" size="sm" testId="inbox-original-row-toggle" expanded={false} icon={item.mail ? "mail" : "chat"} onClick={toggleOriginal}>
                    {viewOwn}
                  </Button>
                </div>
              </div>
            )}
            {originalOpen && !chatAside && own()}
          </>
        ) : showEvent ? <EventBody item={item} onSource={setSource} /> : !event && place ? <InboxExtensionBody key={`${itemKey(item)}/${place.extension}/${place.id}`} item={item} place={place} own={own} onOwn={setOwnShown} /> : own()}
        <InboxHandOffBar item={item} page={page} handOff={handOff} draft={draftChip} field={field} control={bar} />
        {dialog === "draft" && <DraftDialog item={item} onClose={() => setDialog("")} />}
        {dialog === "handoff" && <HandOffDialog item={item} page={page} onClose={() => setDialog("")} presets={presets.map((p) => p.ask)} />}
        {bindingSource && <InboxExternalSourceDialog item={item} source={bindingSource} onClose={() => setBindingSource(undefined)} />}
        <SameMatterDialog open={dialog === "same"} item={item} onClose={() => setDialog("")} />
      </div>
    </ItemManager.Provider>
  );
}

export function DetailPlaceholder() {
  return (
    <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
      <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
        <Icon name="inbox" size={18} />
      </span>
      <p className="text-[13.5px] font-medium text-ink">{t("inbox-inboxdetail.placeholder_title")}</p>
      <p className="text-tree-row text-ink-3">{t("inbox-inboxdetail.placeholder_hint")}</p>
    </div>
  );
}
