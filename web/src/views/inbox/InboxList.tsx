import { ConnectorPicture } from "./ConnectorPicture";
import "./inbox-row-focus.css";
// The inbox list (docs/assistant/inbox.md"App"): the section bar on top (Needs you, In progress, FYI, Done or All;
// "Section bar", #9053), filters by source and kind, search, then the section chosen; under All every section stacked,
// Needs you (agents waiting on you first), In progress, FYI, Collapsed and Done, each opening / closing from its title.
import { Fragment, memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type Dispatch, type SetStateAction } from "react";
import { conversationRoute, interactionAsk, interactionTitle, isDone, itemKey, itemRoute, sameItem, markInbox, reloadInbox, STALE_ACTION_DAYS, useInbox, type InboxItem, type InboxMute, type SectionKey } from "../../lib/inbox";
import { agentDraft, isLark, isStaleAction, liveStaleActionItems, setDone, loadOlderDone } from "../../lib/inbox-more";
import { muteItem, sendReply, setAllDone } from "../../lib/inbox-writes";
import { loadDoneDays, loadDoneGroup, inboxSourceLabelFilter, matches, sections, TIERS, waitingAgents, doneWithHistory } from "../../lib/inbox-list";
import { lineSummary, markdownInSummary, withoutMarks } from "../../lib/inbox-markdown";
import { canAddInboxTodo, canLinkInboxTask, readPersonalTodoSections, singleManagerOf, useInboxWorkScope } from "../../lib/inbox-work";
import { agentWorking, connectorSources, KIND_FILTERS, labelIsUrgent, mailAccounts, repeatsSummary, interactionAgentTitle, listInboxMutes, muteLine, muteShortName, muteTitle, policyMenuTitle, unmuteInbox, BULK_CONFIRM_AT, bulkScope, bulkScopeName, mailShort } from "../../lib/inbox-page";
import { nowText, rowMeta } from "../../lib/inbox-now";
import { chatStacks, dayGroupCounts, doneGroups, groupByChannel, groupBySource, groupByTime, openAtFirst, sortTimeKeys, timeRange, timeTitle, type Grouping, type InboxChatStack, type InboxGroup } from "../../lib/inbox-groups";
import { chooseScope, scopeWaiting, useInboxScopeRows, useInboxScopes } from "../../lib/inbox-scopes";
import { barLanding, barRows, barSectionOf, barStep, inboxBar, searching, type BarChoice } from "../../lib/inbox-bar";
import { useMailAccounts } from "../../lib/mail";
import { hubTranslation, useTranslatePrefs } from "../../lib/translate";
import { machineWithHub } from "../../lib/mesh";
import { href, navigate, onLinkClick } from "../../lib/router";
import { openedInInbox, openedItemState } from "../../lib/inbox-nav";
import { restoreListScroll, useInboxListScroll, useInboxView } from "../../lib/inbox-view-memory";
import { useInboxSourceOptions, useInboxSources } from "../../lib/inbox-sources";
import { integrationHref } from "../../lib/settings-href";
import { subscriptionsHref, useInboxSourcesShown, useSubscriptionsShown } from "../../lib/subscriptions";
import { type Manager } from "../../lib/managers";
import { scoped, useScope, useScoped } from "../../lib/current-assistant";
import { useStore, useLarkOn } from "../../lib/store";
import { usePublicUIPlacements } from "../../lib/ui-placements-client";
import { NARROW, useMedia } from "../../lib/viewport";
import { browserStorage } from "../../lib/compatibility";
import { hubServes, moduleFeature, useModuleStates } from "../../core/module-host";
import { inboxSourceVisibility, visibleInboxKinds } from "../../lib/inbox-source-availability";
import { directoryVisibleCards } from "../../lib/sessions";
import type { Interaction } from "../../lib/types";
import { t } from "../../i18n";
import { When } from "../../ui/When";
import { cardState, requestRoute } from "../../lib/card-focus";
import { useDirectionName } from "../../lib/direction-names";
import { resolveInteractionFallbackTitle } from "../../lib/interaction-title";
import { requestHome, requestHomeMachine } from "../../lib/child-sessions";
import { Button, Collapse, cx, Dialog, IconButton, Loading, Menu, Spinner, toast, useMenu, type MenuItem } from "../../ui/atoms";
import { errorText } from "../../lib/api";
import { contextMenuProps } from "../../ui/context-menu";
import type { MenuAt } from "../../ui/menu-model";
import { Icon, type IconName } from "../../ui/icons";
import { openPolicyDialog, RulesDialog } from "./PolicyDialog";
import { isNoHover } from "../../ui/media-query";
import { scrollBehavior } from "../../ui/stream/motion";
import { whenIdle } from "../../ui/stream/idle";
import { DraftDialog } from "./InboxDialogs";
import { TriageBanner } from "./TriageBanner";
import { UnreadNotice } from "./UnreadNotice";
import { ScopeNotice } from "./InboxScopes";
import { EventMark, showsWaitingOnTask, terminalThreadState, ThreadStateBadge } from "./InboxEvent";
import { primaryConfirmedTaskProgress, TaskProgressIcon, taskProgressTone, todoForwardLabel } from "./InboxTaskLinks";
import { canMerge, mergeItems } from "../../lib/inbox-actions";
import { dueMenu, openTodoDialog } from "./InboxTodoDialog";
import { openCreateTaskDialog, openLinkTaskDialog, preloadInboxTaskDialogs, taskActionMenu } from "./InboxTaskDialogsHost";
import { backgroundPreset } from "./InboxHandOff";
import { queueRowHandOff } from "./handoff-send";
import { handOffPresets } from "../../lib/inbox-handoff";
import { FolderBar, FolderLine, FolderSettingsDialog, openFolderDialog, useFoldersShown } from "./InboxFolders";
import { folderCrumbs, UNFILED } from "../../lib/inbox-folders";
import { AgentWorking, DraftCard, Glyph, ItemAvatar, KindMark, Spark, StatusMenu, type GlyphName } from "./InboxParts";
import { generatedReplies } from "./draft-cache";
import { useItemReadOnly } from "./item-write-gate";
import { CheckMark } from "../settings/ProviderFields";
import { InboxBar } from "./InboxBar";
import { groupClear, type GroupClear } from "./group-clear";
import { OfflineState, useShownOffline } from "../ManagerParts";
import { INBOX_FILTERS, INBOX_FOLDERS, INBOX_SEARCH, INBOX_SELECTION_ACTIONS, projectInboxListToolbar } from "./inbox-list-toolbar-placements";

function useStored(key: string): [string, (v: string) => void] {
  const [v, setV] = useState(() => {
    try { return browserStorage()?.getItem(key) ?? ""; } catch { return ""; }
  });
  return [v, (x: string) => {
    setV(x);
    try {
      const s = browserStorage();
      if (!s) return;
      if (x) s.setItem(key, x);
      else s.removeItem(key);
    } catch { /* storage blocked or full */ }
  }];
}

/** The groups opened or closed by hand, kept on this device (#2059): "<manager group>|<section>|<group>" → open. */
function useFolds(): [Record<string, boolean>, (key: string, open: boolean) => void] {
  const [folds, setFolds] = useState<Record<string, boolean>>(() => {
    try {
      return JSON.parse(localStorage.getItem("inbox.folds") ?? "{}") as Record<string, boolean>;
    } catch {
      return {};
    }
  });
  const put = (key: string, open: boolean) => setFolds((o) => {
    const n = { ...o, [key]: open };
    localStorage.setItem("inbox.folds", JSON.stringify(n));
    return n;
  });
  return [folds, put];
}

/** The sections open at first (in every manager's group): Needs you and FYI. */
const OPEN_AT_FIRST = new Set(["action", "fyi"]);

/** What a choice with nothing in it says, while other sections have rows (#9053). */
const SECTION_EMPTY: Record<Exclude<BarChoice, "all">, string> = {
  action: "inbox-inboxlist.empty_action",
  working: "inbox-inboxlist.empty_working",
  fyi: "inbox-inboxlist.empty_fyi",
  noise: "inbox-inboxlist.empty_noise",
  done: "inbox-inboxlist.empty_done",
};

/** Selecting (#2059): the picked items' keys (itemKey), null when not selecting. */
type Picked = Set<string> | null;
const alwaysBeside = () => true;

/** `selected`: the item opened (its id and manager); `routed`: that item, once the list or the hub has it. `picked` /
 *  `onPicked`: selecting, from the page's "Select". `listBeside`: whether the list is drawn beside an opened item (a wide
 *  page) rather than hidden under it; a list on its own is in sight. `onChatStack` gives the detail pane the opened
 *  item's stack from the same filtered section that the list uses. */
