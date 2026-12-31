// Lazy-loaded Settings search & VS Code-style quick setting toggles for the Cmd+K Palette.
// Loaded on demand only when the user types a jump query so first-screen and idle-tier budgets stay untouched.
import { moduleOn } from "../../core/module-host";
import { t } from "../../i18n";
import { api } from "../../lib/api";
import { stripBase } from "../../lib/base";
import { MANAGER_HEADER, sameManager } from "../../lib/manager-choice";
import { currentRoster } from "../../lib/managers";
import { appCommands, contextCommands, filterCommands, type PaletteCommand, type PaletteContext } from "../../lib/palette";
import { textScore } from "../../lib/palette-search";
import { resolveSettingsV2Route } from "../../lib/settings/compat-routes";
import { integrationManager, SUB } from "../../lib/settings-href";
import type { Bindings } from "../../lib/shortcuts";
import { SCOPE_LABEL, SHORTCUTS } from "../../lib/shortcut-labels";
import type { AssistantInfo, FeatureDecision, Machine } from "../../lib/types";
import { agentDefaultView } from "../../lib/agent-default-view";
import { setAgentDefaultView } from "../../lib/agent-default-view-write";
import { agentEngineBadgeShown, agentIconBackdrop, setAgentEngineBadgeShown, setAgentIconBackdrop } from "../../lib/agent-avatar-style";
import { agentOpenMode, setAgentOpenMode } from "../../lib/agent-open";
import { assistantTokenSpeedShown, setAssistantTokenSpeedShown } from "../../lib/assistant-token-speed";
import { attentionSoundEnabled, setAttentionSoundEnabled } from "../../lib/attention";
import { COMPOSER_QUOTA_WINDOWS, composerQuotaWindow, setComposerQuotaWindow } from "../../lib/composer-quota-window";
import { setAgentDetails } from "../../lib/context-usage";
import { mainChatReturnPosition } from "../../lib/main-chat-return";
import { setMainChatReturnPosition } from "../../lib/main-chat-return-choice";
import { getMessagesCodingMix, getMessagesHome, getMessagesMix, setMessagesCodingMix, setMessagesHome, setMessagesMix } from "../../lib/messages-prefs";
import { navRailSide, setNavRailSide } from "../../lib/nav-rail-side";
import { needsYouAutoOpen } from "../../lib/needs-you-auto-open";
import { setNeedsYouAutoOpen } from "../../lib/needs-you-auto-open-choice";
import { getPutInTerminal, setPutInTerminal } from "../../lib/put-in-terminal-pref";
import { keepPanelComposerOpen, setKeepPanelComposerOpen } from "../../lib/settings/panel-composer";
import { readSettingsScrollMode, writeSettingsScrollMode } from "../../lib/settings/scroll-mode";
import { setTheme, themePreference, type Theme } from "../../lib/settings/theme";
import { getShellEntry, HOME_FEATURE, setShellEntry } from "../../lib/shell-entry";
import { getAlwaysShowSidebarAgents, setAlwaysShowSidebarAgents } from "../../lib/sidebar-agents-visibility";
import { readSidebarConversationTreeEnabled, writeSidebarConversationTreeEnabled } from "../../lib/sidebar-conversation-tree";
import { setSidebarIconMode, sidebarIconMode } from "../../lib/sidebar-icons";
import { getSidebarTerminals, setSidebarTerminals } from "../../lib/sidebar-terminals";
import { setStarredEnabled, starredEnabled } from "../../lib/starred-summary";
import { parsePreference, PREFERENCE_KEY, type ModePreference } from "../../lib/terminal-mode";
import { Icon, type IconName } from "../../ui/icons";
import { REPLY_HIGHLIGHTS, replyHighlight, setReplyHighlight, setSurfaceStyle, setTextSize, surfaceStyle, TEXT_SIZES, textSize } from "../../ui/look";
import { replyMotionEnabled, setReplyMotionEnabled } from "../../ui/stream/reply-motion";
import { decodeIntegrationsRoute, readIntegrationsAddress } from "../settings/integrations/compat/legacy-routes";
import { watchWebShells } from "../settings/WebShellPicker";
import { categoryHint, categoryLabel, categoryMeta, searchV2Settings, type V2CategoryId } from "../settings-v2/registry";

