// What the sidebar's files share: the row and menu types, a row's key, the section heading and count (SidebarSection,
// passed on from here), the badge and dot colors, the pages hook and navigation. It imports none of them (Sidebar,
// SidebarRows, SidebarTree, SidebarRail).
import { createRef, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { t } from "../i18n";
import { isHeldLevel } from "../lib/attention-reads";
import { foldRows } from "../lib/folded-rows";
import { resolveTab } from "../lib/herdr-tree";
import { useInboxBadge } from "../lib/inbox";
import { useMessagesHome } from "../lib/messages-home";
import { agentKey } from "../lib/pins";
import { enabledNavItems, useModuleStates } from "../core/module-host";
import { NAV_PAGES, extensionNavKey, sidebarActiveKey, sidebarRoute } from "../lib/persona-nav";
import { handoffFrom, sidebarPageOf } from "../lib/handoff";
import { arrangeSections, readSidebarOmitted, useSidebarOmitted, useSidebarPrefs } from "../lib/sidebar-pages";
import { useHiddenNavPages, useSyncedSidebarVisibility } from "../lib/sidebar-display";
import { useStartPageCheck } from "../lib/start-page";
import { useExtensionSlot } from "../lib/extension-slots";
import type { UIPlace } from "../lib/extension-ui-slots";
import { toneOf } from "../lib/extension-tone";
import { colorOf, hue, type UIColor } from "../lib/extension-ui-colors";
import { BUILTIN_PAGE_COLORS, useSidebarIconMode } from "../lib/sidebar-icons";
import { BADGE_TONE, navIcon, pageRoute } from "./extensions/ExtensionSlots";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { href, inWorkView, navigate, parse, type Route } from "../lib/router";
import { scoped, useScope } from "../lib/current-assistant";
import { useChosenManager, useShownManager } from "../lib/manager-choice";
import { useOverviewActions as useScopedCounts } from "./overview/use-overview-actions";
import { useOwnerNeeds, useTodoRead } from "../lib/todo-owner-needs";
import { PERSONAL_TODOS_PAGE, useTodosSplit } from "../lib/todos-split";
import { runtimeIdentity } from "../lib/runtime-list";
import { mountAgentRowSource, useStore, type State } from "../lib/store";
import { connPhase } from "../lib/connection";
import { useStarredCount } from "../lib/starred-summary";
import { useArtifactsEnabled } from "../lib/artifacts-availability";
import { useReviewsUnread } from "../sharing/review-unread";
import { useWorkspaceBoardSetting } from "../lib/workspace-board-read";
import type { Session } from "../lib/types";
import { EASE, type MenuItem } from "../ui/atoms";
import { agentsFoldAction, setAgentsFolded, sidebarScrollHeld, type SidebarLocateRequest } from "../lib/sidebar-api";
import { clipsOverflow, glideBox, glideStyle, sameBox, type GlideBox, type Span } from "../lib/glide";
import { keyedRefs } from "../lib/keyed-refs";
import { revealSidebarRow } from "../lib/sidebar-locate";
import type { IconName } from "../ui/icons";
import type { MenuNode } from "../lib/node-actions";
import type { MenuAt } from "../ui/menu-model";

/** The open row's own fill (#2283): it stays while the pointer is elsewhere in the list, a step darker than hover. */
export const CURRENT_ROW = "bg-hover-2";
/** The least an agent row's title gets behind a prefix (styles.css `--row-title-min`, about 4.5 characters). */
export const ROW_TITLE_MIN = "min-w-(--row-title-min)";

/** Machine rows available to resolve a `/t/…` route: the complete rows cached for that machine (exact lookups, clicked
 *  rows, or a non-paging hub), followed by summary rows not already among them, folded like `useAgentSessions`. */
function tabRows(s: Pick<State, "sessions" | "sessionSummaries">, mid: string): Session[] {
  const complete = s.sessions[mid] ?? [];
  const seen = new Set(complete.map((row) => row.session_id));
  const combined = [...complete, ...s.sessionSummaries.filter((row) => row.machine_id === mid && !seen.has(row.session_id))];
  const visible = combined.some((row) => row.hidden_by_directory) ? combined.filter((row) => !row.hidden_by_directory) : combined;
  return foldRows(visible).filter((row) => !row.assistant);
}

/** The row a route lights up in the sidebar: a tab's page is the pane it shows (its row in the tree is the tab's). An
 *  Agent's page opened from inside another page lights that page's row (#12055): its history entry names it, and every
 *  move to another entry draws the sidebar again with the route. */
export function useActiveKey(route: Route): string {
  const work = inWorkView(route);
  const shown = work ? route : sidebarRoute(route, sidebarPageOf(handoffFrom()));
  return useStore((s) => {
    if (work) return "terminal";
    if (shown.name !== "tab") return sidebarActiveKey(shown, s.assistant?.main);
    const pane = resolveTab(tabRows(s, shown.mid), shown);
    if (pane) return rowKey(pane);
    return shown.sid ? rowKey({ machine_id: shown.mid, session_id: shown.sid }) : "";
  });
}

// One function for the component's life, so the rows given it skip a re-render (memo); a click still calls the
// latest onNavigate (the phone's drawer closing).
export function useGo(onNavigate?: () => void): GoFn {
  const latest = useRef(onNavigate);
  useLayoutEffect(() => {
    latest.current = onNavigate;
  });
  return useCallback(
    (to: Route, open?: () => boolean) => (e: React.MouseEvent) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return;
      e.preventDefault();
      // `open`: a row that may open more than its route (Main Chat: the page its conversation kept, #13164)
      if (!open?.()) {
        // Reselecting the open Agent makes it a root: replace its drill-down entry even though the URL is unchanged.
        const root = handoffFrom() !== undefined && href(to) === location.pathname + location.search;
        navigate(to, root, root ? {} : null);
      }
      latest.current?.();
    },
    [],
  );
}

