// An extension's View (docs/extensions/extensions.md "Declarative UI" "UI slots" "Page navigation"), loaded and carried out: an extension page in
// Settings › Extensions or from the sidebar, a section on a launcher's or a machine's page, a card on "Overview", an inbox item's body.
// How the items look is views/extensions/ViewBody.tsx. Here: a button's confirm asks first, submit sends the fields'
// values, a segmented acts when chosen, and what the press answers (a new view, a word, a link, a page pushed or popped)
// is carried out. UI version 3: a page can push another one (list → detail → edit), kept on a stack here (8 deep, the
// browser's back pops it on a full page); the view's search box and filter and a section's "Load more" go to the
// extension; extension_ui {invalidate} draws the view on screen again (one off screen when it comes back). A view with
// refresh_after is drawn again while it is on screen. Logic in lib/extension-ui.ts.
import { pickFiles, uploadFiles, uploadProblem, type UploadProgress } from "../../lib/extension-upload";
import { knownPlace } from "../../lib/extension-slots";
import { Suspense, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { ApiError, credentialOwner, errorText, getToken, isTransient, jitteredDelay, onCredentialChange, subscribeCredentialOwner } from "../../lib/api";
import { browserStorage } from "../../lib/compatibility";
import { BASE, stripBase } from "../../lib/base";
import { currentRoster, onRoster } from "../../lib/managers";
import type { ScopedAssistantClient } from "../../lib/scoped-assistant-api";
import { extIdOf } from "../../lib/extension-api";
import { uuid } from "../../lib/format";
import { openLink } from "../../lib/links";
import { openTarget, requiresOpenConfirmation } from "../../lib/assistant-card-actions";
import { openTargetOf } from "../../ui/AssistantCard";
import {
  actUI, fieldValues, httpOnlyUI, isUnsupported, pushPage, refreshDelay, renderUI, submitValues, uiPlaces, UI_VERSION,
  type ExtensionSettingsIntent, type UIAction, type UIContext, type UIFilter, type UIItem, type UIMore, type UIPage, type UIPlace, type UIPush, type UISearch, type UITabs, type UIView,
} from "../../lib/extension-ui";
import { numberProblem } from "../../lib/extension-ui-presentation";
import { captureReturnTarget, pageOutcome } from "../../lib/extension-conversation";
import { takeOverlayEntry, withoutOverlayState } from "../../lib/back-close";
import { navigate } from "../../lib/router";
import { navStateForInPage } from "../../lib/nav-stack";
import { isResumed } from "../../lib/reconnect";
import { appSocketReady, onAppSocket, onHubEvent, useStore } from "../../lib/store";
import { wideView } from "../../lib/code-view";
import { evalBindableBoolean } from "../../lib/view-expr";
import { evaluateActionValues } from "../../lib/view-expr-data";
import { runCopyAction } from "../../lib/extension-copy";
import { composerKey, isFormStackView, refreshedEdits, RefreshAnchor, resolveViewBindings, useExtensionModel } from "../extensions/extension-refresh";
import { ExtensionSheet } from "../extensions/ExtensionSheet";
import { INERT, sectionVisible, ViewSections, type ViewHandlers } from "../extensions/ViewBody";
import { OverlayBoundary } from "../LazyOverlay";
import { Button, cx, Dialog, Loading, Spinner, toast } from "../../ui/atoms";
import { NATIVE, NativeTabs } from "../../ui/ExtensionNative";
import { keepLoaded, patchView } from "../../lib/code-review";
import { KeysHelp, ReviewBar, ReviewKeys, ReviewProvider, ReviewToolbar, reviewing } from "../extensions/DiffReview";
import { Icon } from "../../ui/icons";
import { Tabs as SharedTabs } from "../../ui/Tabs";
import { canTryUIStream } from "../../lib/extension-ui-stream-gate";
import { lazyPage } from "../../lib/lazy-page";
import { PageBoundary } from "../PageBoundary";
import { sendDraft } from "../../lib/drafts";
import { feedCacheScope } from "../../lib/feed-cache";
import { confirmedDefaultManager, defaultKnown, defaultManager, messageManager, otherManager, useKnownDefault, useLinkManager } from "../../lib/manager-choice";
import { accessLost, ExtensionVisit } from "../../lib/extension-visit";
import { clearKeptState, forgetExtensionView, keepView, NATIVE_UI_VERSION, readKeptState, readKeptView } from "../../lib/extension-view-cache";
import type { UIRowControl } from "../../lib/extension-ui-v6";
import { ExtensionSetupNotice } from "./ExtensionSetupNotice";
import { useExtensionConversation } from "./use-extension-conversation";
import { integrationHref } from "../../lib/settings-href";
import { currentLanguage, t } from "../../i18n";
import { HEALTH_INTAKE_UI, STRENGTH_EVENT } from "../../lib/health-intake-ui";
import { SUBSCRIPTIONS_UI } from "../../lib/subscriptions-ui";
import { ExtensionOwnerScope } from "../../lib/extension-owner";

const fieldBaseClass =
  "h-8 rounded-control bg-field px-2.5 text-meta text-ink shadow-inset-field outline-none placeholder:text-ink-3 focus:shadow-[inset_0_0_0_1px_var(--accent)] disabled:opacity-60";
const inputClass = `w-full ${fieldBaseClass}`;

/** Failed draws in a row nothing is said of: about 15 s of trying again. */
const QUIET_TRIES = 5;
const outOfReach = (e: unknown) => isTransient(e) || (e instanceof ApiError && e.code === "assistant_offline");

/**
 * Draws again while the view is on screen (docs/extensions/extensions.md "Refresh"): `delay` ms after it was last drawn, never while the
 * page is hidden; coming back after the delay draws at once.
 */
function useRefresh(delay: number, drawnAt: number, draw: () => void) {
  const drawRef = useRef(draw);
  drawRef.current = draw;
  useEffect(() => {
    if (!delay || !drawnAt) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const arm = () => {
      clearTimeout(timer);
      if (document.visibilityState !== "visible") return;
      const left = drawnAt + delay - Date.now();
      if (left <= 0) drawRef.current();
      else timer = setTimeout(() => drawRef.current(), left);
    };
    arm();
    document.addEventListener("visibilitychange", arm);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", arm);
    };
  }, [delay, drawnAt]);
}


/**
 * extension_ui {invalidate} from this manager for this extension and UI: `draw` now when the page is visible, else
 * once it is visible again. At most once a second.
 */
