// The feature modules (docs/web/web.md "Modules"): registered before any route is read. Their descriptors only; each
// module's code and strings load when its page first opens.
import "./modules";
import { Suspense, useCallback, useEffect, useEffectEvent, useId, useLayoutEffect, useRef, useState } from "react";
import { ApiError, clearTemporaryViewToken, errorText, getToken, handleUnauthorized, isTemporaryViewSession, isViewLinkToken, latestHttp401Diagnostics, setToken } from "./lib/api";
import { takeToken } from "./lib/auth-token";
import { useCloseOnBack } from "./lib/back-close";
import { SCRIM_FADE, useLingers } from "./lib/lingers";
import { PersonalTodosGate, TodosSplitGate } from "./views/TodosSplitGate";
import { PageBoundary } from "./views/PageBoundary";
import { PerAssistant } from "./views/PerAssistant";
import { lazyDialog, OverlayBoundary, useOpened } from "./views/LazyOverlay";
import type { RootOverlay } from "./views/shell/root-overlays";
import { SidePanel } from "./views/shell/overlays/side-panel-chunks";
import { navigationCrumb } from "./lib/error-hook";
import { openFirstScreenGate, openFirstScreenGateForRoute, openRestCatalogGate } from "./lib/first-screen-gate";
import { needInboxPage } from "./lib/inbox";
import { lazyPage, preloadPages } from "./lib/lazy-page";
import type { ToastLiftProps } from "./ui/toast-lift";
import { drawerA11y, focusBack, useDrawerDrag } from "./lib/drawer";
import { acceptHubs, here, rememberHub, takeHubs } from "./lib/hubs";
import { holdImportLink, takeImportLink } from "./lib/import-link";
import { stripBase } from "./lib/base";
import { useSessionPanels } from "./lib/panel-memory-session";
import { paneRoute, resolveTab, tabOfSessionLink, tabPagePane } from "./lib/herdr-tree";
import { askTeamWorker, isWorker } from "./lib/team";
import { foldsUnderMachine } from "./lib/child-sessions";
import { foldsUnder, isSide, sideFoldOn } from "./lib/side-fold";
import { isAside } from "./lib/conversation-origin-reads";
import { askSide } from "./lib/side-panel";
import { resolveSessionLink, sessionLinkRoute, type SessionLink } from "./lib/session-link";
import { engineSwitchHome } from "./lib/engine-switch";
import { askSubagentPanel, followChildSession, splitSubagentLink } from "./lib/subagent-link";
import { href, inWorkView, navigate, onLinkClick, type Route, routePath, stripExtensionState, useRoute, withWorkView } from "./lib/router";
import { endSplitDrag, readSplitDragPayload, useActiveSplitDrag } from "./lib/split-drag";
import { agentChatKey, noteChatShown, personaChatKey } from "./lib/recent-chats";
import { ago, sessionTitle, shortPath } from "./lib/format";
import type { Session } from "./lib/types";
import { useTabLookup } from "./lib/tab-lookup";
import { ConnectionPill } from "./views/ConnectionPill";
import { NARROW, useKeyboardFrame, useMedia } from "./lib/viewport";
import { usePhoneNavMode } from "./lib/phone-nav";
import { connect, disconnect, getState, reset, subscribe, type State, useHubUnreachable, useStore } from "./lib/store";
import { onMachineTitle } from "./lib/attention-reads";
import { currentRoster, managerOf, onRoster, watchRoster } from "./lib/managers";
import { onManagerChoice, shownManager, useChosenManager } from "./lib/manager-choice";
import { startOutboxRechecks } from "./lib/outbox";
import { formatDate, t } from "./i18n";
import { Button, Collapse, cx, EASE, IconButton, Loading, PageLoading, Spinner, toast, Toasts } from "./ui/atoms";
import { focusables, trapTabIn } from "./ui/overlay";
import { Empty } from "./ui/Empty";
import { AgentsPage } from "./views/AgentsPage";
import { ChatView } from "./views/shell/chat/ChatView";
import { preloadCloseout } from "./views/chat/closeout-chunks";
import { PersonaAssistant } from "./views/shell/overlays/PersonaAssistant";
import { NewWorktreeHost } from "./views/shell/overlays/NewWorktreeHost";
import { CloseAgentLauncher } from "./views/shell/overlays/CloseAgentLauncher";
import { CloseSpaceHost } from "./views/shell/overlays/CloseSpaceHost";
import { WorktreeActionsHost } from "./views/WorktreeActions";
import { openWorktreeActions } from "./lib/worktree-actions";
import { selectWorkspace } from "./lib/workspace-selection";
import { locateInSidebar, onSidebarLocate, setAgentGrouping, sidebarLocateTarget } from "./lib/sidebar-api";
import type { WorkspaceTarget } from "./lib/workspace-target";
import { ForwardHost } from "./views/shell/chat/ForwardHost";
import { onOpenNewAgent, type NewAgentPreset } from "./lib/new-agent";
import { closeHelp, useHelpOpen } from "./lib/shortcut-help";
import { closePalette, openPalette, usePalette } from "./lib/palette";
import { revealSidebar, sidebarRail, sidebarShown, useLayout } from "./lib/layout";
import { useMacChromeMode } from "./lib/mac-chrome";
import { useSidebarTransition, type MacContourDriver, type SidebarMode, preloadSidebarMotion } from "./lib/sidebar-transition";
import { MacBayTools, MacMainContour } from "./views/shell/overlays/MacChrome";
import { SIDEBAR_LABEL, useShortcuts } from "./lib/use-shortcuts";
import { Sidebar, SidebarRail } from "./views/shell/navigation/Sidebar";
import { ShellLive } from "./core/ShellSlots";
import { IncomingCallHost } from "./views/shell/overlays/IncomingCallHost";
import { NodePrompt } from "./views/shell/overlays/NodePrompt";
import { SidebarResize } from "./views/SidebarResize";
import { SidebarRowHoverHost } from "./views/SidebarRowHover";
import { closePanel, registerSidePanelPreloader, usePanel, useSidePanelHost } from "./lib/panel";
import { registerTodoTriageLoader } from "./lib/todo-triage-loader";
import { openMergePRs, supersededFailedStarts, triage } from "./lib/todo-triage";
import { registerPhoneTabBarView, type PhoneTabBarPreviewProps } from "./ui/phone-preview";
import { ExtensionNavPage } from "./views/extensions/ExtensionSlots";
import { useExtensionPlace } from "./lib/extension-slots";
import { AttentionSignals } from "./lib/attention-signals";
import { clearDesktopIsland, DesktopIslandSignals } from "./lib/desktop-island";
import { TextLookupHost } from "./views/shell/overlays/TextLookupHost";
import { openStartPage } from "./lib/start-page";
import { conversationRoute, spacePage } from "./lib/conversation-page";
import { useTrackTitle } from "./lib/tracks-store";
import { homeSession } from "./lib/space-name";
import { healthModuleOff, healthReadOnly } from "./lib/health-archive";
import { connectModuleHub, moduleExtensionAt, moduleTitle, useModuleStates } from "./core/module-host";
import { ModuleExtensionPage, ModulePage } from "./core/ModulePage";

connectModuleHub(getState, subscribe, {
  read: (id = shownManager()) => {
    const manager = managerOf(currentRoster(), id);
    return manager?.online ? manager.module_features : undefined;
  },
  subscribe: (listener) => {
    const offRoster = onRoster(listener);
    const offChoice = onManagerChoice(listener);
    return () => { offRoster(); offChoice(); };
  },
});