/** One entry of the pages under Persona ("Overview", "Inbox" … "Settings", and the extensions' pages). `badgeLabel`:
 *  what a screen reader hears for the badge in place of its digits, when the number alone does not say what it counts.
 *  `color`: its icon's, only with Settings › Appearance › Sidebar icons on Colored (#10822, lib/sidebar-icons.ts).
 *  `navIconUrl`: optional versioned monochrome template icon URL for an extension nav_page (#18267). */
export type NavPage = { k: string; modulePage?: true; to: Route; icon: IconName; navIconUrl?: string; manager?: string; label: string; short?: string; /** In the sidebar's list by default, as `TOP_PAGES` are (lib/sidebar-pages.ts). */ top?: boolean; badge?: number | string; badgeTone?: keyof typeof BADGE_CLASS; badgeLabel?: string; hint?: string; title?: string; group?: { id: string; title: string }; color?: UIColor };

/** A page's icon in its color (#10822), unless it is the open page, whose icon keeps the open row's ink; none without a
 *  color, so Monochrome draws what it always drew. */
export const pageIconStyle = (color: UIColor | undefined, active: boolean) => (color && !active ? { color: hue(color) } : undefined);

/** History's icon (the Agents' sessions that are not running, by day, #10240) wherever its row is drawn: an activity log.
 *  Each built-in entry has a glyph of its own, outside the icons an extension's page can name (#16282): Scheduled tasks
 *  keeps `clock`, as iOS and Android draw it; Recent has `history`; `calendar` is an extension icon. */
export const HISTORY_ICON: IconName = "activity";

/** A page's spoken name with its badge ("Inbox 3", "To-dos 2 to-dos need you"): the phone's grid, the rail and the folded
 *  titles say what the list's row says. */
export function pageLabel(p: NavPage): string {
  return p.badge === undefined ? p.label : `${p.label} ${p.badgeLabel ?? p.badge}`;
}

/** A folded More entry names its pages and, when a badge is present, what its number counts. */
export function morePagesLabel(more: NavPage[]): string {
  return [t("sidebar.more_pages_count", { count: more.length }), ...more.filter((p) => p.badge !== undefined).map(pageLabel)].join(t("sidebar.list_separator"));
}

/** The complete candidate catalog. The sidebar supplies live counts, Studio supplies loaded snapshots only.
 *  Filtering and ordering belong to the projection, so editors can still offer every available page. */