export function useInvalidate(manager: string | undefined, extension: string, ui: string, draw: () => void, skipHello?: () => boolean) {
  const drawRef = useRef(draw);
  drawRef.current = draw;
  const skipHelloRef = useRef(skipHello);
  skipHelloRef.current = skipHello;
  useEffect(() => {
    let dirty = false;
    let last = 0;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const fire = () => {
      dirty = false;
      last = Date.now();
      drawRef.current();
    };
    const now = () => {
      if (document.visibilityState !== "visible") {
        dirty = true;
        return;
      }
      const wait = last + 1000 - Date.now();
      clearTimeout(timer);
      if (wait <= 0) fire();
      else timer = setTimeout(fire, wait);
    };
    const off = onHubEvent("extension_ui", (msg) => {
      if (msg.invalidate !== true || messageManager(msg) !== manager || extIdOf(msg) !== extension) return;
      const id = typeof msg.id === "string" ? msg.id : "";
      if (id && id !== ui) return;
      now();
    });
    // the subscription pages (#2041): a subscription saved, run or deleted anywhere draws them again
    const offSubscription = extension === SUBSCRIPTIONS_UI ? onHubEvent("subscription", () => now()) : () => {};
    // the health pages (#13176): a record logged or undone anywhere, or a goal saved, draws them again; so does any
    // change to strength training (#14713: its message carries nothing, the pages and the home card read again)
    const offIntake = extension === HEALTH_INTAKE_UI ? onHubEvent("health_intake", () => now()) : () => {};
    const offStrength = extension === HEALTH_INTAKE_UI ? onHubEvent(STRENGTH_EVENT, () => now()) : () => {};
    // a reconnect the hub could not resume: an invalidate missed meanwhile is not replayed (#4954)
    const offHello = onHubEvent("hello", (msg) => !isResumed(msg) && !skipHelloRef.current?.() && now());
    const shown = () => {
      if (dirty && document.visibilityState === "visible") now();
    };
    document.addEventListener("visibilitychange", shown);
    return () => {
      off();
      offSubscription();
      offIntake();
      offStrength();
      offHello();
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [manager, extension, ui]);
}

export type ExtensionSectionsProps = ViewHandlers & {
  view: UIView;
  embedded?: boolean;
  compact?: boolean;
};

/** An object without one key (the same object when it does not have it). */
function without<T>(o: Record<string, T>, k: string): Record<string, T> {
  if (!(k in o)) return o;
  const { [k]: _gone, ...rest } = o;
  return rest;
}

/** The controls' values to keep showing when the view is drawn: those whose request is still on its way. */
function keepFlying(c: Record<string, string>, flying: Map<string, unknown>): Record<string, string> {
  const keys = Object.keys(c);
  if (keys.every((k) => flying.has(k))) return c;
  return Object.fromEntries(keys.filter((k) => flying.has(k)).map((k) => [k, c[k]]));
}

/** Where a pushed page opens when the view cannot hold a stack (a card, a section on another page): the full page. */
export function pageHref(extension: string, ui: string, state?: string): string {
  return `/extension/${encodeURIComponent(extension)}/${encodeURIComponent(ui)}${state ? `?state=${encodeURIComponent(state)}` : ""}`;
}

export function openOwnExtensionSettings(extension: string, manager: string, { prefill }: ExtensionSettingsIntent, client?: ScopedAssistantClient) {
  navigate(integrationHref({ kind: "extension", id: extension, prefill }, client?.managerId ?? manager));
}

/**
 * Loads and draws one of an extension's views. `embedded`: inside another page (a launcher's), lighter, and gone when the
 * extension says the launcher is not its (404 unsupported) instead of showing an error. `compact`: a card ("Overview"), no
 * chrome of its own, small charts. `bare`: no heading of its own (the page around it has one). `onFailed`: the first
 * draw failed (no view yet), and the page around it shows something else instead of the error. `revision`: what it is
 * drawn for changed (an inbox item took new messages): drawn again, the fields typed into kept. `onOpenSource`: a press
 * opened the inbox item's own source page (persona://inbox/<context.item>/source). `pages`: where a pushed page goes —
 * on this view's own stack (`stack`, the default; with `history`, the browser's back pops it), or the full page of it
 * (`open`, the default for a card and a section inside another page). `state`: the first page's state (a full page opened by a push).
 */
const HELLO_NEGOTIATION_MS = 5000;
const NOOP = () => {};
// Pages that fell back from the native UI stream to HTTP in this session: reopen over HTTP immediately instead of
// repeating the stream-open round-trip (cleared on credential changes or extension lifecycle updates).
const httpFallbacks = new Set<string>();
let fallbackResetWired = false;
function wireFallbackReset() {
  if (fallbackResetWired) return;
  fallbackResetWired = true;
  if (typeof onCredentialChange === "function") onCredentialChange(() => httpFallbacks.clear());
  if (typeof onHubEvent === "function") onHubEvent("extensions", () => httpFallbacks.clear());
}
// The native stream page and its schema validator are a chunk of their own: most pages are drawn over HTTP and never need it.
const NativeExtensionUI = lazyPage(() => import("./NativeExtensionUI").then((m) => m.NativeExtensionUI));
const ExtensionWebBundleView = lazyPage(() => import("../extensions/ExtensionWebBundleHost").then((m) => m.ExtensionWebBundleView), { listed: false });
type ExtensionUIProps = Parameters<typeof LegacyExtensionUI>[0] & {
  /** A full page, or a card on Overview (`compact`, #11091): drawn at once from its last view while the extension draws
   *  it again (lib/extension-view-cache.ts). */
  remember?: boolean;
  webBundlePlace?: Pick<UIPlace, "web_bundle" | "fallback_ui" | "icon" | "nav_icon_url">;
  /** Called by a custom Web bundle page when its authorized sandbox host enters or leaves active full-viewport mode. */
  onFullViewport?: (active: boolean) => void;
};

type WorkspaceAccess = {
  navPage: boolean;
  discussion: boolean;
  installation?: number;
  rediscovering: boolean;
  redraw: number;
};

export function ExtensionUI({ workspace, ...props }: ExtensionUIProps & { workspace?: WorkspaceAccess }) {
  return workspace ? <ExtensionWorkspace {...props} access={workspace} /> : <ExtensionSurface {...props} />;
}

function ExtensionWorkspace({ access, ...props }: ExtensionUIProps & { access: WorkspaceAccess }) {
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "offline");
  const hub = useStore((s) => s.mesh?.find((h) => h.self)?.hub_id);
  const ready = useSyncExternalStore(onAppSocket, appSocketReady, () => false);
  const roster = useSyncExternalStore(onRoster, currentRoster, currentRoster);
  const manager = roster?.managers.find((m) => m.id === props.setupOwner);
  const { installation } = access;
  const navigation = access.navPage && !httpOnlyUI(props.extension);
  const [requiresNavigation, setRequiresNavigation] = useState(navigation);
  if (navigation && !requiresNavigation) setRequiresNavigation(true);
  const page = JSON.stringify([owner, props.setupOwner, props.extension, props.ui, props.state]);
  const [denied, deny] = useState<string>();
  const [protectedPage, setProtectedPage] = useState<string>();
  const reportView = props.onView;
  // A normal page can become private in an action response. Keep that result
  // mounted for this visit until its access changes.
  const onView = useCallback<NonNullable<ExtensionUIProps["onView"]>>(function trackView(view, ...args) {
    if (view.no_cache && navigation) setProtectedPage(page);
    reportView?.(view, ...args);
  }, [page, navigation, reportView]);
  const sensitive = access.discussion || protectedPage === page;
  const managed = navigation || requiresNavigation || sensitive;
  // The first manager hello can name a previously implicit default. An
  // unregistered page keeps its existing renderer during that negotiation.
  const identity = managed
    ? JSON.stringify([page, hub, manager?.since, installation, access.redraw])
    : JSON.stringify([owner, hub, props.extension, props.ui, props.state, access.redraw]);
  const visit = useMemo(() => navigation && installation ? {
    installation, sensitive, revoke: () => deny(identity),
  } : undefined, [navigation, identity, installation, sensitive]);
  // Keep the admission requirement while discovery is empty. A new, eligible
  // generation mounts a blank surface and never reuses the previous renderer.
  if (access.rediscovering || (managed &&
      (!navigation || (sensitive && (!ready || !visit)) || (roster && !manager?.online) || identity === denied))) {
    return props.missingView ?? null;
  }
  return (
    <ExtensionVisit.Provider key={identity} value={visit}>
      <ExtensionSurface {...props} remember={props.remember && !sensitive} onView={onView} />
    </ExtensionVisit.Provider>
  );
}

function ExtensionSurface({ client, manager, webBundlePlace, onFullViewport, ...props }: ExtensionUIProps) {
  const defaultId = useKnownDefault();
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "offline");
  const explicit = client?.managerId ?? manager;
  const target = explicit ?? (defaultId || undefined);
  const firstDefault = useRef(defaultId);
  if (!firstDefault.current) firstDefault.current = defaultId;
  // The first roster can name the default after an implicit HTTP page was already edited.
  const mountManager = explicit ?? (defaultId === firstDefault.current ? "" : defaultId);
  const hub = globalThis.location?.origin + BASE;
  const partition = JSON.stringify([hub, owner, target]);
  const key = JSON.stringify([hub, owner, mountManager, client?.key, props.extension, props.ui, props.state ?? ""]);
  if (webBundlePlace?.web_bundle) {
    return (
      <PageBoundary page={`extension:${props.extension}/${props.ui}`}>
        <Suspense fallback={<Loading />}>
          <ExtensionWebBundleView
            key={JSON.stringify([key, target])}
            extensionId={props.extension}
            pageId={props.ui}
            manager={target}
            fallbackUi={webBundlePlace.fallback_ui}
            icon={webBundlePlace.icon}
            navIconUrl={webBundlePlace.nav_icon_url}
            embedded={Boolean(props.embedded || props.compact)}
            onFullViewport={onFullViewport}
            onSwitchToFallback={(page) => navigate(pageHref(props.extension, page))}
          />
        </Suspense>
      </PageBoundary>
    );
  }
  return (
    <ExtensionOwnerScope owner={props.extension} partition={partition}>
      <ExtensionView key={key} {...props} client={client} manager={explicit} target={target} partition={partition} />
    </ExtensionOwnerScope>
  );
}

