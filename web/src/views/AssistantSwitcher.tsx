// Once the hub answers with a roster, the sidebar's head names the current assistant. It opens a menu: the roster (with
// several assistants), the pages used now and then (Scheduled tasks, Knowledge, Machines, Settings), appearance, the
// other hubs and Disconnect. Adding another assistant stays in Settings › Assistants. The remembered identity keeps the static title
// while the roster loads or a temporary read fails. A hub without a roster keeps the earlier product row (AppMark,
// Persona and the hub's connection status) and its original menu.
// The current pick is kept per hub (lib/manager-choice.ts), including while its roster loads after a reload.
import { memo, useId, useLayoutEffect, useRef, useState } from "react";
import { t } from "../i18n";
import { errorText } from "../lib/api";
import { useAssistantIdentity } from "../lib/assistant-identity";
import { BREATHING, connStatus, phaseTone, type ConnPhase } from "../lib/connection";
import { chooseManager, useShownManager } from "../lib/manager-choice";
import { useManagerBadges } from "../lib/manager-attention";
import { loadRoster, managerHostName, managerOf, statusLine, switcherLine, switcherShowsSeveral, useRoster, type InstallCode, type Manager } from "../lib/managers";
import { refreshReadiness } from "../lib/readiness";
import { navigate, type Route } from "../lib/router";
import { routeAfterSwitch } from "../lib/persona-nav";
import { sameValue } from "../lib/stable-lines";
import { useStore } from "../lib/store";
import { AppMark } from "../ui/AppMark";
import { AssistantAvatar } from "../ui/AssistantAvatar";
import { cx, Spinner, toast, useNow } from "../ui/atoms";
import { Icon } from "../ui/icons";
import { useDeferredMenu } from "../ui/useDeferredMenu";
import { useDisconnect } from "./DisconnectBrowser";
import { hubMenuItems, useHubs } from "./hub-menu";
import { lazyDialog, lazyOverlay } from "./LazyOverlay";
import type { ShownCode } from "./ManagerInstall";
// Theme's system and cross-tab listeners are startup side effects; only the appearance rows move into the lazy chunk.
import "./theme";
import type { NavPage } from "./SidebarParts";

// New assistant and the install code open only on a click: their chunk (shared with Settings › Assistants) loads on the
// first open, not with the first screen (src/startup-preload.ts FIRST_SCREEN_BUDGET).
type CodeProps = { open: boolean; shown: ShownCode | null; onClose: () => void; onCode: (c: InstallCode, id: string) => void };
const NewManager = lazyDialog(() => import("./ManagerInstall").then((m) => m.NewManager));
const CodeDialog = lazyDialog<CodeProps>(() => import("./ManagerInstall").then(({ CodeDialog: Code }) => ({ open: _open, ...rest }: CodeProps) => <Code {...rest} />));
// Roster, appearance and hub rows load only when their menu opens; the eager owner below retains every dialog and action state.
const SwitcherMenu = lazyOverlay(() => import("./AssistantSwitcherMenu").then((m) => m.AssistantSwitcherMenu));
/** Its menu's code, fetched once the pointer is over its button (or a key or finger on it): loaded by the click, the
 *  menu opens on it rather than a beat later (#23823). A failed fetch is tried again on the open. */
const preloadMenu = () => void SwitcherMenu.preload().catch(() => {});

// The install codes this page was given, by manager: a row still installing shows its code again while it lasts,
// rather than asking for a new one (which ends the old).
const codes = new Map<string, InstallCode>();

/** Makes `m` the current assistant and shows the page that is its own: a page about one thing of the assistant left
 *  behind goes back to that thing's list (lib/persona-nav.ts routeAfterSwitch). */
export function switchAssistant(m: Manager, route: Route) {
  chooseManager(m.id);
  const to = routeAfterSwitch(route);
  if (to) {
    if (route.name === "extension") navigate(to, true);
    else navigate(to);
  }
  void refreshReadiness({ force: true });
  toast(t("sidebar.switched_to", { name: m.name }), "ok");
}

/** `pages`: pages the menu holds as rows (none now: every page is in the sidebar's list), `activeKey` the open one's key. */
type SwitcherProps = { phase: ConnPhase; online: number; total: number; route: Route; pages?: NavPage[]; activeKey?: string; settingsInSidebar?: boolean; /** The folded sidebar's rail: the face alone opens the same menu. */ compact?: boolean };
const NO_BADGES: Record<string, number> = {};
const NO_PAGES: NavPage[] = [];

// The collector subscribes to sessions and cards when the switcher lists several assistants.
// SwitcherRow stays mounted across roster arrival so the avatar and menu keep their state.
export const AssistantSwitcher = memo(function AssistantSwitcher(props: SwitcherProps) {
  const several = switcherShowsSeveral(useRoster());
  const [badges, setBadges] = useState<Record<string, number>>(NO_BADGES);
  return (
    <>
      {several && <ManagerBadgesCollector onChange={setBadges} />}
      <SwitcherRow {...props} badges={several ? badges : NO_BADGES} />
    </>
  );
});