export function buildSidebarPages({
  modules, extensionPages, shown, colored, split, todosSupported, messagesHome, stars, board, artifactsEnabled,
  homeBadge = 0, inbox = 0, todosBadge = 0, reviewsUnread = 0, online = 0, total = 0,
}: {
  modules: ReturnType<typeof enabledNavItems>;
  extensionPages: readonly UIPlace[];
  shown?: string;
  colored: boolean;
  split: boolean;
  todosSupported: boolean | null | undefined;
  messagesHome: boolean;
  stars: number | null | undefined;
  board: boolean | null;
  artifactsEnabled: boolean | null;
  homeBadge?: number;
  inbox?: number;
  todosBadge?: number;
  reviewsUnread?: number;
  online?: number;
  total?: number;
}): NavPage[] {
  const todosBadgeLabel = todosBadge ? t("sidebar.todos_badge_title", { count: todosBadge }) : undefined;
  const homeBadgeLabel = homeBadge ? t("sidebar.home_badge_title", { count: homeBadge }) : undefined;
  const inboxBadgeLabel = inbox ? t("sidebar.inbox_badge_title", { count: inbox }) : undefined;
  const tint = (p: NavPage, color: UIColor | undefined): NavPage => (colored && color ? { ...p, color } : p);
  const reviewsBadgeTitle = reviewsUnread ? t("review-sharing.unread_badge_title", { count: reviewsUnread }) : undefined;
  const tasksBadgeLabel = todosBadge ? t("sidebar.tasks_badge_title", { count: todosBadge }) : undefined;
  const page: Record<(typeof NAV_PAGES)[number], NavPage | false> = {
    // Overview: `grid`, a dashboard of cards (its Arrange button's glyph), outside the icons an extension's page can name;
    // `home` is the main chat's, as on iOS and Android (#16282)
    home: { k: "home", to: { name: "home" }, icon: "grid", label: t("sidebar.nav_home"), short: t("sidebar.nav_home_short"), badge: homeBadge || undefined, badgeTone: "attention", badgeLabel: homeBadgeLabel, title: homeBadgeLabel },
    inbox: { k: "inbox", to: { name: "inbox" }, icon: "inbox", label: t("sidebar.nav_inbox"), short: t("sidebar.nav_inbox_short"), badge: inbox || undefined, badgeTone: "attention", badgeLabel: inboxBadgeLabel, title: inboxBadgeLabel },
    messages: messagesHome && { k: "messages", to: { name: "messages", path: [] }, icon: "chat", label: t("sidebar.nav_messages"), short: t("sidebar.nav_messages_short") },
    starred: stars != null && { k: "starred", to: { name: "starred" }, icon: "star", label: t("starred.title"), badge: stars || undefined, badgeLabel: t("starred.count", { count: stars }), title: stars ? t("starred.count", { count: stars }) : undefined },
    "workspace-board": board === true && { k: "workspace-board", to: { name: "workspace-board" }, icon: "layers", label: t("sidebar.nav_board"), short: t("sidebar.nav_board_short") },
    todos: todosSupported !== false && !split && { k: "todos", to: { name: "todos" }, icon: "todo", label: t("sidebar.nav_todos"), badge: todosBadge || undefined, badgeTone: "attention", badgeLabel: todosBadgeLabel, title: todosBadgeLabel },
    tasks: split && { k: "tasks", to: { name: "tasks" }, icon: "target", label: t("sidebar.nav_tasks"), top: true, badge: todosBadge || undefined, badgeTone: "attention", badgeLabel: tasksBadgeLabel, title: tasksBadgeLabel },
    routines: { k: "routines", to: { name: "routines" }, icon: "clock", label: t("sidebar.nav_routines"), short: t("sidebar.nav_routines_short") },
    kb: { k: "kb", to: { name: "kb" }, icon: "book", label: t("sidebar.nav_kb"), short: t("sidebar.nav_kb_short") },
    machines: { k: "machines", to: { name: "machines" }, icon: "machine", label: t("sidebar.nav_machines"), short: t("sidebar.nav_machines_short"), hint: total ? `${online}/${total}` : undefined, title: total ? t("sidebar.computers_online", { online, total, count: total }) : undefined },
    "review-center": {
      k: "review-center",
      to: { name: "review-center" },
      icon: "read",
      label: t("review-sharing.nav_title"),
      short: t("review-sharing.nav_title"),
      badge: reviewsUnread || undefined,
      badgeTone: "attention",
      badgeLabel: reviewsBadgeTitle,
      title: reviewsBadgeTitle,
    },
    published: artifactsEnabled === true && { k: "published", to: { name: "published" }, icon: "web", label: t("sidebar.nav_published"), short: t("sidebar.nav_published_short") },
    terminal: false, // History belongs to Agents, not the general Pages grid (#10240).
    settings: { k: "settings", to: { name: "settings" }, icon: "gear", label: t("sidebar.nav_settings") },
  };
  // the enabled feature modules' pages (core/module-host.ts), each right after the page it names (one this version does
  // not have: with the last of the built-in pages, before the extensions' and Settings)
  const modulePages = modules
    .filter((m) => split || m.key !== PERSONAL_TODOS_PAGE)
    .map((m) => ((NAV_PAGES as readonly string[]).includes(m.after) && m.after !== "settings" ? m : { ...m, after: "terminal" }));
  return NAV_PAGES.flatMap((k): NavPage[] => [
    // the extensions' pages (docs/extensions/extensions.md "UI slots" nav_page): one entry each, right before "Settings"
    ...(k === "settings"
      ? extensionPages.map((u) => {
          const key = extensionNavKey(u.extension, u.id);
          const extensionTitle = u.extension_name ? `${u.title} · ${u.extension_name}` : u.title;
          return tint({ k: key, to: pageRoute(u.extension, u.id), icon: navIcon(u.icon), ...(u.nav_icon_url ? { navIconUrl: u.nav_icon_url, manager: shown } : {}), label: u.title, badge: u.badge?.text || undefined, badgeTone: BADGE_TONE[toneOf(u.badge?.tone)], badgeLabel: u.badge?.text, title: u.badge?.text ? `${extensionTitle} · ${u.badge.text}` : extensionTitle, group: u.group }, colorOf(u.icon_color));
        })
      : []),
    ...(page[k] ? [tint(page[k], k === "terminal" || k === "starred" || k === "review-center" || k === "published" ? undefined : BUILTIN_PAGE_COLORS[k])] : []),
    ...modulePages.filter((m) => m.after === k).map((m) => tint({ k: m.key, modulePage: true, to: parse(m.path), icon: m.icon, label: m.label(), short: m.short?.(), ...(split && m.key === PERSONAL_TODOS_PAGE && { top: true }) }, m.color)),
  ]);
}