export function InboxList({ selected, routed, picked: requestedPick = null, onPicked, listBeside = alwaysBeside, onChatStack }: {
  selected?: { id: string; manager?: string };
  routed?: InboxItem;
  picked?: Picked;
  onPicked?: Dispatch<SetStateAction<Picked>>;
  listBeside?: () => boolean;
  onChatStack?: (stack: InboxChatStack | undefined) => void;
}) {
  const view = useInboxView();
  // with several assistants the list is the current one's (docs/assistant/managers.md "Clients"); one: every item
  const mine = useScope("installed");
  const workScope = useInboxWorkScope();
  const all = useScoped(useInbox((s) => s.items), "installed");
  // an Inbox scope picked in the header (lib/inbox-scopes.ts, #21259): the rows it names, out of the same list; the
  // folders, the sources to filter by and the whole Inbox's own states still go by every row
  const items = useInboxScopeRows(all);
  const scopePick = useInboxScopes((s) => s.pick);
  const scopeStatus = useInboxScopes((s) => s.status);
  const scopeAnswered = useInboxScopes((s) => s.members !== null);
  // A pick narrows the list only once its answer is in: before it (still out, or its provider not answering) every row is
  // shown, so the waiting Agents, Done's history, the empty state and what a bulk action names stay the whole Inbox's.
  const narrowing = scopePick !== null && scopeAnswered;
  const narrowedTo = narrowing ? scopePick : null;
  // and the bulk actions wait for it rather than act on every row while a scope is picked
  const fullPending = useInbox((s) => s.fullPending);
  const storeLoaded = useStore((s) => s.loaded);
  const loaded = useInbox((s) => s.loaded);
  // A failed scope refresh keeps its previous rows for reading. They cannot authorize a batch, even
  // when a selection was already active or the last successful scope still has members.
  const bulkHeld = !loaded || !storeLoaded || fullPending || (scopePick !== null && (!scopeAnswered || scopeStatus !== "ok"));
  const picked = bulkHeld ? null : requestedPick;
  const loading = useInbox((s) => s.loading);
  const error = useInbox((s) => s.error);
  const triage = useInbox((s) => s.triage);
  const storedSources = useInbox((s) => s.storedSources);
  const larkExtension = useLarkOn();
  useModuleStates();
  const sourceVisibility = inboxSourceVisibility({
    lark: larkExtension || hubServes(moduleFeature("lark")),
    mail: hubServes(moduleFeature("mail")),
  }, storedSources);
  const emptyDoneHint = sourceVisibility.lark && sourceVisibility.mail ? "inbox-inboxlist.empty_all_done_hint"
    : sourceVisibility.lark ? "inbox-inboxlist.empty_all_done_hint_lark"
    : sourceVisibility.mail ? "inbox-inboxlist.empty_all_done_hint_mail"
    : "inbox-inboxlist.empty_all_done_hint_generic";
  // Only a complete answer may establish counts, empty states or the scope of a bulk operation. The
  // unfiltered first screen can already show usable rows from either source while the other one loads.
  const complete = loaded && storeLoaded && (!fullPending || Boolean(error && !all.length))
    && !(scopePick !== null && scopeStatus === "loading");
  const [source, setSource] = useStored("inbox.source");
  const [kind, setKind] = useStored("inbox.kind");
  // A hidden source or kind chip must not remain as an invisible persisted filter (#17399, #17814).
  useEffect(() => {
    if (!sourceVisibility.lark && source === "feishu") setSource("");
    if (!sourceVisibility.mail && kind === "mail") setKind("");
  }, [sourceVisibility.lark, source, sourceVisibility.mail, kind]);
  // Needs you, FYI and Collapsed by source, by channel (#21259) or by time (#2059), kept on this device; Done is always by
  // time. By channel without a channel anywhere draws as By source does.
  const [groupingSaved, setGrouping] = useStored("inbox.grouping");
  const grouping: Grouping = groupingSaved === "time" ? "time" : groupingSaved === "channel" ? "channel" : "source";
  const [folds, putFold] = useFolds();
  const history = useInbox((st) => st.history.filter(isDone));
  const historyMore = useInbox((st) => st.historyMore);
  const historyLoading = useInbox((st) => st.historyLoading);
  const historyError = useInbox((st) => st.historyError);
  const doneDays = useInbox((st) => st.doneDays);
  const groupLoading = useInbox((st) => st.groupLoading);
  const groupComplete = useInbox((st) => st.groupComplete);
  const [storedFolder, setFolder] = useStored("inbox.folder");
  const [query, setQueryState] = useState(() => view.listQuery());
  // The section bar's choice (#9053), kept with this history entry as the search is: each visit opens on Needs you,
  // and it stays while the Inbox is open (an item opened and closed, a refresh, a filter).
  const [bar, setBar] = useState(() => view.listBar());
  useEffect(() => view.setListBar(bar), [view, bar]);
  const choice = bar.chosen;
  const setQuery = (value: string) => {
    setQueryState(value);
    view.setListQuery(value);
    // a search looks through the whole Inbox: its text shows All, and clearing it brings back the choice put aside. It
    // takes over from an opened item's way back (below): what it puts aside is the choice the reader had before that item
    // moved the list, and closing the item then leaves the search where it is
    setBar((b) => {
      const next = barStep({ ...b, query }, { query: value });
      if (next.chosen === b.chosen && next.saved === b.saved) return b;
      return { chosen: next.chosen, saved: b.landedFrom && searching(value) ? b.landedFrom : next.saved, landedFrom: null };
    });
    if (searching(value) !== searching(query)) setLanding(null);
  };
  const publicPlacements = usePublicUIPlacements();
  const narrow = useMedia(NARROW);
  const toolbarPlacement = useMemo(
    () => projectInboxListToolbar(publicPlacements, narrow ? "compact" : "regular"),
    [publicPlacements, narrow],
  );
  const foldersShown = useFoldersShown(all);
  const foldersVisible = foldersShown && toolbarPlacement.showFolders && !fullPending;
  // folders hidden (turned off, nothing filed, or hidden via placements): a folder picked before does not filter what can't be seen
  const folder = foldersVisible ? storedFolder : "";
  // The agents waiting, picked in the store: the list holds the store's own interaction objects, so a sessions or
  // machines push that leaves them as they were keeps the same array (useStore compares it item by item) and the list,
  // with every row in it, does not render again. Under a scope, only the cards of the Agent session it stands for (none
  // for a scope that stands for none): they are the apps' own rows, which the hub's filter never sees.
  const waitingAll = useScoped(useStore((st) => waitingAgents(directoryVisibleCards(st.interactions), st.sessions, st.mutes, { source, kind, query, folder })), "installed");
  const agents = useMemo(() => scopeWaiting(waitingAll, narrowedTo), [waitingAll, narrowedTo]);
  // the sections opened or closed by hand, by "<manager group>:<section>" (each manager's group keeps its own; one
  // manager: the group ""), the others as they are at first
  const [toggled, setToggled] = useState<Set<string>>(() => view.listToggled());
  const isOpen = (group: string, k: string) => OPEN_AT_FIRST.has(k) !== toggled.has(`${group}:${k}`);
  const [editing, setEditing] = useState<InboxItem | null>(null);
  const accounts = useMailAccounts();
  const more = useMenu();
  const taskBulkMenu = useMenu();
  const [mutesOpen, setMutesOpen] = useState(false);
  const [rulesOpen, setRulesOpen] = useState(false);
  const subscriptionsShown = useSubscriptionsShown();
  const sourcesShown = useInboxSourcesShown();
  const [foldersOpen, setFoldersOpen] = useState(false);
  // Clean up all over many items asks first; the items are the ones shown when it was asked.
  const [confirm, setConfirm] = useState<{ items: InboxItem[]; scope: string } | null>(null);
  // Needs you's "Mark {days}d+ as done" (explicit, scoped exception to group-clear.ts's no-batch-on-Needs-you rule;
  // see lib/inbox-more.ts isStaleAction): unlike Clean up all, asks every time, however few items, since this is a
  // standing button on an open-ended section rather than a one-off count the user just chose.
  const [staleConfirm, setStaleConfirm] = useState<{ items: InboxItem[] } | null>(null);

  // The opened item stays in sight in the list (a link straight to it, a click in the detail), except while a returned
  // history entry's own scroll position is being put back.
  const selectedKey = selected ? itemKey(selected) : "";
  const listBox = useRef<HTMLDivElement>(null);
  const showSelected = () => listBox.current?.querySelector("[data-item-current]")?.scrollIntoView({ block: "nearest" });
  useInboxListScroll(listBox, view, selectedKey, loaded && !fullPending, storeLoaded, showSelected);
  const measured = useRef({ rows: false, complete: false });
  useLayoutEffect(() => {
    if (!measured.current.rows && listBox.current?.querySelector("[data-item]")) {
      measured.current.rows = true;
      markInbox("rows");
    }
    if (!measured.current.complete && complete && !error) {
      measured.current.complete = true;
      markInbox("complete");
    }
  }, [all, complete, error]);

  const s = useMemo(() => sections(items, { source, kind, query, folder }), [items, source, kind, query, folder]);
  const stacksByTier = useMemo(() => ({
    action: chatStacks(s.tiers.action),
    working: undefined,
    fyi: chatStacks(s.tiers.fyi),
    noise: undefined,
  }), [s]);
  const selectedSection = routed && barSectionOf(routed);
  const activeChatStack = complete && !bulkHeld && routed && selectedSection && selectedSection !== "done"
    ? stacksByTier[selectedSection]?.get(routed)
    : undefined;
  useLayoutEffect(() => {
    onChatStack?.(activeChatStack);
  }, [activeChatStack, onChatStack]);
  const doneRows = useMemo(() => doneWithHistory(s.done, narrowing ? [] : scoped(history, mine), { source, kind, query, folder }, all),
    [s.done, narrowing, history, mine, source, kind, query, folder, all]);
  // what the folder bar counts: the items the other filters leave
  const inFilters = useMemo(() => (foldersShown ? items.filter((it) => matches(it, { source, kind, query })) : []), [foldersShown, items, source, kind, query]);
  // several assistants: the list's one group is the current assistant's (its Done history and day counts are asked of
  // it by name); one: the group "" as before
  const byManager = useMemo(() => (mine.manager ? [{ manager: mine.manager, sec: s, ags: agents }] : null), [mine.manager, s, agents]);
  // the hub's list of mail accounts is the default assistant's: with several, the Source menu's accounts are the ones the
  // current one's items name
  const chips = mailAccounts(mine.several ? [] : accounts, all);
  const sourceOptions = useInboxSourceOptions(mine.manager?.id);
  const connectors = useMemo(() => {
    const choices = connectorSources(all);
    const seen = new Set(choices.map((choice) => choice.id));
    for (const option of sourceOptions) {
      if (option.source_label || ["lark", "larkcli", "feishu", "mail"].includes(option.source) || seen.has(option.source)) continue;
      choices.push({ id: option.source, name: option.name || option.source });
      seen.add(option.source);
    }
    return choices;
  }, [all, sourceOptions]);
  const sourceLabels = useMemo(() => {
    const labels = new Map<string, string>();
    for (const it of all) {
      if (it.source_label) labels.set(it.source_label, it.source_label_name || it.source_label);
    }
    for (const option of sourceOptions) {
      if (option.source_label) labels.set(option.source_label, option.name || option.source_label);
    }
    return labels;
  }, [all, sourceOptions]);
  const sourceLabel = inboxSourceLabelFilter(source);
  // By channel is offered once some item names its connector's channel
  const channels = useMemo(() => all.some((it) => it.connector?.channel), [all]);
  const failed = Boolean(error) && (!all.length || fullPending);
  const incomplete = fullPending && Boolean(error && all.length);
  const preview = !complete && !picked && choice === "action" && !scopePick && !storedFolder && !source && !kind && !query;
  // A preview or a failed catch-up can render rows and the ordinary inline Retry. Only a
  // complete read can determine empty results, counts, history or group membership.
  const ready = complete || preview || incomplete;
  const empty = !incomplete && !s.tiers.action.length && !s.tiers.working.length && !s.tiers.fyi.length && !s.tiers.noise.length && !agents.length;
  // the current assistant offline (several assistants): the hub's merged list leaves it out, so nothing here means it
  // couldn't answer, not that it has nothing; it says so instead of "All caught up" or the first-run page
  const offline = useShownOffline();
  const away = complete && empty && !failed && Boolean(offline);
  // nothing ever came in, nothing filtered: is anything connected at all? (still unknown: the plain "All caught up")
  const sources = useInboxSources(complete && empty && !failed && !away && !all.length && !narrowing && !query && !source && !kind && !folder);
  const unconnected = complete && !narrowing && sources && !sources.connected ? sources : null;
  const filtered = Boolean(source || kind || query || folder);
  // what a bulk action's words name: the scope first, then the filters and the search
  const narrowed = filtered || narrowing;
  // a filter or a folder narrows the list (the search alone says so in its own field)
  const chipsOn = Boolean(source || kind || folder);
  // "Clear filters" under a filtered list that shows nothing open: back to the whole Inbox (the filters are kept on this
  // device, so a list left filtered last time opens filtered). The button goes with the empty state, so the keyboard
  // moves to the first filter's menu button (a button: no phone keyboard comes up for it).
  const filtersRow = useRef<HTMLDivElement>(null);
  // the sources to choose from: Lark, each mail account, each connector (the source groups' order)
  const hasSources = sourceVisibility.lark || chips.length > 0 || connectors.length > 0 || sourceLabels.size > 0;
  // The Mail kind follows the same offered/retained rule as the Mail source entry (#17814).
  const kindFilters = visibleInboxKinds(KIND_FILTERS, sourceVisibility);
  const clearFilters = () => {
    filtersRow.current?.querySelector<HTMLButtonElement>("[data-filter-menu]")?.focus();
    setSource("");
    setKind("");
    setFolder("");
    setQuery("");
  };
  // Clean up all: the open items the list shows (its filters and search); the agents waiting are not items.
  const openInView = kind === "agent" ? [] : [...s.tiers.action, ...s.tiers.working, ...s.tiers.fyi, ...s.tiers.noise];
  const filterNames = [
    sourceLabel ? sourceLabels.get(sourceLabel) ?? sourceLabel : source === "feishu" ? t("inbox-inboxlist.source_lark") : connectors.find((c) => c.id === source)?.name ?? mailShort(chips.find((a) => a.id === source)?.email ?? ""),
    KIND_FILTERS.find((k) => k.key === kind)?.label ?? "",
    folder === UNFILED ? t("inbox-folders.unfiled") : folderCrumbs(folder).at(-1)?.name ?? "",
  ];
  // what each filter's button says: its choice, or "All …"; a source no longer listed by its id, so it can be seen and cleared
  const sourceName = source ? filterNames[0] || source : t("inbox-inboxlist.all_sources");
  const kindName = kind ? filterNames[1] || kind : t("inbox-inboxlist.all_kinds");
  // what it covers, said only once the list is in: loading or after a failed read there is nothing to count yet, and
  // "Nothing to do" there claimed an Inbox nobody had read (audit item 84). Nothing open under filters or a search
  // names them without a count: "Nothing to do" there read as the whole Inbox done (audit item 15). A scope that narrows
  // the list is named first, as the filters are; one whose rows aren't known yet holds Clean up all, which says nothing.
  const bulkNames = narrowedTo ? [narrowedTo.name, ...filterNames] : filterNames;
  const scope = !complete || failed || bulkHeld ? "" : openInView.length || !narrowed ? bulkScope(bulkNames, query, openInView.length) : bulkScopeName(bulkNames, query);
  // Selecting (#2059): the open items in sight can be picked (in the sections shown open; In progress is always open); the
  // agents waiting and the done items cannot. What is picked counts and is acted on only while the list shows it.
  const picking = picked !== null;
  const cleanAllDisabled = !complete || picking || bulkHeld || !openInView.length;
  // What each manager's sections show (#2059): their groups, titled when there are two or more (or agents above the
  // items), and Done with the hub's history, by when it was done.
  const now = useMemo(() => Date.now(), [items, history]);
  const order = ["lark", ...chips.map((a) => `mail:${a.id}`), ...connectors.map((c) => `c:${c.id}`)];
  const mailName = (account: string) => chips.find((a) => a.id === account)?.email ?? account;
  // the group an opened item's landing opened (below) is open until it is folded or the list goes back
  const [landOpen, setLandOpen] = useState("");
  const groupOpen = (group: string, section: string, key: string) => {
    const id = `${group}|${section}|${key}`;
    return id === landOpen || (folds[id] ?? openAtFirst(section, key));
  };
  const putGroupFold = (id: string, open: boolean) => {
    if (id === landOpen) setLandOpen("");
    putFold(id, open);
  };
  // Done's groups (#2969). With the hub's day counts (#2967) every group they name is listed with its count, loaded or not,
  // and loads its own items when it opens; filtered or searched, the counts are of what is loaded ("n+" until the group
  // is complete). Without them, as before: what the history has loaded, "n+" on the last group while there is more.
  // Under a scope Done is the list's own done rows of it: the history and the day counts are the whole Inbox's (#21259).
  const doneGroupsOf = (group: string, done: InboxItem[]): { groups: DoneGroup[]; next?: DoneGroup } => {
    const loaded = doneGroups(done, now);
    const days = narrowing ? undefined : doneDays[group];
    if (!days) return { groups: loaded.map((g, i) => ({ ...g, count: g.items.length, plus: !narrowing && i === loaded.length - 1 && historyMore.includes(group), more: false, range: timeRange(g.key, now) })) };
    const counts = dayGroupCounts(days, now, filtered ? 0 : loaded.find((g) => g.key === "just")?.items.length ?? 0);
    const byKey = new Map(loaded.map((g) => [g.key, g.items]));
    // complete: a page of its own reached its start, or (unfiltered) as many are loaded as the hub counts. The list's
    // done items don't make a group complete: it carries only the newest of the last days' (#5549), the rest page in.
    const complete = (key: string, loadedCount: number) => groupComplete.includes(`${group}|${key}`)
      || (!filtered && loadedCount >= (counts.get(key) ?? 0));
    const groupOf = (key: string): DoneGroup => {
      const items = byKey.get(key) ?? [];
      const done = complete(key, items.length);
      return { key, title: timeTitle(key), items, count: filtered ? items.length : Math.max(items.length, counts.get(key) ?? 0), plus: filtered && !done, more: !done, range: timeRange(key, now) };
    };
    // filtered, only the groups with items that match show; "Show older" under Done loads the newest one the hub counts
    // that hasn't all come
    const pending = filtered ? sortTimeKeys(counts.keys(), now).find((key) => !complete(key, 0)) : undefined;
    return { groups: sortTimeKeys(filtered ? byKey.keys() : [...byKey.keys(), ...counts.keys()], now).map(groupOf), next: pending ? groupOf(pending) : undefined };
  };
  const layout = (byManager ?? [{ manager: null, sec: s, ags: agents }]).map(({ manager, sec, ags }) => {
    const tiers = TIERS.map((tier) => {
      const list = loaded ? sec.tiers[tier.key] : [];
      const waiting = storeLoaded && tier.key === "action" ? ags : [];
      const stacks = complete ? stacksByTier[tier.key] : undefined;
      const rows = stacks?.size ? list.filter((it) => (stacks.get(it)?.items[0] ?? it) === it) : list;
      const grouped = !complete || tier.key === "working" ? [] : grouping === "time" ? groupByTime(rows, now, (it) => it.updated_at) : grouping === "channel" ? groupByChannel(rows, order, mailName) : groupBySource(rows, order, mailName);
      // A stack belongs to its latest item's group. Actions and counts in that group cover all of its items.
      const groups = grouped.map((g) => ({ ...g, rows: g.items, items: stacks?.size ? g.items.flatMap((it) => stacks.get(it)?.items ?? [it]) : g.items }));
      return { tier, list, waiting, groups, rows, stacks, titled: complete && tier.key !== "working" && (groups.length > 1 || (waiting.length > 0 && list.length > 0)) };
    });
    const group = manager?.id ?? "";
    const { groups: dg, next } = doneGroupsOf(group, doneRows);
    return { manager, group, sec, ags, tiers, done: doneRows, doneGroups: dg, doneNext: next };
  });
  // The section bar (#9053), over the list's one group (the current assistant's, or every item's): each section's rows
  // under the filters and the search (Needs you's with the agents waiting, as its title counts them; Done's loaded, and
  // the hub's day counts while nothing narrows the list), the sections the choice draws, and why it draws nothing.
  const here = layout[0]!;
  const hereDays = narrowing ? undefined : doneDays[here.group];
  const sectionBar = inboxBar({
    rows: barRows(here.sec, here.ags.length, here.done.length),
    chosen: choice,
    chips: chipsOn,
    search: searching(query),
    doneDays: hereDays ? Object.values(hereDays).reduce((n, c) => n + c, 0) : undefined,
    scoped: narrowing,
  });
  if (!complete) {
    sectionBar.bar = sectionBar.bar.map((entry) => ({ ...entry, count: null }));
    sectionBar.shown = preview ? ["action"] : [];
  }
  // a section drawn open: under a choice, the one chosen, which doesn't fold; under All, as its title left it (In
  // progress is always open)
  const sectionOpen = (group: string, k: SectionKey | "done") => (choice === "all" ? k === "working" || isOpen(group, k) : k === choice);
  // the open items in sight: in sections and groups shown open
  const shownOpen = kind === "agent" ? [] : layout.flatMap(({ group, tiers }) => tiers.filter(({ tier }) => sectionOpen(group, tier.key))
    .flatMap(({ tier, list, groups, titled }) => (titled ? groups.filter((g) => groupOpen(group, tier.key, g.key)).flatMap((g) => g.items) : list)));
  const chosen = picking ? openInView.filter((it) => picked.has(itemKey(it))) : [];
  const shownKeys = new Set(shownOpen.map(itemKey));
  const chosenFolded = chosen.filter((it) => !shownKeys.has(itemKey(it))).length;
  // picked rows under another choice are out of sight as a folded group's are; the bar says so in other words
  const chosenElsewhere = choice === "all" ? 0 : chosen.filter((it) => barSectionOf(it) !== choice).length;
  // a group's check: picks all of it, folded or not, or unpicks all of it when all are picked
  const pickGroup = useCallback((list: InboxItem[]) => onPicked?.((p) => {
    if (!p) return p;
    const n = new Set(p);
    const all = list.every((it) => n.has(itemKey(it)));
    for (const it of list) {
      if (all) n.delete(itemKey(it));
      else n.add(itemKey(it));
    }
    return n;
  }), [onPicked]);
  const historyManagers = byManager ? byManager.map((g) => g.manager.id) : [undefined];
  // Done's history from the hub (the list holds only the last few days): each manager's day counts once the list is in
  // (#2967), so Done lists every day's group and count before it opens; a manager without them gets a first page of its
  // history instead, and more on "Show older", as before
  useEffect(() => {
    // under a scope Done has only the list's rows: they are read once All channels is back
    if (!complete || narrowing) return;
    void loadDoneDays(historyManagers).then((without) => {
      if (without.length && !history.length) void loadOlderDone(without);
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [complete, mine.manager?.id, narrowing]);
  // A Done group shown open whose items haven't all come loads its first page by itself, once while the list is up;
  // the next pages come on its "Show older", so opening 1+ month doesn't stream in every item of it
  const autoLoaded = useRef(new Set<string>());
  useEffect(() => {
    if (!complete || narrowing) return; // Done under a scope has only the list's rows
    for (const { manager, group, doneGroups: dg } of layout) {
      if (!doneDays[group] || !sectionOpen(group, "done")) continue;
      for (const g of dg) {
        const id = `${group}|${g.key}`;
        if (!g.more || autoLoaded.current.has(id)) continue;
        // A sole group has no fold control; opening Done already opens it.
        if (dg.length > 1 && !groupOpen(group, "done", g.key)) continue;
        autoLoaded.current.add(id);
        void loadDoneGroup(manager?.id, g.key, g.range);
      }
    }
  });
  const jumpTo = (group: string, key: string) => {
    if (!sectionOpen(group, "done")) toggle(group, "done");
    putFold(`${group}|done|${key}`, true);
    requestAnimationFrame(() => scrollListTo(document.querySelector(`[data-group="${CSS.escape(`${group}|done|${key}`)}"]`)));
  };
  const allChosen = shownOpen.length > 0 && shownOpen.every((it) => picked?.has(itemKey(it)));
  // Select all adds what is in sight to what is picked (a folded group picked whole stays picked); Deselect all clears all
  const pickAll = () => onPicked?.((p) => (allChosen ? new Set() : new Set([...(p ?? []), ...shownOpen.map(itemKey)])));
  // A right click (the owner, 2026-12-03): "Select" in a row's menu starts selecting with that row picked; while selecting,
  // a right click on a row picks it (if it was not) and opens what the bar does, for all that is picked
  const startPick = useCallback((items: InboxItem[]) => onPicked?.(new Set(items.map(itemKey))), [onPicked]);
  const [pickMenu, setPickMenu] = useState<MenuAt | null>(null);
  // Invalidate open menus and confirmations before paint. A retry must never revive actions on a
  // snapshot of an earlier scope, even if the same items are present again.
  if (bulkHeld && (confirm || staleConfirm)) {
    setConfirm(null);
    setStaleConfirm(null);
  }
  if (!chosen.length && (pickMenu || taskBulkMenu.anchor)) {
    setPickMenu(null);
    taskBulkMenu.close();
  }
  const openPickMenu = useCallback((items: InboxItem[], at: MenuAt) => {
    onPicked?.((p) => (p ? new Set([...p, ...items.map(itemKey)]) : p));
    setPickMenu(at);
  }, [onPicked]);
  // Mark as done: one bulk request per manager, then the toast with Undo (setAllDone); selecting ends.
  const markChosenDone = () => {
    void setAllDone(chosen, "done");
    onPicked?.(null);
  };
  // Merge: the picked rows become one row (undoable); Add to to-dos asks the due time once. Both end selecting when they went through.
  const mergeable = canMerge(chosen);
  const mergeChosen = () => void mergeItems(chosen).then((ok) => ok && onPicked?.(null));
  const offerTodo = chosen.length
    ? chosen.every((it) => canAddInboxTodo(workScope(it.manager)))
    : canAddInboxTodo(workScope(mine.id));
  const todoChosen = () => openTodoDialog(chosen, () => onPicked?.(null));
  const chosenBatch = singleManagerOf(chosen);
  const offerTaskLinkBulk = chosen.length
    ? chosenBatch.ok && canLinkInboxTask(workScope(chosenBatch.manager))
    : canLinkInboxTask(workScope(mine.id));
  const clearSelection = () => onPicked?.(null);
  // Clean up all files them as Dismiss (dismiss): the user set them aside, they did not handle them.
  const runBulk = () => {
    if (cleanAllDisabled) return;
    if (openInView.length >= BULK_CONFIRM_AT) setConfirm({ items: openInView, scope: bulkScopeName(bulkNames, query) });
    else void setAllDone(openInView, "dismiss");
  };
  const toggle = (group: string, k: string) => {
    const n = new Set(toggled);
    const at = `${group}:${k}`;
    if (n.has(at)) n.delete(at);
    else n.add(at);
    setToggled(n);
    view.setListToggled(n);
  };
  // A choice in the bar shows that section from its top; a search's choice put aside stays for when it is cleared.
  const pickChoice = (c: BarChoice) => {
    if (c === choice) return;
    setBar((b) => {
      const next = barStep({ ...b, query }, { pick: c });
      return { chosen: next.chosen, saved: next.saved, landedFrom: null };
    });
    setLanding(null);
    if (listBox.current) listBox.current.scrollTop = 0;
  };
  // An item the list doesn't show lands the list on its choice (docs/assistant/inbox.md "Section bar"): Done for a done
  // one, All with Collapsed open for a collapsed one; a folded group it is in opens. Opened from outside the Inbox (a
  // link, ⌘K, a Needs-you line elsewhere), that is where the list stays when the item closes, so a link lands where its
  // item lives. Opened from inside (another item's chain or relations), only a list beside the item moves, and closing
  // the item goes back to where the list was: the choice it moved from, the same scroll; a list
  // hidden under the item is left as it is. Once per item opened, so an item marked done from its own page doesn't take
  // the list along to Done; a returned entry keeps the choice it had.
  const [landedFor, setLandedFor] = useState(() => (view.restored ? selectedKey : ""));
  const [landings, setLandings] = useState(0);
  // what inside landings changed besides the choice, to put back with it: the list's scroll before them
  const [landing, setLanding] = useState<{ top: number } | null>(null);
  // the scroll to put back once the list has gone back
  const [goneBack, setGoneBack] = useState<{ top: number } | null>(null);
  // the folded group the item is in, by its fold's id; "" when it is in none
  const foldOf = (it: InboxItem) => {
    const section = barSectionOf(it);
    const groups = section === "done" ? (here.doneGroups.length > 1 ? here.doneGroups : []) : here.tiers.find((x) => x.tier.key === section && x.titled)?.groups ?? [];
    const g = groups.find((x) => x.items.some((y) => sameItem(y, it)));
    return g && !groupOpen(here.group, section, g.key) ? `${here.group}|${section}|${g.key}` : "";
  };
  if (landedFor !== selectedKey && (!selectedKey || (complete && routed))) {
    setLandedFor(selectedKey);
    const group = here.group;
    if (!selectedKey) {
      // an outside landing has nothing to go back to: the list stays where the item lives, its group open
      if (bar.landedFrom) setBar({ ...bar, chosen: bar.landedFrom, landedFrom: null });
      if (landing || bar.landedFrom) {
        setGoneBack({ top: landing?.top ?? 0 });
        setLandOpen("");
      }
      setLanding(null);
    } else if (routed) {
      const shows = sectionOpen(group, barSectionOf(routed));
      const outside = !openedInInbox(window.history.state); // the browser's: `history` in this list is Done's
      // an item outside the scope picked has no row here to land on: the list stays as it is
      const member = !narrowing || items.some((x) => sameItem(x, routed));
      const moves = !shows && member && (outside || listBeside());
      if (moves) {
        const land = barLanding(routed);
        if (outside) {
          // for good, over any way back an earlier item left
          if (land.choice !== choice || bar.landedFrom) setBar({ ...bar, chosen: land.choice, landedFrom: null });
          setLanding(null);
        } else {
          if (land.choice !== choice) setBar({ ...bar, chosen: land.choice, landedFrom: bar.landedFrom ?? choice });
          setLanding({ top: landing?.top ?? view.listScroll() });
        }
      } else if (shows && (bar.landedFrom || landing)) {
        // opened from the list under the choice it moved to: that is where the reader is now
        if (bar.landedFrom) setBar({ ...bar, landedFrom: null });
        setLanding(null);
      }
      const fold = shows || moves ? foldOf(routed) : "";
      if (fold) setLandOpen(fold);
      if (moves || fold) setLandings((n) => n + 1);
    }
  }
  // the list moved to it: its row in sight, as when it is opened from the list (a row that came later, read by id), and
  // again once a group opened in place has unfolded
  useEffect(() => {
    if (!landings) return;
    showSelected();
    const again = setTimeout(showSelected, 350);
    return () => clearTimeout(again);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [landings]);
  // gone back: the list where it was before the item moved it, as its rows come in
  useLayoutEffect(() => {
    if (goneBack && listBox.current) return restoreListScroll(listBox.current, goneBack.top);
  }, [goneBack]);
  // another scope picked (or All): the list from its top, as a choice in the bar shows it
  const shownScope = useRef(scopePick?.id ?? "");
  useEffect(() => {
    const id = scopePick?.id ?? "";
    if (id === shownScope.current) return;
    shownScope.current = id;
    if (listBox.current) listBox.current.scrollTop = 0;
  }, [scopePick?.id]);
  // Agents have no source: choosing one leaves the Agent filter, and the Agent filter leaves the source. "All …" ("")
  // clears that filter alone.
  const pickSource = (v: string) => {
    setSource(v);
    if (v && kind === "agent") setKind("");
  };
  const pickKind = (v: string) => {
    setKind(v);
    if (v === "agent") setSource("");
  };
  // The two filters' menus (R1 / B, 2026-12): "All …" first, then each choice, the one made checked
  const choiceOf = (key: string, label: string, on: boolean, run: () => void, extra: Partial<MenuItem> = {}): MenuItem => ({ key, label, radio: true, checked: on, onSelect: run, ...extra });
  const sourceItems: MenuItem[] = [
    choiceOf("all", t("inbox-inboxlist.all_sources"), !source, () => pickSource("")),
    ...(sourceVisibility.lark ? [choiceOf("feishu", t("inbox-inboxlist.source_lark"), source === "feishu", () => pickSource("feishu"))] : []),
    ...chips.map((a) => choiceOf(`mail:${a.id}`, mailShort(a.email), source === a.id, () => pickSource(a.id), { tip: a.email })),
    ...connectors.map((c) => choiceOf(`c:${c.id}`, c.name, source === c.id, () => pickSource(c.id))),
    ...[...sourceLabels].map(([label, name]) => choiceOf(`label:${label}`, name, sourceLabel === label, () => pickSource(`label:${label}`))),
  ].map((entry, i) => (i === 1 ? { ...entry, divider: true } : entry));
  const kindItems: MenuItem[] = [
    choiceOf("all", t("inbox-inboxlist.all_kinds"), !kind, () => pickKind("")),
    ...kindFilters.map((k, i) => choiceOf(k.key, k.label, kind === k.key, () => pickKind(k.key), { divider: i === 0 })),
  ];

  // why the list draws nothing under the choice; the whole Inbox's own states (a failed read, the assistant offline,
  // nothing connected) take the place of any of them, as before the bar
  const emptyKind = complete ? sectionBar.empty : null;
  const whole = complete && empty && (failed || away || Boolean(unconnected));
  const emptyCleared = emptyKind === "filtered" || emptyKind === "no_match";

  // Host-protected Inbox toolbar actions (bulk cleanup + overflow menu for Muted / Rules / Folders / Subscriptions):
  // rendered inline beside the Source/Kind filters when filters are visible, and on their own right-aligned row when
  // `core/inbox.filters` is hidden so Inbox settings and cleanup remain reachable.
  const protectedToolbarActions = (
    <div className="flex shrink-0 items-center gap-1.5" data-ui-protected="true" data-inbox-protected-actions>
      {/* keeps bulk cleanup reachable regardless of filter placement */}
      <button
        type="button"
        disabled={cleanAllDisabled}
        title={scope ? t("inbox-inboxlist.clean_all_scope", { scope }) : undefined}
        onClick={runBulk}
        data-clean-all
        className={cx(
          "inline-flex h-7 shrink-0 items-center gap-1.5 rounded-control bg-surface px-2.5 text-label whitespace-nowrap text-ink-2 shadow-btn transition-colors duration-150 hover:bg-hover hover:text-ink disabled:pointer-events-none disabled:opacity-45",
          toolbarPlacement.showFilters && "max-sm:hidden @max-[520px]/inbox-list:hidden",
        )}
      >
        <Icon name="check" size={12} stroke={2.6} />
        {t("inbox-inboxlist.clean_all")}
        {scope && <span className="text-ink-3">{scope}</span>}
      </button>
      {/* keeps the Inbox settings menu reachable */}
      <IconButton icon="more" label={t("inbox-inboxlist.more")} onClick={more.open} active={Boolean(more.anchor)} />
    </div>
  );

  return (
    <div className="flex min-h-0 flex-1 flex-col">
    {/* the section bar stays in sight over the list's scroller, with the counts of the choices not shown, in the list's
        own side padding (its trailing grouping button's mark, not its box, lines up with the search field's end) */}
    <div className="shrink-0 px-3 pt-3 sm:px-4">
      <div className="mx-auto max-w-[760px]">
        <InboxBar entries={sectionBar.bar} chosen={choice} onPick={pickChoice} grouping={grouping} groupable={choice !== "done" && choice !== "working"} onGrouping={(g) => setGrouping(g === "source" ? "" : g)} channels={channels} />
      </div>
    </div>
    {/* `overflow-y-auto` alone makes this a scroll container on both axes, so a row or a long chip (a connector's name)
        wider than the 380px column let the whole list scroll sideways and cut off every card (#3262); `overflow-x-clip`
        clips that overflow instead, and is not a scroll container, so `scrollIntoView` above cannot shift it either. */}
    <div ref={listBox} className="@container/inbox-list min-h-0 flex-1 overflow-y-auto overflow-x-clip" data-picking={picking || undefined} data-inbox-list-scroll>
      <div className="mx-auto max-w-[760px] px-3 pt-2.5 pb-16 sm:px-4">
        <div className="flex flex-col gap-2" data-inbox-toolbar>
          {toolbarPlacement.listOrder.map((controlId) => {
            if (controlId === INBOX_SEARCH) {
              return (
                <label key={controlId} data-ui-placement={INBOX_SEARCH} className="flex h-8 items-center gap-2 rounded-control bg-surface px-2.5 shadow-btn focus-within:shadow-[inset_0_0_0_1px_var(--accent)]">
                  <Icon name="search" size={13} stroke={2} className="shrink-0 text-ink-3" />
                  <input value={query} onChange={(e) => setQuery(e.target.value)} placeholder={t("inbox-inboxlist.search_placeholder")} aria-label={t("inbox-inboxlist.search_label")} className="min-w-0 flex-1 bg-transparent text-[12.5px] text-ink outline-none placeholder:text-ink-3" />
                  {query &&
                    // clears the current search field
                    <IconButton icon="x" label={t("inbox-inboxlist.clear")} size={20} iconSize={11} onClick={() => setQuery("")} />}
                </label>
              );
            }
            if (controlId === INBOX_FILTERS) {
              return (
                /* The filters (R1 / B, 2026-12): two menus of one width, Source and Kind, each saying its choice and tinted while
                   it narrows the list, on a phone too; then Clean up all (hidden in narrow split panes, where it stays first in the
                   ⋯ menu) and ⋯. The section bar above owns the sections' All. A list with no source to choose has no Source
                   menu, unless one is still chosen, so it can be cleared. */
                <div key={controlId} ref={filtersRow} role="group" aria-label={t("inbox-inboxlist.filters")} className="flex items-center gap-1.5" data-inbox-filters data-ui-placement={INBOX_FILTERS}>
                  <div className="grid min-w-0 flex-1 grid-cols-2 gap-1.5">
                    {(hasSources || source) && (
                      <FilterMenu id="source" icon="inbox" header={t("inbox-inboxlist.source_header")} name={sourceName} label={t("inbox-inboxlist.filter_source", { name: sourceName })} on={Boolean(source)} items={sourceItems} />
                    )}
                    <FilterMenu id="kind" icon="filter" header={t("inbox-inboxlist.kind_header")} name={kindName} label={t("inbox-inboxlist.filter_kind", { name: kindName })} on={Boolean(kind)} items={kindItems} />
                  </div>
                  {protectedToolbarActions}
                </div>
              );
            }
            if (controlId === INBOX_FOLDERS && foldersVisible) {
              return <FolderBar key={controlId} className="mt-0.5" items={inFilters} folder={folder} onPick={setFolder} />;
            }
            return null;
          })}
          {!toolbarPlacement.showFilters && (
            <div className="flex items-center justify-end gap-1.5">
              {protectedToolbarActions}
            </div>
          )}
        </div>
        {more.anchor && (
          // menu for host-owned Inbox cleanup and settings
          <Menu anchor={more.anchor} onClose={more.close} align="right" width={240}
            items={[
              // keeps bulk cleanup in Inbox overflow
              { key: "clean-all", label: t("inbox-inboxlist.clean_all"), hint: scope || undefined, icon: "check", disabled: cleanAllDisabled, onSelect: runBulk },
              // opens Inbox mute settings
              { key: "muted", label: t("inbox-inboxlist.muted_list"), icon: "bellOff", divider: true, onSelect: () => setMutesOpen(true) },
              // opens Inbox rule settings
              { key: "rules", label: t("inbox-inboxlist.rules_list"), icon: "target", onSelect: () => setRulesOpen(true) },
              // opens Inbox folder settings
              { key: "folders", label: t("inbox-folders.settings_menu"), icon: "folder", onSelect: () => setFoldersOpen(true) },
              // source subscriptions (#2041): every subscription, with the Inbox's other settings
              // with inbox_sources (#5278): every source of the Inbox, Settings' Inbox Sources (one home for them)
              ...(subscriptionsShown ? [
                // opens Inbox source management
                { key: "subscriptions", label: sourcesShown ? t("inbox-inboxlist.sources") : t("inbox-inboxlist.subscriptions"), icon: "loop" as const,
                onSelect: () => navigate(sourcesShown ? integrationHref({ kind: "data-flow" }) : subscriptionsHref()) }] : []),
            ]} />
        )}
        {mutesOpen && <MutesDialog onClose={() => setMutesOpen(false)} />}
        {rulesOpen && <RulesDialog onClose={() => setRulesOpen(false)} />}
        {foldersOpen && <FolderSettingsDialog onClose={() => setFoldersOpen(false)} />}
        <BulkConfirm confirm={confirm} onClose={() => setConfirm(null)} />
        <StaleActionConfirm confirm={staleConfirm} now={now} onClose={() => setStaleConfirm(null)} />

        <TriageBanner triage={triage} />
        <UnreadNotice triage={triage} />
        <ScopeNotice />
        {/* never loaded (an error and no items): its own empty state with "Retry", not "All caught up" under the error (#2970);
            with agents waiting the list is not empty, so the reason stays a line over it, with its own Retry (audit item 84) */}
        {ready && failed && !empty && (
          <div className="mt-4 flex items-start gap-2" data-inbox-read-failed>
            <p className="min-w-0 flex-1 text-[12.5px] break-words text-red">{error}</p>
            {/* retries the Inbox read while rows are visible */}
            <Button tone="secondary" size="sm" icon="retry" busy={loading} onClick={() => void reloadInbox()} className="touch-hit">
              {loading ? t("inbox-inboxlist.retrying") : t("inbox-inboxlist.retry")}
            </Button>
          </div>
        )}
        {!complete && !incomplete && <div className="mt-6 px-1"><Loading /></div>}
        {ready && failed && empty && (
          <div className="mt-10 flex flex-col items-center gap-2 text-center" role="status" data-inbox-failed>
            <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
              <Icon name="inbox" size={17} />
            </span>
            <p className="text-[13.5px] font-medium text-ink">{t("inbox-inboxlist.failed_title")}</p>
            <p className="max-w-80 text-[12.5px] text-ink-3">{t("inbox-inboxlist.failed_hint")}</p>
            <p className="max-w-80 text-[11.5px] break-words text-ink-3">{error}</p>
            {/* retries the Inbox read from the empty state */}
            <Button tone="secondary" icon="retry" busy={loading} onClick={() => void reloadInbox()} className="mt-2">
              {loading ? t("inbox-inboxlist.retrying") : t("inbox-inboxlist.retry")}
            </Button>
          </div>
        )}
        {away && offline && <OfflineState offline={offline} className="mt-10" />}
        {ready && empty && !failed && !away && unconnected && (
          <div className="mt-10 flex flex-col items-center gap-2 text-center" data-inbox-no-sources>
            <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
              <Icon name="inbox" size={17} />
            </span>
            <p className="text-[13.5px] font-medium text-ink">{t("inbox-inboxlist.no_sources_title")}</p>
            <p className="max-w-80 text-[12.5px] leading-relaxed text-ink-3">{t("inbox-inboxlist.no_sources_hint")}</p>
            <div className="mt-2 flex flex-wrap justify-center gap-1.5">
              {unconnected.offers.map((o, i) => (
                // connects a source from the Inbox setup state
                <Button key={o.id} tone={i === 0 ? "primary" : "secondary"} icon={i === 0 ? "plus" : undefined} onClick={() => navigate(o.href)}>
                  {t("inbox-inboxlist.no_sources_connect", { name: o.name })}
                </Button>
              ))}
            </div>
          </div>
        )}
        {/* nothing open: the green "All caught up", or, where the filters, a folder or the search point, a neutral mark that
            says so and the way back (the Inbox outside the filters may still hold plenty, audit item 15); a choice with
            nothing in it while other sections have rows says so in its own words, under the bar that counts them; nothing
            open in a scope picked (#21259) says so and its way back is All channels, never "All caught up", since the
            rest of the Inbox may hold plenty (the filters and the search, when they leave nothing, say so first, and
            clearing them keeps the scope). One block, so all keep the same type */}
        {emptyKind && !whole && (
          <div className="mt-10 flex flex-col items-center gap-2 text-center" data-inbox-filtered-empty={emptyCleared ? "" : undefined} data-inbox-section-empty={emptyKind === "section" ? choice : undefined} data-inbox-scoped-empty={emptyKind === "scoped" ? "" : undefined}>
            <span className={cx("flex size-10 items-center justify-center rounded-full", emptyKind === "caught_up" ? "bg-green-tint text-green" : "bg-field text-ink-3")}>
              {emptyKind === "caught_up" ? <Icon name="check" size={17} stroke={2.6} /> : <Icon name={emptyKind === "filtered" ? "filter" : emptyKind === "no_match" ? "search" : "inbox"} size={17} />}
            </span>
            <p className="text-[13.5px] font-medium text-ink">{emptyKind === "section" ? choice !== "all" && t(SECTION_EMPTY[choice]) : emptyKind === "scoped" ? t("inbox-scopes.empty_title", { name: narrowedTo?.name ?? "" }) : t(emptyKind === "caught_up" ? "inbox-inboxlist.empty_all_done" : emptyKind === "filtered" ? "inbox-inboxlist.empty_filtered" : "inbox-inboxlist.empty_no_match")}</p>
            {/* a chosen section's: where the rest are, or (Done) what comes to it */}
            {(emptyKind !== "section" || choice !== "all") && <p className={cx("text-[12.5px] text-ink-3", emptyKind !== "caught_up" && "max-w-80")} data-inbox-empty-hint>{emptyKind === "scoped" ? t("inbox-scopes.empty_hint") : t(emptyKind === "section" ? (choice === "done" ? "inbox-inboxlist.empty_done_hint" : "inbox-inboxlist.empty_section_hint") : emptyKind === "caught_up" ? emptyDoneHint : emptyKind === "filtered" ? "inbox-inboxlist.empty_filtered_hint" : "inbox-inboxlist.empty_no_match_hint")}</p>}
            {emptyCleared &&
              // clears narrowing from the filtered empty state
              <Button tone="secondary" onClick={clearFilters} className="mt-2 touch-hit">{t(emptyKind === "filtered" ? "inbox-inboxlist.clear_filters" : "inbox-inboxlist.clear_search")}</Button>}
            {emptyKind === "scoped" &&
              // returns to all channels from the scoped empty state
              <Button tone="secondary" onClick={() => chooseScope(null)} className="mt-2 touch-hit">{t("inbox-scopes.all")}</Button>}
          </div>
        )}

        {layout.map(({ manager, group, tiers, done, doneGroups: dg, doneNext: nextGroup }) => {
          // under a scope Done has only the list's own rows of it: no day counts, nothing older to load
          const exact = !narrowing && Boolean(doneDays[group]);
          const more = narrowing ? false : exact ? Boolean(nextGroup) || dg.some((g) => g.plus) : historyMore.includes(group);
          const doneCount = exact ? dg.reduce((n, g) => n + g.count, 0) : done.length;
          const moreError = historyError[group] ?? "";
          const isSelected = (it: InboxItem) => !!selected && sameItem(it, selected);
          const row = (it: InboxItem, off: boolean, stack?: InboxChatStack) => {
            const scope = workScope(it.manager);
            const members = stack?.items ?? [it];
            const n = picked ? members.filter((member) => picked.has(itemKey(member))).length : 0;
            const checked = n === 0 ? false : n === members.length ? true : "mixed";
            return (
              <ItemRow key={stack?.key ?? itemKey(it)} it={it} stack={stack} selected={members.some(isSelected)} showAccount={chips.length > 1} folder={foldersShown ? folder : undefined} onEdit={setEditing} pick={picking && !off ? pickGroup : undefined} picked={checked} off={off && picking}
                startPick={complete && !bulkHeld && !picking && onPicked && !off && toolbarPlacement.showSelectionActions ? startPick : undefined} pickMenu={picking && !off && toolbarPlacement.showSelectionActions ? openPickMenu : undefined}
                offerTodo={!off && canAddInboxTodo(scope)} offerTaskLink={canLinkInboxTask(scope)} personalTodos={scope.personalTodos} />
            );
          };
          const doneRow = (it: InboxItem) => row(it, true);
          const selectionOf = (items: InboxItem[]): GroupPick | undefined => {
            if (!picked || bulkHeld) return undefined;
            const n = items.filter((it) => picked.has(itemKey(it))).length;
            return { state: n === 0 ? "none" : n === items.length ? "all" : "some", picked: n, run: () => pickGroup(items) };
          };
          const groupOf = (section: string, g: { key: string; title: string; items: InboxItem[] }, body: React.ReactNode, opts: { more?: boolean; pickable?: boolean; count?: number; clear?: GroupClear } = {}) => {
            const id = `${group}|${section}|${g.key}`;
            return (
              <Group key={id} id={id} title={g.title} count={opts.count ?? g.items.length} more={opts.more} open={groupOpen(group, section, g.key)} onToggle={(open) => putGroupFold(id, open)}
                pick={opts.pickable ? selectionOf(g.items) : undefined} clear={picking || bulkHeld ? undefined : opts.clear}>
                {body}
              </Group>
            );
          };
          return (
            <Fragment key={group}>
              {ready && tiers.map(({ tier, list, waiting, groups, rows, stacks, titled }) => {
                if (!sectionBar.shown.includes(tier.key)) return null;
                const clear = tier.key === "fyi" ? t("inbox-inboxlist.clear_fyi") : tier.key === "noise" ? t("inbox-inboxlist.clear_noise") : undefined;
                // Needs you's own "Mark {days}d+ as done" (explicit, scoped exception to group-clear.ts, which still
                // withholds every other batch action from this tier): stale items only (lib/inbox-more.ts isStaleAction),
                // always asked first (staleConfirm), never silent like Clean up all under BULK_CONFIRM_AT. Shown
                // (disabled, not hidden) even with none stale, like Clean up all's own button elsewhere on this page.
                const staleItems = tier.key === "action" ? list.filter((it) => isStaleAction(it, now)) : [];
                const staleAction = tier.key === "action" && !picking && !bulkHeld
                  ? { label: t("inbox-inboxlist.stale_action", { days: STALE_ACTION_DAYS }), run: () => setStaleConfirm({ items: staleItems }), disabled: !staleItems.length }
                  : undefined;
                const agentRows = waiting.map((ix) => <AgentRow key={ix.id} ix={ix} off={picking} />);
                const keep = (it: InboxItem) => stacks?.get(it)?.items.some(isSelected) ?? isSelected(it);
                const renderRow = (it: InboxItem) => row(it, false, stacks?.get(it));
                // under a choice its title stays as a heading that doesn't fold, as In progress's always is
                const folds = choice === "all" && tier.key !== "working";
                return (
                  <Section key={tier.key} k={tier.key} title={tier.title} count={complete ? sectionCount(list.length, waiting.length) : null} open={sectionOpen(group, tier.key)} onToggle={folds ? () => toggle(group, tier.key) : undefined}
                    action={clear && list.length && !picking && !bulkHeld ? { label: clear, run: () => setAllDone(list, true) } : staleAction}>
                    {titled ? (
                      <>
                        {waiting.length > 0 && groupOf(tier.key, { key: "agents", title: t("lib-inbox-groups.group_agents"), items: [] }, agentRows, { count: waiting.length })}
                        {groups.map((g) => groupOf(tier.key, g, <Rows items={g.rows} row={renderRow} keep={keep} all={view.restored} />, { pickable: true, clear: groupClear(tier.key, tier.title, g, list, narrowed ? bulkScopeName(bulkNames, query) : undefined) }))}
                      </>
                    ) : (
                      <>
                        {agentRows}
                        <Rows items={rows} row={renderRow} keep={keep} all={view.restored} />
                      </>
                    )}
                  </Section>
                );
              })}
              {ready && sectionBar.shown.includes("done") && (
                <Section k="done" title={t("inbox-inboxlist.done")} count={more ? { text: `${doneCount}+`, label: `${doneCount}+` } : sectionCount(doneCount, 0)} open={sectionOpen(group, "done")} onToggle={choice === "all" ? () => toggle(group, "done") : undefined}
                  menu={dg.length > 1 ? [
                    ...dg.map((g) => ({ key: `jump:${g.key}`, label: g.title, hint: g.plus ? `${g.count}+` : String(g.count), onSelect: () => jumpTo(group, g.key) })),
                    // folds the existing groups in Done
                    { key: "fold-all", label: t("inbox-inboxlist.fold_all"), divider: true, onSelect: () => dg.forEach((g) => putGroupFold(`${group}|done|${g.key}`, false)) },
                    // unfolds the existing groups in Done
                    { key: "unfold-all", label: t("inbox-inboxlist.unfold_all"), onSelect: () => dg.forEach((g) => putFold(`${group}|done|${g.key}`, true)) },
                  ] : undefined}>
                  {dg.map((g) => {
                    const id = `${group}|${g.key}`;
                    const body = (
                      <>
                        <Rows items={g.items} row={doneRow} keep={isSelected} all={view.restored} />
                        {exact && g.more && !filtered && <OlderButton busy={groupLoading.includes(id)} error={moreError} run={() => void loadDoneGroup(manager?.id, g.key, g.range)} />}
                      </>
                    );
                    return dg.length === 1 ? <Fragment key={id}>{body}</Fragment> : groupOf("done", g, body, { more: g.plus, count: g.count });
                  })}
                  {!exact && more && history.length > 0 && <OlderButton busy={historyLoading} error={moreError} run={() => void loadOlderDone(historyManagers)} />}
                  {nextGroup && <OlderButton busy={groupLoading.includes(`${group}|${nextGroup.key}`)} error={moreError} run={() => void loadDoneGroup(manager?.id, nextGroup.key, nextGroup.range)} />}
                  {narrowing && <p className="px-1 pt-1 text-submeta text-ink-3" data-inbox-scope-done-hint>{t("inbox-scopes.done_hint")}</p>}
                </Section>
              )}
            </Fragment>
          );
        })}
        {loading && loaded && <span className="sr-only">{t("inbox-inboxlist.refreshing")}</span>}
      </div>
      {editing && <DraftDialog item={editing} onClose={() => setEditing(null)} />}
    </div>
    {picking && pickMenu && toolbarPlacement.showSelectionActions && (
      // actions on the current Inbox selection
      <Menu anchor={pickMenu.anchor ?? null} point={pickMenu.point} onClose={() => setPickMenu(null)} width={224} items={[
        // completes the selected Inbox items
        { key: "done", label: t("inbox-inboxlist.mark_done_title"), icon: "check", onSelect: markChosenDone },
        ...(mergeable ? [
          // merges items in the active Inbox selection
          { key: "merge", label: t("inbox-inboxlist.merge"), icon: "merge" as const, onSelect: mergeChosen },
        ] : []),
        ...(offerTaskLinkBulk ? [
          // links the selected items to an existing task
          { key: "link-task", label: t("inbox-task-link.menu_link_existing"), icon: "link" as const, onSelect: () => openLinkTaskDialog(chosen, clearSelection) },
          // creates a task from the selected items
          { key: "create-task", label: t("inbox-task-link.menu_create_task"), icon: "plus" as const, onSelect: () => openCreateTaskDialog(chosen, clearSelection) },
        ] : []),
        ...(offerTodo ? [
          // creates a to-do from the selected items
          { key: "todo", label: t("inbox-inboxlist.todo_add_short"), icon: "todo" as const, onSelect: todoChosen },
        ] : []),
        // exits Inbox selection mode
        { key: "stop", label: t("inbox-inboxlist.stop_selecting"), divider: true, onSelect: () => onPicked?.(null) },
      ]} />
    )}
    {picking && toolbarPlacement.showSelectionActions && (
      <div role="toolbar" aria-label={t("inbox-inboxlist.selection")} data-pick-bar data-ui-placement={INBOX_SELECTION_ACTIONS} className="@container/pick-bar shrink-0 border-t border-line bg-inset px-3 py-2.5 sm:px-4 max-sm:pb-[calc(10px+env(safe-area-inset-bottom))]">
        <div className="mx-auto flex max-w-[760px] items-center gap-2 @max-2xl/pick-bar:gap-1.5">
          {/* changes the current Inbox selection */}
          <Button tone="quiet" onClick={pickAll} disabled={!shownOpen.length || bulkHeld}>{allChosen ? t("inbox-inboxlist.deselect_all") : t("inbox-inboxlist.select_all")}</Button>
          <span className="min-w-0 flex-1 truncate text-label text-ink-3 tabular-nums" aria-live="polite">{chosenElsewhere ? t("inbox-inboxlist.picked_hidden", { count: chosen.length, hidden: chosenFolded }) : chosenFolded ? t("inbox-inboxlist.picked_folded", { count: chosen.length, folded: chosenFolded }) : t("inbox-inboxlist.selected_count", { count: chosen.length })}</span>
          {/* Merge, Link task and Add to to-dos: a label where the bar has room for every label, only the icon on a
              narrower bar. By the bar's own width, not the window's: beside an item the bar is the list column's
              width (380 px) in a wide window, and labels there pushed Mark as done past the column's edge, under
              the item's pane, where a click did nothing. */}
          {/* merges items in the active Inbox selection */}
          <Button tone="secondary" icon="merge" disabled={!mergeable} onClick={mergeChosen} className="@max-2xl/pick-bar:hidden">{t("inbox-inboxlist.merge")}</Button>
          {/* merges selected Inbox items on narrow screens */}
          <IconButton icon="merge" label={t("inbox-inboxlist.merge")} disabled={!mergeable} onClick={mergeChosen} size={32} className="@2xl/pick-bar:hidden" />
          {offerTaskLinkBulk && <>
            {/* opens task actions for the current selection */}
            <Button
              tone="secondary"
              icon="link"
              disabled={!chosen.length}
              expanded={Boolean(taskBulkMenu.anchor)}
              testId="inbox-bulk-link-task"
              onClick={(e) => {
                preloadInboxTaskDialogs();
                taskBulkMenu.open(e);
              }}
              className="@max-2xl/pick-bar:hidden"
            >
              {t("inbox-task-link.action_short")}
              <Icon name="chevron" size={11} className="-mr-0.5 text-ink-3" />
            </Button>
            {/* opens task actions for the current selection on narrow screens */}
            <IconButton
              icon="link"
              label={t("inbox-task-link.action_short")}
              disabled={!chosen.length}
              active={Boolean(taskBulkMenu.anchor)}
              onClick={(e) => {
                preloadInboxTaskDialogs();
                taskBulkMenu.open(e);
              }}
              size={32}
              className="@2xl/pick-bar:hidden"
            />
            {taskBulkMenu.anchor && (
              // task choices for the current Inbox selection
              <Menu
                anchor={taskBulkMenu.anchor}
                onClose={taskBulkMenu.close}
                side="top"
                align="right"
                width={200}
                items={taskActionMenu(chosen, clearSelection)}
              />
            )}
          </>}
          {offerTodo && <>
            {/* creates a to-do from the current selection */}
            <Button tone="secondary" icon="todo" disabled={!chosen.length} onClick={todoChosen} className="@max-2xl/pick-bar:hidden">{t("inbox-inboxlist.todo_add_short")}</Button>
            {/* creates a to-do from the current selection on narrow screens */}
            <IconButton icon="todo" label={t("inbox-inboxlist.todo_add_short")} disabled={!chosen.length} onClick={todoChosen} size={32} className="@2xl/pick-bar:hidden" />
          </>}
          {/* completes the active Inbox selection */}
          <Button tone="primary" icon="check" disabled={!chosen.length} onClick={markChosenDone}>{t("inbox-inboxlist.mark_done_title")}</Button>
        </div>
      </div>
    )}
    </div>
  );
}

/**
 * A section title's count, saying what it counts (#3288): the sidebar's "Inbox" badge counts messages only, while "Needs you"
 * also lists the agents waiting on you (those are "Overview"'s count), so the two are written apart: "4 messages · 7 agents", each
 * with its unit, which a phone has no hover to show (#4146).
 */
export function sectionCount(items: number, agents: number): { text: string; label: string } {
  const parts = [items > 0 && t("inbox-inboxlist.count_items", { count: items }), agents > 0 && t("inbox-inboxlist.count_agents", { count: agents })].filter((x): x is string => Boolean(x));
  return {
    text: items > 0 && agents > 0 ? `${t("inbox-inboxlist.count_items_short", { count: items })} · ${t("inbox-inboxlist.count_agents", { count: agents })}` : agents > 0 ? t("inbox-inboxlist.count_agents", { count: agents }) : String(items),
    label: parts.join(t("inbox-inboxlist.count_separator")),
  };
}

/** How many rows of one run mount at once, and how many more each time the page is idle. */
const ROWS_FIRST = 20;
const ROWS_STEP = 20;

/**
 * A run of rows (a group's, or a section's without groups) that mounts in steps: the first ROWS_FIRST at once, then
 * ROWS_STEP more whenever the page is idle, until all are there. 300 FYI mails built every row, some 7,000 elements,
 * before the Inbox showed anything (a 170 ms task on a phone, audit item 34); the first screen now comes first and the rest
 * follow in short tasks. `keep`: the opened item, there from the start so the list can show it, and kept once it is (the
 * keyboard comes back to its row when the item closes, however soon); `all`: every row at once, for a returned view
 * putting its scroll position back.
 */
function Rows({ items, row, keep, all }: { items: InboxItem[]; row: (it: InboxItem) => React.ReactNode; keep: (it: InboxItem) => boolean; all: boolean }) {
  const [mounted, setMounted] = useState(() => (all ? items.length : ROWS_FIRST));
  const kept = items.findIndex(keep) + 1;
  if (kept > mounted) setMounted(kept);
  const n = Math.max(mounted, kept);
  useEffect(() => {
    if (n >= items.length) return;
    return whenIdle(() => setMounted(n + ROWS_STEP), 500);
  }, [n, items.length]);
  return <>{(n >= items.length ? items : items.slice(0, n)).map(row)}</>;
}

/** A section of the list; without `onToggle` it is always open (In progress: what the AI is on never hides). */
function Section({ k, title, count, open, onToggle, action, menu, children }: { k: SectionKey | "done"; title: string; count: { text: string; label: string } | null; open: boolean; onToggle?: () => void; action?: { label: string; run: () => void; disabled?: boolean }; /** Done's "Jump to": its groups with their counts. */ menu?: MenuItem[]; children: React.ReactNode }) {
  const jump = useMenu();
  // lists local Done group navigation choices
  const jumpMenu = menu && jump.anchor && <Menu anchor={jump.anchor} onClose={jump.close} align="right" width={220} items={menu} />;
  if (!count) return <>{children}</>; // first rows, while the count and groups are still unknown
  const head = (
    <>
      <span className={cx("text-label font-medium whitespace-nowrap", k === "action" ? "text-ink" : "text-ink-3")} data-section-title>{title}</span>
      <span title={count.label} className="text-[11.5px] whitespace-nowrap text-ink-3 tabular-nums"><span aria-hidden>{count.text}</span><span className="sr-only">{count.label}</span></span>
    </>
  );
  return (
    <section className="mt-4" data-section={k}>
      <div className="flex items-center gap-2 px-1 pb-1">
        {onToggle ? (
          // folds the Inbox section in place
          <button type="button" onClick={onToggle} aria-expanded={open} className="flex min-w-0 flex-1 items-center gap-1.5 text-left">
            {head}
            <Icon name="chevronRight" size={11} stroke={2.4} className="text-ink-3 transition-transform duration-200" style={{ transform: open ? "rotate(90deg)" : undefined }} />
          </button>
        ) : (
          <h3 className="flex min-w-0 flex-1 items-center gap-1.5">{head}</h3>
        )}
        {action && (
          // completes the local Inbox section action
          <button type="button" disabled={action.disabled} onClick={action.run} className="h-6 rounded-[6px] px-1.5 text-[11.5px] whitespace-nowrap text-ink-3 transition-colors hover:bg-hover hover:text-ink disabled:pointer-events-none disabled:opacity-45">
            {action.label}
          </button>
        )}
        {menu && (
          // jumps between Done groups
          <button type="button" onClick={jump.open} aria-haspopup="menu" aria-expanded={Boolean(jump.anchor)} className="inline-flex h-6 items-center gap-0.5 rounded-[6px] px-1.5 text-[11.5px] whitespace-nowrap text-ink-3 transition-colors hover:bg-hover hover:text-ink">
            {t("inbox-inboxlist.jump_to")}
            <Icon name="chevron" size={10} stroke={2.4} />
          </button>
        )}
        {jumpMenu}
      </div>
      {/* the clip pulled out by 2px with 2px of padding inside: the rows stay put and a focused one's 1.5px ring is not
          cut at the sides; the top 2px stays while closed, so the header keeps its 6px. The rows sit on the list, one
          under the other with a hairline between them (R1, 2026-12) */}
      <Collapse open={open} unclipped className="-mx-0.5" clipClassName="px-0.5 pt-0.5">
        <div inert={!open} className="flex flex-col pb-0.5">{children}</div>
      </Collapse>
    </section>
  );
}

/**
 * Scrolls the list's own scroller (the nearest box that scrolls) so `el` is at its top. Not scrollIntoView: that scrolls
 * every box above it too, the app shell included, which hides its overflow but still scrolls from code; Jump To then
 * lifted the whole app and left a blank band under it (#2969).
 */
function scrollListTo(el: Element | null) {
  let box = el?.parentElement;
  while (box && !/auto|scroll/.test(getComputedStyle(box).overflowY)) box = box.parentElement;
  if (!el || !box) return;
  box.scrollTo?.({ top: box.scrollTop + el.getBoundingClientRect().top - box.getBoundingClientRect().top, behavior: scrollBehavior() });
}

/** A group of Done (#2969): its items loaded so far, its count (the hub's when it has day counts), whether the count
 *  reads "n+" (plus), whether more of its items can load (more) and its time range (where its pages start). */
type DoneGroup = InboxGroup & { count: number; plus: boolean; more: boolean; range: { start: number; end: number } };

/** "Show older" under Done or in one of its groups: one more page, with why the last one failed. */
function OlderButton({ busy, error, run }: { busy: boolean; error: string; run: () => void }) {
  return (
    <div className="flex items-center gap-2 px-1 pt-1">
      {/* loads older items for the current Done group */}
      <Button tone="quiet" busy={busy} onClick={run}>{busy ? t("inbox-inboxlist.loading_older") : t("inbox-inboxlist.load_older")}</Button>
      {error && <span className="min-w-0 truncate text-[11.5px] text-red" title={error}>{t("inbox-inboxlist.older_failed", { error })}</span>}
    </div>
  );
}

type GroupPick = { state: "none" | "some" | "all"; picked: number; run: () => void };

/** A group's tick while selecting: none, some ("–") or all of it picked. */
function GroupTick({ state, className }: { state: GroupPick["state"]; className?: string }) {
  return (
    <span aria-hidden className={cx("flex size-4 shrink-0 items-center justify-center rounded-chip text-white transition-colors duration-150", state === "none" ? "shadow-[inset_0_0_0_1.5px_var(--line-strong)]" : "bg-accent", className)}>
      {state === "all" && <Icon name="check" size={10} stroke={3} />}
      {state === "some" && <span className="h-[2px] w-2 rounded-full bg-white" />}
    </span>
  );
}

/**
 * A group inside a section (#2059): its title sticks to the top while its rows scroll by, and folds it to the title and
 * count. Selecting, its tick picks or unpicks all of it, folded or not; "n selected" says what is picked in it.
 */
function Group({ id, title, count, more, open, onToggle, pick, clear, children }: { id: string; title: string; count: number; more?: boolean; open: boolean; onToggle: (open: boolean) => void; pick?: GroupPick; /** FYI's / Collapsed's pull-down for the group or the whole section (#10422). */ clear?: GroupClear; children: React.ReactNode }) {
  return (
    <div data-group={id}>
      <div className="sticky top-0 z-10 -mx-1 flex items-center gap-1.5 bg-page/95 px-2 pt-2 pb-0.5 backdrop-blur-sm">
        {pick && (
          // selects the rows in this group
          <button type="button" role="checkbox" aria-checked={pick.state === "all" ? true : pick.state === "some" ? "mixed" : false} aria-label={t("inbox-inboxlist.pick_group", { name: title })} onClick={pick.run} className="touch-hit flex shrink-0 items-center">
            <GroupTick state={pick.state} />
          </button>
        )}
        {/* under the section's title (12px, medium), not as big (#2969) */}
        {/* folds the rows in this group */}
        <button type="button" onClick={() => onToggle(!open)} aria-expanded={open} className="flex min-w-0 flex-1 items-center gap-1.5 text-left text-[11px] text-ink-2">
          <Icon name="chevronRight" size={10} stroke={2.4} className="shrink-0 text-ink-3 transition-transform duration-200" style={{ transform: open ? "rotate(90deg)" : undefined }} />
          <span className="truncate">{title}</span>
          <span className="shrink-0 text-ink-3 tabular-nums">{more ? `${count}+` : count}</span>
        </button>
        {pick && pick.picked > 0 && <span className="shrink-0 text-[11px] text-accent-ink tabular-nums">{t("inbox-inboxlist.group_picked", { count: pick.picked })}</span>}
        {clear && <GroupClearMenu clear={clear} />}
      </div>
      {/* the same 2px of room as the section's (#2703), so a focused row's ring isn't cut inside a group; the header's
          bottom padding gives up those 2px to keep its 4px */}
      <Collapse open={open} className="-mx-0.5" clipClassName="px-0.5 pt-0.5">
        <div inert={!open} className="flex flex-col pb-1">{children}</div>
      </Collapse>
    </div>
  );
}

/**
 * A group title's "Mark all seen ⌄" (#10422): the group's items or the whole section's, each filed at once with Undo on
 * the toast, as the section's own button. With a filter, a folder or a search on, each choice says what "all" covers.
 */
function GroupClearMenu({ clear }: { clear: GroupClear }) {
  const menu = useMenu();
  return (
    <>
      {/* opens the mark-seen choices for this group */}
      <button type="button" onClick={menu.open} aria-haspopup="menu" aria-expanded={Boolean(menu.anchor)} data-group-clear className="touch-hit inline-flex h-6 shrink-0 items-center gap-0.5 rounded-[6px] px-1.5 text-submeta whitespace-nowrap text-ink-3 transition-colors hover:bg-hover hover:text-ink">
        {clear.label}
        <Icon name="chevron" size={10} stroke={2.4} />
      </button>
      {menu.anchor && (
        // marks the group or section seen
        <Menu anchor={menu.anchor} onClose={menu.close} align="right" width={288}
          items={clear.choices.map((c) => ({ key: c.key, label: c.label, detail: clear.scope, onSelect: () => void setAllDone(c.items, true) }))} />
      )}
    </>
  );
}

/** One of the list's two filters (R1 / B, 2026-12): a button as wide as the other that says the choice made ("All
 *  sources", "Lark", "@Me"), tinted in the accent while it narrows the list, and its menu: "All …" first, then each choice,
 *  the one made checked. */
function FilterMenu({ id, icon, header, name, label, on, items }: { id: "source" | "kind"; icon: IconName; header: string; name: string; label: string; on: boolean; items: MenuItem[] }) {
  const menu = useMenu();
  return (
    <>
      {/* chooses an option within the projected Inbox filter */}
      <button type="button" onClick={menu.open} aria-haspopup="menu" aria-expanded={Boolean(menu.anchor)} aria-label={label} title={label} data-filter-menu={id} data-on={on || undefined}
        className={cx("touch-hit inline-flex h-7 min-w-0 items-center gap-1.5 rounded-control px-2.5 text-label transition-colors duration-150",
          on ? "bg-accent/12 font-semibold text-accent-ink" : "bg-surface text-ink shadow-btn hover:bg-hover")}>
        <Icon name={icon} size={13} stroke={2} className={cx("shrink-0", !on && "text-ink-3")} />
        <span className="min-w-0 flex-1 truncate text-left">{name}</span>
        <Icon name="chevron" size={10} stroke={2.4} className="shrink-0 opacity-70" />
      </button>
      {/* each opens under its own button and stays over the list's column: Source from its start, Kind from its end */}
      {menu.anchor &&
        // lists the choices for the projected Inbox filter
        <Menu anchor={menu.anchor} onClose={menu.close} align={id === "kind" ? "right" : "left"} width={224} header={header} items={items} />}
    </>
  );
}

/** Room for the row's buttons, always shown on a touch screen (#4141), right of the time: "Move back" alone on a done
 *  row, three on an open one. */
const touchRoom = (done: boolean) => (done ? "[@media(hover:none)]:mr-8" : "[@media(hover:none)]:mr-20");

/** The row's "Done" / "Move back": on a touch screen marking done says so with "Undo", since a tap there can be a slip. */
export async function markFromRow(it: InboxItem, done: boolean, touch = isNoHover()): Promise<void> {
  // after the request: "Undo" cannot race it, and a failure shows its own error instead of this
  const ok = await setDone(it, done);
  if (ok && done && touch) toast(t("inbox-inboxlist.marked_done"), "ok", { label: t("lib-inbox.undo"), run: () => void setDone(it, false) });
}

/**
 * A row of the list (R1, 2026-12): rows sit on the list, not each on a card, with a hairline between them from the text
 * column's start (none under the avatar, none after a run's last row, none beside a row whose background is drawn). The
 * pointer's row takes the hover color; the opened or picked one an accent tint; both drop the hairlines at their edges.
 */
const ROW = "relative rounded-[8px] after:pointer-events-none after:absolute after:right-2.5 after:bottom-0 after:left-12 after:h-px after:bg-line last:after:hidden hover:after:hidden [&:has(+*:hover)]:after:hidden [&:has(+[data-filled])]:after:hidden";

/**
 * Memoized: a push that leaves this item's object as it was (or one for sessions and machines) skips the row. Selecting
 * (#2059): with `pick` the row is a checkbox that picks it instead of opening it; `off`: it cannot be picked (a done item).
 * Its lines: what the matter is and when; the AI's one line, marked ✦ as the AI's and never as anything said in the chat,
 * with the count of new messages; the kind's mark, then where, who and what was said last. Without a summary that last
 * line is the second and there is no third.
 */
const ItemRow = memo(function ItemRow({ it, stack, selected, showAccount, folder, onEdit, pick, picked = false, off = false, startPick, pickMenu, offerTodo, offerTaskLink = false, personalTodos = false }: {
  it: InboxItem;
  stack?: InboxChatStack;
  selected: boolean;
  showAccount: boolean;
  /** The folder picked; undefined when folders are hidden. */
  folder?: string;
  onEdit: (it: InboxItem) => void;
  pick?: (items: InboxItem[]) => void;
  picked?: boolean | "mixed";
  off?: boolean;
  startPick?: (items: InboxItem[]) => void;
  pickMenu?: (items: InboxItem[], at: MenuAt) => void;
  offerTodo: boolean;
  offerTaskLink?: boolean;
  personalTodos?: boolean;
}) {
  const readOnly = useItemReadOnly(it);
  const to = itemRoute(it);
  const done = isDone(it);
  // a suggestion takes the AI twin's draft's place, and the event's handling the AI twin's "working on it"
  const draft = !done && !it.suggestion && agentDraft(it);
  const working = !done && !it.handling && agentWorking(it);
  // the plain "Needs you" state, nothing prepared, says what its section's title says already: only a state of its own
  // (a reply to confirm, the AI on it, a failure) gets a line
  const needsYou = !done && barSectionOf(it) === "action";
  const plain = needsYou && it.now === "needs_you";
  const staleWaiting = done && it.now === "waiting";
  const now = staleWaiting ? undefined : nowText(it);
  const threadState = terminalThreadState(it);
  const supersededDone = done && now === undefined && it.done_by === "superseded";
  const mark = !plain && (now !== undefined || (done ? (it.done_by === "manager" || supersededDone || Boolean(threadState)) : Boolean(it.suggestion || it.handling || threadState))) ? <EventMark it={it} /> : null;
  const standaloneThreadState = !mark && threadState ? threadState : undefined;
  const waitingOnTask = Boolean(mark && showsWaitingOnTask(it, now));
  const confirmedProgress = !done && !waitingOnTask ? primaryConfirmedTaskProgress(it) : undefined;
  const renderedNow = mark ? now : undefined;
  const taskProgress = confirmedProgress && confirmedProgress.statusLine !== renderedNow ? confirmedProgress : undefined;
  const forward = it.todo_forward;
  const rows = !done ? it.doc?.rows ?? [] : [];
  const first = rows[0];
  const translated = hubTranslation(it, useTranslatePrefs());
  const meta = rowMeta(it, translated?.preview);
  const from = markdownInSummary(it) ? withoutMarks(meta) : meta; // an older assistant row's line is its Markdown (#9041)
  // a connector's own label ("review requested") was the row's tag: it leads the line, the mark says the kind
  const tag = it.connector?.label || (it.source === "assistant" ? it.account_name || it.source : "");
  const said = tag ? [tag, from].filter(Boolean).join(" · ") : from;
  const unread = !done && !it.read;
  // a right click: "Done" / "Move back", then what it can be muted by (iOS: the row's long press)
  // (the menu key / Shift+F10 open it next to the row, see ui/context-menu.ts)
  const [menu, setMenu] = useState<MenuAt | null>(null);
  const picking = Boolean(pick) || off;
  const filled = picked || (selected && !picking);
  const members = stack?.items ?? [it];
  // on a touch screen the buttons' 44 pt tap areas reach the second line: keep its words and count clear of them
  const clearOfButtons = done ? "[@media(hover:none)]:pr-8" : "[@media(hover:none)]:pr-20";
  const n = it.count > 1 && !done ? it.count : 0;
  const count = n > 0 && (
    <span title={t("inbox-inboxlist.count_items", { count: n })} className={cx("shrink-0 text-submeta tabular-nums", labelIsUrgent(it) ? "font-medium text-attention" : "text-ink-3")} data-row-count>
      <span aria-hidden>{n > 99 ? "99+" : n}</span>
      <span className="sr-only">{t("inbox-inboxlist.count_items", { count: n })}</span>
    </span>
  );
  const chatCount = stack && t("inbox-inboxlist.chat_open_count", { count: stack.items.length });
  const counts = (
    <>
      {count}
      {chatCount && (
        <span role="img" aria-label={chatCount} data-chat-open-count className="shrink-0 rounded-full bg-hover px-1.5 text-submeta font-medium text-ink-2 tabular-nums">
          <span aria-hidden>{chatCount}</span>
        </span>
      )}
    </>
  );
  const saidLine = (
    <>
      <KindMark it={it} />
      <span className="min-w-0 truncate">{said}</span>
    </>
  );
  const head = (
    <>
        {pick && (picked === "mixed" ? <GroupTick state="some" className="mt-1.5" /> : <CheckMark on={picked} className="mt-1.5" />)}
        <span className="relative mt-px shrink-0">
          {/* selecting, the tick takes the place on the left: the title's weight still says it */}
          {unread && !pick && <span aria-hidden className="absolute top-1/2 -left-2 size-1.5 -translate-y-1/2 rounded-full bg-accent" data-unread-dot />}
          <ItemAvatar it={it} size={28} />
        </span>
        <span className="min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-1.5">
            <span className={cx("truncate text-meta group-focus-within:pr-11 group-hover:pr-11", done ? "text-ink-2" : unread || needsYou ? "font-semibold text-ink" : "font-medium text-ink")}>{translated?.subject || it.title}</span>
            {unread && <span className="sr-only">{t("inbox-inboxlist.unread")}</span>}
            {translated && <span role="img" aria-label={t("inbox-inboxlist.translated")} title={t("inbox-inboxlist.translated")} className="shrink-0 text-ink-3"><Icon name="translate" size={12} /></span>}
            <span className="flex-1" />
            <When at={it.updated_at} className={cx("shrink-0 text-submeta text-ink-3 group-focus-within:invisible group-hover:invisible", touchRoom(done))} />
          </span>
          {it.summary ? (
            <>
              <span className={cx("mt-0.5 flex min-w-0 items-center gap-2", clearOfButtons)} data-row-summary>
                <span className={cx("min-w-0 flex-1 truncate text-tree-row", done ? "text-ink-2" : "text-ink")}><Spark size={10} ai />{lineSummary(it)}</span>
                {counts}
              </span>
              {!repeatsSummary(it) && <span className="mt-px flex min-w-0 items-center gap-1.5 text-submeta text-ink-3" data-row-said>{saidLine}</span>}
            </>
          ) : (
            <span className={cx("mt-0.5 flex min-w-0 items-center gap-2", clearOfButtons)}>
              <span className="flex min-w-0 flex-1 items-center gap-1.5 text-tree-row text-ink-2" data-row-said>{saidLine}</span>
              {counts}
            </span>
          )}
          {it.merged_from && it.merged_from.length > 0 && <span className="mt-px block truncate text-submeta text-ink-3" data-merged>{t("inbox-inboxlist.merged_from", { count: it.merged_from.length + 1 })}</span>}
          {it.source_label
            ? <span className="mt-px block truncate text-submeta text-ink-3" data-inbox-source-label>{it.source_label_name || it.source_label}</span>
            : showAccount && !isLark(it) && !it.connector && <span className="mt-px block truncate text-submeta text-ink-3">{it.account_name || it.source}</span>}
          {folder !== undefined && <FolderLine it={it} folder={folder} />}
        </span>
    </>
  );
  const lines = "flex gap-2.5 rounded-[8px] px-2.5 pt-1.5 pb-2";
  return (
    // selecting: a click anywhere on the row picks it (its draft and the rest under it are inert, so clicks there land here)
    <div data-item={it.id} data-manager={it.manager} data-item-current={selected || undefined} data-picked={Boolean(picked) || undefined} data-filled={Boolean(filled) || undefined} onClick={pick ? () => pick(members) : undefined} {...(picking ? (pickMenu ? contextMenuProps((at) => pickMenu(members, at)) : {}) : contextMenuProps((at) => setMenu(at)))}
      className={cx(ROW, "inbox-item-row group scroll-my-3 transition-[background-color,box-shadow,opacity] duration-150", pick && "after:left-[74px]", off && "opacity-45",
        filled ? "bg-accent/10 after:hidden" : !off && "hover:bg-hover")}>
      {pick ? (
        // toggles the current row in selection mode
        <button type="button" role="checkbox" aria-checked={picked} className={cx(lines, "w-full text-left outline-offset-[-2px]")}>{head}</button>
      ) : off ? (
        <div inert className={lines}>{head}</div>
      ) : (
        <a href={href(to)} onClick={(e) => onLinkClick(e, to, openedItemState())} aria-current={selected ? "page" : undefined} className={cx(lines, "outline-none!")}>{head}</a>
      )}
      {!pick && !off && it.connector?.preview_media?.map((media, index) => <div key={media.ref || index} className="ml-12"><ConnectorPicture id={it.source} media={media} manager={it.manager} compact /></div>)}
      {/* what goes on under the row, in its text column: a document's row, the AI twin's draft, an Agent at work, a state of
          its own (a reply to confirm, the assistant on it, a failure) and where a to-do it became went */}
      {(first || draft || working || mark || standaloneThreadState || taskProgress || forward) && (
        <div inert={picking} className="-mt-1 flex gap-2.5 px-2.5 pb-2">
          {pick && <span className="w-4 shrink-0" />}
          <span className="w-7 shrink-0" />
          <div className="flex min-w-0 flex-1 flex-col gap-1.5">
            {first && (
              <div className="flex min-w-0 items-center gap-1.5 text-submeta text-ink-2">
                <Glyph name="reply" size={12} className="shrink-0 -scale-y-100 text-ink-3" />
                <span className="min-w-0 truncate">{first.title}</span>
                {first.status?.[0] && <StatusMenu it={it} row={first} status={first.status[0]} />}
                {rows.length > 1 && <span className="shrink-0 text-ink-3">{t("inbox-inboxlist.more_rows", { count: rows.length - 1 })}</span>}
              </div>
            )}
            {draft && <DraftCard it={it} onEdit={() => onEdit(it)} onSend={(text, changes) => {
              if (readOnly) return;
              generatedReplies.delete(itemKey(it));
              void sendReply(it, text, changes);
            }} />}
            {working && <AgentWorking it={it} />}
            {mark}
            {standaloneThreadState && (
              <p className="flex min-w-0 items-center gap-1.5 text-submeta whitespace-nowrap text-ink-3" data-event-mark="thread-state">
                <ThreadStateBadge state={standaloneThreadState} />
              </p>
            )}
            {taskProgress && (
              <p
                className={cx("flex min-w-0 items-center gap-1.5 text-submeta whitespace-nowrap", taskProgressTone(taskProgress.task.progress_state))}
                data-inbox-task-status={taskProgress.task.progress_state || "plain"}
                data-inbox-task-status-id={taskProgress.task.id}
                title={taskProgress.statusLine}
              >
                <TaskProgressIcon state={taskProgress.task.progress_state} />
                <span className="min-w-0 truncate">{taskProgress.statusLine}</span>
              </p>
            )}
            {forward && (
              <p className={cx("flex min-w-0 items-center gap-1.5 text-submeta", forward.status === "failed" ? "text-red" : "text-ink-2")} data-inbox-forward-badge={forward.status}>
                <Icon name="todo" size={12} className="shrink-0" />
                <span className="truncate">{todoForwardLabel(forward.status)}</span>
              </p>
            )}
          </div>
        </div>
      )}
      {/* Shown on hover with a mouse, in the time's place; on a touch screen (no hover, #4141) always there beside the
          time, so an item is looked into, made a to-do or marked without opening it, with "Undo" in the toast in case the
          tap was a slip. */}
      {!picking && <RowActions it={it} done={done} offerTodo={offerTodo} offerTaskLink={offerTaskLink} personalTodos={personalTodos} />}
      {menu &&
        // menu for the current Inbox item's actions
        <Menu anchor={menu.anchor ?? null} point={menu.point} onClose={() => setMenu(null)} width={224} items={rowMenu(it, done, folder !== undefined, startPick && !done ? () => startPick(members) : undefined, offerTodo, offerTaskLink)} />}
    </div>
  );
});

/** A row's own buttons (the 2026-12 quick actions): Look into it, Link task ⌄, Add to to-dos ⌄, Done; a done row has Move back. */
function RowActions({ it, done, offerTodo, offerTaskLink, personalTodos }: { it: InboxItem; done: boolean; offerTodo: boolean; offerTaskLink: boolean; personalTodos: boolean }) {
  const due = useMenu();
  const taskMenu = useMenu();
  const [findingTarget, setFindingTarget] = useState(false);
  const look = it.source !== "assistant" && !done ? backgroundPreset(handOffPresets()) : undefined;
  // borderless, 24px, at the end of the row's first line in the time's place; 4px in from the row's corners, so their
  // corners are the row's 8px less those 4
  const button = "touch-hit flex size-6 shrink-0 items-center justify-center rounded-[4px] text-ink-2 transition-colors duration-150 hover:bg-hover-2 hover:text-ink";
  return (
    <div data-row-actions className="absolute top-1 right-1 flex items-center gap-0.5 opacity-0 transition-opacity duration-150 group-focus-within:opacity-100 group-hover:opacity-100 has-[[aria-expanded=true]]:opacity-100 [@media(hover:none)]:opacity-100">
      {look && (
        // hands off the current Inbox item
        <button type="button" onClick={() => {
          setFindingTarget(true);
          void queueRowHandOff(it, look).catch((e) => toast(errorText(e), "error")).finally(() => setFindingTarget(false));
        }} disabled={findingTarget} aria-busy={findingTarget} aria-label={look.title} title={look.title} data-row-action="background" className={button}>
          {findingTarget ? <Spinner size={12} /> : <Icon name="search" size={12} stroke={2.4} />}
        </button>
      )}
      {offerTaskLink && (
        // opens the current item's task choices
        <button
          type="button"
          onClick={(e) => {
            preloadInboxTaskDialogs();
            taskMenu.open(e);
          }}
          aria-haspopup="menu"
          aria-expanded={Boolean(taskMenu.anchor)}
          aria-label={t("inbox-task-link.action_short")}
          title={t("inbox-task-link.action_short")}
          data-row-action="task"
          className={button}
        >
          <Icon name="link" size={12} stroke={2.2} />
        </button>
      )}
      {!done && offerTodo && (
        // opens the current item's to-do choices
        <button
          type="button"
          onClick={(e) => {
            if (personalTodos) void readPersonalTodoSections(it.manager);
            due.open(e);
          }}
          aria-haspopup="menu"
          aria-expanded={Boolean(due.anchor)}
          aria-label={t("inbox-inboxlist.todo_add_short")}
          title={t("inbox-inboxlist.todo_add_short")}
          data-row-action="todo"
          className={button}
        >
          <Icon name="todo" size={12} stroke={2.2} />
        </button>
      )}
      {/* changes the current Inbox item's done state */}
      <button type="button" onClick={() => void markFromRow(it, !done)} aria-label={done ? t("inbox-inboxlist.move_back_title") : t("inbox-inboxlist.mark_done_title")}
        title={done ? t("inbox-inboxlist.move_back_title") : t("inbox-inboxlist.mark_done_title")} data-row-action={done ? "undone" : "done"} className={button}>
        {done ? <Glyph name="undo" size={12} stroke={2.2} /> : <Icon name="check" size={12} stroke={2.6} />}
      </button>
      {offerTaskLink && taskMenu.anchor &&
        // task choices for the current Inbox item
        <Menu anchor={taskMenu.anchor} onClose={taskMenu.close} align="right" width={200} items={taskActionMenu([it])} />}
      {!done && offerTodo && due.anchor &&
        // to-do choices for the current Inbox item
        <Menu anchor={due.anchor} onClose={due.close} align="right" width={216} items={dueMenu([it], { personalTodos })} />}
    </div>
  );
}

/** A row's menu: "Done" (or "Move back"), then task linking / "Add to to-dos", "Mute this repository / chat / sender" with the name under it (iOS InboxView.rowMenu),
 *  and "Move to folder…" when the list shows folders. */
export function rowMenu(it: InboxItem, done: boolean, folders = false, select?: () => void, offerTodo = true, offerTaskLink = false): MenuItem[] {
  const items: MenuItem[] = [
    done
      ?
        // restores the current Inbox item
        { key: "undone", label: t("inbox-inboxlist.move_back"), icon: "inbox", onSelect: () => void setDone(it, false) }
      :
        // completes the current Inbox item
        { key: "done", label: t("inbox-inboxlist.done"), icon: "check", onSelect: () => void markFromRow(it, true, true) }, // a menu pick: "Undo" on any screen (#4162)
  ];
  if (offerTaskLink) {
    items.push(
      // links the current Inbox item to an existing task
      { key: "link-task", label: t("inbox-task-link.menu_link_existing"), icon: "link", onSelect: () => openLinkTaskDialog([it]) },
      // creates a task from the current Inbox item
      { key: "create-task", label: t("inbox-task-link.menu_create_task"), icon: "plus", onSelect: () => openCreateTaskDialog([it]) },
    );
  }
  if (!done && offerTodo) items.push(
    // creates a to-do from the current Inbox item
    { key: "todo", label: t("inbox-inboxlist.todo_add_short"), icon: "todo", onSelect: () => openTodoDialog([it]) });
  (it.mutes ?? []).forEach((m, i) => items.push({ key: `mute:${m.tag}:${m.value}`, label: muteTitle(m), detail: muteShortName(m), icon: "bellOff", divider: i === 0, onSelect: () => void muteItem(it, m) }));
  // then a rule for each (docs/assistant/inbox.md "Policies"): the tier its items get, what the AI twin does with them
  (it.mutes ?? []).forEach((m, i) => items.push({ key: `policy:${m.tag}:${m.value}`, label: policyMenuTitle(m), detail: muteShortName(m), icon: "target", divider: i === 0, onSelect: () => openPolicyDialog({ item: it, option: m, source: it.source }) }));
  if (folders) items.push(
    // opens the folder dialog for the current item
    { key: "folder", label: t("inbox-folders.move_menu"), hint: it.folder, icon: "folder", divider: true, onSelect: () => openFolderDialog(it) });
  // "Select": several rows at once, starting with this one (the list's own menu only)
  if (select) items.push(
    // starts selecting from the current item
    { key: "select", label: t("inbox-inbox.select"), icon: "square", divider: true, onSelect: select });
  return items;
}

/** One manager's mutes in the "Muted" dialog (several managers: each keeps its own, read with its name). */
type MuteGroup = { manager: Manager; mutes: InboxMute[] | null; error: string };

/** Each installed manager's mutes, the default first; one that can't answer (offline) says why under its name. */
async function mutesByManager(managers: Manager[]): Promise<MuteGroup[]> {
  const read = await Promise.allSettled(managers.map((m) => listInboxMutes(m.id)));
  return managers.map((m, i) => {
    const r = read[i];
    return r.status === "fulfilled" ? { manager: m, mutes: r.value, error: "" } : { manager: m, mutes: null, error: errorText(r.reason) };
  });
}

/** "Muted" (the ⋯ menu; iOS InboxMutesView): every source's muted repositories, chats and senders, newest first, each
 *  with "Unmute". Only what comes in later comes back. With several assistants, the current one's. */
function MutesDialog({ onClose }: { onClose: () => void }) {
  // several assistants: the current one's mutes, asked of it by name
  const mine = useScope("installed").manager;
  const managers = useMemo(() => (mine ? [mine] : null), [mine]);
  const [list, setList] = useState<InboxMute[] | null>(null);
  const [groups, setGroups] = useState<MuteGroup[] | null>(null);
  const [failed, setFailed] = useState("");
  const [busy, setBusy] = useState<string | null>(null);
  const several = managers?.map((m) => m.id).join(",") ?? "";
  const load = () => {
    setFailed("");
    if (managers) void mutesByManager(managers).then(setGroups);
    else listInboxMutes().then(setList, (e) => setFailed(errorText(e)));
  };
  useEffect(load, [several]);
  const unmute = async (m: InboxMute) => {
    const key = `${m.manager ?? ""}:${m.id}`;
    setBusy(key);
    try {
      await unmuteInbox(m);
      setList((l) => (l ?? []).filter((x) => x.id !== m.id));
      setGroups((gs) => gs?.map((g) => (g.manager.id === m.manager ? { ...g, mutes: g.mutes?.filter((x) => x.id !== m.id) ?? null } : g)) ?? gs);
      toast(t("inbox-inboxlist.unmuted", { name: m.name }), "ok");
    } catch (e) {
      toast(t("inbox-inboxlist.unmute_failed", { error: errorText(e) }), "error");
    } finally {
      setBusy(null);
    }
  };
  const row = (m: InboxMute) => {
    const key = `${m.manager ?? ""}:${m.id}`;
    return (
      <li key={key} data-mute={m.id} className="flex items-center gap-3 rounded-control px-1 py-2 hover:bg-hover">
        <Icon name="bellOff" size={14} className="shrink-0 text-ink-3" />
        <span className="min-w-0 flex-1">
          <span className="block truncate text-meta text-ink" title={m.name}>{m.name}</span>
          <span className="mt-0.5 block truncate text-submeta text-ink-3">{muteLine(m)}</span>
        </span>
        {/* removes one mute inside the mutes dialog */}
        <Button tone="quiet" busy={busy === key} disabled={busy !== null && busy !== key} onClick={() => void unmute(m)}>
          {t("inbox-inboxlist.unmute")}
        </Button>
      </li>
    );
  };
  // several assistants: the current one's group when it has something to say (mutes, or why they could not be read)
  const shownGroups = groups?.filter((g) => g.error || g.mutes?.length) ?? null;
  const empty = managers ? shownGroups?.length === 0 : list?.length === 0;
  return (
    <Dialog open onClose={onClose} title={t("inbox-inboxlist.muted_list")} width={420} footer={
      // closes the Inbox mutes dialog
      <Button tone="primary" onClick={onClose}>{t("inbox-inboxlist.close")}</Button>}>
      {failed ? (
        <div className="flex flex-col items-start gap-2">
          <p className="text-meta break-words text-red">{t("inbox-inboxlist.mutes_load_failed", { error: failed })}</p>
          {/* retries the failed mutes read */}
          <Button tone="secondary" icon="retry" onClick={load}>{t("inbox-inboxlist.retry")}</Button>
        </div>
      ) : (managers ? !groups : !list) ? (
        <div className="py-2"><Loading /></div>
      ) : empty ? (
        <div className="flex flex-col items-center gap-2 py-4 text-center">
          <span className="flex size-10 items-center justify-center rounded-full bg-field text-ink-3">
            <Icon name="bellOff" size={17} />
          </span>
          <p className="text-meta font-medium text-ink">{t("inbox-inboxlist.muted_empty_title")}</p>
          <p className="max-w-[300px] text-meta leading-relaxed text-ink-3">{t("inbox-inboxlist.muted_empty_hint")}</p>
        </div>
      ) : (
        <>
          {shownGroups ? (
            shownGroups.map((g) => (
              <section key={g.manager.id} data-mutes-manager={g.manager.id} className="mb-2">
                {g.error ? (
                  <p className="px-1 py-1.5 text-meta break-words text-ink-3">{g.manager.online ? t("inbox-inboxlist.mutes_load_failed", { error: g.error }) : t("inbox-inboxlist.mutes_offline")}</p>
                ) : (
                  <ul className="-mx-1 flex flex-col">{g.mutes!.map(row)}</ul>
                )}
              </section>
            ))
          ) : (
            <ul className="-mx-1 flex flex-col">{list!.map(row)}</ul>
          )}
          <p className="mt-2 text-submeta leading-relaxed text-ink-3">{t("inbox-inboxlist.muted_note")}</p>
        </>
      )}
    </Dialog>
  );
}

const IX_GLYPH: Record<Interaction["kind"], GlyphName | "list" | "terminal"> = { question: "question", plan: "list", permission: "hand", screen: "terminal", elicitation: "sheet" };

/**
 * An agent waiting on you: which agent, what it asks, then what it waits for (amber) and where. Memoized, and it reads
 * from the store only its route and its place, whose fields are strings: a sessions or machines push renders it again
 * only when one of those changed.
 */
const AgentRow = memo(function AgentRow({ ix, off = false }: { ix: Interaction; off?: boolean }) {
  // a child session's card opens its parent's page, where it is answered (#5120); a side session's its parent's page
  // with the side shown (#7944, requestRoute)
  const to = useStore((s) => ix.session_id === "" || ix.folded_as === "side" || ix.folded_side ? requestRoute(ix) : conversationRoute(requestHomeMachine(ix), requestHome(ix), s.sessions, s.assistant));
  const persona = to.name === "persona";
  const where = useStore((s) => (persona ? "Persona" : machineWithHub(ix.machine_id, s.machines)));
  const directionName = useDirectionName(ix.session_id);
  const fallbackTitle = useStore((s) => resolveInteractionFallbackTitle(ix, {
    sessions: s.sessions, sessionSummaries: s.sessionSummaries, assistant: s.assistant, todos: s.todos, directionName,
  }));
  const ask = interactionAsk(ix);
  const glyph = IX_GLYPH[ix.kind];
  return (
    // an item row's treatment (R1, 2026-12): on the list, the hairline under it, its mark as small as an avatar there
    <a href={href(to)} onClick={(e) => onLinkClick(e, to, to.name === "request" ? null : cardState(ix.id))} inert={off} className={cx(ROW, "flex gap-2.5 px-2.5 pt-1.5 pb-2 transition-[background-color,opacity] duration-150", off ? "opacity-45" : "hover:bg-hover")}>
      <span className="mt-px flex size-7 shrink-0 items-center justify-center rounded-[7px] bg-field text-status-needs-ink">
        {glyph === "list" || glyph === "terminal" ? <Icon name={glyph} size={14} stroke={2} /> : <Glyph name={glyph} size={14} stroke={2} />}
      </span>
      <span className="min-w-0 flex-1">
        <span className="flex min-w-0 items-center gap-1.5">
          <span className="truncate text-meta font-semibold text-ink">{interactionAgentTitle(ix, fallbackTitle)}</span>
          <span className="flex-1" />
          <When at={ix.created_at} className="shrink-0 text-submeta text-ink-3" />
        </span>
        {ask ? (
          <>
            <span className="mt-0.5 block truncate text-tree-row text-ink">{ask}</span>
            <span className="mt-px block truncate text-submeta">
              <span className="font-medium text-status-needs-ink">{interactionTitle(ix)}</span>
              <span className="text-ink-3"> · {where}</span>
            </span>
          </>
        ) : (
          <>
            <span className="mt-0.5 block truncate text-tree-row font-medium text-status-needs-ink">{interactionTitle(ix)}</span>
            <span className="mt-px block truncate text-submeta text-ink-3">{where}</span>
          </>
        )}
      </span>
    </a>
  );
});

/** "Will clean up N items": asked before Clean up all over BULK_CONFIRM_AT items or more. */
function BulkConfirm({ confirm, onClose }: { confirm: { items: InboxItem[]; scope: string } | null; onClose: () => void }) {
  const n = confirm?.items.length ?? 0;
  return (
    <Dialog
      open={Boolean(confirm)}
      onClose={onClose}
      title={t("inbox-inboxlist.confirm_clean_title")}
      width={380}
      footer={
        <>
          {/* cancels the bulk cleanup confirmation */}
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          {/* confirms bulk cleanup for the named items */}
          <Button
            tone="primary"
            icon="check"
            onClick={() => {
              if (confirm) void setAllDone(confirm.items, "dismiss");
              onClose();
            }}
          >
            {t("inbox-inboxlist.confirm_clean", { count: n })}
          </Button>
        </>
      }
    >
      <p className="text-meta leading-relaxed text-ink-2">{t("inbox-inboxlist.confirm_body", { count: n, scope: confirm?.scope ?? "" })}</p>
    </Dialog>
  );
}

/** Needs you's "Mark {days}d+ as done": a deliberate, narrow exception to group-clear.ts's rule against any batch
 *  action on this tier (asked for by the user, not a reinterpretation of that rule), kept safe two ways: it only ever
 *  reaches items `isStaleAction` already filtered to (nothing active in the last STALE_ACTION_DAYS), and unlike Clean
 *  up all's BULK_CONFIRM_AT threshold, it always asks first, however few items, since the count is never the user's
 *  own choice the way a Clean up all click is. `action: "done"` (not "dismiss"): these items were actually handled
 *  (or aged out unanswered), the same meaning as a single item's Done, not "set aside without handling".
 *
 *  `liveStaleActionItems` re-checks `confirm.items` against the live list on every render (codex review): the dialog
 *  can sit open for a while, and one of its items can turn fresh (a new message lands) or leave (done elsewhere)
 *  before the user confirms. Showing and sending the re-checked set, not the snapshot from the click, keeps a
 *  newly-active item from going through on its current version just because it was stale a few seconds earlier. */
function StaleActionConfirm({ confirm, now, onClose }: { confirm: { items: InboxItem[] } | null; now: number; onClose: () => void }) {
  const live = confirm ? liveStaleActionItems(confirm.items, now) : [];
  const n = live.length;
  return (
    <Dialog
      open={Boolean(confirm)}
      onClose={onClose}
      title={t("inbox-inboxlist.confirm_stale_title")}
      width={380}
      footer={
        <>
          {/* cancels the stale selection confirmation */}
          <Button tone="quiet" onClick={onClose}>{t("common.cancel")}</Button>
          {/* confirms the Inbox action for the remaining items */}
          <Button
            tone="primary"
            icon="check"
            disabled={!n}
            onClick={() => {
              if (live.length) void setAllDone(live, "done");
              onClose();
            }}
          >
            {t("inbox-inboxlist.confirm_stale_action", { count: n })}
          </Button>
        </>
      }
    >
      <p className="text-meta leading-relaxed text-ink-2">{t("inbox-inboxlist.confirm_stale_body", { count: n, days: STALE_ACTION_DAYS })}</p>
    </Dialog>
  );
}