export function ManagerBadgesCollector({ onChange }: { onChange: (badges: Record<string, number>) => void }) {
  const badges = useManagerBadges();
  const published = useRef<Record<string, number> | undefined>(undefined);
  useLayoutEffect(() => {
    if (published.current && sameValue(published.current, badges)) return;
    published.current = badges;
    onChange(badges);
  }, [badges, onChange]);
  return null;
}

/** The eager owner of roster actions and their dialogs. Menu rows live in AssistantSwitcherMenu, so closing that lazy
 *  menu never unmounts a new-assistant, install-code or disconnect flow that its row just opened. */
function useAssistantList(open: boolean) {
  const [creating, setCreating] = useState(false);
  const [shown, setShown] = useState<ShownCode | null>(null);
  const [asking, setAsking] = useState(false);
  // the lines count minutes (an install code running out, "last synced"): once a minute while the list is open
  const now = useNow(30_000, open);

  // a manager still installing: its install commands, with the code this page has while it lasts, else a new one
  const showCode = async (m: Manager) => {
    const kept = codes.get(m.id);
    if (kept && Date.parse(kept.expires_at) > Date.now()) return setShown({ id: m.id, name: m.name, code: kept, fresh: true });
    setAsking(true);
    let formatError = errorText;
    try {
      const { renewCode, managerError } = await import("../lib/managers-admin");
      formatError = managerError;
      const r = await renewCode(m.id, m.name, true);
      codes.set(r.id, r.code);
      setShown({ id: r.id, name: m.name, code: r.code, fresh: true });
      void loadRoster();
    } catch (e) {
      toast(formatError(e), "error");
    } finally {
      setAsking(false);
    }
  };

  const dialogs = (
    <>
      <NewManager
        open={creating}
        onClose={() => setCreating(false)}
        onMade={(m, code) => {
          setCreating(false);
          codes.set(m.id, code);
          setShown({ id: m.id, name: m.name, code, fresh: true });
          void loadRoster();
        }}
      />
      <CodeDialog
        open={Boolean(shown)}
        shown={shown}
        onClose={() => setShown(null)}
        onCode={(code, id) => {
          codes.set(id, code);
          setShown((s) => (s ? { ...s, code, id } : s));
          void loadRoster();
        }}
      />
    </>
  );
  return { dialogs, asking, now, showCode, newAssistant: () => setCreating(true) };
}