export interface QuickSettingState {
  valueLabel: string;
  /** Defined for boolean switches so the row can render an active/inactive pill; undefined for multi-option enums. */
  isOn?: boolean;
}

export interface QuickSettingControl {
  kind: "toggle" | "enum";
  state: QuickSettingState;
  toggle: () => QuickSettingState;
}

export interface SettingRow {
  kind: "setting";
  key: string;
  category: V2CategoryId;
  anchor?: string;
  title: string;
  subtitle: string;
  icon: IconName;
  to: string;
  score: number;
  quick?: QuickSettingControl;
}

export interface SettingsMoreRow {
  kind: "settings-more";
  key: "settings:more";
  totalCount: number;
  score: number;
}

export interface PaletteSettingsContext {
  features: readonly string[];
  assistant?: AssistantInfo | null;
  assistantFeatures?: readonly FeatureDecision[] | null;
  hasDirectionDecisionsWait?: boolean;
  hasInboxSources?: boolean;
  hasWebShells?: boolean;
  taskWorkspace?: boolean;
  manager?: string;
  /** Explicit or owned Settings manager scope (e.g. `?manager=B` or an owned integration address). */
  explicitManager?: string;
  /** Active app route used to inspect `?manager=` or owned integration scope while on `/settings`. */
  route?: PaletteContext["route"];
  /** Optional location snapshot overriding `window.location` when inspecting active Settings scope. */
  location?: { pathname: string; search: string; hash: string } | null;
  controlledScope?: boolean;
}

interface QuickSettingSpec {
  kind: "toggle" | "enum";
  visible?: (ctx: PaletteSettingsContext) => boolean;
  read: () => QuickSettingState;
  toggle: () => QuickSettingState;
}

const onOffLabel = (on: boolean): QuickSettingState => ({
  valueLabel: on ? t("palette.setting_on") : t("palette.setting_off"),
  isOn: on,
});

function boolSpec(
  get: () => boolean,
  set: (next: boolean) => void,
  visible?: (ctx: PaletteSettingsContext) => boolean,
): QuickSettingSpec {
  return {
    kind: "toggle",
    visible,
    read: () => onOffLabel(get()),
    toggle: () => {
      const next = !get();
      set(next);
      return onOffLabel(next);
    },
  };
}

function enumSpec<T extends string>(
  values: readonly T[],
  get: () => T,
  set: (next: T) => void,
  labelOf: (v: T) => string,
  visible?: (ctx: PaletteSettingsContext) => boolean,
): QuickSettingSpec {
  return {
    kind: "enum",
    visible,
    read: () => ({ valueLabel: labelOf(get()) }),
    toggle: () => {
      const cur = get();
      const idx = values.indexOf(cur);
      const next = values[(idx + 1) % values.length]!;
      set(next);
      return { valueLabel: labelOf(next) };
    },
  };
}

function readTerminalModePref(): ModePreference {
  try {
    return parsePreference(localStorage.getItem(PREFERENCE_KEY));
  } catch {
    return "full";
  }
}

function writeTerminalModePref(next: ModePreference): void {
  try {
    if (next === "full") localStorage.removeItem(PREFERENCE_KEY);
    else localStorage.setItem(PREFERENCE_KEY, next);
  } catch {
    // ignore storage errors in private browsing
  }
}

function readAgentDetailsPref(): boolean {
  try {
    return localStorage.getItem("agent.details") === "1";
  } catch {
    return false;
  }
}

const hasHomeShells = (ctx: PaletteSettingsContext) => ctx.features.includes(HOME_FEATURE);
const hasHerdrClient = (ctx: PaletteSettingsContext) => ctx.features.includes("herdr_client");
const withoutWorkBrowser = (ctx: PaletteSettingsContext) => !ctx.features.includes("sessions_dimensions");