/** The sidebar's pages ("Overview" … "Settings", the extensions' pages) and the connection, shared by the sidebar and its rail. */
export function useNavPages(readInboxBadge = true) {
  const phase = connPhase(useStore((s) => s.conn), useStore((s) => s.link));
  // the counts on the pages are the current assistant's (docs/assistant/managers.md "Clients"); the other assistants' are in
  // the switcher at the sidebar's head. Numbers, not the computers: a push of a computer's load or memory leaves them
  // equal and doesn't draw the sidebar again.
  const machineScope = useScope();
  const online = useStore((s) => scoped(s.machines, machineScope).filter((m) => m.online).length);
  const total = useStore((s) => scoped(s.machines, machineScope).length);
  const assistant = useStore((s) => s.assistant);
  const todosSupported = useStore((s) => s.todosSupported);
  const todoScope = useScope("installed");
  const { layout, board: todoBoard } = useTodoRead(todoScope);
  const legacyNeeds = useOwnerNeeds(layout !== null && !todoBoard);
  const todosBadge = todoBoard?.counts.needs_you ?? legacyNeeds.size;
  const counts = useScopedCounts();
  const grading = useStore((s) => s.pushGrading);
  // Keep every request on the page. Only the navigation alert follows push grading.
  const homeBadge = counts && grading
    ? counts.count - counts.cards.filter((ix) => isHeldLevel(ix.push_level)).length
    : counts?.count;
  const inbox = useInboxBadge(readInboxBadge);
  const slotManager = useChosenManager() ?? undefined;
  const shown = useShownManager();
  const extensionPages = useExtensionSlot("nav_page", slotManager);
  // the extensions' side panel pages (side_panel): not sidebar rows, ⌘K opens them beside the page
  const sidePanelPlaces = useExtensionSlot("side_panel", slotManager);
  const sidePanels = useMemo(() => sidePanelPlaces.map((p) => ({ ...p, ...(slotManager ? { manager: slotManager } : {}) })), [sidePanelPlaces, slotManager]);
  // Colored sidebar icons (#10822): a built-in page's color, an extension's page the one its manifest names; none otherwise
  const colored = useSidebarIconMode() === "colored";
  // off unless turned on in Settings › General › Agent (#2475); null until the hub answered
  const board = useWorkspaceBoardSetting().enabled;
  const stars = useStarredCount(useStore((s) => s.features.includes("starred_messages")));
  const artifactsEnabled = useArtifactsEnabled();
  const messagesHome = useMessagesHome();
  const reviewsUnread = useReviewsUnread();
  const split = useTodosSplit();

  const main = assistant?.main ? assistant.conversations.find((c) => c.session_id === assistant.main) : undefined;
  useModuleStates();
  const all = buildSidebarPages({
    modules: enabledNavItems(), extensionPages, shown, colored, split, todosSupported, messagesHome, stars, board, artifactsEnabled,
    homeBadge, inbox, todosBadge, reviewsUnread, online, total,
  });

  // as arranged in Settings › General › Sidebar pages: the list, and the pages that wait under More (docs/web/web.md "The sidebar's pages")
  // and in their groups (#9071): `pages` is every group's in order, for the rail, the drawer and ⌘K.
  // Entries hidden in Settings › Appearance › Show in sidebar & More (#27527) are omitted from sidebar/More while `all` stays
  // complete so ⌘K, direct routes, Start page, and Settings › Sidebar pages remain unaffected.
  const local = useHiddenNavPages();
  const omitted = useSidebarOmitted();
  const syncedVisibility = useSyncedSidebarVisibility();
  const hiddenNavPages = syncedVisibility ? omitted : readSidebarOmitted([...local]);
  const prefs = useSidebarPrefs();
  const { sections, more, keys: order } = arrangeSections(all, prefs, hiddenNavPages);
  const pages = sections.flatMap((s) => s.pages);
  // the start page this load opened on, if it is not there after all, gives way to the main chat (lib/start-page.ts);
  // To-dos split opens Tasks (lib/todos-split.ts)
  const starredKnown = stars !== undefined;
  useStartPageCheck((k) => all.some((p) => p.k === k) || (split && k === "todos"), board !== null, starredKnown, slotManager, artifactsEnabled !== null);

  return { phase, online, total, main, pages, sections, more, order, all, prefs, starredKnown, hiddenNavPages, syncedVisibility, sidePanels };
}

