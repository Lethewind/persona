// "Messages": unified inbox-style messaging list combining every enabled `contributes.messaging` source
// (/api/v1/messaging/{source}/…), personal AI assistants (lib/agents.ts), and opt-in active coding Agents
// (lib/store.ts). Smoothly falls back to legacy /api/v1/lark when connected to an older hub without /api/v1/messaging.
// Controlled by the independent Settings › Messages page (/settings?tab=messaging), with no dependency on any
// single connector extension.
import { memo, Suspense, useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { providerLabel, refreshAgentSessions, togglePin, updateAgentPrefs, useAgentList, useAgentPrefs, type AgentSession } from "../../lib/agents";
import { flipPin } from "../../lib/agent-actions";
import { awaitsReply, justFinished, type AgentMutes } from "../../lib/agent-groups";
import { resolveHostingEngine } from "../../lib/coding-agent-avatar";
import { activityOf, backgroundWaiting, sessionPreview, sessionTitle, stateOf } from "../../lib/format";
import { shortTime } from "../../lib/inbox";
import { accountTitle, larkAccounts, useLarkAccounts, type LarkAccountsState } from "../../lib/lark-accounts";
import { useLarkDisplayState } from "../../lib/lark-display";
import { entryOf, type LarkEntry } from "../../lib/lark-history";
import { lazyPage } from "../../lib/lazy-page";
import { machineWithHub } from "../../lib/mesh";
import {
  messagingAvatarUrl,
  resolveMessagingCapabilities,
  sourceConversationsFor,
  useMessagingSources,
  type MessagingConversation,
  type MessagingSource,
  type SourceConversationsState,
  type SourceConversationsStore,
} from "../../lib/messaging-sources";
import { isPinned } from "../../lib/pins";
import { SignedImg } from "../../ui/SignedImg";
import { plainMarkdown } from "../../lib/plain-markdown";
import { isResumed } from "../../lib/reconnect";
import { href, navigate, onLinkClick, type Route } from "../../lib/router";
import { rowLine } from "../../lib/row-line";
import { isMuted } from "../../lib/session-actions";
import { onHubEvent, refresh as refreshHub, rememberSessionRow, useLarkOn, useStore } from "../../lib/store";
import { rowCards } from "../../lib/supervisor-held";
import type { Machine, Session } from "../../lib/types";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { hubServes, moduleFeature } from "../../core/module-host";
import { moduleSwitchedOff } from "../../core/module-switch";
import { t } from "../../i18n";
import { Button, cx, IconButton, Loading, Menu, Spinner, useMenu, type MenuItem } from "../../ui/atoms";
import { CodingAgentAvatar } from "../../ui/CodingAgentAvatar";
import { Icon } from "../../ui/icons";
import { NARROW, useMedia } from "../../ui/media-query";
import { ShellSwitch } from "../ShellSwitch";
import { Chip, Count, LarkAvatar } from "../inbox/InboxParts";
import { LarkThread } from "../inbox/LarkThread";
import { AgentAvatar } from "../agents/AgentAvatar";
import { QuotaBattery, QuotaRing } from "../agents/AgentQuota";
import { AgentConversation } from "../agents/AgentsView";
import { useChatSurface } from "../chat/chat-surface";
import { SwarmBoardSlot } from "../chat/SwarmBoardSlot";
import { useMessagesHome } from "../../lib/messages-home";
import {
  arrangeConversations, conversationPreview, larkChatsFor, unreadBadge, useLarkChats, type LarkChatsStore, type LarkConversation,
} from "./legacy-lark-chats";
import {
  agentKey, agentPreview, arrangeFeed, codingKey, collectCodingSessions, eligibleCodingSessions, messagesTarget,
  messagingKey, sourceFilter, sourceFilterId, type FeedFilter, type FeedItem, type MessagingSourceSlice,
} from "./mixed-feed";
import { useDisabledMessagingSources, useMessagesCodingMix, useMessagesMix } from "../../lib/messages-prefs";
import { credentialOwner, subscribeCredentialOwner } from "../../lib/api";
import { COLLAB_SOURCE_ID, collabSetting } from "../../lib/collab";
import { useSidewaysRow } from "../../ui/use-sideways-row";
import {
  MESSAGES_NEW_COLLABORATION,
  MESSAGES_PIN,
  MESSAGES_REFRESH,
  MESSAGES_SETTINGS,
  projectMessagesWorkspaceToolbar,
} from "./messages-workspace-placements";

const SETTINGS = "/settings?tab=messaging";

const MessagingThread = lazyPage(() => import("./MessagingThread").then((m) => m.MessagingThread), { listed: false });
// A collaboration group (the first-party "collab" source, #18605) opens in its own view, and "New group" in a dialog.
const CollabThread = lazyPage(() => import("./CollabThread").then((m) => m.CollabThread), { listed: false });
const CollabGroupModal = lazyPage(() => import("./CollabGroupModal").then((m) => m.CollabGroupModal), { listed: false });

/** The page's address in the app: the list, or a legacy Lark chat. */
export const messagesRoute = (id?: string): Route => ({ name: "messages", path: id ? [id] : [] });
/** A generic `contributes.messaging` conversation opened in-tab: `/messages/source/<sourceId>/<conversationId>`. */
export const sourceMessagesRoute = (sourceId: string, id: string): Route => ({ name: "messages", path: ["source", sourceId, id] });
/** A personal Agent opened on the page: `/messages/agent/<sessionId>`. */
export const agentMessagesRoute = (id: string): Route => ({ name: "messages", path: ["agent", id] });
/** A coding Agent opened on the page: `/messages/coding/<mid>/<sid>`. */
export const codingMessagesRoute = (mid: string, sid: string): Route => ({ name: "messages", path: ["coding", mid, sid] });

const itemRoute = (x: FeedItem): Route => (
  x.kind === "messaging" ? sourceMessagesRoute(x.source.id, x.conversation.id)
    : x.kind === "agent" ? agentMessagesRoute(x.session.id)
      : x.kind === "coding" ? codingMessagesRoute(x.session.machine_id, x.session.session_id)
        : messagesRoute(x.chat.id)
);

/** First-class Messages page: `/messages`, `/messages/<chatId>`, `/messages/source/<sourceId>/<id>`, `/messages/agent/<id>`, `/messages/coding/<mid>/<sid>`. */
export function MessagesPage({ path, onToggleSidebar }: { path: readonly string[]; onToggleSidebar?: () => void }) {
  const target = messagesTarget(path);
  return (
    <Messages
      id={target?.kind === "lark" ? target.id : undefined}
      sourceTarget={target?.kind === "messaging" ? { sourceId: target.sourceId, id: target.id } : undefined}
      agent={target?.kind === "agent" ? target.id : undefined}
      coding={target?.kind === "coding" ? { mid: target.mid, sid: target.sid } : undefined}
      onToggleSidebar={onToggleSidebar ?? (() => {})}
    />
  );
}

// The list's filter, kept for this tab while the page comes and goes.
let lastFilter: FeedFilter = "all";

/** Subscribes to a dynamic list of per-source conversation stores and returns their current snapshots. */
function useMultiSourceStates(stores: readonly SourceConversationsStore[]): SourceConversationsState[] {
  const [, setTick] = useState(0);
  useEffect(() => {
    if (!stores.length) return;
    const unsubs = stores.map((st) => st.subscribe(() => setTick((n) => n + 1)));
    return () => {
      unsubs.forEach((off) => off());
    };
  }, [stores]);
  return stores.map((st) => st.state);
}

function messagingPreview(c: Pick<MessagingConversation, "preview" | "preview_sender" | "preview_mine" | "kind">): string {
  const text = c.preview?.trim() ?? "";
  if (!text) return "";
  if (c.preview_mine) return t("messages-chats.preview_mine", { text });
  if ((c.kind === "group" || c.kind === "topic_group") && c.preview_sender) {
    return t("messages-chats.preview_sender", { sender: c.preview_sender, text });
  }
  return text;
}

function messagingUnreadBadge(c: Pick<MessagingConversation, "unread" | "marked_unread" | "muted">): { count?: number; dot?: boolean; muted: boolean } {
  const muted = Boolean(c.muted);
  if (c.unread > 0) return { count: c.unread, muted };
  if (c.marked_unread) return { dot: true, muted };
  return { muted };
}

export function Messages({ id: larkId, sourceTarget, agent, coding, onToggleSidebar }: {
  id?: string;
  sourceTarget?: { sourceId: string; id: string };
  agent?: string;
  coding?: { mid: string; sid: string };
  onToggleSidebar: () => void;
}) {
  const { ChatView } = useChatSurface();
  const id = agent || coding || sourceTarget ? undefined : larkId;
  const open = Boolean(id || sourceTarget || agent || coding);
  const lark = useLarkOn();
  const on = useMessagesHome();
  const disabledSources = useDisabledMessagingSources();
  const discovered = useMessagingSources(on);

  // Enabled `contributes.messaging` sources discovered via GET /api/v1/messaging.
  const enabledSources = useMemo(
    () => discovered.sources.filter((src) => !disabledSources.includes(src.id)),
    [discovered.sources, disabledSources],
  );
  const sourceStores = useMemo(
    () => enabledSources.map((src) => sourceConversationsFor(src)),
    [enabledSources],
  );
  const sourceStates = useMultiSourceStates(sourceStores);
  const [newGroup, setNewGroup] = useState<{ owner: string; initialMemberKey?: string }>();
  const collabSource = discovered.sources.find((src) => src.id === COLLAB_SOURCE_ID && src.extension === COLLAB_SOURCE_ID);
  const readOnly = useStore((s) => s.readOnlySession);
  const collabOn = collabSource && !disabledSources.includes(COLLAB_SOURCE_ID);
  const canCreate = collabOn && !readOnly && resolveMessagingCapabilities(collabSource).canSend;
  // Keep the existing placement and both opt-ins. A missing source can be off at the hub or hidden in this browser.
  const credential = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, credentialOwner);
  const [setupOwner, setSetupOwner] = useState<string>();
  const shellRef = useRef<HTMLDivElement>(null);
  const [wideShell, setWideShell] = useState(false);
  useEffect(() => {
    const el = shellRef.current;
    if (!el) return;
    const sync = () => setWideShell(el.offsetWidth >= 896);
    sync();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(sync);
    ro.observe(el);
    return () => ro.disconnect();
  }, []);
  const headerMoreMenu = useMenu();
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectMessagesWorkspaceToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );

  // A hub with no active sources does not advertise "messaging". Check the existing owner-only setting
  // only on an opted-in Messages page. Unavailable settings and older hubs keep their original toolbar.
  const checkSetup = on && !readOnly && !collabSource && discovered.loaded && !discovered.error
    && !toolbarPlacement.hidden.has(MESSAGES_NEW_COLLABORATION);
  useEffect(() => {
    if (!checkSetup) return;
    let live = true;
    collabSetting().then((setting) => {
      if (live) setSetupOwner(setting?.writable && setting.enabled === false ? credential : undefined);
    }).catch(() => { if (live) setSetupOwner(undefined); });
    return () => { live = false; };
  }, [checkSetup, credential]);
  const canSetup = (!readOnly && !collabOn && !!collabSource)
    || (checkSetup && setupOwner === credential);

  // Legacy `/api/v1/lark` fallback when the hub exposes no `/api/v1/messaging` sources and the optional Lark module is available.
  const larkModuleAvailable = hubServes(moduleFeature("lark")) && !moduleSwitchedOff("lark");
  const useLegacyLark = discovered.sources.length === 0 && lark && larkModuleAvailable;

  const accounts = useLarkAccounts();
  const larkChats = larkChatsFor(accounts.request);
  const s = useLarkChats(larkChats);
  const [pins, setPins] = useState(false);
  const chat = useMemo(() => (id ? [...s.pinned, ...s.rows].find((c) => c.id === id) : undefined), [id, s.pinned, s.rows]);
  const entryKey = `${accounts.request ?? ""}:${id ?? ""}`;
  const [entry, setEntry] = useState<{ key: string; at: LarkEntry } | null>(null);
  if (id && entry?.key !== entryKey && chat) setEntry({ key: entryKey, at: entryOf(chat) });
  const missing = Boolean(id) && useLegacyLark && !chat && s.loaded && entry?.key !== entryKey;
  useEffect(() => {
    if (!missing || !id) return;
    let live = true;
    void larkChats.find(id).then((row) => live && setEntry((cur) => (cur?.key === entryKey ? cur : { key: entryKey, at: entryOf(row) })));
    return () => {
      live = false;
    };
  }, [missing, id, entryKey, larkChats]);
  const landing = entry?.key === entryKey ? entry.at : null;

  // Resolve an opened generic messaging source + conversation.
  const openedSourceStore = useMemo(() => {
    if (!sourceTarget) return undefined;
    const enabled = sourceStores.find((st) => st.state.source.id === sourceTarget.sourceId);
    if (enabled) return enabled;
    const anyDiscovered = discovered.sources.find((src) => src.id === sourceTarget.sourceId);
    return anyDiscovered ? sourceConversationsFor(anyDiscovered) : undefined;
  }, [sourceTarget, sourceStores, discovered.sources]);
  const openedSourceConv = useMemo(() => {
    if (!sourceTarget || !openedSourceStore) return undefined;
    const st = openedSourceStore.state;
    return [...st.pinned, ...st.rows].find((c) => c.id === sourceTarget.id);
  }, [sourceTarget, openedSourceStore, sourceStates]);

  useEffect(() => setPins(false), [id]);

  // Personal AI assistants & opt-in coding Agents.
  const agentList = useAgentList();
  const agentPrefs = useAgentPrefs();
  const mix = useMessagesMix();
  const codingMix = useMessagesCodingMix();
  const agentSession = agent ? agentList.sessions.find((x) => x.id === agent) : undefined;
  const agentPinned = Boolean(agent && agentPrefs.pins.includes(agent));

  const rawSessions = useStore((st) => (codingMix || coding ? st.sessions : EMPTY_SESSIONS));
  const rawSummaries = useStore((st) => (codingMix || coding ? st.sessionSummaries : EMPTY_LIST));
  const storePins = useStore((st) => st.pins);
  const storeMutes = useStore((st) => st.mutes);
  const storeMachines = useStore((st) => st.machines);
  const codingSessions = useMemo(
    () => (codingMix ? collectCodingSessions(rawSessions, rawSummaries) : []),
    [codingMix, rawSessions, rawSummaries],
  );
  const codingSession = useMemo(() => {
    if (!coding) return undefined;
    return (rawSessions[coding.mid] ?? []).find((x) => x.session_id === coding.sid)
      ?? rawSummaries.find((x) => x.machine_id === coding.mid && x.session_id === coding.sid);
  }, [coding, rawSessions, rawSummaries]);
  const codingPinned = Boolean(coding && isPinned({ machine_id: coding.mid, session_id: coding.sid }, storePins));

  useEffect(() => {
    if (on && (mix || agent) && !agentList.loaded) void refreshAgentSessions(false);
  }, [on, mix, agent, agentList.loaded]);

  // Concurrent refresh & live push for all enabled generic `contributes.messaging` sources.
  useEffect(() => {
    if (!on || !sourceStores.length) return;
    sourceStores.forEach((st) => void st.refresh());
    const timers = new Map<string, ReturnType<typeof setTimeout>>();
    const schedule = (st: SourceConversationsStore) => {
      const k = st.state.source.id;
      const prev = timers.get(k);
      if (prev) clearTimeout(prev);
      timers.set(k, setTimeout(() => {
        timers.delete(k);
        void st.refresh();
      }, 800));
    };
    const offMsg = onHubEvent("messaging", (ev) => {
      const st = sourceStores.find((x) => x.state.source.id === ev.source);
      if (st) schedule(st);
    });
    const offHello = onHubEvent("hello", (msg) => {
      if (!isResumed(msg)) sourceStores.forEach((st) => schedule(st));
    });
    return () => {
      offMsg();
      offHello();
      timers.forEach((tm) => clearTimeout(tm));
    };
  }, [on, sourceStores]);

  // Legacy Lark refresh & live push when running in legacy fallback mode.
  useEffect(() => {
    if (!on || !useLegacyLark) return;
    void larkChats.refresh();
    void larkAccounts.refresh();
    let timer: ReturnType<typeof setTimeout> | undefined;
    const settle = () => {
      clearTimeout(timer);
      timer = setTimeout(() => {
        void larkChats.refresh();
        void larkAccounts.refresh();
      }, 800);
    };
    const off = onHubEvent("lark", (msg) => {
      if (Array.isArray(msg.feed_ids) && !msg.feed_ids.length) return;
      settle();
    });
    const offHello = onHubEvent("hello", (msg) => !isResumed(msg) && settle());
    return () => {
      off();
      offHello();
      clearTimeout(timer);
    };
  }, [on, useLegacyLark, larkChats]);

  const shownAccount = useRef(accounts.request);
  const listed = useRef(false);
  useEffect(() => {
    const switched = listed.current && shownAccount.current !== accounts.request;
    shownAccount.current = accounts.request;
    listed.current = accounts.accounts.length > 0;
    if (switched && id) navigate(messagesRoute());
  }, [accounts.request, accounts.accounts.length, id]);

  const title = coding
    ? (codingSession ? sessionTitle(codingSession) : t("messages.kind_coding"))
    : agent
      ? agentSession?.title || t("lib-format.untitled_session")
      : sourceTarget
        ? openedSourceConv?.name || openedSourceStore?.state.source.name || t("messages.title")
        : chat?.name || t("messages.lark_chat");
  const selectedKey = coding
    ? codingKey(coding.mid, coding.sid)
    : agent
      ? agentKey(agent)
      : sourceTarget
        ? messagingKey(sourceTarget.sourceId, sourceTarget.id)
        : id;

  const anyLoading = (useLegacyLark && s.loading && s.loaded)
    || sourceStates.some((st) => st.loading && st.loaded);

  if (!on) {
    return (
      <div className="flex h-full flex-col">
        <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
          {/* host-owned sidebar navigation toggle */}
          <IconButton icon="sidebar" label={t("messages.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
          <h1 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">{t("messages.title")}</h1>
        </header>
        <div className="flex flex-1 flex-col items-center justify-center gap-2 p-6 text-center">
          <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3"><Icon name="chat" size={18} /></span>
          <p className="text-meta font-medium text-ink">{t("messages.off_title")}</p>
          <p className="max-w-[340px] text-tree-row text-ink-3">{t("messages.off_hint")}</p>
          {/* opens Messages settings when Messages home is switched off */}
          <Button tone="secondary" icon="gear" className="mt-2" onClick={() => navigate(SETTINGS)}>{t("messages.goto_messages_settings")}</Button>
        </div>
      </div>
    );
  }

  const refreshAll = () => {
    if (useLegacyLark) void larkChats.refresh();
    sourceStores.forEach((st) => void st.refresh());
    if (mix) void refreshAgentSessions(false);
    if (codingMix) void refreshHub();
  };
  const refreshDisabled = useLegacyLark ? s.loading : sourceStates.some((st) => st.loading);

  // One projected action for both list and detail. Carry only the eligible member key into a new draft.
  const initialMemberKey = !open ? undefined : agentSession?.canSend ? `ensemble:${agentSession.id}`
    : codingSession && eligibleCodingSessions([codingSession]).length
      ? codingKey(codingSession.machine_id, codingSession.session_id)
      : undefined;
  const groupDraft = { owner: credential, initialMemberKey };
  const groupLabel = initialMemberKey ? t("messages.collab_from_chat") : t("messages.collab_new_group");
  const openSettings = () => navigate(SETTINGS + (collabSource ? "#messages-sources" : "#messages-collab"));

  const headerMoreItems: MenuItem[] = [];
  for (const actionId of toolbarPlacement.headerMore) {
    if (actionId === MESSAGES_PIN) {
      if (id) {
        headerMoreItems.push(
          // overflow row for projected messages-pin action (Lark pins)
          { key: "pin", label: t("messages.pin_messages"), icon: "pin", onSelect: () => setPins(true) },
        );
      } else if (agent) {
        headerMoreItems.push(
          // overflow row for projected messages-pin action (agent pin)
          {
            key: "pin",
            label: agentPinned ? t("messages.unpin_agent") : t("messages.pin_agent"),
            icon: "pin",
            onSelect: () => updateAgentPrefs((x) => togglePin(x, agent)),
          },
        );
      } else if (coding && codingSession) {
        headerMoreItems.push(
          // overflow row for projected messages-pin action (coding agent pin)
          {
            key: "pin",
            label: codingPinned ? t("messages.unpin_agent") : t("messages.pin_agent"),
            icon: "pin",
            onSelect: () => void flipPin(codingSession),
          },
        );
      }
    } else if (actionId === MESSAGES_REFRESH) {
      headerMoreItems.push(
        // overflow row for projected messages-refresh action
        { key: "refresh", label: t("messages.refresh"), icon: "retry", disabled: refreshDisabled, onSelect: refreshAll },
      );
    } else if (actionId === MESSAGES_NEW_COLLABORATION && collabOn) {
      if (!canCreate) continue;
      headerMoreItems.push(
        // overflow row for projected messages-new-collaboration action
        { key: "new-collab", label: groupLabel, icon: "plus", onSelect: () => setNewGroup(groupDraft) },
      );
    } else if (actionId === MESSAGES_SETTINGS) {
      headerMoreItems.push(
        // overflow row for projected messages-settings action
        { key: "settings", label: t("messages.messages_settings"), icon: "gear", onSelect: () => navigate(SETTINGS) },
      );
    } else if (actionId === MESSAGES_NEW_COLLABORATION && canSetup) {
      headerMoreItems.push({ key: "new-collab", label: t("messages.collab_setup"), icon: "plus", onSelect: openSettings });
    }
  }

  const swarmInCodingHeader = Boolean(coding && codingSession && wideShell);
  const codingSwarmSlot = coding ? (
    <SwarmBoardSlot
      mid={coding.mid}
      sid={coding.sid}
      session={codingSession}
      working={codingSession ? stateOf(codingSession) === "working" : false}
      variant="header"
    />
  ) : null;

  return (
    <div ref={shellRef} className="@container flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3 sm:px-4">
        {/* host-owned sidebar navigation toggle */}
        <IconButton icon="sidebar" label={t("messages.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
        {open && (
          /* host-owned mobile back navigation control */
          <IconButton icon="chevronLeft" label={t("messages.back")} onClick={() => navigate(messagesRoute())} className="@4xl:hidden" />
        )}
        {!open && (
          <div className="flex min-w-0 flex-1 justify-center lg:hidden">
            <ShellSwitch page="messages" />
          </div>
        )}
        <h1 className={cx("min-w-0 flex-1 truncate text-card-title font-semibold text-ink", !open && "hidden lg:block")}>
          {open ? <><span className="@4xl:hidden">{title}</span><span className="hidden @4xl:inline">{t("messages.title")}</span></> : t("messages.title")}
        </h1>
        {anyLoading && <Spinner />}
        {!swarmInCodingHeader && codingSwarmSlot}
        {toolbarPlacement.headerPinned.map((actionId) => {
          if (actionId === MESSAGES_PIN) {
            if (id) {
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected messages-pin action (Lark pinned messages) */}
                  <IconButton icon="pin" label={t("messages.pin_messages")} onClick={() => setPins(true)} />
                </span>
              );
            }
            if (agent) {
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected messages-pin action (personal agent) */}
                  <IconButton
                    icon="pin"
                    label={agentPinned ? t("messages.unpin_agent") : t("messages.pin_agent")}
                    onClick={() => updateAgentPrefs((x) => togglePin(x, agent))}
                    className={agentPinned ? "text-accent" : undefined}
                  />
                </span>
              );
            }
            if (coding && codingSession) {
              return (
                <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                  {/* projected messages-pin action (coding agent) */}
                  <IconButton
                    icon="pin"
                    label={codingPinned ? t("messages.unpin_agent") : t("messages.pin_agent")}
                    onClick={() => void flipPin(codingSession)}
                    className={codingPinned ? "text-accent" : undefined}
                  />
                </span>
              );
            }
            return null;
          }
          if (actionId === MESSAGES_REFRESH) {
            return (
              <span key={actionId} data-ui-placement={actionId} className="inline-flex">
                {/* projected messages-refresh action */}
                <IconButton
                  icon="retry"
                  label={t("messages.refresh")}
                  onClick={refreshAll}
                  disabled={refreshDisabled}
                />
              </span>
            );
          }
          if (actionId === MESSAGES_NEW_COLLABORATION) {
            const origin = open ? "detail" : "list";
            if (canSetup) return (
              <span key={actionId} data-ui-placement={actionId} data-collab-origin={origin} className="inline-flex">
                <IconButton icon="plus" iconSize={17} label={t("messages.collab_setup")} onClick={openSettings} />
              </span>
            );
            if (!collabOn) return null;
            if (!canCreate) return null;
            return (
              <span key={actionId} data-ui-placement={actionId} data-collab-origin={origin} className="inline-flex">
                {/* projected messages-new-collaboration action */}
                <IconButton icon="plus" iconSize={17} label={groupLabel} aria-haspopup="dialog" onClick={() => setNewGroup(groupDraft)} />
              </span>
            );
          }
          return (
            <span key={actionId} data-ui-placement={actionId} className="inline-flex">
              {/* projected messages-settings action */}
              <IconButton icon="gear" label={t("messages.messages_settings")} onClick={() => navigate(SETTINGS)} />
            </span>
          );
        })}
        {headerMoreItems.length > 0 && (
          <>
            {/* overflow menu trigger for tucked messages header actions */}
            <IconButton icon="more" label={t("messages.title")} active={Boolean(headerMoreMenu.anchor)} onClick={headerMoreMenu.open} />
            {headerMoreMenu.anchor && (
              /* overflow menu for projected messages header actions */
              <Menu anchor={headerMoreMenu.anchor} onClose={headerMoreMenu.close} align="right" items={headerMoreItems} />
            )}
          </>
        )}
      </header>
      {newGroup?.owner === credential && canCreate && (
        <Suspense fallback={null}>
          <CollabGroupModal
            open
            initialMemberKey={newGroup.initialMemberKey}
            onClose={() => setNewGroup(undefined)}
            onCreated={(groupId) => {
              if (credentialOwner() !== credential) return;
              setNewGroup(undefined);
              sourceStores.find((st) => st.state.source.id === COLLAB_SOURCE_ID)?.refresh();
              navigate(sourceMessagesRoute(COLLAB_SOURCE_ID, groupId));
            }}
          />
        </Suspense>
      )}
      <div className="flex min-h-0 flex-1">
        <section aria-label={t("messages.chat_list")} className={cx("min-h-0 w-full flex-col bg-surface @4xl:flex @4xl:w-[380px] @4xl:shrink-0 @4xl:border-r @4xl:border-line", open ? "hidden" : "flex")}>
          <ChatList
            selected={selectedKey}
            useLegacyLark={useLegacyLark}
            store={larkChats}
            accounts={accounts}
            sourceStores={sourceStores}
            sourceStates={sourceStates}
            agents={mix ? agentList.sessions : []}
            agentPins={agentPrefs.pins}
            coding={codingSessions}
            codingPins={storePins.sessions}
            codingMix={codingMix}
            hasAnyStream={useLegacyLark || enabledSources.length > 0 || mix || codingMix}
            mutes={storeMutes}
            machines={storeMachines}
          />
        </section>
        <section aria-label={t("messages.chat")} className={cx("min-h-0 min-w-0 flex-1 flex-col @4xl:flex", open ? "flex" : "hidden")}>
          {coding ? (
            <div className="flex h-full min-h-0 flex-col">
              <CodingAgentHeader session={codingSession} machines={storeMachines} swarm={swarmInCodingHeader ? codingSwarmSlot : undefined} />
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                <ChatView key={`${coding.mid}/${coding.sid}`} mid={coding.mid} sid={coding.sid} embedded swarmInHeader />
              </div>
            </div>
          ) : agent ? (
            <div className="flex h-full min-h-0 flex-col">
              <AgentHeader session={agentSession} />
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                <AgentConversation id={agent} />
              </div>
            </div>
          ) : sourceTarget && openedSourceStore ? (
            <div className="flex h-full min-h-0 flex-col">
              <SourceChatHeader
                source={openedSourceStore.state.source}
                conversation={openedSourceConv}
                account={openedSourceStore.state.account}
              />
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                <Suspense fallback={<div className="p-5"><Loading label={t("messages.loading_source", { name: openedSourceStore.state.source.name })} /></div>}>
                  {sourceTarget.sourceId === COLLAB_SOURCE_ID && openedSourceStore.state.source.extension === COLLAB_SOURCE_ID ? (
                    <CollabThread
                      key={`${credential}:${sourceTarget.sourceId}:${sourceTarget.id}:${openedSourceStore.state.account ?? ""}`}
                      provider={openedSourceStore.sourceProvider}
                      conversationId={sourceTarget.id}
                      account={openedSourceStore.state.account}
                    />
                  ) : <MessagingThread
                    key={`${sourceTarget.sourceId}:${sourceTarget.id}:${openedSourceStore.state.account ?? ""}`}
                    provider={openedSourceStore.sourceProvider}
                    conversationId={sourceTarget.id}
                    account={openedSourceStore.state.account}
                  />}
                </Suspense>
              </div>
            </div>
          ) : id ? (
            <div className="flex h-full min-h-0 flex-col">
              <ChatHeader chat={chat} accountName={accounts.selectedName} account={accounts.selected} />
              <div className="flex min-h-0 flex-1 flex-col overflow-hidden">
                {landing ? (
                  <LarkThread key={entryKey} chat={{ feed: id, title: chat?.name || t("messages.lark_chat"), topic: chat?.is_topic, account: accounts.request,
                    senderAccount: accounts.selected, group: chat?.is_group, ...landing }} pinsOpen={pins} onPinsOpen={setPins} />
                ) : <div className="p-5"><Loading label={t("inbox-larkthread.loading")} /></div>}
              </div>
            </div>
          ) : (
            <div className="flex h-full flex-col items-center justify-center gap-2 p-6 text-center">
              <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3"><Icon name="chat" size={18} /></span>
              <p className="text-meta font-medium text-ink">{t("messages.pick_title")}</p>
              <p className="text-tree-row text-ink-3">{t("messages.pick_hint")}</p>
            </div>
          )}
        </section>
      </div>
    </div>
  );
}

