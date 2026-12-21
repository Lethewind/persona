import { createElement } from "react";
// Settings v2 category pages (CategoryContent.tsx draws them). General, where Settings opens, comes with the shell;
// every other page is a chunk of its own, so opening Settings fetches the shell and the page shown rather than every
// page in one chunk (#28869 had grown it to about 565 KB). The shell starts the shown page's chunk as it loads
// (SettingsV2Entry.tsx, preloadShownSettingsPage), before its first render.
import { stripBase } from "../../lib/base";
import { lazyPage } from "../../lib/lazy-page";
import { chosenManager } from "../../lib/manager-choice";
import { resolveSettingsV2Route, type SettingsCategoryId } from "../../lib/settings/compat-routes";
import { restoredSettingsPage } from "./last-page";

export { GeneralPage } from "./GeneralPage";
export const AppearancePage = lazyPage<{ onOpenInterfaceLayout?: () => void }>(() =>
  import("./AppearancePage").then((m) => m.AppearancePage),
);
export const InterfaceLayoutPage = lazyPage(() => import("./InterfaceLayoutPage").then((m) => m.InterfaceLayoutPage));
export const NotificationsPage = lazyPage(() => import("./NotificationsPage").then((m) => m.NotificationsPage));
export const ShortcutSettings = lazyPage(() => import("../settings/ShortcutSettings").then((m) => m.ShortcutSettings));
export const AssistantPage = lazyPage(() => import("./AssistantPage").then((m) => m.AssistantPage));
export const MemoryPage = lazyPage(() => import("./MemoryPage").then((m) => m.MemoryPage));
export const KnowledgePage = lazyPage(() => import("./KnowledgePage").then((m) => m.KnowledgePage));
export const AutomationPage = lazyPage(() => import("./AutomationPage").then((m) => m.AutomationPage));
export const BackgroundAiPage = lazyPage(() => import("../../pages/background-ai/BackgroundAiPage").then((m) => m.BackgroundAiPage));
export const AdmissionSettingsPage = lazyPage(() =>
  import("./AdmissionSettingsPage").then((m) => m.AdmissionSettingsPage),
);
export const PermissionsPage = lazyPage(() => import("./PermissionsPage").then((m) => m.PermissionsPage));
export const ModelsPageV2 = lazyPage(() => import("./ModelsPageV2").then((m) => m.ModelsPageV2));
export const AgentsPage = lazyPage(() => import("./AgentsPage").then((m) => m.AgentsPage));
export const RepositoriesPage = lazyPage(() => import("./RepositoriesPage").then((m) => m.RepositoriesPage));
export const SkillsPage = lazyPage(() => import("./SkillsPage").then((m) => m.SkillsPage));
export const IntegrationsPage = lazyPage(() => import("./SystemIntegrationsPages").then((m) => m.IntegrationsPage));
export const DevicesPage = lazyPage(() => import("./SystemIntegrationsPages").then((m) => m.DevicesPage));
export const HubPage = lazyPage(() => import("./SystemIntegrationsPages").then((m) => m.HubPage));
export const LabsPage = lazyPage(() => import("./SystemIntegrationsPages").then((m) => m.LabsPage));

/** Each lazy category's page; a new category does not compile until it has one. */
const PAGE_OF: { [C in Exclude<SettingsCategoryId, "general">]: { preload: () => Promise<unknown> } } = {
  appearance: AppearancePage,
  "interface-layout": InterfaceLayoutPage,
  notifications: NotificationsPage,
  shortcuts: ShortcutSettings,
  assistant: AssistantPage,
  memory: MemoryPage,
  knowledge: KnowledgePage,
  automation: AutomationPage,
  safety: PermissionsPage,
  "background-ai": BackgroundAiPage,
  models: ModelsPageV2,
  agents: AgentsPage,
  repositories: RepositoriesPage,
  skills: SkillsPage,
  integrations: IntegrationsPage,
  devices: DevicesPage,
  hub: HubPage,
  labs: LabsPage,
};

/** Starts loading the page the current Settings address shows. A guess only: the shell still picks the page it draws,
 *  and a wrong guess costs one chunk the reader may open next anyway. */
export function preloadShownSettingsPage(loc: Pick<Location, "pathname" | "search" | "hash"> = location): void {
  const { pathname, search, hash } = restoredSettingsPage(loc, chosenManager()) ?? loc;
  const route = resolveSettingsV2Route({ pathname: stripBase(pathname), search, hash });
  if (!route) return;
  const category = route.category;
  if (category === "general") return; // in the shell's chunk
  const query = new URLSearchParams(search);
  const sub = query.get("purpose") ?? query.get("page") ?? query.get("sub");
  const page =
    category === "automation" && (sub === "admission" || route.anchor === "admission")
      ? AdmissionSettingsPage
      : PAGE_OF[category];
  void page.preload().catch(() => {});
}

export function backgroundAiPageNode() {
  return createElement(BackgroundAiPage);
}