/** The pages under "More" as menu rows (the phone's grid, the rail): a choice opens the page, then `onNavigate`
 *  (the phone's drawer closes, as it does for a tap on any other page). */
export function morePagesMenu(more: NavPage[], activeKey: string, onNavigate?: () => void): MenuItem[] {
  const open = (to: Route) => () => {
    navigate(to);
    onNavigate?.();
  };
  return [
    ...more.map((p): MenuItem => ({
      key: p.k,
      label: p.label,
      // its icon in its color (#10822), as in the list; the open one keeps the open row's ink
      lead: (
        <span className={p.k === activeKey ? "text-ink" : "text-ink-3"} style={pageIconStyle(p.color, p.k === activeKey)}>
          <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
        </span>
      ),
      hint: p.badge !== undefined ? String(p.badge) : p.hint,
      checked: p.k === activeKey || undefined,
      onSelect: open(p.to),
    })),
    { key: "-arrange", label: t("sidebar.arrange_pages"), icon: "gear", divider: true, onSelect: open({ name: "settings" }) },
  ];
}

export { NavPageIcon } from "./extensions/NavPageIcon";

export { GroupCount, Section, SidebarGroup } from "./SidebarSection";

const FOLD_LABEL = { "open-block": "sidebar.open_all", "fold-groups": "sidebar.fold_all", "open-groups": "sidebar.open_all" } as const;

/** The Agents list's one fold control (#3222), a row of the title row's ⋯ (the owner, 2026-12-02): it acts on the
 *  list under the controls, never on the grouping tabs, quick filters, search or Filter. Its action follows the group
 *  headings on screen, folded by hand, by the keyboard shortcut or by it, and the block's own fold under the Agents
 *  title (`block`, absent where the list cannot fold), so choosing it always changes something; a list without groups
 *  has no row (#6447, lib/sidebar-api.ts `agentsFoldAction`). */
export function useGroupFoldItem({ groups, onAction, block, flat }: { groups: React.RefObject<HTMLElement | null>; onAction: () => void; block?: { folded: boolean; toggle: () => void }; flat?: boolean }): MenuItem | null {
  const [seen, setSeen] = useState({ groups: 0, open: false });
  useEffect(() => {
    const root = groups.current;
    if (!root) return;
    const read = () => {
      const shown = [...root.querySelectorAll<HTMLButtonElement>("[data-sidebar-group-heading] button[aria-expanded]")]
        .filter((button) => !button.closest("[data-sidebar-agents-controls], [inert]"));
      const open = shown.some((button) => button.getAttribute("aria-expanded") === "true");
      setSeen((s) => (s.groups === shown.length && s.open === open ? s : { groups: shown.length, open }));
    };
    read();
    const observer = new MutationObserver(read);
    observer.observe(root, { attributes: true, attributeFilter: ["aria-expanded", "inert"], childList: true, subtree: true });
    return () => observer.disconnect();
  }, [groups]);
  const action = agentsFoldAction({ blockFolded: Boolean(block?.folded), flat, groups: seen.groups, open: seen.open });
  if (!action) return null;
  return {
    key: "fold-all",
    label: t(FOLD_LABEL[action]),
    // corners in for Collapse all, out for Expand all (ui/FoldAllButton.tsx)
    icon: action === "fold-groups" ? "foldToggle" : "unfoldToggle",
    onSelect: () => {
      if (action === "open-block") block?.toggle();
      setAgentsFolded(action === "fold-groups");
      onAction();
    },
  };
}


export type RegFn = (k: string) => (el: HTMLElement | null) => void;
/** An agent row's key in the sidebar (highlight, active): sidebarActiveKey's for a session. */
export const rowKey = (s: Pick<Session, "machine_id" | "session_id" | "assistant" | "listed_in_agents">) =>
  s.assistant && s.listed_in_agents ? `j:${s.session_id}` : `s:${agentKey(s)}`;