const EMPTY_SESSIONS: Record<string, Session[]> = {};
const EMPTY_LIST: Session[] = [];

function SourceAvatar({ sourceId, name, row, account, size }: {
  sourceId: string;
  name: string;
  row: { avatar?: string; avatar_url?: string };
  account?: string;
  size: number;
}) {
  const src = messagingAvatarUrl(sourceId, row, account);
  return (
    <span
      style={{ width: size, height: size }}
      className="flex shrink-0 items-center justify-center overflow-hidden rounded-full bg-field text-submeta font-semibold text-ink-2"
    >
      {src ? <SignedImg src={src} alt={name} className="size-full object-cover" /> : (name.trim().slice(0, 1).toUpperCase() || "?")}
    </span>
  );
}

function SourceChatHeader({ source, conversation, account }: {
  source: MessagingSource;
  conversation?: MessagingConversation;
  account?: string;
}) {
  const caps = resolveMessagingCapabilities(source);
  const kindLabel = conversation?.kind === "topic_group"
    ? t("messages.kind_topic")
    : conversation?.kind === "group"
      ? t("messages.kind_group")
      : conversation?.kind === "bot"
        ? t("messages.kind_bot")
        : t("messages.kind_dm");
  const subtitle = [source.name, conversation ? kindLabel : undefined, caps.isReadOnly ? t("messages.read_only_badge") : undefined]
    .filter(Boolean)
    .join(" · ");
  return (
    <div className="hidden shrink-0 items-center gap-3 border-b border-line px-4 py-2.5 @4xl:flex sm:px-6">
      <SourceAvatar sourceId={source.id} name={conversation?.name || source.name} row={conversation ?? {}} account={account} size={28} />
      <div className="min-w-0 flex-1">
        <p className="truncate text-meta font-semibold text-ink">{conversation?.name || source.name}</p>
        <p className="truncate text-submeta text-ink-3">{subtitle}</p>
      </div>
    </div>
  );
}