// The pages a first screen doesn't need load when they are opened (#1996), or as a link to their route is reached
// (lib/lazy-page.ts); "Chat", Persona and "Overview" stay in the main bundle (the extensions' page too: the sidebar already has
// ExtensionSlots for its icons).
// The sign-in page is only for a browser that isn't signed in yet (#4603): every load after that would carry it on the
// first screen for nothing. Its chunk (and its words, the login namespace) loads when it is drawn.
const Login = lazyPage(() => import("./views/Login").then((m) => m.Login));
// the folded sidebar unfolding over the page while the pointer rests on the rail (views/shell/overlays/SidebarPeek.tsx)
// (fetched when a pointer first comes onto the rail, which a peek has to rest on anyway; the idle tier has no room)
const SidebarPeek: RootOverlay<"SidebarPeek"> = lazyPage(() => import("./views/shell/overlays/SidebarPeek").then((m) => m.default));
const AgentsView = lazyPage(() => import("./views/agents/AgentsView").then((m) => m.AgentsView), { routes: ["agents"] });
const AgentArchives = lazyPage(() => import("./views/agents/AgentArchives").then((m) => m.AgentArchives), { routes: ["agent-archives"] });
const CompareRuns = lazyPage(() => import("./views/CompareRuns").then((m) => m.CompareRuns), { routes: ["compare"] });
const SplitStage: RootOverlay<"core/shell.split-stage"> = lazyPage(() => import("./views/shell/overlays/SplitStage").then((m) => m.SplitStage), { routes: ["split"] });
const RequestPage = lazyPage(() => import("./views/RequestPage").then((m) => m.RequestPage), { routes: ["request"] });
const WorkspaceBoard = lazyPage(() => import("./views/WorkspaceBoard").then((m) => m.WorkspaceBoard), { routes: ["workspace-board"] });
const Machines = lazyPage(() => import("./views/Machines").then((m) => m.Machines), { routes: ["machines", "machine"] });
const TerminalPage = lazyPage(() => import("./views/terminal/TerminalPage").then((m) => m.TerminalPage), { routes: ["terminal"] });
const ShellPage = lazyPage(() => import("./views/terminal/ShellPage").then((m) => m.ShellPage), { routes: ["shell"] });
// Lark opens this callback in a new navigation after authorization.
const LarkOAuthReturn = lazyPage(() => import("./views/settings/LarkOAuthReturn").then((m) => m.LarkOAuthReturn));
const AuthorizeBrowser = lazyPage(() => import("./views/AuthorizeBrowser").then((m) => m.AuthorizeBrowser), { routes: ["authorize-browser"] });
const ExtensionTerminalView = lazyPage(() => import("./views/extensions/ExtensionTerminalView").then((m) => m.ExtensionTerminalView), { routes: ["ext-terminal"] });
const SubscriptionsPage = lazyPage(() => import("./views/subscriptions/SubscriptionsPage").then((m) => m.SubscriptionsPage), { routes: ["subscriptions"] });
const SpacePage = lazyPage(() => import("./views/SpacePage").then((m) => m.SpacePage), { routes: ["space"] });
const Settings = lazyPage(() => import("./views/Settings").then((m) => m.Settings), { routes: ["settings"] });
const ReviewsPage = lazyPage(() => import("./views/ReviewsPage").then((m) => m.ReviewsPage), { routes: ["review-center"] });
const SpaceExtensionEntry = lazyPage(() => import("./views/spaces/SpaceExtensionEntry").then((m) => m.SpaceExtensionEntry), { routes: ["track", "track-new"] });
const Space = lazyPage(() => import("./views/spaces/Space").then((m) => m.Space), { routes: ["track"] });
const History = lazyPage(() => import("./views/assistant/History").then((m) => m.History), { routes: ["history"] });
const Profile = lazyPage(() => import("./views/assistant/Profile").then((m) => m.Profile), { routes: ["profile"] });
const Routines = lazyPage(() => import("./views/assistant/Routines").then((m) => m.Routines), { routes: ["routines"] });
// Overview, the morning glance (#overview): a chunk of its own, fetched at the start when it is the page opened
const Home = lazyPage(() => import("./views/Home").then((m) => m.Home), { routes: ["home"] });
const Inbox = lazyPage(() => import("./views/inbox/Inbox").then((m) => m.Inbox), { routes: ["inbox"] });
const MessagesPage = lazyPage(() => import("./views/messages/Messages").then((m) => m.MessagesPage), { routes: ["messages"] });
const StarredMessages = lazyPage(() => import("./views/StarredMessages").then((m) => m.StarredMessages), { routes: ["starred"] });
const PublishedPages = lazyPage(() => import("./views/artifacts/PublishedPages").then((m) => m.PublishedPages), { routes: ["published"] });
const ArtifactSignIn = lazyPage(() => import("./views/artifacts/ArtifactSignIn").then((m) => m.ArtifactSignIn));
const FileOpenPage = lazyPage(() => import("./views/FileOpenPage").then((m) => m.FileOpenPage));
const ReportPage = lazyPage(() => import("./views/ReportPage").then((m) => m.ReportPage));
const Knowledge = lazyPage(() => import("./views/knowledge/Knowledge").then((m) => m.Knowledge), { routes: ["kb"] });
const TasksBasicPage = lazyPage(() => import("./views/tasks/TasksBasicPage").then((m) => m.TasksBasicPage), { routes: ["tasks"] });
const ScopedTasksPage = lazyPage(() => import("./views/TodosLinkPages").then((m) => m.ScopedTasksPage), { listed: false });
// an address that is no page (lib/router.ts "not-found"): loaded only by one
const NotFound = lazyPage(() => import("./views/NotFound").then((m) => m.NotFound));

// A closed side panel is not part of startup. Keep it mounted after first use so its hooks preserve focus and layout.
function SidePanelHost() {
  useSidePanelHost();
  useEffect(() => registerSidePanelPreloader(() => { void SidePanel.preload(); }), []);
  const open = Boolean(usePanel());
  if (!useOpened(open)) return null;
  return (
    <OverlayBoundary open={open} onClose={closePanel}>
      <Suspense fallback={open && <div className="fixed right-4 top-4 z-40"><Loading /></div>}>
        <SidePanel />
      </Suspense>
    </OverlayBoundary>
  );
}
// Keep the shortcut palette warm. The new-agent dialog loads only when opened.
const Palette: RootOverlay<"core/shell.search-and-command-palette"> = lazyPage(() => import("./views/shell/overlays/Palette").then((m) => m.Palette), { idle: true });
// Where the toasts sit on a narrow screen (ui/toast-lift.tsx): off the first screen and out of the idle tier, which a
// wide screen loads too; Shell loads it once the screen is narrow. A load that fails leaves the toasts at the bottom of
// the page until the next toast tries again.
const ToastLift: RootOverlay<"ToastLift"> = lazyPage(() => import("./ui/toast-lift").then((m) => m.ToastLift));
// the phone tab bar (lib/phone-nav.ts) loads only where it is drawn: a narrow screen that chose it
const PhoneTabBar = lazyPage(() => import("./views/shell/navigation/PhoneTabBar").then((m) => m.PhoneTabBar));
// The settings Interface Layout preview renders the pure view through the public contract; keep the host module lazy.
const PhoneTabBarPreview = lazyPage(() => import("./views/shell/navigation/PhoneTabBar").then((m) => m.PhoneTabBarView));
function PhoneTabBarPreviewBridge(props: PhoneTabBarPreviewProps) {
  const { onNavigate, ...rest } = props;
  return <PhoneTabBarPreview {...rest} onNavigate={onNavigate ? (event, to) => onNavigate(event, to) : undefined} />;
}
registerPhoneTabBarView(PhoneTabBarPreviewBridge);
function PhoneToasts(props: ToastLiftProps) {
  return (
    <OverlayBoundary open onClose={() => {}}>
      <ToastLift {...props} />
    </OverlayBoundary>
  );
}
const NewAgent: RootOverlay<"NewAgent"> = lazyPage(() => import("./views/NewAgent").then((m) => m.NewAgent));
const StartingAgent = lazyPage(() => import("./views/StartingAgent").then((m) => m.StartingAgent));
const ShortcutHelpDialog: RootOverlay<"ShortcutHelpDialog"> = lazyDialog(() => import("./views/shell/overlays/ShortcutHelp").then((m) => m.ShortcutHelp));
// The keyboard opener stays in the eager shell even before this dialog's first load.
function ShortcutHelp() {
  return <ShortcutHelpDialog open={useHelpOpen()} onClose={closeHelp} />;
}

// A link with the hub's token (`?token=…` or `#token=…`) signs in without the form. The token leaves the address bar
// before anything else runs (history, bookmarks, a copied link), and is traded for this browser's own one.
const linked = typeof window === "undefined" ? null : takeToken(window.location.href);
if (linked) window.history.replaceState(window.history.state, "", linked.rest);

// Switching from another hub's page hands its list of hubs over in the fragment (`#hubs=`, lib/hubs.ts): take it into
// this browser's list and out of the address bar the same way.
const carried = typeof window === "undefined" ? null : takeHubs(window.location.href);
if (carried) {
  acceptHubs(carried.hubs, carried.removed);
  window.history.replaceState(window.history.state, "", carried.rest);
}

// An opening at the root address shows the start page the user chose (lib/start-page.ts), before the first paint.
if (typeof window !== "undefined") openStartPage();

