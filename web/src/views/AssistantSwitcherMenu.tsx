// Click-only switcher content: roster rows, appearance, other hubs and the shared Menu. The eager owner keeps all dialog state.
import { useEffect, useMemo, useState } from "react";
import { t } from "../i18n";
import { isDesktopApp } from "../lib/desktop-runtime";
import { withUse } from "../lib/ui-placement-activation";
import { managerHostName, managerOrder, switcherLine, switcherManagers, type Manager, type ManagerList } from "../lib/managers";
import { navigate } from "../lib/router";
import { useStore } from "../lib/store";
import { usePublicUIPlacements } from "../lib/ui-placements-client";
import { NARROW, useMedia } from "../lib/viewport";
import { AssistantAvatar } from "../ui/AssistantAvatar";
import { Menu, type MenuItem } from "../ui/atoms";
import { type IconName } from "../ui/icons";
import { ASSISTANT_MENU_WIDTH } from "../ui/menu-model";
import { pageIconStyle, type NavPage } from "./SidebarParts";
import { NavPageIcon } from "./extensions/NavPageIcon";
import { projectSidebarHeader } from "./sidebar-placements";
import { setTheme as applyTheme, useTheme, type Theme } from "./theme";
import { useGroupedHubItems } from "./hub-switcher-items";

interface BaseProps {
  anchor: HTMLElement;
  beforeBackClose?: () => void;
  onClose: () => void;
}

interface ListProps extends BaseProps {
  roster: ManagerList | null;
  current: string;
  badges: Record<string, number>;
  now: number;
  onSwitch: (m: Manager) => void;
  onShowCode: (m: Manager) => void | Promise<void>;
  onNewAssistant: () => void;
}

interface SidebarProps extends ListProps {
  mode: "sidebar";
  hasAssistant: boolean;
  otherHubs: MenuItem[];
  /** Pages drawn as rows under the assistants. */
  pages?: readonly NavPage[];
  /** The sidebar already has a direct Settings link. */
  settingsInSidebar?: boolean;
  /** The sidebar's open row, so the page open now is checked. */
  activeKey?: string;
  onDisconnect: () => void;
}

interface SettingsProps extends ListProps {
  mode: "settings";
}

interface HubProps extends BaseProps {
  mode: "hub";
  otherHubs: MenuItem[];
}

export type AssistantSwitcherMenuProps = SidebarProps | SettingsProps | HubProps;

type FullscreenDocument = Document & {
  webkitFullscreenElement?: Element | null;
  webkitFullscreenEnabled?: boolean;
  webkitExitFullscreen?: () => Promise<void> | void;
};
type FullscreenRoot = HTMLElement & { webkitRequestFullscreen?: () => Promise<void> | void };

function useFullscreenMenu() {
  const narrow = useMedia(NARROW);
  const standalone = useMedia("(display-mode: standalone)");
  const doc = document as FullscreenDocument;
  const root = doc.documentElement as FullscreenRoot;
  const current = () => Boolean(doc.fullscreenElement || doc.webkitFullscreenElement);
  const [full, setFull] = useState(current);
  useEffect(() => {
    const changed = () => setFull(current());
    doc.addEventListener("fullscreenchange", changed);
    doc.addEventListener("webkitfullscreenchange", changed);
    changed();
    return () => {
      doc.removeEventListener("fullscreenchange", changed);
      doc.removeEventListener("webkitfullscreenchange", changed);
    };
  }, []);
  const standard = typeof root.requestFullscreen === "function" && typeof doc.exitFullscreen === "function" && doc.fullscreenEnabled !== false;
  const webkit = typeof root.webkitRequestFullscreen === "function" && typeof doc.webkitExitFullscreen === "function" && doc.webkitFullscreenEnabled !== false;
  const supported = !standalone && !(navigator as Navigator & { standalone?: boolean }).standalone && (standard || webkit);
  const available = narrow && supported;
  const toggle = () => {
    try {
      const result = current()
        ? doc.fullscreenElement ? doc.exitFullscreen() : doc.webkitExitFullscreen?.()
        : standard ? root.requestFullscreen() : root.webkitRequestFullscreen?.();
      void Promise.resolve(result).catch(() => {});
    } catch {
      // The browser can deny a full-screen request even when it advertises the API.
    }
  };
  return { available, supported, full, toggle };
}