function ChatHeader({ chat, accountName, account }: { chat?: LarkConversation; accountName?: string; account?: number }) {
  if (!chat) return null;
  return (
    <div className="hidden shrink-0 items-center gap-3 border-b border-line px-4 py-2.5 @4xl:flex sm:px-6">
      <LarkAvatar name={chat.name} size={28} avatarURL={chat.avatar_url} avatar={chat.avatar} account={account} />
      <div className="min-w-0 flex-1">
        <p className="truncate text-meta font-semibold text-ink">{chat.name}</p>
        <p className="truncate text-submeta text-ink-3">{[chat.is_topic ? t("messages.kind_topic") : chat.is_group ? t("messages.kind_group") : t("messages.kind_dm"), accountName].filter(Boolean).join(" · ")}</p>
      </div>
    </div>
  );
}

function AgentHeader({ session }: { session?: AgentSession }) {
  if (!session) return null;
  return (
    <div className="hidden shrink-0 items-center gap-3 border-b border-line px-4 py-2.5 @4xl:flex sm:px-6">
      <QuotaRing quota={session.quota} size={28}><AgentAvatar s={session} size={28} /></QuotaRing>
      <div className="min-w-0 flex-1">
        <p className="flex min-w-0 items-center gap-2"><span className="truncate text-meta font-semibold text-ink">{session.title || t("lib-format.untitled_session")}</span><QuotaBattery quota={session.quota} /></p>
        <p className="truncate text-submeta text-ink-3">{[t("messages.kind_agent"), providerLabel(session.provider)].join(" · ")}</p>
      </div>
    </div>
  );
}