/** Whether the open row (`activeKey`) is one of these agents': its group opens for it (useFolded). */
export const holdsRow = (sessions: readonly Session[], activeKey: string) => sessions.some((s) => rowKey(s) === activeKey);
/** A row's click: goes to `to`, unless `open` opened what the row stands for itself (true). */
export type GoFn = (to: Route, open?: () => boolean) => (e: React.MouseEvent) => void;
/** `at`: where a right click or the menu key opened it; without it (the ⋯) the row's menu toggles beside its button.
 *  A row's ⋯ lies beside its link, not in it, and gives as `anchor` its parent, the box holding both: the menu
 *  closes on a pointerdown outside its anchor, and a press on the ⋯ has to stay inside it for the click that
 *  follows to toggle. */
export type RowMenuFn = (s: Session, anchor: HTMLElement, at?: MenuAt, readSource?: () => Session | undefined) => void;

/** A filtered list can refresh independently while a menu anchored to its row is open. Each
 *  mounted identity owns its source so a removed or recycled row cannot run an old command. */
export function useRowMenuSource(s: Session) {
  const id = runtimeIdentity(s);
  const current = useMemo(() => createRef<Session>(), [id]);
  const read = useCallback(() => current.current ?? undefined, [current]);
  useLayoutEffect(() => {
    current.current = s;
    return () => { current.current = null; };
  }, [current, s]);
  useLayoutEffect(() => mountAgentRowSource(id, read), [id, read]);
  return read;
}

type GlideState = { at: GlideBox | null; on: boolean; snap?: boolean };

function glideStore() {
  let state: GlideState = { at: null, on: false };
  const subs = new Set<() => void>();
  return {
    get: () => state,
    set(f: (b: GlideState) => GlideState) {
      const next = f(state);
      if (next === state) return;
      state = next;
      subs.forEach((s) => s());
    },
    subscribe(s: () => void) {
      subs.add(s);
      return () => void subs.delete(s);
    },
  };
}

function GlideHighlight({ box }: { box: ReturnType<typeof glideStore> }) {
  const { at, on, snap } = useSyncExternalStore(box.subscribe, box.get, box.get);
  return (
    <span
      aria-hidden
      data-glide
      className="pointer-events-none absolute rounded-row bg-hover"
      style={glideStyle(at, on, EASE, snap)}
      onTransitionEnd={(e) => {
        if (e.propertyName === "opacity") box.set((b) => (!b.on && b.at ? { at: null, on: false } : b));
      }}
    />
  );
}

/** Shared gliding highlight + row registration + scroll-to-row coordination for both Sidebar and SidebarDerived.
 *  Handles both normal navigation follow and explicit "locate current conversation" requests:
 *  - Leaves scroll untouched when the target row is already fully visible (zero wobble).
 *  - Avoids sticky headings and retries cleanly while a newly unfolded Collapse animates open.
 *  - Cancels pending scroll immediately when the user scrolls manually or switches conversations. */