/** Safe, browser-local settings that can be toggled or cycled directly inside Cmd+K. */
const QUICK_SETTINGS: Record<string, QuickSettingSpec> = {
  // Agents & Terminal
  "sidebar-agents-always-show": boolSpec(getAlwaysShowSidebarAgents, setAlwaysShowSidebarAgents),
  "sidebar-terminals": boolSpec(getSidebarTerminals, setSidebarTerminals, withoutWorkBrowser),
  "sidebar-shell": boolSpec(getShellEntry, setShellEntry, hasHomeShells),
  "put-in-terminal": boolSpec(getPutInTerminal, setPutInTerminal, hasHomeShells),
  "agent-details": boolSpec(readAgentDetailsPref, setAgentDetails),
  "agent-open": enumSpec(["panel", "page"], agentOpenMode, setAgentOpenMode, (v) =>
    v === "panel" ? t("settings-agentopen.panel") : t("settings-agentopen.page"),
  ),
  "agent-default-view": enumSpec(["chat", "term"], agentDefaultView, setAgentDefaultView, (v) =>
    v === "chat" ? t("settings-agentview.chat") : t("settings-agentview.term"),
  ),
  "terminal-mode": enumSpec<ModePreference>(
    ["full", "pane", "last"],
    readTerminalModePref,
    writeTerminalModePref,
    (v) => (v === "full" ? t("terminal-full.mode_full") : v === "pane" ? t("terminal-full.mode_pane") : t("terminal-full.pref_last")),
    hasHerdrClient,
  ),
  // General & Reading
  "reply-motion": boolSpec(replyMotionEnabled, setReplyMotionEnabled),
  "starred-messages": boolSpec(starredEnabled, setStarredEnabled),
  "needs-you-auto-open": boolSpec(needsYouAutoOpen, setNeedsYouAutoOpen),
  "main-chat-return-position": enumSpec(["latest", "restore"], mainChatReturnPosition, setMainChatReturnPosition, (v) =>
    v === "latest" ? t("settings.main_chat_return_latest") : t("settings.main_chat_return_restore"),
  ),
  // Appearance & Layout
  theme: enumSpec<Theme>(["system", "light", "dark"], themePreference, setTheme, (v) =>
    v === "system" ? t("language.system") : v === "light" ? t("settings.theme_light") : t("settings.theme_dark"),
  ),
  "surface-style": enumSpec(["default", "liquid-glass"], surfaceStyle, setSurfaceStyle, (v) =>
    v === "default" ? t("ui-look.surface_default") : t("ui-look.surface_liquid_glass"),
  ),
  "text-size": enumSpec(TEXT_SIZES, textSize, setTextSize, (v) => t(`ui-look.${v}`)),
  "reply-highlight": enumSpec(REPLY_HIGHLIGHTS, replyHighlight, setReplyHighlight, (v) => t(`ui-look.reply_highlight_${v}`)),
  "sidebar-icons": enumSpec(["monochrome", "colored"], sidebarIconMode, setSidebarIconMode, (v) =>
    v === "monochrome" ? t("ui-look.sidebar_icons_monochrome") : t("ui-look.sidebar_icons_colored"),
  ),
  "sidebar-conversation-tree": boolSpec(readSidebarConversationTreeEnabled, writeSidebarConversationTreeEnabled),
  "agent-icon-backdrop": enumSpec(["none", "circle"], agentIconBackdrop, setAgentIconBackdrop, (v) =>
    v === "none" ? t("ui-look.agent_icon_backdrop_none") : t("ui-look.agent_icon_backdrop_circle"),
  ),
  "agent-engine-badge": boolSpec(agentEngineBadgeShown, setAgentEngineBadgeShown),
  "assistant-token-speed": boolSpec(assistantTokenSpeedShown, setAssistantTokenSpeedShown),
  "nav-rail-side": enumSpec(["right", "left"], navRailSide, setNavRailSide, (v) =>
    v === "right" ? t("ui-look.nav_rail_side_right") : t("ui-look.nav_rail_side_left"),
  ),
  "composer-quota-window": enumSpec(COMPOSER_QUOTA_WINDOWS, composerQuotaWindow, setComposerQuotaWindow, (v) =>
    t(`ui-look.composer_quota_window_${v}`),
  ),
  "scroll-mode": boolSpec(readSettingsScrollMode, writeSettingsScrollMode),
  "keep-panel-composer-open": boolSpec(keepPanelComposerOpen, setKeepPanelComposerOpen),
  // Notifications & Messages
  "notify-sound": boolSpec(attentionSoundEnabled, setAttentionSoundEnabled),
  "messages-entry": boolSpec(getMessagesHome, setMessagesHome),
  "messages-agents": boolSpec(getMessagesMix, setMessagesMix),
  "messages-mix-coding": boolSpec(getMessagesCodingMix, setMessagesCodingMix),
};