function CodingAgentHeader({ session, machines, swarm }: { session?: Session; machines: readonly Machine[]; swarm?: ReactNode }) {
  if (!session) return null;
  const machine = machines.find((m) => m.id === session.machine_id);
  const engine = resolveHostingEngine(session, machine);
  const machineLabel = machineWithHub(session.machine_id, [...machines]) || session.machine_id;
  return (
    <div className="hidden shrink-0 items-center gap-3 border-b border-line px-4 py-2.5 @4xl:flex sm:px-6">
      <CodingAgentAvatar session={session} size={28} ring="page" machine={machine} />
      <div className="min-w-0 flex-1">
        <p className="truncate text-meta font-semibold text-ink">{sessionTitle(session)}</p>
        <p className="truncate text-submeta text-ink-3">{[t("messages.kind_coding"), engine?.name, machineLabel].filter(Boolean).join(" · ")}</p>
      </div>
      {swarm}
    </div>
  );
}

function ChatList({
  selected,
  useLegacyLark,
  store: larkChats,
  accounts,
  sourceStores,
  sourceStates,
  agents,
  agentPins,
  coding,
  codingPins,
  codingMix,
  hasAnyStream,
  mutes,
  machines,
}: {
  selected?: string;
  useLegacyLark: boolean;
  store: LarkChatsStore;
  accounts: LarkAccountsState;
  sourceStores: readonly SourceConversationsStore[];
  sourceStates: readonly SourceConversationsState[];
  agents: readonly AgentSession[];
  agentPins: readonly string[];
  coding: readonly Session[];
  codingPins: readonly string[];
  codingMix: boolean;
  hasAnyStream: boolean;
  mutes: AgentMutes;
  machines: readonly Machine[];
}) {
  useLarkDisplayState(useLegacyLark ? accounts.request : undefined);
  const s = useLarkChats(larkChats);
  const [query, setQuery] = useState("");
  const [filterState, setFilterState] = useState<FeedFilter>(lastFilter);
  const end = useRef<HTMLDivElement>(null);
  const machineMap = useMemo(() => new Map(machines.map((m) => [m.id, m])), [machines]);
  const withAgents = agents.length > 0;
  const withCoding = codingMix && coding.length > 0;

  const sourceNames = useMemo(
    () => new Map(sourceStates.map((st) => [st.source.id, st.source.name])),
    [sourceStates],
  );

  // Build filter chips dynamically: show when at least 2 distinct streams exist.
  const filters: FeedFilter[] = useMemo(() => {
    const streams: FeedFilter[] = [];
    if (useLegacyLark) streams.push("lark");
    for (const st of sourceStates) streams.push(sourceFilter(st.source.id));
    if (withAgents) streams.push("agents");
    if (withCoding) streams.push("coding");
    if (streams.length < 2) return [];
    return ["all", ...streams];
  }, [useLegacyLark, sourceStates, withAgents, withCoding]);

  const filter: FeedFilter = filters.includes(filterState) ? filterState : "all";
  const setFilter = (f: FeedFilter) => setFilterState((lastFilter = f));

  const filterLabel = (f: FeedFilter) => {
    const sid = sourceFilterId(f);
    if (sid) return sourceNames.get(sid) ?? sid;
    if (f === "lark") return t("messages.filter_lark");
    if (f === "agents") return t("messages.filter_agents");
    if (f === "coding") return t("messages.filter_coding");
    return t("messages.filter_all");
  };

  const { pinned: larkPinned, rest } = useLegacyLark ? arrangeConversations(s.pinned, s.rows) : { pinned: [], rest: [] };
  const sourceSlices: MessagingSourceSlice[] = useMemo(
    () => sourceStates.map((st) => ({
      source: st.source,
      account: st.account,
      pinned: st.pinned,
      rows: st.rows,
      more: Boolean(st.cursor),
    })),
    [sourceStates],
  );
  const codingMeta = useCallback((row: Session) => {
    const machine = machineMap.get(row.machine_id);
    return {
      machine: machine?.name,
      engine: resolveHostingEngine(row, machine)?.name,
    };
  }, [machineMap]);

  const feed = arrangeFeed({
    larkPinned,
    larkRows: rest,
    larkMore: useLegacyLark && Boolean(s.cursor),
    sources: sourceSlices,
    agents,
    agentPins,
    mix: withAgents,
    coding,
    codingPins,
    codingMix: withCoding,
    codingMeta,
    filter,
    query,
  });
  const shown = feed.rows;
  const showLark = useLegacyLark && filter !== "agents" && filter !== "coding" && !sourceFilterId(filter);
  const showSourceBadges = sourceStates.length > 1 || withAgents || withCoding;
  const selectedSourceId = sourceFilterId(filter);
  const activeSourceStore = selectedSourceId
    ? sourceStores.find((st) => st.state.source.id === selectedSourceId)
    : sourceStores.length === 1
      ? sourceStores[0]
      : undefined;

  const hasMoreToLoad = feed.pagesLarkMore || feed.pagesMoreSources.length > 0;
  const anySourceInitialLoading = sourceStates.some((st) => !st.loaded && !st.rows.length);
  const anySourceProblem = sourceStates.filter((st) => {
    if (selectedSourceId && st.source.id !== selectedSourceId) return false;
    if (filter === "agents" || filter === "coding") return false;
    return Boolean(st.problem);
  });
  const anySourceMoreProblem = sourceStates.find((st) => feed.pagesMoreSources.includes(st.source.id) && st.moreProblem);

  // Load next pages as the list nears its end.
  useEffect(() => {
    const el = end.current;
    if (!el || query || !hasMoreToLoad) return;
    if (feed.pagesLarkMore && s.moreProblem) return;
    const io = new IntersectionObserver((es) => {
      if (!es.some((e) => e.isIntersecting)) return;
      if (feed.pagesLarkMore) void larkChats.more();
      for (const sid of feed.pagesMoreSources) {
        const st = sourceStores.find((x) => x.state.source.id === sid);
        if (st && !st.state.moreProblem) void st.more();
      }
    }, { rootMargin: "240px" });
    io.observe(el);
    return () => io.disconnect();
  }, [hasMoreToLoad, feed.pagesLarkMore, feed.pagesMoreSources, query, s.moreProblem, s.loading, s.rows.length, larkChats, sourceStores]);

  const larkAccountRow = useSidewaysRow({ chosen: accounts.selected });
  const sourceAccountRow = useSidewaysRow({ chosen: activeSourceStore?.state.account });
  useEffect(() => {
    if (!selected) return;
    document.querySelector(`[data-chat="${CSS.escape(selected)}"]`)?.scrollIntoView({ block: "nearest" });
  }, [selected, s.loaded, sourceStates.length]);

  const allLoaded = (!showLark || s.loaded) && !anySourceInitialLoading;

  return (
    <div className="min-h-0 flex-1 overflow-y-auto">
      <div className="mx-auto max-w-[760px] px-3 pt-3 pb-16 sm:px-4">
        <label className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-control bg-field px-2.5 focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
          <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
          <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t("messages.search_placeholder")} aria-label={t("messages.search_label")} className="min-w-0 flex-1 bg-transparent text-tree-row text-ink outline-none placeholder:text-ink-3" />
          {query && (
            /* clears the local messages search input */
            <IconButton icon="x" label={t("messages.clear")} size={20} iconSize={11} onClick={() => setQuery("")} />
          )}
        </label>

        {filters.length > 0 && (
          <div role="group" aria-label={t("messages.filter_label")} className="mt-2.5 flex flex-wrap gap-1.5 pb-0.5">
            {filters.map((f) => <Chip key={f} on={f === filter} onClick={() => setFilter(f)}>{filterLabel(f)}</Chip>)}
          </div>
        )}

        {showLark && accounts.accounts.length > 1 && (
          <div ref={larkAccountRow} role="group" aria-label={t("messages.accounts")} className="mt-2.5 flex gap-1.5 overflow-x-auto pb-0.5">
            {accounts.accounts.map((a) => (
              <Chip key={a.id} on={a.id === accounts.selected} onClick={() => larkAccounts.select(a.id)} title={a.tenant}>
                <span className="inline-flex items-center gap-1.5">
                  {accountTitle(a)}
                  {a.unread > 0 && <span className="text-submeta tabular-nums opacity-70">{a.unread > 99 ? "99+" : a.unread}</span>}
                </span>
              </Chip>
            ))}
          </div>
        )}

        {activeSourceStore && activeSourceStore.state.capabilities.hasAccounts && activeSourceStore.state.accounts.length > 1 && (
          <div ref={sourceAccountRow} role="group" aria-label={activeSourceStore.state.source.name} className="mt-2.5 flex gap-1.5 overflow-x-auto pb-0.5">
            {activeSourceStore.state.accounts.map((a) => (
              <Chip key={a.id} on={a.id === activeSourceStore.state.account} onClick={() => activeSourceStore.selectAccount(a.id)} title={a.tenant}>
                <span className="inline-flex items-center gap-1.5">
                  {a.name || a.id}
                  {(a.unread ?? 0) > 0 && <span className="text-submeta tabular-nums opacity-70">{(a.unread ?? 0) > 99 ? "99+" : a.unread}</span>}
                </span>
              </Chip>
            ))}
          </div>
        )}

        {showLark && s.problem && (
          <div className="mt-3 flex items-start gap-3 rounded-[14px] bg-surface px-3 py-3 shadow-card">
            <Icon name="info" size={14} className="mt-0.5 shrink-0 text-orange" />
            <p className="min-w-0 flex-1 text-tree-row leading-relaxed text-ink-2">{s.problem.text}</p>
            {s.problem.kind === "other" ? (
              /* retries failed legacy Lark chat list load */
              <Button tone="secondary" icon="retry" busy={s.loading} onClick={() => void larkChats.refresh()}>{t("messages.retry")}</Button>
            ) : (
              /* opens Messages settings to recover source configuration */
              <Button tone="secondary" icon="gear" onClick={() => navigate(SETTINGS)}>{t("messages.messages_settings")}</Button>
            )}
          </div>
        )}

        {anySourceProblem.map((st) => {
          const store = sourceStores.find((x) => x.state.source.id === st.source.id);
          return (
            <div key={st.source.id} className="mt-3 flex items-start gap-3 rounded-[14px] bg-surface px-3 py-3 shadow-card">
              <Icon name="info" size={14} className="mt-0.5 shrink-0 text-orange" />
              <p className="min-w-0 flex-1 text-tree-row leading-relaxed text-ink-2">
                <span className="font-medium text-ink">{st.source.name}: </span>
                {st.problem?.text}
              </p>
              {store && (
                /* retries failed messaging source load */
                <Button tone="secondary" icon="retry" busy={st.loading} onClick={() => void store.refresh()}>
                  {t("messages.retry")}
                </Button>
              )}
            </div>
          );
        })}

        {((showLark && !s.loaded && !s.rows.length) || anySourceInitialLoading) && (
          <div className="mt-6 px-1"><Loading label={t("messages.loading")} /></div>
        )}

        {!query && feed.pinned.length > 0 && (
          <PinnedShelf items={feed.pinned} selected={selected} account={accounts.selected} mutes={mutes} machineMap={machineMap} />
        )}

        {allLoaded && !shown.length && !(showLark && s.problem) && anySourceProblem.length === 0 && (
          <div className="mt-10 flex flex-col items-center gap-2 text-center">
            <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3"><Icon name={query ? "search" : "chat"} size={17} /></span>
            <p className="text-meta font-medium text-ink">
              {query ? t("messages.empty_no_match") : hasAnyStream ? t("messages.empty_none") : t("messages.empty_no_sources_title")}
            </p>
            <p className="max-w-[320px] text-tree-row text-ink-3">
              {query ? t("messages.empty_no_match_hint") : hasAnyStream ? t("messages.empty_none_hint") : t("messages.empty_no_sources_hint")}
            </p>
            {!query && !hasAnyStream && (
              /* opens Messages settings from the empty no-sources state */
              <Button tone="secondary" icon="gear" className="mt-2" onClick={() => navigate(SETTINGS)}>
                {t("messages.goto_messages_settings")}
              </Button>
            )}
          </div>
        )}

        {shown.length > 0 && (
          <div className="mt-3 flex flex-col gap-0.5">
            {shown.map((x) => x.kind === "agent"
              ? <AgentRow key={x.key} s={x.session} selected={x.key === selected} time={x.at ? shortTime(new Date(x.at).toISOString()) : ""} />
              : x.kind === "coding"
                ? (
                  <CodingAgentRow
                    key={x.key}
                    s={x.session}
                    selected={x.key === selected}
                    time={x.at ? shortTime(new Date(x.at).toISOString()) : ""}
                    mutes={mutes}
                    machine={machineMap.get(x.session.machine_id)}
                  />
                )
                : x.kind === "messaging"
                  ? (
                    <MessagingRow
                      key={x.key}
                      source={x.source}
                      account={x.account}
                      conversation={x.conversation}
                      selected={x.key === selected}
                      showSourceBadge={showSourceBadges}
                      time={x.conversation.updated_at ? shortTime(x.conversation.updated_at) : ""}
                    />
                  )
                  : <ChatRow key={x.key} c={x.chat} account={accounts.selected} selected={x.key === selected} time={shortTime(x.chat.updated_at)} />)}
          </div>
        )}

        {!query && showLark && s.moreProblem && (
          <div className="mt-3 flex items-center gap-3 px-1">
            <p className="min-w-0 flex-1 truncate text-label text-red">{s.moreProblem}</p>
            {/* retries loading the next page of Lark chats */}
            <Button tone="secondary" icon="retry" onClick={() => void larkChats.more()}>{t("messages.retry")}</Button>
          </div>
        )}
        {!query && anySourceMoreProblem && (
          <div className="mt-3 flex items-center gap-3 px-1">
            <p className="min-w-0 flex-1 truncate text-label text-red">{anySourceMoreProblem.moreProblem}</p>
            {/* retries loading the next page of messaging conversations */}
            <Button
              tone="secondary"
              icon="retry"
              onClick={() => void sourceStores.find((x) => x.state.source.id === anySourceMoreProblem.source.id)?.more()}
            >
              {t("messages.retry")}
            </Button>
          </div>
        )}
        {!query && hasMoreToLoad && !(showLark && s.moreProblem) && !anySourceMoreProblem && (
          <div ref={end} className="flex justify-center py-4"><Spinner /></div>
        )}
      </div>
    </div>
  );
}