function ExtensionView({ remember, target, partition, onView: onViewProp, ...props }: ExtensionUIProps & { target?: string; partition: string }) {
  const workspace = useContext(ExtensionVisit);
  useLayoutEffect(() => {
    if (workspace?.sensitive) forgetExtensionView({ extension: props.extension, ui: props.ui });
  }, [workspace, props.extension, props.ui]);
  const supported = useStore((s) => canTryUIStream(s.features));
  const known = useStore((s) => s.features.length > 0);
  const group = useStore((s) => s.mesh?.find((h) => h.self)?.hub_id) ?? (typeof location !== "undefined" ? location.origin : "offline");
  const ready = useSyncExternalStore(onAppSocket, appSocketReady, appSocketReady);
  const negotiated = useRef(false);
  const [legacyNegotiation, setLegacyNegotiation] = useState(false);
  if (ready) negotiated.current = true;
  // System/embedded slots remain full fitted snapshots. Old hubs keep the exact existing component.
  // Another manager's extension draws over HTTP, which names its manager on each request (docs/assistant/managers.md "Clients").
  // So does a panel beside a conversation: the stream's open does not carry which one.
  // The manager's own pages (an id starting with "-": the subscription pages #2041, Dashboards #15017) are drawn over HTTP
  // only, so they have nothing to wait for the hello for either.
  const managerPage = httpOnlyUI(props.extension);
  const httpOnly = !!(props.context?.conversation || props.embedded || props.compact || otherManager(props.manager) || managerPage || legacyNegotiation || (known && !supported));
  const language = currentLanguage();
  const rememberState = Boolean(remember && !props.compact && !props.embedded && !props.state);
  const scope = useMemo(feedCacheScope, []);
  const [discardedRemembered, setDiscardedRemembered] = useState(false);
  const readRemembered = useCallback(
    (mgr: string) => (rememberState && !discardedRemembered ? readKeptState({ extension: props.extension, ui: props.ui, manager: mgr }, scope) ?? undefined : undefined),
    [rememberState, discardedRemembered, props.extension, props.ui, scope],
  );
  const rememberedState = useMemo(() => (target ? readRemembered(target) : undefined), [target, readRemembered]);
  const initialState = props.state || rememberedState || "";
  const page = useMemo(() => ({ extension: props.extension, ui: props.ui, state: initialState, language }),
    [props.extension, props.ui, initialState, language]);
  const kept = useMemo(() => remember && target
    ? readKeptView(page, httpOnly ? [UI_VERSION] : [NATIVE_UI_VERSION, UI_VERSION], target, scope, httpOnly ? { native: false } : undefined)
    : null, [remember, page, httpOnly, target, scope]);
  // Pages whose last render used HTTP (cached without native flag) or that already fell back to HTTP in this session start
  // their HTTP render immediately instead of waiting for WebSocket hello, GET /managers, and a failing stream probe.
  const fallbackKey = JSON.stringify([partition, group, props.extension, props.ui]);
  const knownHttp = (kept !== null && !kept.key.native) || httpFallbacks.has(fallbackKey);
  const httpLocked = useRef(false);
  const lockedHttp = httpLocked.current;
  const http = lockedHttp || !supported || httpOnly || knownHttp;
  const waitingHello = !lockedHttp && !knownHttp && !managerPage && !props.embedded && !props.compact && browserStorage() !== null && !!getToken() && !ready && !negotiated.current;
  useEffect(() => {
    if (!waitingHello || legacyNegotiation) return;
    const timer = setTimeout(() => setLegacyNegotiation(true), HELLO_NEGOTIATION_MS);
    return () => clearTimeout(timer);
  }, [waitingHello, legacyNegotiation]);
  const placeholder = kept ? <KeptView view={kept.view} native={Boolean(kept.key.native)} compact={props.compact} bare={props.bare} title={props.title} onWide={props.onWide} onTitle={props.onTitle} /> : undefined;
  const onView = useCallback((view: UIView, version: number, manager?: string, ui = page.ui, native = false) => {
    if (remember || view.no_cache) keepView({ ...page, ui, version, manager, ...(native ? { native: true } : {}) }, view, scope, rememberState);
    onViewProp?.(view, version, manager, ui, native);
  }, [page, scope, remember, rememberState, onViewProp]);
  const onRememberedStateFailed = useCallback((manager?: string) => {
    if (!rememberState) return;
    const mgr = manager ?? target;
    if (mgr) clearKeptState({ extension: props.extension, ui: props.ui, manager: mgr }, scope);
    setDiscardedRemembered(true);
  }, [rememberState, target, props.extension, props.ui, scope]);
  const onLegacyFallback = useCallback(() => {
    wireFallbackReset();
    httpFallbacks.add(fallbackKey);
  }, [fallbackKey]);
  const keeps = { placeholder, onView, ...(rememberState ? { rememberedState, onRememberedStateFailed } : {}) };
  // Bound initial negotiation when HTTP works but WebSocket upgrades do not. Once HTTP
  // mounts, retain it even if a late hello arrives: never allocate a second source page.
  if (waitingHello && !legacyNegotiation) return placeholder ?? <Loading />;
  if (http) {
    httpLocked.current = true;
    return <LegacyExtensionUI {...props} {...keeps} />;
  }
  return (
    <PageBoundary page={`extension:${props.extension}/${props.ui}`}>
      <Suspense fallback={placeholder ?? <Loading />}>
        <NativeExtensionUI
          key={group}
          {...props}
          {...keeps}
          readRememberedState={rememberState ? readRemembered : undefined}
          manager={target}
          onLegacyFallback={onLegacyFallback}
          legacy={(page) => <LegacyExtensionUI {...page} />}
        />
      </Suspense>
    </PageBoundary>
  );
}

function SectionsBoundary({ children, resetKey }: { children: ReactNode; resetKey?: unknown }) {
  const fallback = <p role="alert" data-extension-view-error className="rounded-card bg-surface px-4 py-6 text-center text-meta text-ink-3 shadow-card">{t("ui-assistantcard.unavailable")}</p>;
  return <OverlayBoundary open onClose={() => {}} ownNotice resetKey={resetKey} fallback={fallback}>{children}</OverlayBoundary>;
}

function firstVisibleItem(view: UIView | null, model = view?.model) {
  return view?.sections.find((section) => sectionVisible(section, model))
    ?.items.find((item) => evalBindableBoolean(item.visible, model ?? {}, true));
}

/** The page's last view while its extension draws it again (docs/web/web.md "Extension pages on reload"): as it was, as
 *  wide, with its View-level tabs, search and filter intact, but nothing in it can be pressed or focused, and a quiet
 *  "Updating" in the page's top margin, so nothing moves when the drawing replaces it. `native`: drawn over the socket,
 *  which titles the page itself. `compact`: a card's (#11091), its sections laid out as the drawing's own in the card's
 *  column (`contents`), "Updating" for screen readers only: the card's heading marks it (OverviewCard, by `data-kept-view`). */
function KeptView({ view, native, compact, bare, title, onWide, onTitle }: { view: UIView; native: boolean; compact?: boolean; bare?: boolean; title?: string; onWide?: (wide: boolean) => void; onTitle?: (title: string | undefined) => void }) {
  const wide = wideView(view);
  useEffect(() => onWide?.(wide), [wide, onWide]);
  useEffect(() => onTitle?.(view.title), [view.title, onTitle]);
  const values = useMemo(() => fieldValues(view), [view]);
  const first = firstVisibleItem(view);
  const titled = view.title || title;
  const heading = first?.type === "header" && first.title === titled ? undefined : titled;
  const filterValue = view.filter ? view.filter.value ?? view.filter.choices[0]?.value ?? "" : "";
  if (compact)
    return (
      <div className="contents" data-kept-view>
        <p role="status" className="sr-only">{t("settings-extensionview.updating")}</p>
        <div inert aria-busy="true" className="contents">
          {view.tabs && <Tabs tabs={view.tabs} value={view.tabs.value} busy="" onChoose={NOOP} />}
          {(view.search || view.filter) && (
            <SearchFilterBar search={view.search} filter={view.filter} query={view.search?.value ?? ""} filterValue={filterValue} compact busy="" onQuery={NOOP} onFilter={NOOP} />
          )}
          <SectionsBoundary resetKey={view}><ViewSections view={view} compact {...INERT} values={values} /></SectionsBoundary>
        </div>
      </div>
    );
  return (
    <div className="relative" data-kept-view>
      <p role="status" className="absolute right-1 -top-5 flex items-center gap-1.5 text-label text-ink-3">
        <Spinner size={10} />
        {t("settings-extensionview.updating")}
      </p>
      <div inert aria-busy="true" className={native ? NATIVE.page : "flex flex-col gap-6"}>
        {native ? (
          <>
            {view.title !== undefined && <h2 className="text-xl font-semibold text-ink">{view.title}</h2>}
            {view.tabs && <NativeTabs name={view.tabs.name} items={view.tabs.items} value={view.tabs.value} disabled onChoose={NOOP} />}
            {(view.search || view.filter) && (
              <div className="flex flex-wrap items-center gap-2">
                {view.search && (
                  <input
                    type="search"
                    aria-label={view.search.placeholder ?? t("settings-extensionview.search")}
                    placeholder={view.search.placeholder}
                    className={NATIVE.field}
                    value={view.search.value ?? ""}
                    disabled
                    onChange={NOOP}
                  />
                )}
                {view.filter && (
                  <select aria-label={view.filter.title ?? view.filter.name} className={NATIVE.field} value={filterValue} disabled onChange={NOOP}>
                    {view.filter.choices.map((it) => (
                      <option key={it.value} value={it.value}>
                        {it.title ?? it.value}
                      </option>
                    ))}
                  </select>
                )}
              </div>
            )}
          </>
        ) : (
          <>
            {!bare && heading && (
              <div className="flex items-center gap-2 px-1">
                <h2 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">{heading}</h2>
              </div>
            )}
            {view.tabs && <Tabs tabs={view.tabs} value={view.tabs.value} busy="" onChoose={NOOP} />}
            {(view.search || view.filter) && (
              <SearchFilterBar search={view.search} filter={view.filter} query={view.search?.value ?? ""} filterValue={filterValue} busy="" onQuery={NOOP} onFilter={NOOP} />
            )}
          </>
        )}
        <SectionsBoundary resetKey={view}><ViewSections view={view} {...INERT} values={values} /></SectionsBoundary>
      </div>
    </div>
  );
}
function shouldFallbackFromRememberedState(e: unknown): boolean {
  if (!(e instanceof ApiError)) return false;
  return e.status !== 401 && e.status !== 403 && e.status !== 503 && e.status !== 504;
}