export const QUICK_SETTING_ANCHORS = Object.keys(QUICK_SETTINGS);

export const DEFAULT_SETTINGS_LIMIT = 6;
export const JUMP_COMMAND_LIMIT = 4;

export interface PaletteCommandSearchContext {
  controlledCommands?: readonly PaletteCommand[];
  controlledContextCommands?: readonly PaletteCommand[] | ((ctx: PaletteContext) => readonly PaletteCommand[]);
  route: PaletteContext["route"];
  pane?: PaletteContext["pane"];
  bindings: Bindings;
  available: (id: string) => boolean;
  run: (id: string, digit?: number) => void;
  machines: readonly Machine[];
  extra?: readonly PaletteCommand[];
}

export function queryJumpCommandHits(
  query: string,
  ctx: PaletteCommandSearchContext,
): { kind: "command"; key: string; cmd: PaletteCommand; score: number }[] {
  const trimmed = query.trim();
  if (!trimmed) return [];
  let source: readonly PaletteCommand[];
  if (ctx.controlledCommands !== undefined) {
    source = ctx.controlledCommands;
  } else {
    const ctxCmds =
      ctx.controlledContextCommands === undefined
        ? contextCommands({ route: ctx.route, pane: ctx.pane })
        : typeof ctx.controlledContextCommands === "function"
          ? ctx.controlledContextCommands({ route: ctx.route, pane: ctx.pane })
          : ctx.controlledContextCommands;
    const registered = appCommands({
      bindings: ctx.bindings,
      available: ctx.available,
      run: ctx.run,
      machines: ctx.machines.map((m) => ({ id: m.id, name: m.name })),
      shortcuts: SHORTCUTS,
      scopeLabels: SCOPE_LABEL,
      extra: ctx.extra ? [...ctx.extra] : undefined,
    });
    source = ctxCmds.concat(registered);
  }
  const groupLabel = t("palette.group_commands");
  return filterCommands(source, trimmed)
    .map((cmd) => ({
      kind: "command" as const,
      key: `jcmd:${cmd.id}`,
      cmd: { ...cmd, section: groupLabel, sectionAsWritten: false },
      score: Math.max(40, textScore(cmd.title, [cmd.detail, cmd.keywords, cmd.section], trimmed)),
    }))
    .sort((a, b) => b.score - a.score)
    .slice(0, JUMP_COMMAND_LIMIT);
}

export interface PaletteSettingsSearchResult {
  rows: SettingRow[];
  totalCount: number;
  truncated: boolean;
}

export function watchPaletteWebShells(onChange: (hasWebShells: boolean) => void): () => void {
  return watchWebShells((items) => onChange(items.length > 0));
}

function settingsRoute(category: V2CategoryId, sub?: string, anchor?: string, explicitManager?: string): string {
  const q = new URLSearchParams({ tab: category });
  if (sub) q.set(SUB[category] ?? "sub", sub);
  const carriesManager =
    categoryMeta(category).assistantScoped
    || category === "labs"
    || (category === "appearance" && anchor === "sidebar-keep-place");
  if (explicitManager && carriesManager) q.set("manager", explicitManager);
  return `/settings?${q.toString()}${anchor ? `#${encodeURIComponent(anchor)}` : ""}`;
}