/** "Pinned": pinned conversations across all active sources, personal AI assistants, and coding Agents. */
function PinnedShelf({ items, selected, account, mutes, machineMap }: {
  items: FeedItem[];
  selected?: string;
  account?: number;
  mutes: AgentMutes;
  machineMap: ReadonlyMap<string, Machine>;
}) {
  const row = useSidewaysRow();
  return (
    <section aria-label={t("messages.pinned_label")} className="mt-3">
      <p className="px-1 pb-1.5 text-label font-medium text-ink-3">{t("messages.pinned")} <span className="text-submeta tabular-nums">{items.length}</span></p>
      <div ref={row} className="flex gap-1 overflow-x-auto pb-1">
        {items.map((x) => {
          const to = itemRoute(x);
          const name = x.kind === "agent"
            ? x.session.title || t("lib-format.untitled_session")
            : x.kind === "coding"
              ? sessionTitle(x.session)
              : x.kind === "messaging"
                ? x.conversation.name
                : x.chat.name;
          const codingPending = x.kind === "coding" ? (x.session.pending_interactions ?? 0) : 0;
          const codingMuted = x.kind === "coding" ? isMuted(x.session, mutes) : false;
          const b = x.kind === "agent"
            ? { count: x.session.unreadCount || undefined, dot: false, muted: false }
            : x.kind === "coding"
              ? { count: codingPending > 0 ? codingPending : undefined, dot: false, muted: codingMuted }
              : x.kind === "messaging"
                ? messagingUnreadBadge(x.conversation)
                : unreadBadge(x.chat);
          const codingMachine = x.kind === "coding" ? machineMap.get(x.session.machine_id) : undefined;
          const codingEngine = x.kind === "coding" ? resolveHostingEngine(x.session, codingMachine) : null;
          const tip = x.kind === "agent"
            ? `${name} · ${providerLabel(x.session.provider)}`
            : x.kind === "coding"
              ? [name, codingEngine?.name].filter(Boolean).join(" · ")
              : x.kind === "messaging"
                ? `${name} · ${x.source.name}`
                : name;
          return (
            <a
              key={x.key}
              data-chat={x.key}
              href={href(to)}
              onClick={(e) => {
                if (x.kind === "coding") rememberSessionRow(x.session);
                onLinkClick(e, to);
              }}
              aria-current={x.key === selected ? "page" : undefined}
              title={tip}
              className={cx("flex w-[64px] shrink-0 flex-col items-center gap-1 rounded-[12px] px-1 py-2 transition-colors hover:bg-hover", x.key === selected && "bg-inset shadow-[0_0_0_1.5px_var(--accent)]")}
            >
              <span className="relative">
                {x.kind === "agent" ? (
                  <QuotaRing quota={x.session.quota} size={40}><AgentAvatar s={x.session} size={40} /></QuotaRing>
                ) : x.kind === "coding" ? (
                  <CodingAgentAvatar
                    session={x.session}
                    size={40}
                    ring="page"
                    machine={codingMachine}
                    status={b.count ? undefined : {
                      state: stateOf(x.session),
                      awaiting: awaitsReply(x.session, mutes),
                      finished: justFinished(x.session, mutes),
                      waiting: backgroundWaiting(x.session),
                    }}
                  />
                ) : x.kind === "messaging" ? (
                  <SourceAvatar sourceId={x.source.id} name={x.conversation.name} row={x.conversation} account={x.account} size={40} />
                ) : (
                  <LarkAvatar name={x.chat.name} size={40} avatarURL={x.chat.avatar_url} avatar={x.chat.avatar} account={account} />
                )}
                {(b.count || b.dot) && (
                  <span className="absolute -top-1 -right-1 z-20">
                    {b.count ? <Count n={b.count} /> : <span className={cx("block size-2.5 rounded-full ring-2 ring-page", b.muted ? "bg-ink-3" : "bg-accent")} />}
                  </span>
                )}
              </span>
              <span className="w-full truncate text-center text-submeta text-ink-2">{name}</span>
            </a>
          );
        })}
      </div>
    </section>
  );
}