// A provider import link (`/settings?tab=models#import=…`, #5420) left the address bar before anything loaded (main.tsx,
// lib/import-link.ts says why). Pasted into the address bar of a page already open, only the fragment changes and
// nothing loads: it is taken then, the rest of the fragment with it (this page is signed in: nothing reads it now).
function takeImportLinkHere() {
  const importing = takeImportLink(window.location.href);
  if (!importing) return;
  // the fragment goes first: navigate does nothing for an address that differs only in it, and on an open page another
  // address goes through the router, or the page the link was pasted over would stay
  window.history.replaceState(window.history.state, "", location.pathname + location.search);
  navigate(stripBase(importing.rest.replace(/#.*$/, "")), true);
  holdImportLink(importing.text);
}
if (typeof window !== "undefined") window.addEventListener("hashchange", takeImportLinkHere);

const workspaceActions = { onWorkspaceMenu: openWorktreeActions };
function openWorkspaceInTree(target: WorkspaceTarget) {
  selectWorkspace(target);
  setAgentGrouping("repo");
  navigate({ name: "agent-list" });
}

// The recorder in features/tasks/todo-view-shadow.ts can load before App. Bind its triage loader to this same
// first-screen module so lib/todo-triage.ts stays in the first screen's chunk (docs/lessons/web.md #10226) and the
// shadow never imports App. The loader hands over the static bindings: a dynamic import of the module would keep every
// one of its exports on the first screen.
export { openMergePRs, supersededFailedStarts, triage };
registerTodoTriageLoader(async () => ({ triage, supersededFailedStarts, openMergePRs }));

// What the desktop app's tray can start (#21379): its own chunk, loaded only in an app that has the bridge's setLive.
if (typeof window !== "undefined" && window.personaDesktop?.setLive) void import("./lib/desktop-live-offers").then((m) => m.startDesktopOffers());

export function App() {
  const route = useRoute();
  const isArtifactSignIn = route.name === "artifact-sign-in";
  const isFileOpen = route.name === "file-open";
  const isReport = route.name === "report";
  const [authed, setAuthed] = useState(() => !linked?.token && Boolean(getToken()));
  const [joining, setJoining] = useState(() => Boolean(linked?.token));
  const [linkError, setLinkError] = useState("");

  useEffect(() => authed ? startOutboxRechecks() : undefined, [authed]);
  useEffect(() => {
    if (!authed && !joining) openRestCatalogGate();
  }, [authed, joining]);

  // One join at a time, shared by the load-time token and hashchange pastes (round-2 review finding 1). A second
  // token pasted while the first join is in flight is still stripped from the address bar by the hashchange listener;
  // only the redundant join is skipped here.
  const joinInFlight = useRef(false);
  const joinToken = useCallback(async (token: string) => {
    if (!token || joinInFlight.current) return;
    joinInFlight.current = true;
    setLinkError("");
    setJoining(true);
    const viewLink = isViewLinkToken(token);
    try {
      openRestCatalogGate();
      const { openLinkedToken } = await import("./lib/auth");
      await openLinkedToken(token);
      setAuthed(true);
    } catch (err) {
      const msg = errorText(err);
      const invalid = (err instanceof ApiError && (err.status === 401 || err.status === 403)) || msg === "invalid token";
      const signedIn = Boolean(getToken());
      if (signedIn && viewLink && invalid) toast(t("app.view_link_expired"), "error");
      if (!signedIn) setLinkError(invalid ? t(viewLink ? "app.view_link_expired" : "app.link_token_invalid") : msg);
      setAuthed(signedIn);
    } finally {
      joinInFlight.current = false;
      setJoining(false);
    }
  }, []);

  // A token link present at load (the module scope already wiped it from the address bar before React ran).
  useEffect(() => {
    if (!linked?.token) return;
    void joinToken(linked.token);
  }, [joinToken]);

  // A token link pasted into the address bar of the already-open sign-in page changes only the fragment (UX review
  // D7): the module-scope takeToken ran once at load and nothing reloads. Strip the token from the URL BEFORE the
  // in-flight check so repeated pastes and empty `token=` fragments never leave a credential in the address bar.
  useEffect(() => {
    const onHashChange = () => {
      const taken = takeToken(window.location.href);
      if (!taken) return;
      window.history.replaceState(window.history.state, "", taken.rest);
      void joinToken(taken.token);
    };
    window.addEventListener("hashchange", onHashChange);
    return () => window.removeEventListener("hashchange", onHashChange);
  }, [joinToken]);

  useEffect(() => {
    handleUnauthorized((reason = "http_401") => {
      const wasTemporary = isTemporaryViewSession();
      if (reason === "http_401") setToken("", undefined, reason, latestHttp401Diagnostics());
      else setToken("", undefined, reason);
      reset();
      // and the notch island's agents (#7669), as signing out clears them: not left to the shell's unmount
      clearDesktopIsland();
      // say why the sign-in page is back: a temporary view link expired, or this browser's credential was revoked
      setLinkError(t(wasTemporary ? "app.view_link_expired" : "app.signed_out"));
      setAuthed(false);
    });
  }, []);

  const exitReadOnlyView = useCallback(() => {
    clearTemporaryViewToken();
    reset();
    clearDesktopIsland();
    setLinkError("");
    setAuthed(false);
  }, []);

  useEffect(() => {
    if (!authed || isArtifactSignIn || isFileOpen) return;
    connect();
    // the managers' roster from the start (docs/assistant/managers.md "Clients"): what goes by the default waits for it
    watchRoster();
    return () => disconnect();
  }, [authed, isArtifactSignIn, isFileOpen]);

  return (
    <>
      {joining ? (
        <Joining />
      ) : authed ? (
        isArtifactSignIn ? (
          <PageBoundary page="artifact-sign-in">
            <Suspense fallback={<PageLoading />}>
              <ArtifactSignIn returnTo={route.returnTo} onSignIn={exitReadOnlyView} />
            </Suspense>
          </PageBoundary>
        ) : isFileOpen ? (
          <PageBoundary page="file-open">
            <Suspense fallback={<PageLoading />}>
              <FileOpenPage route={route} />
            </Suspense>
          </PageBoundary>
        ) : isReport ? (
          <PageBoundary page="report">
            <Suspense fallback={<PageLoading />}>
              <ReportPage route={route} />
            </Suspense>
          </PageBoundary>
        ) : (
          <PageBoundary page="shell">
            <Shell onSignIn={exitReadOnlyView} />
          </PageBoundary>
        )
      ) : (
        <PageBoundary page="login">
          <Suspense fallback={<PageLoading />}>
            <Login error={linkError} onDone={() => setAuthed(true)} />
          </Suspense>
        </PageBoundary>
      )}
      <Toasts lift={PhoneToasts} />
    </>
  );
}

// A machine's sessions as a `/s/…` or `/t/…` page looks them up: the complete rows, then the summaries not among them.
function pageRows(s: State, mid: string): Session[] {
  const complete = s.sessions[mid] ?? [];
  const details = new Set(complete.map((row) => row.session_id));
  return [...complete, ...s.sessionSummaries.filter((row) => row.machine_id === mid && !details.has(row.session_id))];
}

/** The browser tab's name for an Agent's page: the session's title as the page's header has it (sessionTitle), so
 *  several open tabs, the history and bookmarks tell them apart; "" until its row is in. */
function paneTitle(s: State, mid: string, sid: string): string {
  const row = (s.sessions[mid] ?? []).find((r) => r.session_id === sid) ?? s.sessionSummaries.find((r) => r.machine_id === mid && r.session_id === sid);
  return row ? sessionTitle(row) : "";
}

/** What a `/s/…` or `/t/…` page opens, settled from its machine's rows. Only plain values: a push for another session on
 *  the machine leaves it equal (useStore's shallow compare), so the shell and everything it draws are left alone. */
interface PageTarget {
  /** How a `/s/…` link's id settled (lib/session-link.ts); undefined on a `/t/…` page. */
  link?: SessionLink["kind"];
  /** Where the link really goes, replacing it in place (Back doesn't come here again); "" when it stays. */
  to: string;
  /** The page's machine: a tab's panes are all on it. */
  mid: string;
  /** The conversation shown; undefined while there is none to show. */
  sid?: string;
  /** The link is a child session's (#5120): the session it folds under, whose chat `to` opens at its card. */
  parent?: string;
  /** The link is a lead's worker's (#5180): the worker, which the lead's page (`to`, `parent` the lead) shows in its Team panel. */
  worker?: string;
  /** The link is a side session's, or a row's that belongs to one (#7944): the side, which its parent's page (`to`,
   *  `parent`) shows in its Side sessions panel; `child`, the row of the side's own that the link named. */
  side?: string;
  child?: string;
  /** The link is a subagent's (`<parent>@<agent>` or folded child session): opens the parent page + subagent detail panel. */
  subagent?: { mid: string; sid: string };
}

/** A side session's link (#7944), or a link to a row of a side's own (`folded_side`): the parent's page, its Side
 *  sessions panel on the side; undefined when `row` is neither. */
function sideTarget(rows: Session[], mid: string, row: Session | undefined, view: boolean): PageTarget | undefined {
  if (!row) return undefined;
  const side = isSide(row) ? row.session_id : sideFoldOn() && row.folded_side ? row.folded_side : undefined;
  const parent = side ? row.folded_under : undefined;
  if (!side || !parent || parent === row.session_id) return undefined;
  const parentRow = rows.find((r) => r.session_id === parent);
  const to = routePath(withWorkView(parentRow ? paneRoute(parentRow) : { name: "session", mid, sid: parent }, view));
  return { link: undefined, to, mid, sid: undefined, parent, side, child: side === row.session_id ? undefined : row.session_id };
}

/** A worker's link (#5180): the lead's page, its Team panel on the worker; undefined when `row` is not a worker. */
function workerTarget(rows: Session[], mid: string, row: Session | undefined, view: boolean): PageTarget | undefined {
  const lead = row && isWorker(row) && row.folded_under && row.folded_under !== row.session_id ? row.folded_under : undefined;
  if (!lead || !row) return undefined;
  const leadRow = rows.find((r) => r.session_id === lead);
  const to = routePath(withWorkView(leadRow ? paneRoute(leadRow) : { name: "session", mid, sid: lead }, view));
  return { link: undefined, to, mid, sid: undefined, parent: lead, worker: row.session_id };
}

function pageTarget(s: State, route: Route): PageTarget | undefined {
  if (route.name === "tab") {
    // the pane a tab opens on: the asked-for one, its session, or the tab's most urgent (lib/herdr-tree.ts); a worker's
    // is its lead's page, the worker in its Team panel (#5180)
    const rows = pageRows(s, route.mid);
    const at = resolveTab(rows, route);
    // a link naming a worker: the lead's chat at once (the tab is the lead's too), its panel on the worker
    const named = at && route.sid === at.session_id ? workerTarget(rows, route.mid, at, inWorkView(route)) : undefined;
    if (named) return { ...named, sid: named.parent };
    // a tab opened without a pane whose most urgent one is a worker: its lead, the panel left as the lead's page has it
    const lead = at && isWorker(at) && !named ? rows.find((r) => r.session_id === at.folded_under) : undefined;
    const pane = tabPagePane(lead ?? at, route, s.loaded);
    return { link: undefined, to: "", mid: route.mid, sid: pane?.sid };
  }
  if (route.name !== "session") return undefined;
  // A page's link: the address, and the machine whose rows it opens.
  const go = (to: string, mid = route.mid, sid?: string): PageTarget => ({ link: undefined, to, mid, sid });
  // A compact card, explicit standalone page ("Open as page"), or message link opens this conversation directly.
  const exact = (): PageTarget => ({ link: "exact", to: "", mid: route.mid, sid: route.sid });
  // An outbox refusal names the pane to open, even when its chat normally redirects to Assistant or a parent.
  if (route.standalone && route.view === "term") return exact();
  // Deep link to an embedded subagent (`<parent>@<agent>`): open its parent session + subagent detail panel (#14323).
  const sub = splitSubagentLink(route.sid);
  if (sub) {
    const parentRow = pageRows(s, route.mid).find((r) => r.session_id === sub.parent);
    // A stored Health parent whose module is off opens its read-only archive even for a message or standalone link:
    // the subagent panel has no writer to embed there.
    if (parentRow?.assistant && parentRow.space && healthReadOnly(parentRow.space)) return go(routePath(spacePage(parentRow.space, sub.parent, route.at)));
    // Cold start with the module off: wait for the parent row rather than mount the writer chat on a full-UUID link.
    if (!parentRow && !s.loaded && healthModuleOff(true)) return go("");
    if (route.at || route.standalone) return exact();
    const dest = parentRow?.assistant
      ? conversationRoute(route.mid, sub.parent, s.sessions, s.assistant, parentRow)
      : { ...route, sid: sub.parent };
    return { ...go(routePath(dest)), parent: sub.parent, subagent: { mid: route.mid, sid: route.sid } };
  }
  const rows = pageRows(s, route.mid);
  const row = rows.find((r) => r.session_id === route.sid);
  // Cold start with the Health module off: a full-UUID link settles "exact" below and would mount the writer chat
  // before the row that proves it a stored Health conversation arrives. Wait for the rows first (#13403).
  if (!row && !s.loaded && healthModuleOff(true)) return go("");
  // a Persona conversation's side chat (lib/side-chat.ts): the conversation it was asked from, the side in its Side
  // sessions panel (landed at a message link's message), as an Agent's side session opens (sideTarget)
  const asideParent = row && isAside(row) && !route.standalone ? row.folded_under || row.origin_ref : undefined;
  if (row && asideParent && asideParent !== row.session_id) {
    const parentRow = rows.find((r) => r.session_id === asideParent);
    return { ...go(routePath(conversationRoute(route.mid, asideParent, s.sessions, s.assistant, parentRow))), sid: undefined, parent: asideParent, side: row.session_id };
  }
  // a Persona conversation's `/s/…` link (a push, a copied address): its own page, which draws its plan cards, questions
  // and tasks; the agent chat here shows none of them. A stored Health conversation whose module is off keeps this
  // move for a message link too: the read-only archive opens at that message, never the writer chat.
  if (row?.assistant && (!route.at || (row.space && healthReadOnly(row.space)))) return go(routePath(route.at && row.space ? spacePage(row.space, route.sid, route.at) : conversationRoute(route.mid, route.sid, s.sessions, s.assistant, row)));
  // a lead's worker's (#5180): the lead's page, the worker in its Team panel
  const worker = workerTarget(rows, route.mid, row, inWorkView(route));
  if (worker && !route.standalone) return worker;
  // a side session's (#7944): its parent's page, the side in its Side sessions panel
  const side = sideTarget(rows, route.mid, row, inWorkView(route));
  if (side && !route.standalone) return route.at && side.child ? exact() : side;
  // a child session's (#5120, #14323): open its parent's page + subagent detail panel unless opened standalone
  const parent = row ? foldsUnder(row) : undefined;
  const parentMid = row ? foldsUnderMachine(row) : route.mid;
  if (parent && !(parentMid === route.mid && parent === route.sid)) {
    const parentRow = pageRows(s, parentMid).find((r) => r.session_id === parent);
    // A Health parent whose module is off keeps the read-only archive even through a folded child's message link.
    if (parentRow?.assistant && parentRow.space && healthReadOnly(parentRow.space)) return go(routePath(spacePage(parentRow.space, parent, route.at)), parentMid);
    if (!parentRow && !s.loaded && healthModuleOff(true)) return go("");
    if (route.at || route.standalone) return exact();
    const dest = parentRow?.assistant
      ? conversationRoute(parentMid, parent, s.sessions, s.assistant, parentRow)
      : withWorkView({ name: "session", mid: parentMid, sid: parent }, inWorkView(route));
    return { ...go(routePath(dest), parentMid), parent, subagent: { mid: route.mid, sid: route.sid } };
  }
  // an earlier session of a conversation that moved between Claude Code and Codex (#5054): the conversation's own row,
  // whose chat reads that session's stretch in its place
  const home = engineSwitchHome(rows, route.sid);
  if (home) return route.at ? exact() : go(routePath(withWorkView({ name: "session", mid: route.mid, sid: home.session_id }, inWorkView(route))));
  // an old `/s/…` link of a pane in a tab becomes that tab's `/t/…`
  const tab = tabOfSessionLink(rows, route);
  // a `/s/…` link with only the front of an id (the 8-character ones shown everywhere, #2464): the whole id's link;
  // several sessions starting with it are listed to pick from (SessionChoices)
  const link = resolveSessionLink(rows, route.mid, route.sid, s.loaded);
  const resolved = tab ?? (link.kind === "prefix" ? sessionLinkRoute(rows, link.session, route.view) : undefined);
  const landing = resolved && (resolved.name === "session" || resolved.name === "tab") && route.at ? { ...resolved, at: route.at } : resolved;
  const to = landing ? routePath(withWorkView(landing, inWorkView(route))) : "";
  const shown = link.kind === "exact" || link.kind === "unlisted";
  return { link: link.kind, to, mid: route.mid, sid: shown ? route.sid : undefined };
}

function Shell({ onSignIn }: { onSignIn: () => void }) {
  // a module switched on or off, or the hub's features changing what it serves, routes the address again
  useModuleStates();
  const route = useRoute();
  // an error report's breadcrumb: the kind of page only (its name), never the ids or the query in its address
  useEffect(() => navigationCrumb(route.name), [route.name]);
  const conn = useStore((s) => s.conn);
  const readOnlySession = useStore((s) => s.readOnlySession);
  const readOnlyExpiresAt = useStore((s) => s.readOnlyExpiresAt);
  // this hub goes on the list of hubs to switch between, under the name it gives itself
  const hubName = useStore((s) => s.hubName);
  useEffect(() => void rememberHub(here(), hubName), [hubName]);
  // the conversation on the page: a session's (`/s/…`), or the pane a tab (`/t/…`) opens on
  const target = useStore((s) => pageTarget(s, route));
  const loaded = useStore((s) => s.loaded);
  const tabLinkPath = target?.to ?? "";
  const linkAt = route.name === "session" || route.name === "tab" ? route.at : undefined;
  const linkParent = target?.parent;
  const linkWorker = target?.worker;
  const linkSide = target?.side;
  const linkChild = target?.child;
  const linkSubagentMid = target?.subagent?.mid;
  const linkSubagentSid = target?.subagent?.sid;
  const targetMid = target?.mid ?? "";
  useEffect(() => {
    if (!tabLinkPath) return;
    if (linkWorker && linkParent) askTeamWorker(targetMid, linkParent, linkWorker, linkAt);
    else if (linkSide && linkParent) {
      askSide(targetMid, linkParent, linkSide, linkAt);
      // a row of the side's own (its Codex child): the side's chat opens at its card
      if (linkChild) followChildSession(targetMid, linkChild, linkSide);
    } else if (linkSubagentMid && linkSubagentSid && linkParent) {
      askSubagentPanel(targetMid, linkParent, { mid: linkSubagentMid, sid: linkSubagentSid, from: "link" });
    }
    navigate(tabLinkPath, true);
  }, [tabLinkPath, linkAt, linkParent, linkWorker, linkSide, linkChild, linkSubagentMid, linkSubagentSid, targetMid]);
  // a tab not among the page's rows (a paged hub lists only active and pinned ones): asked of the hub before it is gone
  const tabRoute = route.name === "tab" ? route : undefined;
  const lookup = useTabLookup(tabRoute, !!tabRoute && loaded && !target?.sid);
  const found = lookup.state === "found" ? { mid: lookup.mid, sid: lookup.sid } : undefined;
  const pane = target?.sid ? { mid: target.mid, sid: target.sid } : found;
  const launch = useStore((s) => (pane ? s.launches[pane.sid] : undefined));
  const starting = useStore((s) => (pane ? (s.sessions[pane.mid] ?? []).find((session) => session.session_id === pane.sid)?.starting : undefined));
  const agentTitle = useStore((s) => (pane ? paneTitle(s, pane.mid, pane.sid) : ""));
  const shell = useRef<HTMLDivElement>(null);
  useKeyboardFrame(shell);
  // a tab opened without a pane settles on the one it picked: another pane needing you later does not swap the page
  const picked = route.name === "tab" && !route.sid ? pane?.sid : undefined;
  useEffect(() => {
    if (picked && route.name === "tab") navigate({ ...route, sid: picked }, true);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [picked]);
  const palette = usePalette();
  const layout = useLayout();
  const [newAgent, setNewAgent] = useState(false);
  const [preset, setPreset] = useState<NewAgentPreset | null>(null);
  useEffect(() => preloadPages(), []);
  useEffect(() => preloadCloseout(), []);
  useEffect(() => onOpenNewAgent((p) => {
    setPreset(p);
    setNewAgent(true);
  }), []);
  const openNewAgent = useCallback(() => setNewAgent(true), []);
  useEffect(() => {
    if (newAgent) void StartingAgent.preload().catch(() => {});
  }, [newAgent]);
  const closeNewAgent = useCallback(() => {
    setNewAgent(false);
    setPreset(null);
  }, []);
  const paletteOpened = useOpened(palette.open);
  const newAgentOpened = useOpened(newAgent);

  // ── the sidebar: a column on a wide screen, a drawer over the page on a narrow one (#1996) ──
  const narrow = useMedia(NARROW);
  const phoneNav = usePhoneNavMode();
  // the toasts' placement, in before the first toast in practice
  useEffect(() => {
    if (narrow) void ToastLift.preload().catch(() => {});
  }, [narrow]);
  const [drawer, setDrawer] = useState(false);
  const toggle = useCallback(() => setDrawer((d) => !d), []);
  const close = useCallback(() => setDrawer(false), []);
  // The scrim leaves the page once it has faded out (#2102): kept there at opacity 0, iOS took its colour (the page's
  // under 20% black) for the status bar strip of the installed app.
  const scrimShown = useLingers(drawer, SCRIM_FADE);
  const drawerBox = useRef<HTMLDivElement>(null);
  const sidebarId = useId();
  const scrim = useRef<HTMLDivElement>(null);
  const mainBox = useRef<HTMLElement | null>(null);
  const [mainEl, setMainEl] = useState<HTMLElement | null>(null);
  const setMainRef = useCallback((el: HTMLElement | null) => {
    mainBox.current = el;
    setMainEl(el);
  }, []);
  const a11y = drawerA11y(narrow, drawer);
  // folded to its icons on a wide screen (⌘⌥B, kept in this browser); a narrow screen keeps the full drawer
  const rail = !narrow && sidebarRail(layout);
  const [peek, setPeek] = useState(false);
  if (peek && !rail) setPeek(false);
  // folded away by a press or Esc while the pointer is on the rail: it unfolds again only once the pointer has left it
  const peekMuted = useRef(false);
  const onPeek = useCallback((on: boolean) => {
    if (!on) peekMuted.current = false;
    else if (!peekMuted.current) setPeek(true);
  }, []);
  const macChrome = useMacChromeMode();
  const macWindowed = macChrome === "windowed" && !narrow;
  const sidebarMode: SidebarMode = rail ? "rail" : sidebarShown(layout) ? "expanded" : "hidden";
  const macBay = macWindowed ? sidebarMode : undefined;
  const fullLayerRef = useRef<HTMLDivElement>(null);
  const railLayerRef = useRef<HTMLDivElement>(null);
  const contourDriverRef = useRef<MacContourDriver>(null);
  const { animating: sidebarAnimating, leaving: leavingSidebar } = useSidebarTransition({
    shellRef: shell,
    columnRef: drawerBox,
    mainEl,
    fullLayerRef,
    railLayerRef,
    contourDriverRef,
    mode: sidebarMode,
    narrow,
    macWindowed,
  });
  useEffect(() => {
    if (!narrow) setDrawer(false);
  }, [narrow]);
  // One-click "locate current conversation in sidebar" opens the collapsed rail, exits maximize, or opens the drawer.
  useEffect(() => onSidebarLocate(() => {
    if (narrow) {
      setDrawer(true);
    } else {
      setPeek(false);
      revealSidebar();
    }
  }), [narrow]);
  // dragged out and back with a finger anywhere on the page or the drawer (not on a full-screen side panel)
  useDrawerDrag({
    root: shell,
    drawer: drawerBox,
    scrim,
    open: drawer,
    setOpen: setDrawer,
    enabled: narrow,
    scope: (t) => [mainBox, drawerBox, scrim].some((r) => r.current?.contains(t)),
  });
  // Back closes it first
  useCloseOnBack(drawer, close, narrow);
  // Its Search hands over to the palette: closed in the same commit, the drawer's history entry becomes the palette's
  // (lib/back-close.ts), so one Back closes the palette, and a pick's page replaces it with no copy of this page left under.
  // (A wide screen has no drawer open to close.)
  const searchFromSidebar = useCallback(() => {
    close();
    openPalette("jump");
  }, [close]);
  // Esc closes it (a menu or a dialog over it closes first); Tab stays in it, like a dialog's
  useEffect(() => {
    if (!a11y.modal) return;
    const key = (e: KeyboardEvent) => {
      if (document.querySelector("[role=menu]") || document.querySelectorAll("[role=dialog]").length > 1) return;
      if (e.key === "Tab" && drawerBox.current) {
        const list = focusables(drawerBox.current);
        const to = trapTabIn(drawerBox.current, list, e.shiftKey);
        if (to === null) return;
        e.preventDefault();
        list[to]?.focus();
        return;
      }
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      close();
    };
    addEventListener("keydown", key, true);
    return () => removeEventListener("keydown", key, true);
  }, [a11y.modal, close]);
  // open, focus moves into it; shut, back to what opened it
  const opener = useRef<HTMLElement | null>(null);
  useEffect(() => {
    const box = drawerBox.current;
    if (!box || !narrow) return;
    if (drawer) {
      opener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
      focusables(box)[0]?.focus({ preventScroll: true });
      return;
    }
    const back = focusBack(opener.current, document.activeElement, box.contains(document.activeElement), document.body);
    opener.current = null;
    back?.focus({ preventScroll: true });
  }, [drawer, narrow]);

  // the keyboard shortcuts (⌘K and the rest, lib/shortcuts.ts): what they do here, and the listener that runs them
  const workPane = useRef<{ mid: string; sid: string } | undefined>(undefined);
  const reportWorkPane = useCallback((available?: { mid: string; sid: string }) => { workPane.current = available; }, []);
  const workPaneAvailable = (at: { mid: string; sid: string }) => workPane.current?.mid === at.mid && workPane.current?.sid === at.sid;
  const offline = useHubUnreachable();
  const personaMain = useStore((s) => s.assistant?.main ?? "");
  const locateTarget = offline ? null
    : route.name === "persona" ? sidebarLocateTarget({ mid: route.mid ?? "", sid: route.sid ?? "", assistant: true, mainId: personaMain })
    : pane ? sidebarLocateTarget(pane) : null;
  useShortcuts({ route, pane, narrow, toggleDrawer: toggle, closeDrawer: close, workPaneAvailable, locateTarget });
  const locateFromMenu = useEffectEvent(() => {
    if (locateTarget) locateInSidebar(locateTarget);
  });
  useEffect(() => window.personaDesktop?.onLocateInSidebar?.(() => locateFromMenu()), []);

  // Mod+Shift+M opens or exits Split Stage without colliding with reserved browser shortcuts.
  useEffect(() => {
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || e.altKey || !e.shiftKey) return;
      if (!(e.metaKey || e.ctrlKey) || e.key.toLowerCase() !== "m") return;
      if (document.querySelector('[role="dialog"][aria-modal="true"], [data-shortcut-layer]')) return;
      e.preventDefault();
      if (route.name === "split") {
        navigate({ name: "home" });
      } else if (pane) {
        void import("./lib/split-stage")
          .then((m) => {
            m.openSessionInSplitStage({ mid: pane.mid, sid: pane.sid });
            navigate({ name: "split" });
          })
          .catch(() => {
            navigate({ name: "split" });
          });
      } else {
        navigate({ name: "split" });
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [pane, route.name]);

  useEffect(() => setDrawer(false), [route.name, pane ? pane.sid : route.name === "persona" ? route.sid : route.name === "agents" ? route.id : ""]);
  // a session's files / Git belong to that conversation: moving to another page closes them (a link and a task stay),
  // and coming back to it opens them again where they were (#5150, lib/panel-memory.ts); a Persona chat's panel too
  // (#6199)
  const chat = route.name === "persona" ? (route.sid ?? "") : undefined;
  // the conversation on the page goes first among the recently opened ones, ⌘K's first group (#2191): an Agent's, or a
  // Persona conversation (the main one when the page names none); any other page shows none
  const personaShown = route.name === "persona" ? (route.sid || personaMain) : "";
  const shownChat = pane ? agentChatKey(pane.mid, pane.sid) : personaShown ? personaChatKey(personaShown) : "";
  useEffect(() => noteChatShown(shownChat), [shownChat]);
  const at = pane ? `${pane.mid}/${pane.sid}` : chat !== undefined ? `persona/${chat}` : route.name;
  useSessionPanels(at, pane, chat);

  const trackTitle = useTrackTitle(route.name === "track" ? route.slug : "");
  // a computer's home space is My terminals in the tab title too, never the node's label for it
  const homeSpace = useStore((s) => route.name === "space" && (s.sessions[route.mid] ?? []).some((x) => x.space_name === route.space && homeSession(x)));
  // the computer a page is about names it in the tab title (#34991)
  const titleMid = route.name === "machine" || route.name === "space" ? route.mid : "";
  const titleMachine = useStore((s) => (titleMid ? (s.machines.find((m) => m.id === titleMid)?.name ?? "") : ""));
  const extensionPicked = useChosenManager();
  const extensionSwitchRef = useRef(extensionPicked);
  const switchedExtension = route.name === "extension" && !moduleExtensionAt(route.extension) && extensionSwitchRef.current !== extensionPicked;
  useEffect(() => {
    extensionSwitchRef.current = extensionPicked;
    if (!switchedExtension) return;
    const next = stripExtensionState();
    if (next !== null) navigate(next, true);
  }, [extensionPicked, switchedExtension]);
  const extensionTitle = useExtensionPlace(route.name === "extension" ? route.extension : "", route.name === "extension" ? route.ui : "", extensionPicked ?? undefined)?.title;
  const title =
    inWorkView(route) || route.name === "terminal" ? t("work-entry.title") : route.name === "shell" ? t("sidebar.nav_shell") : pane ? agentTitle || "Agent" : route.name === "persona" ? "Persona" : route.name === "persona-new" ? t("app.title_new_chat") : route.name === "history" ? t("app.title_history") : route.name === "module" ? moduleTitle(route) ?? t("app.title_home") : route.name === "track" ? trackTitle || t("app.title_space") : route.name === "track-new" ? t("app.title_new_space") : route.name === "profile" ? t("app.title_profile") : route.name === "inbox" ? t("app.title_inbox") : route.name === "messages" ? t("app.title_messages") : route.name === "starred" ? t("starred.title") : route.name === "published" ? t("sidebar.nav_published")
      : route.name === "request" ? t("app.title_request") : route.name === "routines" ? t("app.title_routines") : route.name === "kb" ? t("app.title_kb") : route.name === "workspace-board" ? t("app.title_workspace_board") : route.name === "todos" ? t("app.title_todos") : route.name === "tasks" ? t("sidebar.nav_tasks") : route.name === "machines" ? t("app.title_machines") : route.name === "machine" ? titleMachine || t("app.title_machines") : route.name === "space" ? onMachineTitle(homeSpace ? t("lib-terminals.my_terminals") : route.space, titleMachine) : route.name === "settings" || route.name === "lark-oauth" ? t("app.title_settings") : route.name === "authorize-browser" ? t("app.title_authorize_browser")
      : route.name === "agents" ? t("app.title_agents") : route.name === "agent-list" ? "Agents" : route.name === "agent-archives" ? t("app.title_agent_archives") : route.name === "compare" ? t("app.title_compare_runs") : route.name === "split" ? t("app.title_split") : route.name === "extension" ? extensionTitle || t("app.title_extension") : route.name === "ext-terminal" ? route.target : route.name === "subscriptions" ? t("app.title_subscriptions") : route.name === "review-center" ? t("app.title_reviews") : route.name === "not-found" ? t("app.title_not_found") : t("app.title_home");

  // never reached the hub: say so with a way to try again, instead of pages loading forever (kept through a retry); the
  // Agents list reads the same flag, so the two always agree
  // Publish the route before the sidebar's passive effects start their reads.
  useLayoutEffect(() => {
    if (offline) openFirstScreenGate();
    else {
      // Selecting Inbox needs its full list even while the page's code is loading.
      if (route.name === "inbox") needInboxPage();
      openFirstScreenGateForRoute(route);
    }
  }, [offline, route]);
  let main: React.ReactNode;
  if (offline) main = <Offline onToggleSidebar={toggle} trying={conn === "connecting"} />;
  else switch (route.name) {
    case "request":
      main = <RequestPage id={route.id} onToggleSidebar={toggle} />;
      break;
    case "session":
    case "tab": {
      const detail = (terminalAvailable?: boolean) =>
        route.name === "session" && target?.link === "ambiguous" ? <SessionChoices mid={route.mid} sid={route.sid} onToggleSidebar={toggle} />
          : !pane ? (loaded && route.name === "tab" && lookup.state === "missing" ? <TabGone onToggleSidebar={toggle} /> : <Loading />)
          : launch ? <StartingAgent launch={launch} onToggleSidebar={toggle} />
          : <ChatView key={`${pane.mid}/${pane.sid}`} mid={pane.mid} sid={pane.sid} starting={starting} onToggleSidebar={terminalAvailable === undefined ? toggle : undefined} inPage terminalAvailable={terminalAvailable} landAt={route.at} />;
      main = inWorkView(route)
        ? <TerminalPage onToggleSidebar={toggle} onNewAgent={openNewAgent} detail={{ selected: pane, render: detail }} onWorkPane={reportWorkPane} />
        : detail();
      break;
    }
    case "persona":
      main = <PersonaAssistant sid={route.sid} routed={route.mid || route.manager ? { mid: route.mid, manager: route.manager } : undefined} at={route.at} onToggleSidebar={toggle} />;
      break;
    case "persona-new":
      main = <PersonaAssistant fresh onToggleSidebar={toggle} />;
      break;
    case "history":
      main = <History origin={route.origin} onToggleSidebar={toggle} />;
      break;
    case "module":
      main = (
        <PersonalTodosGate route={route} onToggleSidebar={toggle}>
          <ModulePage key={route.module} route={route} onToggleSidebar={toggle} />
        </PersonalTodosGate>
      );
      break;
    case "track": {
      // Health's existing data stays in the default panel without its module (including a core-only build), rather
      // than depending on the optional Space Conversations extension or opening an editable new-conversation home.
      const archive = healthReadOnly(route.slug);
      main = route.sid || route.fresh || archive ? <Space key={`${route.slug}/${route.sid ?? "home"}`} slug={route.slug} sid={route.sid} fresh={route.fresh || archive} at={route.at} onToggleSidebar={toggle} /> : <SpaceExtensionEntry slug={route.slug} />;
      break;
    }
    case "track-new":
      main = <SpaceExtensionEntry fresh />;
      break;
    case "profile":
      main = <Profile onToggleSidebar={toggle} />;
      break;
    case "inbox":
      main = <Inbox id={route.id} manager={route.manager} view={route.view} focus={route.focus} onToggleSidebar={toggle} />;
      break;
    case "messages":
      main = <MessagesPage path={route.path} onToggleSidebar={toggle} />;
      break;
    case "starred":
      main = <StarredMessages onToggleSidebar={toggle} />;
      break;
    case "published":
      main = <PublishedPages initialDraftId={route.draft} onToggleSidebar={toggle} />;
      break;
    case "review-center":
      main = <ReviewsPage selectedId={route.id} onToggleSidebar={toggle} />;
      break;
    case "routines":
      main = <Routines onToggleSidebar={toggle} />;
      break;
    case "kb":
      main = <Knowledge kind={route.kind} id={route.id} onToggleSidebar={toggle} />;
      break;
    case "workspace-board":
      main = <WorkspaceBoard onToggleSidebar={toggle} />;
      break;
    case "todos":
      main = <TodosSplitGate route={route} onToggleSidebar={toggle} />;
      break;
    case "tasks":
      main = route.conversation || route.direction
        ? <ScopedTasksPage route={route} onToggleSidebar={toggle} />
        : <TasksBasicPage selectedId={route.id} manager={route.manager} onToggleSidebar={toggle} />;
      break;
    case "agents":
      main = <AgentsView key={route.id ?? ""} id={route.id} onToggleSidebar={toggle} />;
      break;
    case "agent-list":
      main = <AgentsPage route={route} onToggleSidebar={toggle} onNewAgent={openNewAgent} workspaceActions={workspaceActions} />;
      break;
    case "agent-archives":
      main = <AgentArchives onToggleSidebar={toggle} />;
      break;
    case "compare":
      main = <CompareRuns id={route.id} onToggleSidebar={toggle} />;
      break;
    case "split":
      main = <SplitStage onToggleSidebar={toggle} />;
      break;
    case "machine":
    case "machines":
      main = <Machines onToggleSidebar={toggle} />;
      break;
    case "terminal":
      main = <TerminalPage route={route} onToggleSidebar={toggle} onNewAgent={openNewAgent} />;
      break;
    case "shell":
      main = <ShellPage route={route} onToggleSidebar={toggle} />;
      break;
    case "space":
      main = <SpacePage key={`${route.mid}/${route.workspace ?? route.space}`} workspaceId={route.workspace} mid={route.mid} space={route.space} onToggleSidebar={toggle} />;
      break;
    case "settings":
      main = <Settings onToggleSidebar={toggle} />;
      break;
    case "subscriptions":
      main = <SubscriptionsPage onToggleSidebar={toggle} />;
      break;
    case "lark-oauth":
      main = <LarkOAuthReturn onToggleSidebar={toggle} />;
      break;
    case "authorize-browser":
      main = <AuthorizeBrowser requestId={route.request ?? ""} onToggleSidebar={toggle} />;
      break;
    case "extension":
      // a reserved extension-page id a feature module draws (the health module's water and protein pages, #13176)
      main = moduleExtensionAt(route.extension)
        ? <ModuleExtensionPage key={`${route.extension}/${route.ui}${location.search}`} extension={route.extension} ui={route.ui} onToggleSidebar={toggle} />
        : <ExtensionNavPage key={`${extensionPicked ?? ""}/${route.extension}/${route.ui}`} extension={route.extension} ui={route.ui} state={switchedExtension ? "" : (route.state ?? "")} onToggleSidebar={toggle} />;
      break;
    case "ext-terminal":
      main = <ExtensionTerminalView key={`${route.extension}/${route.target}`} extension={route.extension} target={route.target} />;
      break;
    case "not-found":
      main = (
        <PersonalTodosGate route={route} onToggleSidebar={toggle}>
          <NotFound onToggleSidebar={toggle} />
        </PersonalTodosGate>
      );
      break;
    default:
      main = <Home onToggleSidebar={toggle} />;
  }

  return (
    // #root is 100dvh (index.html); with a soft keyboard up (iOS) the shell is only the part above it (lib/viewport.ts)
    <div
      ref={shell}
      data-app-shell
      data-sidebar-hidden={!sidebarShown(layout) || undefined}
      data-mac-chrome={macChrome}
      data-mac-bay={macBay}
      className="flex h-full overflow-hidden bg-page"
    >
      {/* wide: a fixed column; narrow: a drawer over the page, clear of a landscape notch and the home indicator */}
      <div
        ref={drawerBox}
        id={sidebarId}
        data-sidebar-column
        // the pointer's approach loads the fold's motion (lib/sidebar-transition.ts), before any press of its button
        onPointerEnter={preloadSidebarMotion}
        onFocus={preloadSidebarMotion}
        role={a11y.modal ? "dialog" : undefined}
        aria-modal={a11y.modal || undefined}
        aria-label={a11y.modal ? SIDEBAR_LABEL : undefined}
        inert={a11y.inert || undefined}
        className={cx(
          "fixed inset-y-0 left-0 z-30 w-[284px] border-r border-line transition-transform duration-300 max-lg:w-[calc(284px+env(safe-area-inset-left))] max-lg:bg-canvas max-lg:pb-[env(safe-area-inset-bottom)] max-lg:pl-[env(safe-area-inset-left)] lg:relative lg:z-auto lg:translate-x-0 lg:shadow-none",
          drawer ? "translate-x-0 shadow-overlay" : "-translate-x-full",
          // ⌘⌥B folds it to the rail, ⌘⇧↵ hides it, on a wide screen; unfolded, its right edge drags (SidebarResize)
          rail ? "lg:w-14" : "lg:w-[var(--sidebar-w,284px)]",
          !sidebarShown(layout) && !sidebarAnimating && "lg:hidden",
        )}
        style={{ transitionTimingFunction: EASE }}
      >
        {(narrow || sidebarMode === "expanded" || leavingSidebar === "expanded") && (
          <div
            key="full"
            ref={fullLayerRef}
            inert={leavingSidebar === "expanded" || undefined}
            aria-hidden={leavingSidebar === "expanded" || undefined}
            className={cx(
              "h-full",
              leavingSidebar === "expanded"
                ? "pointer-events-none absolute inset-y-0 left-0 overflow-hidden"
                : sidebarAnimating
                  ? "overflow-hidden"
                  : "w-full",
            )}
            style={leavingSidebar === "expanded" || (sidebarAnimating && sidebarMode === "expanded") ? { width: "var(--sidebar-w, 284px)" } : undefined}
          >
            <Sidebar active={narrow ? drawer : sidebarMode === "expanded" || leavingSidebar === "expanded"} opening={sidebarMode === "expanded" && sidebarAnimating} route={route} onSearch={searchFromSidebar} onNewAgent={openNewAgent} onNavigate={close} workspaceActions={workspaceActions} hideCollapse={macWindowed} />
          </div>
        )}
        {!narrow && (sidebarMode === "rail" || leavingSidebar === "rail") && (
          <div
            key="rail"
            ref={railLayerRef}
            inert={leavingSidebar === "rail" || undefined}
            aria-hidden={leavingSidebar === "rail" || undefined}
            className={cx(
              "h-full",
              leavingSidebar === "rail"
                ? "pointer-events-none absolute inset-y-0 left-0 w-14 overflow-hidden"
                : sidebarAnimating
                  ? "w-14 overflow-hidden"
                  : "w-full",
            )}
          >
            <SidebarRail route={route} onSearch={() => openPalette("jump")} onNewAgent={openNewAgent} hideCollapse={macWindowed} onPeek={onPeek} />
          </div>
        )}
        {rail && peek && !sidebarAnimating && (
          <Suspense fallback={null}>
            <SidebarPeek onClose={(muted) => { peekMuted.current = muted; setPeek(false); }}>
              <Sidebar route={route} onSearch={searchFromSidebar} onNewAgent={openNewAgent} workspaceActions={workspaceActions} hideCollapse={macWindowed} />
            </SidebarPeek>
          </Suspense>
        )}
        {!narrow && !rail && sidebarShown(layout) && <SidebarResize column={sidebarId} />}
      </div>
      {/* the scrim fades out as well as in; a drag sets its opacity as it goes (lib/drawer.ts) */}
      <div
        ref={scrim}
        aria-hidden
        className={cx("fixed inset-0 z-20 bg-black/20 transition-opacity duration-200 lg:hidden", drawer ? "opacity-100 starting:opacity-0" : "pointer-events-none opacity-0", !scrimShown && "hidden")}
        onClick={close}
      />
      <main ref={setMainRef} inert={a11y.modal || undefined} className="@container relative flex min-w-0 flex-1 flex-col">
        {macChrome !== undefined && <MacMainContour mainEl={mainEl} bay={macBay} animating={macWindowed && sidebarAnimating} contourRef={contourDriverRef} />}
        {/* dropped after loading: which phase, and a click explains with "Retry now" (views/ConnectionPill.tsx). A strip
            over the page that pushes it down while it shows, never a layer over its header, its fields or its title
            (web usability audit item 87); its details open over the page. */}
        {readOnlySession && (
          <div
            role="status"
            data-readonly-view-banner
            className="flex shrink-0 items-center justify-between gap-2 border-b border-line bg-inset px-3 py-1.5 text-xs text-ink-2"
          >
            <span className="min-w-0 truncate">
              {readOnlyExpiresAt
                ? t("app.readonly_view_until", { time: formatDate(readOnlyExpiresAt, { hour: "2-digit", minute: "2-digit" }) })
                : t("app.readonly_view")}
            </span>
            <Button tone="secondary" size="sm" onClick={onSignIn} className="shrink-0">
              {t("app.readonly_sign_in")}
            </Button>
          </div>
        )}
        {/* a narrow screen has no sidebar on screen: what a module keeps live away from its page is a strip over it (#20622) */}
        {narrow && <ShellLive place="top" />}
        <Collapse open={conn !== "online" && loaded && !offline} lazy unclipped className="shrink-0">
          <div className="flex justify-center px-4 pt-2 pb-1">
            <ConnectionPill />
          </div>
        </Collapse>
        <div className="relative min-h-0 flex-1">
          <PageBoundary page={href(route)}><Suspense fallback={<PageLoading />}><PerAssistant route={route}>{main}</PerAssistant></Suspense></PageBoundary>
          {!narrow && route.name === "session" && <SingleChatSplitDropDock mid={route.mid} sid={route.sid} />}
        </div>
        {/* Settings › Advanced › Appearance › Phone navigation: Tab bar puts the four main places along the bottom (#16761) */}
        {narrow && phoneNav === "tabs" && <Suspense fallback={null}><PhoneTabBar route={route} /></Suspense>}
      </main>
      {macBay && <MacBayTools bay={macBay} onSearch={() => openPalette("jump")} />}
      {/* Shell owns the global mounts in DOM order. Anchored overlays stay with their triggers. */}
      <SidebarRowHoverHost />
      <SidePanelHost />
      {/* an urgent call ringing this page (#20818): nothing until one does */}
      <IncomingCallHost />
      {paletteOpened && (
        <OverlayBoundary open={palette.open} onClose={closePalette}>
          <Suspense fallback={null}>
            <Palette open={palette.open} onClose={closePalette} onNewAgent={openNewAgent} pane={pane} route={route} listShown={!narrow && !rail && sidebarShown(layout)} />
          </Suspense>
        </OverlayBoundary>
      )}
      <ShortcutHelp />
      {newAgentOpened && (
        <OverlayBoundary open={newAgent} onClose={closeNewAgent}>
          <Suspense fallback={null}>
            <NewAgent open={newAgent} preset={preset} onClose={closeNewAgent} />
          </Suspense>
        </OverlayBoundary>
      )}
      <NewWorktreeHost />
      <CloseAgentLauncher />
      <CloseSpaceHost />
      <ForwardHost />
      <WorktreeActionsHost onOpenWorkspace={openWorkspaceInTree} />
      {/* tab title with the "Needs you" count, favicon badge, optional sounds (#2332): a leaf, so a sessions push re-renders
          only it, not the whole shell */}
      <AttentionSignals label={title} pane={pane} />
      {/* the counts for the desktop app's island at the MacBook notch (#7669), only in a desktop app that has it */}
      {window.personaDesktop?.setIslandState && <DesktopIslandSignals />}
      <TextLookupHost />
      <NodePrompt />
    </div>
  );
}

/** Edge drop dock shown ONLY while dragging a sidebar session over a single chat page so users can drag straight into Split Stage. */
function SingleChatSplitDropDock({ mid, sid }: { mid: string; sid: string }) {
  const drag = useActiveSplitDrag();
  const [zone, setZone] = useState<"right" | "bottom" | null>(null);

  useEffect(() => {
    if (!drag) setZone(null);
  }, [drag]);

  if (!drag || drag.kind !== "session" || (drag.mid === mid && drag.sid === sid)) return null;

  const dropTo = (region: "right" | "bottom") => (e: React.DragEvent) => {
    e.preventDefault();
    e.stopPropagation();
    const payload = readSplitDragPayload(e.dataTransfer);
    setZone(null);
    endSplitDrag();
    if (!payload || payload.kind !== "session") return;
    void import("./lib/split-stage")
      .then((m) => {
        m.splitWithTwoSessions({ mid, sid }, { mid: payload.mid, sid: payload.sid }, region);
        navigate({ name: "split" });
      })
      .catch(() => {
        navigate({ name: "split" });
      });
  };

  return (
    <div data-chat-split-drop-dock className="pointer-events-none absolute inset-0 z-30">
      <div
        data-chat-split-drop="right"
        onDragOver={(e) => {
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          setZone("right");
        }}
        onDragLeave={() => setZone((z) => (z === "right" ? null : z))}
        onDrop={dropTo("right")}
        className={cx(
          "pointer-events-auto absolute inset-y-3 right-3 flex items-center justify-center rounded-card border-2 border-dashed transition-all",
          zone === "right"
            ? "w-1/2 border-accent-ink bg-ai-tint backdrop-blur-sm"
            : "w-32 border-accent-ink/60 bg-surface/90 backdrop-blur-sm",
        )}
      >
        <span className="rounded-control border border-line bg-surface px-2.5 py-1 text-center text-xs font-medium text-ink shadow-card">
          {t("app.split_drop_right")}
        </span>
      </div>
      <div
        data-chat-split-drop="bottom"
        onDragOver={(e) => {
          e.preventDefault();
          e.dataTransfer.dropEffect = "move";
          setZone("bottom");
        }}
        onDragLeave={() => setZone((z) => (z === "bottom" ? null : z))}
        onDrop={dropTo("bottom")}
        className={cx(
          "pointer-events-auto absolute bottom-3 left-3 flex items-center justify-center rounded-card border-2 border-dashed transition-all",
          zone === "bottom"
            ? "right-3 h-1/2 border-accent-ink bg-ai-tint backdrop-blur-sm"
            : "right-40 h-24 border-accent-ink/60 bg-surface/90 backdrop-blur-sm",
        )}
      >
        <span className="rounded-control border border-line bg-surface px-2.5 py-1 text-center text-xs font-medium text-ink shadow-card">
          {t("app.split_drop_bottom")}
        </span>
      </div>
    </div>
  );
}

// The hub was never reached (offline, or it is down): an empty state that says so and tries again on a tap, instead of
// every page loading forever. The socket keeps retrying on its own as well; once in, the page comes back by itself.
function Offline({ onToggleSidebar, trying }: { onToggleSidebar: () => void; trying: boolean }) {
  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center px-3 sm:px-4">
        <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} className="lg:hidden" />
      </header>
      <div className="flex min-h-0 flex-1 flex-col pb-[10vh]" role="status">
        <Empty
          icon="hub"
          title={t("app.offline_title")}
          detail={t("app.offline_detail")}
          action={<Button tone="secondary" icon="retry" busy={trying} onClick={connect}>{trying ? t("app.connecting") : t("app.retry")}</Button>}
        />
      </div>
    </div>
  );
}

// A tab link whose tab is gone (closed, or herdr restarted with new ids) and no pane to fall back to.
function TabGone({ onToggleSidebar }: { onToggleSidebar: () => void }) {
  return (
    <NoticePage onToggleSidebar={onToggleSidebar}>
      <p className="text-[13px] text-ink-2">{t("app.tab_gone")}</p>
    </NoticePage>
  );
}

// A notice in the middle of a page with no header of its own, under Offline's: the sidebar button where every page has
// it. A wide screen shows the sidebar itself, and the notice stays as it was there.
function NoticePage({ onToggleSidebar, children }: { onToggleSidebar: () => void; children: React.ReactNode }) {
  return (
    <div className="flex h-full flex-col">
      <header className="flex h-14 shrink-0 items-center px-3 sm:px-4 lg:hidden">
        <IconButton icon="sidebar" label={t("app.sidebar")} onClick={onToggleSidebar} />
      </header>
      <div className="flex min-h-0 flex-1 flex-col items-center justify-center gap-3 px-6 text-center">{children}</div>
    </div>
  );
}

// A `/s/…` link whose id prefix more than one session on the machine starts with (#2464): pick one, none is guessed.
function SessionChoices({ mid, sid, onToggleSidebar }: { mid: string; sid: string; onToggleSidebar: () => void }) {
  // read here, not in the shell: the list keeps up with the machine's pushes without drawing the whole app again
  const all = useStore((s) => pageRows(s, mid));
  const loaded = useStore((s) => s.loaded);
  const link = resolveSessionLink(all, mid, sid, loaded);
  const candidates = link.kind === "ambiguous" ? link.candidates : [];
  return (
    <NoticePage onToggleSidebar={onToggleSidebar}>
      <p className="text-[13px] text-ink-2">{t("app.session_choices", { count: candidates.length, sid })}</p>
      <ul className="flex w-full max-w-96 flex-col gap-1">
        {candidates.map((s) => {
          const to = sessionLinkRoute(all, s);
          return (
            <li key={s.session_id}>
              <a href={href(to)} onClick={(e) => onLinkClick(e, to)} className="flex flex-col items-start gap-0.5 rounded-control px-3 py-2 text-left hover:bg-hover">
                <span className="w-full truncate text-[13px] font-medium text-ink">{sessionTitle(s)}</span>
                <span className="w-full truncate font-mono text-[11.5px] text-ink-3">{s.session_id}</span>
                {(s.cwd || s.activity_at || s.updated_at) && (
                  <span className="w-full truncate text-[11.5px] text-ink-3">{[shortPath(s.cwd), ago(s.activity_at || s.updated_at)].filter(Boolean).join(" · ")}</span>
                )}
              </a>
            </li>
          );
        })}
      </ul>
    </NoticePage>
  );
}

// Signing in with the link's token: a moment, no form.
function Joining() {
  return (
    <div className="flex min-h-full items-center justify-center bg-page" role="status" aria-live="polite">
      <span className="flex items-center gap-2 text-[13px] text-ink-2">
        <Spinner />
        {t("app.joining")}
      </span>
    </div>
  );
}