export function resolveLinkedSettingsManager(ctx: PaletteSettingsContext): string | undefined {
  const explicitManager = resolveExplicitSettingsManager(ctx);
  if (!explicitManager) return undefined;
  if (ctx.assistant && sameManager(ctx.assistant.manager, explicitManager)) return undefined;
  return explicitManager;
}

export async function fetchLinkedAssistant(manager: string, signal?: AbortSignal): Promise<AssistantInfo | null> {
  const view = await api<AssistantInfo>("/assistant", {
    headers: { [MANAGER_HEADER]: manager },
    signal,
  });
  return view && typeof view === "object" && sameManager(view.manager, manager) ? view : null;
}

function resolveTaskWorkspace(ctx: PaletteSettingsContext, manager?: string): boolean {
  if (ctx.taskWorkspace !== undefined) return ctx.taskWorkspace;
  const hubContracts = ctx.features.includes("tasks_contracts_v1");
  const roster = ctx.controlledScope ? null : currentRoster();
  const entry = roster?.managers.find((m) => sameManager(m.id, manager));
  const taskContracts = entry ? entry.tasks_contracts_v1 === true : hubContracts;
  return taskContracts && moduleOn("task-workspace");
}

function resolveExplicitSettingsManager(ctx: PaletteSettingsContext): string | undefined {
  if (ctx.explicitManager !== undefined) return ctx.explicitManager || undefined;
  if (ctx.route?.name !== "settings") return undefined;
  const current = ctx.location ?? (typeof location !== "undefined" ? location : null);
  if (!current) return undefined;
  const path = stripBase(current.pathname);
  if (path !== "/settings" && !path.startsWith("/settings/")) return undefined;
  const queryParams = new URLSearchParams(current.search);
  const linkedManager = queryParams.get("manager") ?? undefined;
  const integrationAddress = readIntegrationsAddress(current.search, path, current.hash);
  const directNamed = integrationAddress?.route && integrationManager(integrationAddress.route.scope);
  if (directNamed) return directNamed;
  const preliminaryManager = linkedManager ?? ctx.manager;
  const resolvedRoute = resolveSettingsV2Route(
    new URL(path + current.search + current.hash, "https://example.invalid"),
    { taskWorkspace: resolveTaskWorkspace(ctx, preliminaryManager) },
  );
  const legacySub = resolvedRoute?.integrationSub;
  const legacyIntegration = legacySub ? decodeIntegrationsRoute("integrations", legacySub, queryParams) : undefined;
  const legacyNamed = legacyIntegration && integrationManager(legacyIntegration.scope);
  return legacyNamed ?? linkedManager;
}