/** One conversation from a generic `contributes.messaging` source, with source badge when mixed with other streams. */
function conversationRowClass(selected: boolean) {
  return cx("flex scroll-my-3 items-center gap-3 rounded-control px-2.5 py-2.5 -outline-offset-2 transition-colors",
    selected ? "bg-accent/10" : "hover:bg-hover");
}

const MessagingRow = memo(function MessagingRow({
  source,
  account,
  conversation: c,
  selected,
  showSourceBadge,
  time,
}: {
  source: MessagingSource;
  account?: string;
  conversation: MessagingConversation;
  selected: boolean;
  showSourceBadge: boolean;
  time: string;
}) {
  const to = sourceMessagesRoute(source.id, c.id);
  const b = messagingUnreadBadge(c);
  const preview = messagingPreview(c);
  const isGroup = c.kind === "group" || c.kind === "topic_group";
  return (
    <a
      data-chat={messagingKey(source.id, c.id)}
      data-source={source.id}
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      aria-current={selected ? "page" : undefined}
      className={conversationRowClass(selected)}
    >
      <SourceAvatar sourceId={source.id} name={c.name} row={c} account={account} size={40} />
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cx("truncate text-meta", b.count || b.dot ? "font-semibold text-ink" : "font-medium text-ink")}>{c.name}</span>
          {showSourceBadge && (
            <span className="shrink-0 rounded-full bg-field px-1.5 text-submeta leading-[16px] font-medium whitespace-nowrap text-ink-3">{source.name}</span>
          )}
          {isGroup && <Icon name="layers" size={11} className="shrink-0 text-ink-3" />}
          {c.muted && <Icon name="bellOff" size={11} className="shrink-0 text-ink-3" />}
          <span className="flex-1" />
          <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{time}</span>
        </span>
        <span className="mt-0.5 flex items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-tree-row text-ink-2">
            {c.mentioned && <span className="mr-1 font-medium text-attention">{t("messages.at_me")}</span>}
            {preview}
          </span>
          {b.count ? <Count n={b.count} /> : b.dot ? <span className={cx("size-2 shrink-0 rounded-full", b.muted ? "bg-ink-3" : "bg-accent")} /> : null}
        </span>
      </span>
    </a>
  );
});