export function useSidebarGlide(
  activeKey: string,
  locate?: { request: SidebarLocateRequest | null; onSettled: (id: number) => void; opening?: boolean },
) {
  const nav = useRef<HTMLDivElement>(null);
  const track = useRef<HTMLDivElement>(null);
  const rows = useRef(new Map<string, HTMLElement>());
  const lastKey = useRef<string | null>(null);
  const following = useRef(false);
  const hovered = useRef<string | null>(null);
  const gapClear = useRef<ReturnType<typeof setTimeout> | null>(null);
  const settleTimer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const clipFrame = useRef(0);
  const [box] = useState(glideStore);
  const locateReq = locate?.request ?? null;
  const targetKey = locateReq ? locateReq.key : activeKey;
  const active = useRef(targetKey);
  active.current = targetKey;
  const activeLocateRef = useRef<SidebarLocateRequest | null>(locateReq);
  activeLocateRef.current = locateReq;
  const onSettledRef = useRef(locate?.onSettled);
  onSettledRef.current = locate?.onSettled;
  const seenLocateId = useRef<number>(0);
  const wasLocating = useRef(false);
  const sizes = useRef<ResizeObserver | null>(null);

  const clearPendingScroll = useCallback(() => {
    if (settleTimer.current) {
      clearTimeout(settleTimer.current);
      settleTimer.current = null;
    }
    if (clipFrame.current) {
      cancelAnimationFrame(clipFrame.current);
      clipFrame.current = 0;
    }
  }, []);

  const measure = useRef(() => {});
  measure.current = () => {
    const host = track.current ?? nav.current;
    const k = hovered.current;
    const el = k && k !== active.current ? rows.current.get(k) : undefined;
    let next: GlideBox | null = null;
    if (host && el?.isConnected && host.contains(el)) {
      const clips: Span[] = [];
      for (let p = el.parentElement; p && p !== host; p = p.parentElement) if (clipsOverflow(getComputedStyle(p).overflowY)) clips.push(p.getBoundingClientRect());
      next = glideBox(el.getBoundingClientRect(), clips, host.getBoundingClientRect(), host.scrollTop);
    }
    // only a real move updates; snap into position when revealing from hidden instead of sliding from a stale row
    // clear stale horizontal bounds once hidden so narrowing the sidebar never leaves an invisible wide box behind
    box.set((b) => (next ? (b.on && sameBox(b.at, next) ? b : { at: next, on: true, snap: !b.on }) : b.on ? { at: b.at, on: false } : b.at ? { at: null, on: false } : b));
  };

  const tryReveal = useRef(() => {});
  tryReveal.current = () => {
    // The column clips horizontally while it opens, even if the row already has its full height.
    if (!following.current || locate?.opening) return;
    const key = active.current;
    const reqId = activeLocateRef.current?.id ?? null;
    const open = rows.current.get(key);
    if (!open || !open.isConnected || !open.offsetHeight) return;
    const outcome = revealSidebarRow(open);
    if (outcome === "visible") {
      clearPendingScroll();
      if (reqId !== null) onSettledRef.current?.(reqId);
      return;
    }
    if (outcome === "clipped") {
      // Newly mounted inside an opening 0fr Collapse: wait for next frame and transition settle.
      if (!clipFrame.current) {
        clipFrame.current = requestAnimationFrame(() => {
          clipFrame.current = 0;
          if (!following.current || active.current !== key) return;
          if (reqId !== null && activeLocateRef.current?.id !== reqId) return;
          tryReveal.current();
        });
      }
      if (!settleTimer.current) {
        settleTimer.current = setTimeout(() => {
          settleTimer.current = null;
          if (!following.current || active.current !== key) return;
          if (reqId !== null && activeLocateRef.current?.id !== reqId) return;
          const el = rows.current.get(key);
          if (el?.isConnected && el.offsetHeight) revealSidebarRow(el);
          if (reqId !== null) onSettledRef.current?.(reqId);
        }, 380);
      }
      return;
    }
    if (outcome === "scrolled") {
      // A group that opened for it may still be growing; verify once after the fold motion settles.
      clearPendingScroll();
      settleTimer.current = setTimeout(() => {
        settleTimer.current = null;
        if (!following.current || active.current !== key) return;
        if (reqId !== null && activeLocateRef.current?.id !== reqId) return;
        const el = rows.current.get(key);
        if (el?.isConnected && el.offsetHeight) revealSidebarRow(el);
        if (reqId !== null) onSettledRef.current?.(reqId);
      }, 350);
    }
  };

  useEffect(() => {
    const n = nav.current;
    if (!n) return;
    const stop = () => {
      following.current = false;
      clearPendingScroll();
      if (activeLocateRef.current) onSettledRef.current?.(activeLocateRef.current.id);
    };
    const events = ["wheel", "touchstart", "pointerdown", "keydown"] as const;
    for (const e of events) n.addEventListener(e, stop, { passive: true });
    let frame = 0;
    const soon = () => {
      if (!frame) frame = requestAnimationFrame(() => ((frame = 0), measure.current()));
    };
    const onTransitionEnd = () => {
      soon();
      if (following.current) tryReveal.current();
    };
    const ro = new ResizeObserver(soon);
    sizes.current = ro;
    const scroller = track.current;
    const watch = () => {
      ro.observe(n);
      for (const c of n.children) ro.observe(c);
      if (scroller) for (const c of scroller.children) ro.observe(c);
      for (const el of rows.current.values()) ro.observe(el);
    };
    watch();
    const mo = new MutationObserver(() => (ro.disconnect(), watch(), soon()));
    mo.observe(n, { childList: true });
    if (scroller) mo.observe(scroller, { childList: true });
    n.addEventListener("transitionend", onTransitionEnd);
    return () => {
      events.forEach((e) => n.removeEventListener(e, stop));
      n.removeEventListener("transitionend", onTransitionEnd);
      mo.disconnect();
      ro.disconnect();
      sizes.current = null;
      cancelAnimationFrame(frame);
      clearPendingScroll();
      if (gapClear.current) clearTimeout(gapClear.current);
      gapClear.current = null;
    };
  }, [clearPendingScroll]);

  // the check waiting for the next paint (one covers every render until then)
  const afterPaint = useRef(false);
  useLayoutEffect(() => {
    if (locate?.opening) clearPendingScroll();
    if (locateReq) {
      wasLocating.current = true;
      if (seenLocateId.current !== locateReq.id) {
        seenLocateId.current = locateReq.id;
        clearPendingScroll();
        following.current = true;
      }
    } else {
      if (wasLocating.current) {
        wasLocating.current = false;
        clearPendingScroll();
      }
      if (lastKey.current !== activeKey) {
        lastKey.current = activeKey;
        clearPendingScroll();
        // a move from the pinned chip leaves the list's scroll alone (lib/sidebar-api.ts holdSidebarScroll)
        following.current = !sidebarScrollHeld(activeKey);
      }
    }
    // While a locate request is out, its row is revealed before paint. Everything else after a render (another open
    // row, rows folding, lists changing) is checked after the next paint, when reading the rows lays nothing out:
    // checking here, after every render, made each render of the sidebar lay out the whole page, and the sidebar renders
    // on every push and on every switch (#36378).
    if (locateReq) tryReveal.current();
    if (afterPaint.current) return;
    afterPaint.current = true;
    requestAnimationFrame(() => setTimeout(() => {
      afterPaint.current = false;
      tryReveal.current();
      measure.current();
    }, 0));
  });

  const [reg] = useState<RegFn>(() => {
    const keyed = keyedRefs(rows.current);
    let later = 0;
    const revealLater = () => {
      later = 0;
      tryReveal.current();
    };
    return (k: string) => {
      const set = keyed(k);
      let mine: HTMLElement | null = null;
      return (el: HTMLElement | null) => {
        if (mine && mine !== el) sizes.current?.unobserve(mine);
        set(el);
        mine = el;
        if (el) sizes.current?.observe(el);
        if (el && k === active.current && following.current && !later) later = requestAnimationFrame(revealLater);
      };
    };
  });

  const [hover] = useState(() => (k: string | null) => {
    if (gapClear.current) {
      clearTimeout(gapClear.current);
      gapClear.current = null;
    }
    hovered.current = k;
    measure.current();
  });

  const [hoverOver] = useState(() => (e: React.MouseEvent<HTMLElement>) => {
    const k = hovered.current;
    if (!k) return;
    const el = rows.current.get(k);
    const own = el ? (el.closest<HTMLElement>(".group\\/row") ?? el) : null;
    const target = e.target as HTMLElement | null;
    if (own && target && own.contains(target)) {
      if (gapClear.current) {
        clearTimeout(gapClear.current);
        gapClear.current = null;
      }
      return;
    }
    if (target) {
      for (const [rk, r] of rows.current) {
        if ((r.closest<HTMLElement>(".group\\/row") ?? r).contains(target)) {
          if (rk !== k) {
            hover(rk);
          } else if (gapClear.current) {
            clearTimeout(gapClear.current);
            gapClear.current = null;
          }
          return;
        }
      }
    }
    if (own && target && target.classList.contains("gap-px") && target.contains(own)) {
      if (!gapClear.current) {
        gapClear.current = setTimeout(() => {
          gapClear.current = null;
          hover(null);
        }, 40);
      }
      return;
    }
    hover(null);
  });

  const highlight = <GlideHighlight box={box} />;
  return { nav, track, reg, hover, hoverOver, highlight };
}