export function searchPaletteSettings(
  query: string,
  ctx: PaletteSettingsContext & { expandAll?: boolean },
): PaletteSettingsSearchResult {
  const trimmed = query.trim();
  if (!trimmed) return { rows: [], totalCount: 0, truncated: false };

  const explicitManager = resolveExplicitSettingsManager(ctx);
  const activeManager = explicitManager ?? ctx.manager;
  const shownAssistant =
    ctx.assistant && (!activeManager || sameManager(ctx.assistant.manager, activeManager))
      ? ctx.assistant
      : null;
  const assistantFeatures =
    ctx.assistantFeatures !== undefined
      ? ctx.assistantFeatures
      : (shownAssistant?.features ?? null);
  const hasDirectionDecisionsWait =
    ctx.hasDirectionDecisionsWait !== undefined
      ? ctx.hasDirectionDecisionsWait
      : typeof (shownAssistant as unknown as Record<string, unknown> | null)?.direction_decisions_wait === "boolean";

  const found = searchV2Settings(
    trimmed,
    ctx.hasInboxSources ?? false,
    ctx.hasWebShells ?? false,
    resolveTaskWorkspace(ctx, activeManager),
    assistantFeatures,
    hasDirectionDecisionsWait,
    { limit: Infinity, hubFeatures: ctx.features, manager: activeManager },
  );

  const out: SettingRow[] = [];
  const seen = new Set<string>();

  for (const item of found.items) {
    const meta = categoryMeta(item.category);
    const sub = item.integrationSub;
    const dedupeKey = `${item.category}|${sub ?? ""}|${item.anchor ?? ""}|${item.title}`;
    if (seen.has(dedupeKey)) continue;
    seen.add(dedupeKey);

    const spec = item.anchor ? QUICK_SETTINGS[item.anchor] : undefined;
    const quick: QuickSettingControl | undefined =
      spec && (!spec.visible || spec.visible(ctx))
        ? { kind: spec.kind, state: spec.read(), toggle: spec.toggle }
        : undefined;

    out.push({
      kind: "setting",
      key: `set:${dedupeKey}`,
      category: item.category,
      anchor: item.anchor,
      title: item.title,
      subtitle: item.subtitle ?? categoryLabel(meta),
      icon: meta.icon,
      to: settingsRoute(item.category, sub, item.anchor, explicitManager),
      // Give directly toggleable settings a tiny tie-break nudge over passive rows with identical text score.
      score: (item.score ?? 60) + (quick ? 1 : 0),
      quick,
    });
  }

  for (const cat of found.categories) {
    const title = categoryLabel(cat);
    const dedupeKey = `${cat.id}|||${title}`;
    if (seen.has(dedupeKey)) continue;
    seen.add(dedupeKey);
    out.push({
      kind: "setting",
      key: `set-cat:${cat.id}`,
      category: cat.id,
      title,
      subtitle: categoryHint(cat),
      icon: cat.icon,
      to: settingsRoute(cat.id, undefined, undefined, explicitManager),
      score: found.topCategoryScore ?? 75,
    });
  }

  out.sort((a, b) => b.score - a.score);
  const rows = ctx.expandAll ? out : out.slice(0, DEFAULT_SETTINGS_LIMIT);
  return {
    rows,
    totalCount: out.length,
    truncated: !ctx.expandAll && out.length > DEFAULT_SETTINGS_LIMIT,
  };
}

const groupHeadingClass = "px-2.5 pt-2 pb-1 text-submeta font-medium uppercase tracking-[0.06em] text-ink-3";

export function SettingsHeading() {
  return <div className={groupHeadingClass}>{t("palette.group_settings")}</div>;
}

export function SettingRowBody({ row }: { row: SettingRow }) {
  const quick = row.quick;
  const pillClass = quick
    ? quick.kind === "toggle"
      ? quick.state.isOn
        ? "bg-accent-tint text-accent-ink shadow-hairline"
        : "bg-field text-ink-3 shadow-hairline"
      : "bg-field text-ink-2 shadow-hairline"
    : "";

  return (
    <>
      <span className="flex size-5 shrink-0 items-center justify-center">
        <Icon name={row.icon} size={13} className="text-ink-3" />
      </span>
      <span className="min-w-0 flex-1">
        <span className="block truncate text-meta font-medium text-ink">{row.title}</span>
        <span className="block truncate text-label text-ink-3">{row.subtitle}</span>
      </span>
      {quick && (
        <span
          data-setting-state={quick.kind === "toggle" ? (quick.state.isOn ? "on" : "off") : "value"}
          className={`shrink-0 rounded-chip px-1.5 py-0.5 text-label font-medium ${pillClass}`}
        >
          {quick.state.valueLabel}
        </span>
      )}
      {quick && (
        <span
          data-open-in-settings={row.anchor}
          title={t("palette.open_in_settings")}
          className="flex size-6 shrink-0 items-center justify-center rounded-chip text-ink-3 transition-colors hover:bg-field hover:text-ink"
        >
          <Icon name="gear" size={13} />
        </span>
      )}
    </>
  );
}

export function SettingsMoreRowBody({ row }: { row: SettingsMoreRow }) {
  return (
    <>
      <span className="flex size-5 shrink-0 items-center justify-center">
        <Icon name="chevron-right" size={13} className="text-ink-3" />
      </span>
      <span className="min-w-0 flex-1 truncate text-meta font-medium text-accent-ink">
        {t("palette.show_more_settings", { count: row.totalCount })}
      </span>
    </>
  );
}