const CodingAgentRow = memo(function CodingAgentRow({ s, selected, time, mutes, machine }: {
  s: Session;
  selected: boolean;
  time: string;
  mutes: AgentMutes;
  machine?: Machine;
}) {
  const { ix, heldOnly } = useStore((state) => rowCards(state.interactions, s.machine_id, s.session_id));
  const row = !s.view && heldOnly && stateOf(s) === "needs_you" ? { ...s, state: "working" as const, pending_interactions: 0 } : s;
  const st = stateOf(row);
  const act = activityOf(row);
  const muted = isMuted(row, mutes);
  const awaiting = awaitsReply(row, mutes);
  const finished = justFinished(row, mutes);
  const waiting = backgroundWaiting(row);
  const line = rowLine(row, ix, awaiting, finished);
  const preview = line?.text || plainMarkdown(sessionPreview(row)) || row.activity || "";
  const pending = row.pending_interactions ?? 0;
  const unreadDot = !muted && pending === 0 && (act === "unread" || act === "needs_you");
  const engine = resolveHostingEngine(row, machine);
  const badgeText = engine?.name || machine?.name || "";
  const to = codingMessagesRoute(s.machine_id, s.session_id);
  const title = sessionTitle(row);

  return (
    <a
      data-chat={codingKey(s.machine_id, s.session_id)}
      href={href(to)}
      onClick={(e) => {
        rememberSessionRow(s);
        onLinkClick(e, to);
      }}
      aria-current={selected ? "page" : undefined}
      className={conversationRowClass(selected)}
    >
      <CodingAgentAvatar
        session={row}
        size={40}
        ring="surface"
        machine={machine}
        status={{ state: st, awaiting, finished, waiting }}
      />
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cx("truncate text-meta", (pending > 0 || act === "unread" || act === "needs_you") && !muted ? "font-semibold text-ink" : "font-medium text-ink")}>{title}</span>
          {badgeText && (
            <span className="shrink-0 rounded-full bg-field px-1.5 text-submeta leading-[16px] font-medium whitespace-nowrap text-ink-3">{badgeText}</span>
          )}
          {muted && <Icon name="bellOff" size={11} className="shrink-0 text-ink-3" />}
          <span className="flex-1" />
          <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{time}</span>
        </span>
        <span className="mt-0.5 flex items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-tree-row text-ink-2">
            {line?.lead && (
              <span className={cx("mr-1 font-medium", line.tone === "reply" ? "text-green" : "text-status-needs-ink")}>
                {line.lead}
              </span>
            )}
            {preview || t("messages.kind_coding")}
          </span>
          {pending > 0 ? <Count n={pending} /> : unreadDot ? <span className="size-2 shrink-0 rounded-full bg-accent" /> : null}
        </span>
      </span>
    </a>
  );
});