/** A machine's, a workspace's or a tab's menu (src/lib/node-actions.ts); `toggle`: from its ⋯, which closes it again
 *  (a row's ⋯ anchors it on the box holding the row and the ⋯, as in RowMenuFn). */
export type NodeMenuFn = (node: MenuNode, at: MenuAt, header?: string, toggle?: boolean) => void;

export const BADGE_CLASS = { attention: "bg-field text-status-needs-ink", neutral: "bg-field text-ink-2", red: "bg-red-tint text-red", orange: "bg-orange-tint text-orange", green: "bg-green-tint text-green", accent: "bg-accent-tint text-accent-ink" } as const;

/** Section title and Agents title typography + touch hit targets shared with lazy agent tabs. */
export const SECTION_TITLE = "text-base font-semibold text-ink";
export const AGENTS_TITLE = `min-w-0 flex-1 ${SECTION_TITLE}`;
export const TITLE_ICON_TOUCH = "size-7 before:absolute before:-inset-0.5 before:content-[''] [@media(pointer:coarse)]:size-11";
export const TITLE_ROW_TOUCH = "[@media(pointer:coarse)]:pr-0";

/** A group's rows on one rounded fill a step off the sidebar, concentric with row corners. */
export const GROUP_FILL = "mt-1 flex flex-col gap-px rounded-row-group bg-surface p-1";

/** The badge of a folded page, as a dot on its icon. */
export const DOT_CLASS = { attention: "bg-status-needs", neutral: "bg-ink-3", red: "bg-red", orange: "bg-orange", green: "bg-green", accent: "bg-accent" } as const;