function useAssistantItems({ roster, current, badges, now, onSwitch, onShowCode, onNewAssistant }: ListProps, groupRows?: (rows: MenuItem[]) => MenuItem[]): MenuItem[] {
  const machines = useStore((s) => s.machines);
  if (!roster) return [];
  const installed = managerOrder(roster);
  const installing = roster.managers.filter((m) => m.installing);
  // the Default tag counts a hidden built-in too (it still runs); only its row is left out (#9055)
  const several = installed.length > 1;
  const listed = switcherManagers(roster);
  const row = (m: Manager): MenuItem => ({
    key: `assistant:${m.id}`,
    label: m.name,
    tag: several && m.id === roster.default ? t("settings-managers.default") : undefined,
    detail: switcherLine(m, now, managerHostName(m, machines)),
    // no status dot on the 28 px face: the line under the name says it, and the row's count is the one mark
    lead: <AssistantAvatar id={m.id} name={m.name} isDefault={m.id === roster.default} size={28} className={!m.online && !m.installing ? "opacity-55" : undefined} />,
    dim: !m.online && !m.installing,
    ...(m.installing ? {} : { radio: true, checked: m.id === current, badge: m.id === current ? 0 : badges[m.id] ?? 0, badgeLabel: t("sidebar.switcher_count", { count: badges[m.id] ?? 0 }) }),
    onSelect: () => {
      if (m.installing) void onShowCode(m);
      else if (m.id !== current) onSwitch(m);
    },
  });
  const rows = [...listed, ...installing].map(row);
  return [
    ...(groupRows?.(rows) ?? rows),
    // assistant setup lives in the host roster
    { key: "new-assistant", label: t("sidebar.new_assistant"), icon: "plus" as const, divider: true, onSelect: onNewAssistant },
    // assistant management stays reachable from the roster
    { key: "manage-assistants", label: t("sidebar.manage_assistants"), icon: "users" as const, onSelect: () => navigate("/settings?tab=managers") },
  ];
}