const AgentRow = memo(function AgentRow({ s, selected, time }: { s: AgentSession; selected: boolean; time: string }) {
  const to = agentMessagesRoute(s.id);
  const preview = agentPreview(s, (text) => t("messages-chats.preview_mine", { text }));
  const unread = s.unreadCount > 0;
  return (
    <a
      data-chat={agentKey(s.id)}
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      aria-current={selected ? "page" : undefined}
      className={conversationRowClass(selected)}
    >
      <QuotaRing quota={s.quota} size={40}><AgentAvatar s={s} size={40} /></QuotaRing>
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cx("truncate text-meta", unread ? "font-semibold text-ink" : "font-medium text-ink")}>{s.title || t("lib-format.untitled_session")}</span>
          <span className="shrink-0 rounded-full bg-field px-1.5 text-submeta leading-[16px] font-medium whitespace-nowrap text-ink-3">{providerLabel(s.provider)}</span>
          <QuotaBattery quota={s.quota} />
          <span className="flex-1" />
          <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{time}</span>
        </span>
        <span className="mt-0.5 flex items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-tree-row text-ink-2">{preview || t("messages.kind_agent")}</span>
          {unread && <Count n={s.unreadCount} />}
        </span>
      </span>
    </a>
  );
});

const ChatRow = memo(function ChatRow({ c, selected, time, account }: { c: LarkConversation; selected: boolean; time: string; account?: number }) {
  const to = messagesRoute(c.id);
  const b = unreadBadge(c);
  const preview = conversationPreview(c);
  return (
    <a
      data-chat={c.id}
      href={href(to)}
      onClick={(e) => onLinkClick(e, to)}
      aria-current={selected ? "page" : undefined}
      className={conversationRowClass(selected)}
    >
      <LarkAvatar name={c.name} size={40} avatarURL={c.avatar_url} avatar={c.avatar} account={account} />
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className={cx("truncate text-meta", b.count || b.dot ? "font-semibold text-ink" : "font-medium text-ink")}>{c.name}</span>
          {c.is_group && <Icon name="layers" size={11} className="shrink-0 text-ink-3" />}
          {c.muted && <Icon name="bellOff" size={11} className="shrink-0 text-ink-3" />}
          <span className="flex-1" />
          <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{time}</span>
        </span>
        <span className="mt-0.5 flex items-center gap-2">
          <span className="min-w-0 flex-1 truncate text-tree-row text-ink-2">
            {c.at_me && <span className="mr-1 font-medium text-attention">{c.at_all ? t("messages.at_all") : t("messages.at_me")}</span>}
            {preview}
          </span>
          {b.count ? <Count n={b.count} /> : b.dot ? <span className={cx("size-2 shrink-0 rounded-full", b.muted ? "bg-ink-3" : "bg-accent")} /> : null}
        </span>
      </span>
    </a>
  );
});