export function LegacyExtensionUI({
  extension, ui, context: placement, embedded, compact, bare, title, onUnsupported, onMissing, onFailed, revision, onOpenSource, pages, history: withHistory, state: firstState, rememberedState, onRememberedStateFailed, onWide, onDepth, navigation, active = true, manager, client,
  placeholder, onView, onTitle, openPage, onClose, setupOwner, missingView, renderSections, conversationBindingReady,
}: {
  extension: string; ui: string; context?: UIContext; embedded?: boolean; compact?: boolean; bare?: boolean; title?: string;
  conversationBindingReady?: boolean;
  /** Whose extension it is (for example, an inbox item's or computer's manager). Omit to follow the default. */
  manager?: string;
  client?: ScopedAssistantClient;
  /** A direct page can recover from its first 404 by opening the owning installation's settings. */
  setupOwner?: string; // empty until the direct page's default manager is known
  /** Shown instead of the generic error card when the first draw returns 404 and the extension is not awaiting setup. */
  missingView?: ReactNode;
  onUnsupported?: () => void; onMissing?: () => void; onFailed?: (e: unknown) => void; revision?: string; onOpenSource?: () => void;
  pages?: "stack" | "open"; history?: boolean; state?: string;
  /** Remembered root-page state when no explicit `?state=` was given (never pins `initialState`). */
  rememberedState?: string;
  /** Called once if the initial render using `rememberedState` fails and falls back to empty state. */
  onRememberedStateFailed?: (manager?: string) => void;
  /** A native/legacy mixed stack has one history owner; HTTP entries delegate navigation. */
  navigation?: { push: (page: UIPush) => void; pop: () => void };
  active?: boolean;
  /** The view drawn needs a wide page (split, columns, code, diffs, or canvas components such as graph, scene, map) or not. */
  onWide?: (wide: boolean) => void;
  /** How many pages deep its stack is, whenever that changes (Inbox Sources keeps its List / Relationships switch on the first). */
  onDepth?: (depth: number) => void;
  /** Drawn instead of the loading state until the first view is (the page's last view, ExtensionUI's `remember`). */
  placeholder?: ReactNode;
  /** The root page drew a view, or a protected page needs its own cache entry removed. */
  onView?: (view: UIView, version: number, manager?: string, ui?: string, native?: boolean) => void;
  /** The first page's title as its view (or the kept one) says it, each time it is drawn: the page around it titles its
   *  header with it (a Dashboards page, whose place is not listed unless pinned, #15017). */
  onTitle?: (title: string | undefined) => void;
  /** A push the page around opens itself, as a page of its own; true when it did (Dashboards' index opening a page, #15017). */
  openPage?: (page: UIPush) => boolean;
  /** The first page asked to be taken off (a pop with nothing under it): the page around it closes. Without it, ignored. */
  onClose?: () => void;
  /** A page may present its own grouped sections while keeping all field values and actions. */
  renderSections?: (props: ExtensionSectionsProps) => ReactNode;
}) {
  type StackEntry = UIPage & { id: number; initialState?: string };
  const nextEntryId = useRef(1);
  const [stack, setStack] = useState<StackEntry[]>(() => {
    const startState = firstState || rememberedState;
    return [{ id: 1, ui, ...(startState ? { state: startState } : {}), ...(firstState ? { initialState: firstState } : {}) }];
  });
  const usedRememberedRef = useRef(Boolean(!firstState && rememberedState));
  const retriedWithoutRememberedRef = useRef(false);
  const stackRef = useRef(stack);
  stackRef.current = stack;
  const poppingRef = useRef<number | null>(null);
  const linkOwner = useLinkManager();
  const defaultId = useKnownDefault();
  const owner = browserStorage() === null ? "offline" : credentialOwner();
  const top = stack[stack.length - 1];
  const depth = stack.length;
  const pageKey = `${top.id}\n${depth}\n${top.ui}`;
  const pageKeyRef = useRef(pageKey);
  pageKeyRef.current = pageKey;
  const ctxKey = `${placement?.launcher ?? ""}\n${placement?.machine ?? ""}\n${placement?.item ?? ""}\n${placement?.size ?? ""}`;
  const targetKey = `${extension}\0${pageKey}\0${ctxKey}\0${client?.key ?? manager ?? ""}`;
  const workspace = useContext(ExtensionVisit);
  const currentWorkspace = useRef(workspace);
  currentWorkspace.current = workspace;
  const openConversation = useExtensionConversation(manager ?? defaultId, extension, top.ui, targetKey, active, conversationBindingReady);
  const conversationPanel = !!openConversation;
  const context = { ...placement, conversationPanel };
  const selection = useRef(0);
  const targetKeyRef = useRef(targetKey);
  targetKeyRef.current = targetKey;
  const [shownView, setShownView] = useState<{ key: string; view: UIView; manager?: string; cacheManager?: string } | null>(null);
  const shown = shownView?.key === targetKey ? shownView : null;
  const view = shown?.view ?? null;
  const viewNow = useRef(view);
  viewNow.current = view;
  const pageRoot = useRef<HTMLDivElement>(null);
  const [edits, setEdits] = useState<Record<string, string>>({});
  const { model: liveModel, change: changeModel, apply: applyModel, clearKey: clearModelKey } = useExtensionModel(view, edits);
  const modelRef = useRef(liveModel);
  modelRef.current = liveModel;
  const [copiedId, setCopiedId] = useState<string>();
  const copiedTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const triggerCopy = useCallback((action: UIAction): Promise<boolean> => {
    if (!action.copy) return Promise.resolve(false);
    return runCopyAction(action.copy).then((ok) => {
      if (ok && mountedRef.current) {
        setCopiedId(action.id);
        clearTimeout(copiedTimer.current);
        copiedTimer.current = setTimeout(() => { if (mountedRef.current) setCopiedId(undefined); }, 1600);
      }
      return ok;
    });
  }, []);
  const nextSheetId = useRef(0);
  const [sheet, setSheet] = useState<{ id: number; ui: string; state?: string; title?: string; drawnTitle?: string } | null>(null);
  const viewManager = shown ? shown.manager : manager;
  const cacheManager = shown?.cacheManager ?? viewManager;
  const linkManager = linkOwner ?? viewManager;
  const patchItems = (items: UIItem[]) => {
    setShownView((cur) => cur?.key === targetKey ? { ...cur, view: patchView(cur.view, items) } : cur);
  };
  const [failure, setFailure] = useState<{ message: string; checkSetup: boolean; notFound: boolean; attempt: number }>();
  const error = failure?.message;
  const [unsupported, setUnsupported] = useState<string | true>();
  const showUnsupported = (e: ApiError) => {
    setUnsupported(e.code === "unsupported_client" ? e.message : true);
    onUnsupported?.();
  };
  const [loading, setLoading] = useState(false);
  const values = useMemo(() => ({ ...fieldValues(view), ...edits }), [view, edits]);
  const [busy, setBusy] = useState("");
  const [uploading, setUploading] = useState<UploadProgress | null>(null);
  const busyReqRef = useRef(0);
  const loadReqRef = useRef(0);
  // `done`: told whether the action asked about was done (a code component's act waits for it)
  const [confirming, setConfirming] = useState<{ action: UIAction; destructive: boolean; values?: Record<string, string>; control?: { c: UIRowControl; value: string }; done?: (ok: boolean) => void } | null>(null);
  const confirmingRef = useRef(confirming);
  confirmingRef.current = confirming;
  // UI version 6: a control's value the user chose, by its name, shown until the extension's answer is drawn; the ones on
  // their way more than a second (a small spinner); each control's request on its way and the latest change made meanwhile
  const [controls, setControls] = useState<Record<string, string>>({});
  const [slow, setSlow] = useState<Record<string, boolean>>({});
  const flight = useRef(new Map<string, { timer: ReturnType<typeof setTimeout>; queued?: { c: UIRowControl; value: string } }>());
  const [drawnAt, setDrawnAt] = useState(0);
  const [query, setQuery] = useState(""); // the search box as typed
  const stateRef = useRef<string | undefined>(top.state);
  const drawnRef = useRef(false); // a view has been drawn
  const gap = useRef<{ tries: number; timer?: ReturnType<typeof setTimeout> }>({ tries: 0 }); // failed draws in a row, and the next try
  const asked = useRef(0);
  const visitRef = useRef(0);
  const inFlightRef = useRef(false);
  const refreshPending = useRef(false);
  const mountedRef = useRef(true);
  const isCurrentPage = (
    expectedKey: string,
    expectedId: number | undefined,
    expectedVisit: number,
    expectedTarget: string,
  ) =>
    mountedRef.current
    && owner === credentialOwner()
    && visitRef.current === expectedVisit
    && targetKeyRef.current === expectedTarget
    && pageKeyRef.current === expectedKey
    && stackRef.current.at(-1)?.id === expectedId;
  const mode = pages ?? (compact || embedded ? "open" : "stack");
  useLayoutEffect(() => {
    mountedRef.current = true;
    const live = flight.current;
    return () => {
      mountedRef.current = false;
      visitRef.current += 1;
      asked.current += 1;
      loadReqRef.current += 1;
      inFlightRef.current = false;
      live.forEach((f) => clearTimeout(f.timer));
      live.clear();
      clearTimeout(gap.current.timer);
      clearTimeout(copiedTimer.current);
      if (confirmingRef.current) {
        const pending = confirmingRef.current;
        confirmingRef.current = null;
        pending.done?.(false);
      }
    };
  }, []);
  useEffect(() => onDepth?.(depth), [depth, onDepth]);

  // the first page follows the props (a different extension or page opened in the same place)
  const propKey = `${extension}\0${ui}\0${firstState ?? ""}`;
  const lastPropKey = useRef(propKey);
  useEffect(() => {
    if (lastPropKey.current === propKey) return;
    lastPropKey.current = propKey;
    visitRef.current += 1;
    asked.current += 1;
    poppingRef.current = null;
    usedRememberedRef.current = Boolean(!firstState && rememberedState);
    retriedWithoutRememberedRef.current = false;
    const startState = firstState || rememberedState;
    const entry: StackEntry = { id: ++nextEntryId.current, ui, ...(startState ? { state: startState } : {}), ...(firstState ? { initialState: firstState } : {}) };
    const next = [entry];
    stackRef.current = next;
    pageKeyRef.current = `${entry.id}\n1\n${entry.ui}`;
    setStack(next);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [propKey, ui, firstState]);

  // keep: drawn again for the same thing, the fields typed into stay as typed
  const show = (
    v: UIView,
    manager: string | undefined,
    keep = false,
    expectedKey = pageKeyRef.current,
    expectedId = stackRef.current.at(-1)?.id,
    expectedVisit = visitRef.current,
    expectedTarget = targetKeyRef.current,
    cacheOwner?: string,
  ) => {
    const current = stackRef.current;
    const lastIdx = current.length - 1;
    const curTop = current[lastIdx];
    if (!curTop || !isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) return;
    // drawn again for the same page: the diffs loaded since stay (UI version 5)
    setShownView((cur) => {
      const previous = keep && cur?.key === expectedTarget ? cur.view : null;
      const view = previous?.no_cache && !v.no_cache ? v : keepLoaded(previous, v);
      return { key: expectedTarget, manager, view, cacheManager: cacheOwner };
    });
    const before = keep ? viewNow.current : null;
    setEdits((old) => refreshedEdits(before, v, old));
    const nextState = v.state ?? curTop.initialState;
    stateRef.current = nextState;
    const nextTitle = v.title || curTop.title;
    if (curTop.state !== nextState || curTop.title !== nextTitle) {
      const updated: StackEntry = { id: curTop.id, ui: curTop.ui };
      if (curTop.initialState !== undefined) updated.initialState = curTop.initialState;
      if (nextState !== undefined) updated.state = nextState;
      if (nextTitle !== undefined) updated.title = nextTitle;
      const nextStack = [...current.slice(0, lastIdx), updated];
      stackRef.current = nextStack;
      setStack(nextStack);
    }
    drawnRef.current = true;
    gap.current.tries = 0;
    if (current.length === 1) usedRememberedRef.current = false;
    // a control's choice stays only while its request is on its way: once answered, what the extension draws is shown
    setControls((c) => keepFlying(c, flight.current));
    if (!keep) setQuery(v.search?.value ?? "");
    setFailure(undefined);
    setUnsupported(undefined);
    setDrawnAt(Date.now());
  };
  // Every request that draws the whole view (a draw, a press, a search) takes the next number when it leaves: an answer
  // whose number is not the latest any more is older than what was asked since (a press, another page, the next search)
  // and is not drawn, nor its error shown (#4931).
  const load = useCallback((keep?: boolean) => {
    refreshPending.current = false;
    clearTimeout(gap.current.timer);
    const mine = ++asked.current;
    const loadMine = ++loadReqRef.current;
    const expectedKey = pageKey;
    const expectedId = top.id;
    const expectedVisit = visitRef.current;
    const expectedTarget = targetKey;
    // Health requests go to the default manager without a header. Its confirmed owner is only for the view cache.
    const health = extension === HEALTH_INTAKE_UI;
    const cacheOwner = health ? confirmedDefaultManager() : undefined;
    const drawManager = health ? undefined : manager ?? (defaultKnown() ? defaultManager() : undefined);
    inFlightRef.current = true;
    setLoading(true);
    renderUI(extension, top.ui, context, stateRef.current, drawManager, client)
      .then((v) => mine === asked.current && isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)
        && show(v, drawManager, keep === true, expectedKey, expectedId, expectedVisit, expectedTarget, cacheOwner))
      .catch((e) => {
        if (!isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) return;
        if (currentWorkspace.current && accessLost(e)) return currentWorkspace.current.revoke();
        if (mine !== asked.current) return;
        if (
          !drawnRef.current && depth === 1 && usedRememberedRef.current && !retriedWithoutRememberedRef.current
          && !isUnsupported(e) && shouldFallbackFromRememberedState(e)
        ) {
          retriedWithoutRememberedRef.current = true;
          usedRememberedRef.current = false;
          onRememberedStateFailed?.(drawManager);
          stateRef.current = undefined;
          const current = stackRef.current;
          if (current.length === 1 && current[0].state !== undefined) {
            const cleared: StackEntry = { id: current[0].id, ui: current[0].ui };
            if (current[0].title !== undefined) cleared.title = current[0].title;
            stackRef.current = [cleared];
            setStack([cleared]);
          }
          load();
          return;
        }
        if (isUnsupported(e)) showUnsupported(e);
        else if (onMissing && e instanceof ApiError && e.status === 404 && depth === 1) onMissing();
        else if (onFailed && !drawnRef.current) onFailed(e);
        else {
          // Beside a conversation, out of reach for a moment (the server or its assistant restarts): what is drawn stays
          // and it asks again by itself, saying so only when that goes on.
          if (context?.conversation && outOfReach(e)) {
            const tries = gap.current.tries++;
            gap.current.timer = setTimeout(() => load(keep === true || drawnRef.current), jitteredDelay(Math.min(500 * 2 ** tries, 15_000)));
            if (tries < QUIET_TRIES) return;
          }
          const notFound = !drawnRef.current && depth === 1 && e instanceof ApiError && e.status === 404;
          setFailure({ message: errorText(e), attempt: mine, notFound, checkSetup: notFound && setupOwner !== undefined && !httpOnlyUI(extension) });
          setDrawnAt(Date.now()); // a failed refresh waits a whole interval too
        }
      })
      .finally(() => {
        if (loadMine === loadReqRef.current) {
          inFlightRef.current = false;
          if (mountedRef.current) setLoading(false);
        }
      });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [extension, pageKey, ctxKey, manager, client, owner, conversationPanel]);
  // a new page (pushed, popped, another one): its own state, a fresh view
  useEffect(() => {
    visitRef.current += 1;
    gap.current.tries = 0;
    stateRef.current = top.state;
    drawnRef.current = false;
    flight.current.forEach((f) => clearTimeout(f.timer));
    flight.current.clear();
    if (confirmingRef.current) {
      const pending = confirmingRef.current;
      confirmingRef.current = null;
      pending.done?.(false);
      setConfirming(null);
    }
    busyReqRef.current = 0;
    setBusy("");
    setControls({});
    setSlow({});
    setShownView(null);
    setFailure(undefined);
    setUnsupported(undefined); // "nothing here" was the page before's answer
    load();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [load]);
  const wide = wideView(view);
  useEffect(() => {
    if (view) onWide?.(wide);
  }, [wide, view, onWide]);
  const viewTitle = view && depth === 1 ? view.title : null;
  useEffect(() => {
    if (viewTitle !== null) onTitle?.(viewTitle);
  }, [viewTitle, onTitle]);
  // the first page as the extension drew it, unless its fields hold what was typed and not sent (a redraw keeps them)
  const valuesNow = useRef(values);
  valuesNow.current = values;
  useEffect(() => {
    if (!view || !onView) return;
    if (view.no_cache) {
      onView(view, UI_VERSION, cacheManager, top.ui);
    } else if (depth === 1) {
      const unchanged = Object.entries(fieldValues(view)).every(([name, value]) => (valuesNow.current[name] ?? value) === value);
      if (unchanged) onView(view, UI_VERSION, cacheManager);
    }
  }, [view, depth, top.ui, onView, cacheManager]);
  useRefresh(active && !busy ? refreshDelay(view) : 0, drawnAt, () => {
    if (!busy && !inFlightRef.current) load(true);
  });
  const refresh = () => {
    if (!active || busy || inFlightRef.current) refreshPending.current = true;
    else load(true);
  };
  useEffect(() => {
    if (refreshPending.current && active && !busy && !loading) load(true);
  }, [active, busy, loading, load]);
  useInvalidate(
    viewManager ?? (defaultId || undefined),
    extension,
    top.ui,
    refresh,
    // Skip the initial non-resumed hello while the first draw started before hello is already in flight.
    () => !drawnRef.current && inFlightRef.current,
  );
  const drawnFor = useRef(revision);
  useEffect(() => {
    if (drawnFor.current === revision) return;
    drawnFor.current = revision;
    if (drawnRef.current) refresh();
  }, [revision, load]);

  // the browser's back pops a page pushed here (a full page only: a section or a card never holds one)
  const historied = !navigation && (withHistory ?? (!embedded && !compact && mode === "stack"));
  useEffect(() => {
    if (!historied) return;
    const onPop = (e: PopStateEvent) => {
      poppingRef.current = null;
      const at = typeof (e.state as { extPage?: unknown } | null)?.extPage === "number" ? (e.state as { extPage: number }).extPage : 1;
      const current = stackRef.current;
      if (at >= current.length) return;
      const next = current.slice(0, Math.max(1, at));
      const nextTop = next[next.length - 1];
      visitRef.current += 1;
      asked.current += 1;
      stackRef.current = next;
      pageKeyRef.current = `${nextTop.id}\n${next.length}\n${nextTop.ui}`;
      setStack(next);
    };
    addEventListener("popstate", onPop);
    return () => {
      poppingRef.current = null;
      removeEventListener("popstate", onPop);
    };
  }, [historied]);

  const push = (p: UIPush) => {
    if (p.presentation === "sheet") {
      if (openPage?.(p)) return;
      const curTop = stackRef.current[stackRef.current.length - 1];
      setSheet({
        id: ++nextSheetId.current,
        ui: p.ui || curTop.ui,
        ...(p.state !== undefined ? { state: p.state } : {}),
        ...(p.title ? { title: p.title } : {}),
      });
      return;
    }
    if (openPage?.(p)) return;
    if (navigation) { navigation.push(p); return; }
    const current = stackRef.current;
    const curTop = current[current.length - 1];
    if (mode === "open") {
      navigate(pageHref(extension, p.ui || curTop.ui, p.state));
      return;
    }
    const pushed = pushPage(current, p, curTop.ui);
    const next: StackEntry[] = pushed.map((entry, idx) =>
      idx === pushed.length - 1
        ? { ...entry, id: ++nextEntryId.current, ...(entry.state !== undefined ? { initialState: entry.state } : {}) }
        : current[idx] ?? { ...entry, id: ++nextEntryId.current, ...(entry.state !== undefined ? { initialState: entry.state } : {}) },
    );
    const nextTop = next[next.length - 1];
    visitRef.current += 1;
    asked.current += 1;
    poppingRef.current = null;
    if (historied && next.length > current.length) {
      // Pushing onto this stack from inside an open overlay (e.g. a Full screen map/graph stop) replaces the
      // overlay's entry without its markers so closing the overlay does not immediately history.back() off the new page.
      const nextState = { ...(withoutOverlayState(history.state) ?? {}), extPage: next.length };
      if (takeOverlayEntry()) history.replaceState(navStateForInPage(nextState, location.href, false), "", location.href);
      else history.pushState(navStateForInPage(nextState, location.href, true), "", location.href);
    }
    stackRef.current = next;
    pageKeyRef.current = `${nextTop.id}\n${next.length}\n${nextTop.ui}`;
    setStack(next);
  };
  const pop = () => {
    if (navigation) { navigation.pop(); return; }
    const current = stackRef.current;
    if (current.length <= 1) {
      onClose?.();
      return;
    }
    if (historied) {
      if (poppingRef.current === current.length) return;
      poppingRef.current = current.length;
      history.back(); // the popstate above takes the page off
    } else {
      const next = current.slice(0, -1);
      const nextTop = next[next.length - 1];
      visitRef.current += 1;
      asked.current += 1;
      stackRef.current = next;
      pageKeyRef.current = `${nextTop.id}\n${next.length}\n${nextTop.ui}`;
      setStack(next);
    }
  };

  // an action with upload (docs/extensions/extensions.md "Files from the user"): the picker opens inside the press, the
  // files are checked against the page's declaration, uploaded with their progress shown, then the action goes with them
  const pickAndUpload = async (action: UIAction, extra?: Record<string, string>): Promise<boolean> => {
    const spec = knownPlace(extension, top.ui, viewManager)?.upload;
    if (!spec) {
      toast(t("settings-extensionview.upload_unavailable"), "error");
      return false;
    }
    const files = await pickFiles(spec);
    if (!files.length || !mountedRef.current) return false;
    const problem = uploadProblem(spec, files);
    if (problem) {
      toast(problem, "error");
      return false;
    }
    setBusy(action.id);
    let ids: string[];
    try {
      ids = await uploadFiles(extension, top.ui, files, { manager: viewManager, onProgress: (p) => { if (mountedRef.current) setUploading(p); } });
    } catch (e) {
      if (workspace && mountedRef.current && accessLost(e)) { workspace.revoke(); return false; }
      if (mountedRef.current) toast(t("settings-extensionview.upload_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (mountedRef.current) {
        setUploading(null);
        setBusy("");
      }
    }
    return run(action, extra, ids);
  };
  // Evaluate carried bindings against the model that is current when the request is made, not an older callback closure.
  const carriedValues = (action: UIAction) => evaluateActionValues(action.values, modelRef.current ?? {});

  // resolves to whether the action was done: false when it did not go (a field not a number) or failed
  const run = async (action: UIAction, extra?: Record<string, string>, uploads?: string[]): Promise<boolean> => {
    if (action.copy) return triggerCopy(action);
    if (action.upload && !uploads) return pickAndUpload(action, extra);
    const selected = ++selection.current;
    if (action.set) return applyModel(action.set);
    // A full page may open an existing Persona session or to-do (#14617): route locally, like an assistant card.
    // The hub only keeps session and task targets on extension pages; other forms still go through ui.action.
    if (action.open) {
      const to = openTarget(action.open);
      if (to?.kind === "ext-terminal" && to.extension !== extension) {
        toast(t("ui-assistantcard.cannot_open"), "error");
        return false;
      }
      openTargetOf(action.open, linkManager);
      return true;
    }
    if (action.push) {
      push(action.push);
      return true;
    }
    // the fields' values (when it submits), what the component sends, then what the action carries (UI version 4)
    const own = carriedValues(action);
    const merged = { ...(action.submit ? submitValues(view, values) : {}), ...extra, ...own };
    const sent = action.submit || extra || action.values ? merged : undefined;
    if (sent && view) {
      const bad = view.sections.flatMap((s) => s.items).find((it) => it.type === "field" && it.kind === "number" && it.name && numberProblem(sent[it.name] ?? ""));
      if (bad) {
        toast(t("settings-extensionview.not_a_number", { field: bad.label || bad.name || "" }), "error");
        return false;
      }
    }
    const mine = ++asked.current;
    if (inFlightRef.current) {
      loadReqRef.current += 1;
      inFlightRef.current = false;
      setLoading(false);
    }
    const returnTarget = captureReturnTarget();
    busyReqRef.current = mine;
    setBusy(action.id);
    const actionOwner = viewManager ?? defaultManager();
    const expectedKey = pageKey;
    const expectedId = top.id;
    const expectedVisit = visitRef.current;
    const expectedTarget = targetKey;
    try {
      const r = pageOutcome(await actUI(extension, top.ui, action.id, { context, state: stateRef.current, values: sent, manager: viewManager, client, uploads }), context?.item, extension);
      // Do not apply view updates or trigger navigation/open/pop/reload side effects after unmount or page switch.
      const sameEntry = isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget);
      if (!sameEntry || (r.conversation && selected !== selection.current)) return false;
      // what it says to do is still done; the view it answers only while nothing was asked since
      const latest = mine === asked.current;
      if (r.view && latest) show(r.view, viewManager, !!r.conversation || !!(extra && "q" in extra), expectedKey, expectedId, expectedVisit, expectedTarget);
      if (r.items && latest) patchItems(r.items);
      if (r.toast) toast(r.toast, "ok");
      if (r.conversation) openConversation?.(r.conversation, returnTarget);
      if (r.url) openLink(r.url, undefined, linkManager);
      if (r.track) navigate(r.track);
      if (r.source) onOpenSource?.();
      if (r.settings) openOwnExtensionSettings(extension, actionOwner, r.settings, client);
      // the subscription pages' Set Up with … (persona://ask): the text to the assistant's main conversation, which opens
      if (r.ask) askAssistant(r.ask, actionOwner);
      if (r.compose) composeAssistant(r.compose);
      if (r.push) push(r.push);
      if (r.pop) pop();
      if (r.reload && !r.push && !r.pop && isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) load(!action.submit);
      return true;
    } catch (e) {
      if (!isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) return false;
      if (workspace && accessLost(e)) { workspace.revoke(); return false; }
      // an older one's "unsupported" does not take away a view drawn since; a press that failed still says so
      if (isUnsupported(e)) {
        if (mine === asked.current) showUnsupported(e);
      } else toast(t("settings-extensionview.action_failed", { error: errorText(e) }), "error");
      return false;
    } finally {
      if (mountedRef.current && busyReqRef.current === mine) setBusy("");
    }
  };
  // an action that does not hold the page (UI version 5: a diff's lines, a viewed mark, a diff loaded as it comes near):
  // its components go in place, a new view is shown as a redraw; it says what was answered, null when it failed
  const fetchQuiet = useCallback(
    async (action: UIAction, extra?: Record<string, string>) => {
      // it does not take a number (it does not make a draw on its way older), but its view is not drawn over a newer one
      const at = asked.current;
      const expectedKey = pageKey;
      const expectedId = top.id;
      const expectedVisit = visitRef.current;
      const expectedTarget = targetKey;
      try {
        const r = await actUI(extension, top.ui, action.id, { context, state: stateRef.current, values: { ...extra, ...carriedValues(action) }, manager: viewManager, client });
        if (!isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) return null;
        if (r.items?.length) patchItems(r.items);
        if (r.view && at === asked.current) show(r.view, viewManager, true, expectedKey, expectedId, expectedVisit, expectedTarget);
        if (r.toast) toast(r.toast, "ok");
        return r;
      } catch (e) {
        if (currentWorkspace.current && accessLost(e) && isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) {
          currentWorkspace.current.revoke();
          return null;
        }
        if (isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) toast(t("settings-extensionview.action_failed", { error: errorText(e) }), "error");
        return null;
      }
    },
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [extension, pageKey, ctxKey, viewManager, client, owner, conversationPanel],
  );
  // UI version 6: a control changed (docs/extensions/extensions.md "UI version 6" "Controls"). The new value shows at once; one
  // request per control is on its way at a time, a change made meanwhile goes after it (the latest only). The answer's
  // view or items say what the control is now; an empty answer draws the page again; a failure puts the extension's
  // last value back and says why. A redraw meanwhile (invalidate, refresh) keeps the user's value until its own answer.
  const sendControl = async (c: UIRowControl, value: string) => {
    const selected = ++selection.current;
    const returnTarget = captureReturnTarget();
    const entry: { timer: ReturnType<typeof setTimeout>; queued?: { c: UIRowControl; value: string } } = {
      timer: setTimeout(() => {
        if (mountedRef.current && flight.current.get(c.name) === entry) setSlow((x) => ({ ...x, [c.name]: true }));
      }, 1000),
    };
    flight.current.set(c.name, entry);
    const at = asked.current;
    const expectedKey = pageKey;
    const expectedId = top.id;
    const expectedVisit = visitRef.current;
    const expectedTarget = targetKey;
    let r: ReturnType<typeof pageOutcome> | null = null;
    let failed: unknown = null;
    try {
      r = pageOutcome(await actUI(extension, top.ui, c.action.id, { context, state: stateRef.current, values: { ...carriedValues(c.action), [c.name]: value }, manager: viewManager, client }), context?.item, extension);
    } catch (e) {
      failed = e;
    }
    clearTimeout(entry.timer);
    if (flight.current.get(c.name) === entry) flight.current.delete(c.name);
    if (!isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget)) return;
    setSlow((x) => without(x, c.name));
    if (workspace && accessLost(failed)) return workspace.revoke();
    if (failed !== null) toast(t("settings-extensionview.action_failed", { error: errorText(failed) }), "error");
    // changed again while this one was on its way: the latest goes now, and stays shown (unless leaving this page)
    if (entry.queued && !r?.push && !r?.pop) void sendControl(entry.queued.c, entry.queued.value);
    else if (!r) setControls((x) => without(x, c.name)); // failed: the extension's last value again
    if (!r || (r.conversation && selected !== selection.current)) return;
    const applied = (!!r.view && at === asked.current) || !!r.items;
    if (r.view && at === asked.current) show(r.view, viewManager, true, expectedKey, expectedId, expectedVisit, expectedTarget);
    if (r.items) patchItems(r.items);
    if (applied && !entry.queued) setControls((x) => without(x, c.name));
    if (r.toast) toast(r.toast, "ok");
    if (r.conversation) openConversation?.(r.conversation, returnTarget);
    if (r.url) openLink(r.url, undefined, linkManager);
    if (r.push) push(r.push);
    if (r.pop) pop();
    if (!r.push && !r.pop && isCurrentPage(expectedKey, expectedId, expectedVisit, expectedTarget) && (r.reload || (r.view && at !== asked.current && !inFlightRef.current))) load(true);
  };
  const applyControl = (c: UIRowControl, value: string) => {
    setControls((x) => ({ ...x, [c.name]: value }));
    const on = flight.current.get(c.name);
    if (on) on.queued = { c, value };
    else void sendControl(c, value);
  };
  const confirmTextFor = (action: UIAction): string => {
    if (action.confirm?.trim()) return action.confirm;
    if (action.open) {
      const to = openTarget(action.open);
      if (to?.kind === "terminal") return t("settings-extensionview.confirm_open_terminal", { machine: to.mid });
      if (to?.kind === "ext-terminal") return t("settings-extensionview.confirm_open_ext_terminal", { extension: to.extension, target: to.target });
    }
    return "";
  };
  const changeControl = (c: UIRowControl, value: string) => {
    if (c.disabled) return;
    // asked first when the action says so; cancelled, nothing changed
    if (confirmTextFor(c.action)) setConfirming({ action: c.action, destructive: false, control: { c, value } });
    else applyControl(c, value);
  };
  // a hub picture that does not load may have outlived its token (15 minutes): the page is drawn again, which signs
  // anew; at most once a minute, so a picture that is gone for good does not keep drawing the page
  const imageRedraw = useRef(0);
  const imageFailed = () => {
    if (Date.now() - imageRedraw.current < 60_000 || busy) return;
    imageRedraw.current = Date.now();
    load(true);
  };
  const [keysOpen, setKeysOpen] = useState(false);
  const isReview = !compact && !embedded && reviewing(view);
  const press = (action: UIAction, destructive = false) => {
    if (action.copy) {
      void triggerCopy(action);
      return;
    }
    if (busy) return;
    if (action.confirm?.trim() || requiresOpenConfirmation(action.open)) setConfirming({ action, destructive });
    else void run(action);
  };
  // a code hosting component's action (UI version 4): with its own values (a path, a line, a comment), confirmed first
  // when it says so. It resolves to whether it was done (false: busy, cancelled at the confirmation or failed), so a
  // box clears what was typed only once the extension has taken it.
  const act = (action: UIAction, extra?: Record<string, string>): Promise<boolean> => {
    if (action.copy) return triggerCopy(action);
    if (busy) return Promise.resolve(false);
    if (action.confirm?.trim() || requiresOpenConfirmation(action.open)) return new Promise((done) => setConfirming({ action, destructive: false, values: extra, done }));
    return run(action, extra);
  };
  const cancelConfirm = () => {
    const pending = confirmingRef.current;
    if (!pending) return;
    confirmingRef.current = null;
    pending.done?.(false);
    setConfirming(null);
  };
  // a segmented acts as soon as another choice is made: its own value goes along (the rest only when it submits)
  const choose = (item: UIItem, value: string) => {
    if (busy || !item.name || !item.action) return;
    setEdits((old) => ({ ...old, [item.name!]: value }));
    void run(item.action, { [item.name]: value });
  };
  // the search box, the filter and "Load more" send what the list is narrowed to: the text typed and the filter's choice
  const listValues = (): Record<string, string> => ({
    ...(view?.search ? { q: query } : {}),
    ...(view?.tabs ? { [view.tabs.name]: values[view.tabs.name] ?? view.tabs.value } : {}),
    ...(view?.filter ? { [view.filter.name]: values[view.filter.name] ?? view.filter.value ?? view.filter.choices[0]?.value ?? "" } : {}),
  });
  const more = useCallback((m: UIMore) => {
    if (!busy) void run(m.action, listValues());
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [busy, view, query, values]);
  // typed into the search box: asked 0.3 s after the last key
  const searched = useRef(query);
  useEffect(() => {
    const s = view?.search;
    if (!s || query === searched.current) return;
    const timer = setTimeout(() => {
      searched.current = query;
      void run(s.action, listValues());
    }, 300);
    return () => clearTimeout(timer);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query]);
  useEffect(() => {
    searched.current = view?.search?.value ?? "";
  }, [pageKey, view?.search?.value]);

  const closeSheet = useCallback(() => setSheet(null), []);
  const handleSheetTitle = useCallback((nextTitle: string | undefined) => {
    setSheet((cur) => (cur ? { ...cur, drawnTitle: nextTitle } : null));
  }, []);

  const below = depth > 1 ? stack[depth - 2].title || (depth === 2 ? title : undefined) || t("settings-extensionview.back") : "";
  const back = depth > 1 && (
    <div className="-mb-3 flex items-center px-1">
      <Button tone="quiet" icon="chevronLeft" onClick={pop} className="-ml-2 max-w-full">
        <span className="truncate">{below}</span>
      </Button>
    </div>
  );
  if (unsupported) {
    if (embedded || compact) return null;
    const nothing = (
      <p role="status" className="rounded-card bg-surface px-4 py-6 text-center text-meta text-ink-3 shadow-card">
        {unsupported === true ? t("settings-extensionview.nothing_here") : unsupported}
      </p>
    );
    // a pushed page that has nothing still goes back to the page below
    return back ? <div className="flex flex-col gap-6">{back}{nothing}</div> : nothing;
  }

  // a page that opens with a header (UI version 4) of the same title has its big title there: not said twice
  const first = firstVisibleItem(view, liveModel);
  const titled = view?.title || top.title || (depth === 1 ? title : undefined);
  const heading = first?.type === "header" && first.title === titled ? undefined : titled;
  const light = embedded || compact;
  const drawSections = (currentView: UIView) => {
    const resolvedView = currentView === view ? resolveViewBindings(currentView, liveModel) : currentView;
    const sectionProps: ExtensionSectionsProps = {
      view: resolvedView,
      model: currentView === view ? liveModel : currentView.model,
      onModelChange: currentView === view ? (key, value) => { selection.current++; changeModel(key, value); } : undefined,
      composerDraft: (item) => {
        const key = composerKey(item);
        return { value: edits[key] ?? item.value ?? "", setValue: (value) => setEdits((old) => ({ ...old, [key]: value })) };
      },
      embedded,
      compact,
      values,
      setValue: (key, value) => {
        setEdits((old) => ({ ...old, [key]: value }));
        const boundField = currentView.sections
          .flatMap((s) => s.items)
          .find((it) => it.type === "field" && it.name === key && it.kind !== "secret" && it.bind);
        if (boundField?.bind) clearModelKey(boundField.bind);
      },
      busy,
      chosen: copiedId,
      onPress: press,
      onChoose: choose,
      onMore: more,
      onAct: act,
      controls,
      slow,
      onControl: changeControl,
      onImageFailed: imageFailed,
    };
    const Sections = renderSections;
    const content = Sections ? <Sections {...sectionProps} /> : <ViewSections {...sectionProps} />;
    return <SectionsBoundary key={`${targetKey}/${pageKey}`} resetKey={currentView}>{content}</SectionsBoundary>;
  };
  const formRestrained = !light && isFormStackView(view);
  return (
    <div ref={pageRoot} data-form-layout={formRestrained ? "restrained" : undefined} className={cx("flex flex-col", compact ? "gap-1" : embedded ? "gap-3" : "gap-6", formRestrained && "mx-auto w-full max-w-[760px]")}>
      <RefreshAnchor root={pageRoot} view={view} />
      {back}
      {uploading && (
        <div role="status" data-upload-progress className="flex flex-col gap-1.5 rounded-card bg-surface px-4 py-3 shadow-card">
          <p className="truncate text-label text-ink-2">
            {t("settings-extensionview.uploading", { name: uploading.name, percent: uploading.total ? Math.floor((uploading.sent / uploading.total) * 100) : 100 })}
          </p>
          <div className="h-1 overflow-hidden rounded-full bg-field">
            <div className="h-full rounded-full bg-accent transition-[width]" style={{ width: `${uploading.total ? (uploading.sent / uploading.total) * 100 : 100}%` }} />
          </div>
        </div>
      )}
      {!light && (!bare || depth > 1) && heading && (
        <div className="flex items-center gap-2 px-1">
          <h2 className="min-w-0 flex-1 truncate text-card-title font-semibold text-ink">{heading}</h2>
          {loading && view && <Spinner />}
        </div>
      )}
      {view?.tabs && (
        <Tabs
          tabs={view.tabs}
          value={values[view.tabs.name] ?? view.tabs.value}
          busy={busy}
          onChoose={(v) => {
            const tb = view.tabs!;
            if (busy || v === (values[tb.name] ?? tb.value)) return;
            setEdits((old) => ({ ...old, [tb.name]: v }));
            void run(tb.action, { ...listValues(), [tb.name]: v });
          }}
        />
      )}
      {view && (view.search || view.filter) && (
        <SearchFilterBar
          search={view.search}
          filter={view.filter}
          query={query}
          filterValue={view.filter ? values[view.filter.name] ?? view.filter.value ?? view.filter.choices[0]?.value ?? "" : ""}
          compact={compact}
          busy={busy}
          onQuery={setQuery}
          onFilter={(next) => {
            const f = view.filter!;
            setEdits((old) => ({ ...old, [f.name]: next }));
            void run(f.action, { ...listValues(), [f.name]: next });
          }}
        />
      )}
      {!view && !error && (placeholder ?? (
        <div className={cx(compact ? "px-4 py-3" : embedded ? "py-2" : "rounded-card bg-surface px-4 py-3 shadow-card")}>
          <Loading />
        </div>
      ))}
      {error && compact && (
        <div className="flex items-center gap-2 px-4 py-2.5">
          <p className="min-w-0 flex-1 truncate text-label text-red" title={error}>
            {view ? t("settings-extensionview.update_failed_inline", { error }) : t("settings-extensionview.draw_failed_inline", { error })}
          </p>
          <Button tone="quiet" icon="retry" busy={loading} onClick={() => load()}>
            {t("settings-extensionview.retry")}
          </Button>
        </div>
      )}
      {error && !compact && (
        <ExtensionSetupNotice key={JSON.stringify([failure.attempt, setupOwner])} check={failure.checkSetup} extension={extension} manager={setupOwner || undefined}>
          {failure.notFound && missingView ? missingView : (
            <div className={cx("flex flex-col items-center gap-2 px-6 text-center", embedded ? "rounded-control bg-inset py-4 shadow-hairline" : "rounded-card bg-surface py-8 shadow-card")}>
              <span className="flex size-9 items-center justify-center rounded-[10px] bg-red-tint text-red">
                <Icon name="extension" size={16} />
              </span>
              <p className="text-meta font-medium text-ink">{view ? t("settings-extensionview.update_failed") : t("settings-extensionview.draw_failed")}</p>
              <p className="max-w-[420px] text-label leading-relaxed break-words text-ink-3 select-text">{error}</p>
              <Button tone="secondary" icon="retry" busy={loading} onClick={() => load()}>
                {t("settings-extensionview.retry")}
              </Button>
            </div>
          )}
        </ExtensionSetupNotice>
      )}
      {view && (
        <ReviewProvider view={isReview ? view : null} page={pageKey} fetch={fetchQuiet}>
          {isReview && <ReviewToolbar view={view} onHelp={() => setKeysOpen(true)} />}
          {drawSections(view)}
          {isReview && (
            <>
              <ReviewBar view={view} act={act} busy={busy} />
              <ReviewKeys onHelp={() => setKeysOpen(true)} />
              <KeysHelp open={keysOpen} onClose={() => setKeysOpen(false)} />
            </>
          )}
        </ReviewProvider>
      )}
      {confirming && (
        <Dialog
          open
          onClose={cancelConfirm}
          width={400}
          title={t("settings-extensionview.confirm_title")}
          footer={
            <>
              <Button tone="quiet" onClick={cancelConfirm}>
                {t("common.cancel")}
              </Button>
              <Button
                tone={confirming.destructive ? "danger" : "primary"}
                onClick={() => {
                  const pending = confirmingRef.current;
                  if (!pending) return;
                  confirmingRef.current = null;
                  setConfirming(null);
                  const { action: a, values: v, control, done } = pending;
                  if (control) applyControl(control.c, control.value);
                  else void run(a, v).then((ok) => done?.(ok));
                }}
              >
                {t("settings-extensionview.ok")}
              </Button>
            </>
          }
        >
          <p className="text-meta leading-relaxed whitespace-pre-line break-words text-ink-2">{confirmTextFor(confirming.action)}</p>
        </Dialog>
      )}
      {sheet && (
        <ExtensionSheet
          open
          title={sheet.drawnTitle || sheet.title}
          onClose={closeSheet}
        >
          <LegacyExtensionUI
            key={sheet.id}
            extension={extension}
            ui={sheet.ui}
            state={sheet.state}
            title={sheet.title}
            context={placement}
            manager={viewManager}
            client={client}
            bare
            history={false}
            openPage={openPage}
            onTitle={handleSheetTitle}
            onClose={closeSheet}
          />
        </ExtensionSheet>
      )}
    </div>
  );
}

/** A view's search box and filter bar (UI version 3): shared between live and cached views so refresh swaps only data. */
function SearchFilterBar({
  search, filter, query, filterValue, compact, busy, onQuery, onFilter,
}: {
  search?: UISearch; filter?: UIFilter; query: string; filterValue: string; compact?: boolean; busy: string;
  onQuery: (v: string) => void; onFilter: (v: string) => void;
}) {
  return (
    <div className={cx("flex items-center gap-2", compact ? "px-4" : "px-0")}>
      {search && (
        <label className="relative min-w-0 flex-1">
          <Icon name="search" size={13} className="pointer-events-none absolute top-1/2 left-2.5 -translate-y-1/2 text-ink-3" />
          <input
            type="search"
            value={query}
            onChange={(e) => onQuery(e.target.value)}
            placeholder={search.placeholder || t("settings-extensionview.search")}
            aria-label={search.placeholder || t("settings-extensionview.search")}
            spellCheck={false}
            autoComplete="off"
            className={cx(inputClass, "pl-8")}
          />
        </label>
      )}
      {filter && (
        <select
          aria-label={filter.title || filter.name}
          value={filterValue}
          disabled={!!busy}
          onChange={(e) => onFilter(e.target.value)}
          className={cx(fieldBaseClass, "w-auto max-w-[200px] shrink-0")}
        >
          {filter.choices.map((c) => (
            <option key={c.value} value={c.value}>
              {c.title || c.value}
            </option>
          ))}
        </select>
      )}
      {busy && <Spinner />}
    </div>
  );
}

/** A view's tabs (UI version 4): the shared in-page tab bar (ui/Tabs.tsx, #24539) under the title. Choosing one runs the
 *  view's action, so the others wait while it runs, the chosen one with a spinner. */
function Tabs({ tabs, value, busy, onChoose }: { tabs: UITabs; value: string; busy: string; onChoose: (v: string) => void }) {
  return (
    <SharedTabs
      label={tabs.name}
      value={value}
      onChange={onChoose}
      items={tabs.items.map((it) => {
        const on = it.value === value;
        return {
          id: it.value,
          label: it.title || it.value,
          disabled: !!busy && !on,
          trailing: <>
            {it.badge && <span className="rounded-full bg-field px-1.5 text-[length:var(--extension-meta-size)] leading-[18px] font-medium text-ink-2 tabular-nums">{it.badge}</span>}
            {busy === tabs.action.id && on && <Spinner size={10} />}
          </>,
        };
      })}
    />
  );
}

/**
 * The extensions' sections on a launcher's page (placement launcher_section): one per extension whose gateway matches. A
 * extension that says this launcher is not its gateway (404 unsupported) leaves no trace; nothing listed, nothing drawn.
 */
export function LauncherExtensionSections({ launcher, machine }: { launcher: string; machine?: string }) {
  const [places, setPlaces] = useState<UIPlace[]>([]);
  useEffect(() => {
    let live = true;
    setPlaces([]);
    uiPlaces("launcher_section", launcher, machine).then(
      (l) => live && setPlaces(l),
      () => {}, // an older hub, or no extensions: no section
    );
    return () => {
      live = false;
    };
  }, [launcher, machine]);
  return (
    <>
      {places.map((u) => (
        <LauncherSection key={`${u.extension}/${u.id}`} place={u} launcher={launcher} machine={machine} />
      ))}
    </>
  );
}

function LauncherSection({ place, launcher, machine }: { place: UIPlace; launcher: string; machine?: string }) {
  const [gone, setGone] = useState(false);
  const context = useMemo(() => ({ launcher, machine }), [launcher, machine]);
  if (gone) return null;
  return (
    <div data-extension-section={`${place.extension}/${place.id}`}>
      <div className="mb-1 flex items-center gap-1.5 text-submeta font-medium text-ink-3">
        <Icon name="extension" size={11} className="shrink-0" />
        {place.title}
      </div>
      {/* the extension's own id scopes what a graph's `key` keeps (lib/extension-owner.tsx) */}
      <ExtensionOwnerScope owner={place.extension}>
        <ExtensionUI extension={place.extension} ui={place.id} context={context} embedded onUnsupported={() => setGone(true)} />
      </ExtensionOwnerScope>
    </div>
  );
}

/** Sends the subscription pages' Set Up with … text to the assistant's main conversation (Ask Persona), loading the
 *  outbox only then; a conversation that can't start says so. Inbox Sources' relationship view sends the same. */
export function askAssistant(text: string, assistantId: string) {
  const context = { credential: credentialOwner(), opId: uuid() };
  void import("../../lib/ask-persona")
    .then((m) => m.askPersonaOfWithContext(assistantId, text, context))
    .catch((e: unknown) => toast(t("settings-extensionview.action_failed", { error: errorText(e) }), "error"));
}

export function composeAssistant(text: string) {
  sendDraft("persona-new", { type: "replace", text });
  if (stripBase(location.pathname) !== "/persona/new") navigate("/persona/new");
}