function SidebarMenu(props: SidebarProps) {
  const { anchor, onClose, beforeBackClose, hasAssistant, pages = [], activeKey, settingsInSidebar, onDisconnect } = props;
  const groupRows = useGroupedHubItems(hasAssistant, props.otherHubs);
  const assistants = useAssistantItems(props, groupRows);
  const otherHubs = groupRows ? [] : props.otherHubs;
  const theme = useTheme();
  const rawFullscreen = useFullscreenMenu();
  const narrow = useMedia(NARROW);
  const formFactor = narrow ? "compact" : "regular";
  const setTheme = (next: Theme) => {
    withUse("core/navigation.theme", () => applyTheme(next), true, formFactor)();
  };
  const fullscreen = { ...rawFullscreen, toggle: withUse("core/navigation.fullscreen", rawFullscreen.toggle, true, formFactor) };
  const publicPlacements = usePublicUIPlacements();
  const headerPlacement = useMemo(
    () => projectSidebarHeader(publicPlacements, formFactor),
    [publicPlacements, formFactor],
  );
  const showTheme = headerPlacement.showThemeInMenu;
  const showFullscreen = headerPlacement.showFullscreenInMenu && (headerPlacement.fullscreenPinned ? fullscreen.supported : fullscreen.available);
  const themes: { k: Theme; label: string; icon: IconName }[] = [
    { k: "system", label: t("sidebar.theme_system"), icon: "monitor" },
    { k: "light", label: t("sidebar.theme_light"), icon: "sun" },
    { k: "dark", label: t("sidebar.theme_dark"), icon: "moon" },
  ];
  // the pages used now and then, right under the assistants; Settings is one of them
  const pageRows: MenuItem[] = pages.map((p, i) => ({
    key: `page:${p.k}`,
    label: p.label,
    // its icon in its color (#10822); the open one keeps the open row's ink
    lead: (
      <span className={p.k === activeKey ? "text-ink" : "text-ink-3"} style={pageIconStyle(p.color, p.k === activeKey)}>
        <NavPageIcon icon={p.icon} navIconUrl={p.navIconUrl} manager={p.manager} size={14} templateSize={15} />
      </span>
    ),
    hint: p.hint,
    badge: typeof p.badge === "number" ? p.badge : undefined,
    // the pages' "attention" badge counts things waiting for you (Overview, Inbox, To-dos): the Needs-you blue, like
    // the switcher's trigger dot; any other numeric badge (starred messages) is a plain count and stays neutral
    badgeTone: p.badgeTone === "attention" ? "needs" : "neutral",
    badgeLabel: p.badgeLabel,
    checked: p.k === activeKey,
    divider: i === 0 && hasAssistant,
    onSelect: () => navigate(p.to),
  }));
  const settingsRow = settingsInSidebar || pages.some((p) => p.k === "settings");
  const showAppearance = showTheme || showFullscreen;
  const items: MenuItem[] = [
    ...(hasAssistant ? assistants : []),
    ...pageRows,
    // Keep the appearance rows in this menu: a narrow-screen submenu would cover Settings and Disconnect.
    ...(hasAssistant && showAppearance ? [
      // heading for the appearance choices
      { key: "appearance", label: t("sidebar.appearance"), heading: true, divider: true, onSelect: () => {} },
    ] : []),
    ...(showTheme ? themes.map((x) => ({ key: x.k, label: x.label, icon: x.icon, checked: theme === x.k, onSelect: () => setTheme(x.k) })) : []),
    ...(showFullscreen ? [
      // projected fullscreen menu row
      { key: "fullscreen", label: t(fullscreen.full ? "sidebar.exit_fullscreen" : "sidebar.enter_fullscreen"), icon: (fullscreen.full ? "collapse" : "expand") as IconName, onSelect: fullscreen.toggle },
    ] : []),
    ...otherHubs,
    ...(settingsRow ? [] : [
      // keeps Settings reachable when it has no sidebar row
      { key: "settings", label: t("sidebar.nav_settings"), icon: "gear" as const, divider: otherHubs.length > 0 || (hasAssistant && !showAppearance), onSelect: () => navigate({ name: "settings" }) },
    ]),
    // disconnect stays reachable from the shell
    { key: "logout", label: t(isDesktopApp() ? "sidebar.disconnect_app" : "sidebar.disconnect"), icon: "logout", danger: true, divider: settingsRow, onSelect: onDisconnect },
  ];
  return (
    <Menu anchor={anchor} onClose={onClose} beforeBackClose={beforeBackClose} width={hasAssistant ? ASSISTANT_MENU_WIDTH.roster : ASSISTANT_MENU_WIDTH.product} header={groupRows ? undefined : hasAssistant ? t("sidebar.assistants") : t("sidebar.appearance")} items={items} />
  );
}

function SettingsMenu(props: SettingsProps) {
  return (
    // assistant roster inside Settings
    <Menu anchor={props.anchor} onClose={props.onClose} beforeBackClose={props.beforeBackClose} width={264} header={t("sidebar.assistants")} items={useAssistantItems(props)} />
  );
}

function HubMenu({ anchor, onClose, beforeBackClose, otherHubs }: HubProps) {
  return (
    // local hub chooser
    <Menu anchor={anchor} onClose={onClose} beforeBackClose={beforeBackClose} width={220} header={t("hubs.group_title")} items={otherHubs} />
  );
}

export function AssistantSwitcherMenu(props: AssistantSwitcherMenuProps) {
  if (props.mode === "sidebar") return <SidebarMenu {...props} />;
  if (props.mode === "settings") return <SettingsMenu {...props} />;
  return <HubMenu {...props} />;
}