const SwitcherRow = memo(function SwitcherRow({ phase, online, total, route, badges, pages = NO_PAGES, activeKey, settingsInSidebar, compact }: SwitcherProps & { badges: Record<string, number> }) {
  const menu = useDeferredMenu(SwitcherMenu.ready);
  const roster = useRoster();
  const current = useShownManager();
  const hubs = useHubs();
  const otherHubs = hubMenuItems(hubs);
  const disconnect = useDisconnect();
  const list = useAssistantList(Boolean(menu.anchor));
  const { now, asking } = list;
  const statusId = useId();
  const currentRecord = managerOf(roster, current);
  const known = currentRecord?.installing ? null : currentRecord;
  const me = useAssistantIdentity();
  const hasAssistant = me !== null;
  const linked = phase === "online";
  const othersWaiting = Object.entries(badges).some(([id, n]) => id !== current && n > 0);

  const name = me?.name ?? "Persona";
  const tone = known ? statusLine(known, now).tone : me?.tone;
  const hostName = useStore((s) => known ? managerHostName(known, s.machines) : undefined);
  const assistantLine = known ? switcherLine(known, now, hostName) : me?.line;
  const quiet = linked && !!assistantLine && tone === "green";
  // a page the menu holds is open (Settings, Machines…): the head is lit as the open row is, and its line names the page,
  // so the sidebar still says where you are; what is not as usual (offline, connecting) still takes the line first
  const openPage = pages.find((p) => p.k === activeKey);
  const headClass = "flex max-w-full items-center gap-2.5 rounded-control p-1.5 text-left";
  const face = me ? (
    <AssistantAvatar id={me.id} name={me.name} isDefault={Boolean(me.isDefault)} size={32} status={linked ? tone : undefined} waiting={othersWaiting} />
  ) : (
    <AppMark size={32} radius={8} className="shadow-hairline" />
  );
  const headBody = (
    <>
      {face}
      <span className="min-w-0">
        <span className="block truncate text-[13px] leading-tight font-medium text-ink">{name}</span>
        {quiet && openPage && (
          <span aria-hidden data-head-page={openPage.k} className="flex items-center gap-1 truncate text-submeta leading-tight text-ink-2">
            <Icon name={openPage.icon} size={11} stroke={2} className="shrink-0" />
            <span className="truncate">{openPage.label}</span>
          </span>
        )}
        {/* The online dot is enough when there is no computer name to show. */}
        <span id={statusId} className={cx("flex items-center gap-1.5 truncate text-[11px] leading-tight text-ink-3", quiet && (openPage || !hostName) && "sr-only")}>
          {/* the hub out of reach matters more than the assistant's own state: its line and dot take the place */}
          {assistantLine && linked ? (
            <span className="truncate">{assistantLine}</span>
          ) : (
            <>
              <span aria-hidden data-conn-dot className={cx("size-1.5 shrink-0 rounded-full", phaseTone(phase).color)} style={phaseTone(phase).breathing ? BREATHING : undefined} />
              <span className="truncate">{connStatus(phase, online, total)}</span>
            </>
          )}
        </span>
      </span>
    </>
  );
  return (
    <>
      <button
        type="button"
        onClick={menu.open}
        onPointerEnter={preloadMenu}
        onPointerDown={preloadMenu}
        onFocus={preloadMenu}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        aria-label={me ? t(othersWaiting ? "sidebar.switcher_label_waiting" : "sidebar.switcher_label", { name }) : undefined}
        aria-describedby={me ? statusId : undefined}
        data-assistant-switcher={me?.id ?? ""}
        aria-current={openPage ? "page" : undefined}
        title={compact ? [name, openPage?.label, quiet && !hostName ? "" : assistantLine || connStatus(phase, online, total)].filter(Boolean).join(" · ") : undefined}
        className={cx(compact ? "flex rounded-control p-0.5" : headClass, "transition-[background-color,transform] duration-100 hover:bg-hover active:scale-[0.98]", openPage ? "bg-hover-2" : menu.anchor && "bg-hover")}
      >
        {compact ? face : headBody}
        {/* the menu is gone while the hub revokes this browser's token or makes an install code: the row says it is busy */}
        {compact ? null : disconnect.busy || asking ? <Spinner size={12} /> : <Icon name="chevron" size={12} stroke={2} className={cx("shrink-0 text-ink-3 transition-transform duration-200", menu.anchor && "rotate-180")} />}
      </button>
      {menu.anchor && (
        <SwitcherMenu
          mode="sidebar"
          anchor={menu.anchor}
          onClose={menu.close}
          beforeBackClose={menu.beforeBackClose}
          hasAssistant={hasAssistant}
          roster={roster}
          current={current}
          badges={badges}
          now={now}
          onSwitch={(m) => switchAssistant(m, route)}
          onShowCode={list.showCode}
          onNewAssistant={list.newAssistant}
          otherHubs={otherHubs}
          pages={pages}
          activeKey={activeKey}
          settingsInSidebar={settingsInSidebar}
          onDisconnect={disconnect.start}
        />
      )}
      {disconnect.dialog}
      {list.dialogs}
    </>
  );
});

/** Settings' Switch beside "<name>'s settings": the sidebar's list of assistants (the same rows: switch, New assistant,
 *  Manage assistants…) under a text button. Shown with one assistant too; a hub without a roster has none to show. */
export function AssistantSwitchButton({ route }: { route: Route }) {
  const several = switcherShowsSeveral(useRoster());
  const [badges, setBadges] = useState<Record<string, number>>(NO_BADGES);
  return (
    <>
      {several && <ManagerBadgesCollector onChange={setBadges} />}
      <SwitchButton route={route} badges={several ? badges : NO_BADGES} />
    </>
  );
}

function SwitchButton({ route, badges }: { route: Route; badges: Record<string, number> }) {
  const menu = useDeferredMenu(SwitcherMenu.ready);
  const roster = useRoster();
  const current = useShownManager();
  const list = useAssistantList(Boolean(menu.anchor));
  if (!roster) return null;
  return (
    <>
      <button
        type="button"
        onClick={menu.open}
        onPointerEnter={preloadMenu}
        onPointerDown={preloadMenu}
        onFocus={preloadMenu}
        aria-haspopup="menu"
        aria-expanded={Boolean(menu.anchor)}
        aria-label={t("settings-nav.switch_label")}
        data-settings-switch
        className="touch-hit inline-flex shrink-0 items-center gap-1 rounded-control px-1.5 py-0.5 text-[12px] font-medium whitespace-nowrap text-accent-ink transition-colors hover:bg-hover"
      >
        {list.asking ? <Spinner size={12} /> : null}
        {t("settings-nav.switch")}
      </button>
      {menu.anchor && (
        <SwitcherMenu
          mode="settings"
          anchor={menu.anchor}
          onClose={menu.close}
          beforeBackClose={menu.beforeBackClose}
          roster={roster}
          current={current}
          badges={badges}
          now={list.now}
          onSwitch={(m) => switchAssistant(m, route)}
          onShowCode={list.showCode}
          onNewAssistant={list.newAssistant}
        />
      )}
      {list.dialogs}
    </>
  );
}
