// The sidebar and Overview need extension slot metadata before a page renders.
import { api, CLIENT_PLATFORM } from "./api";
import { extRoot } from "./extension-api";
import { stampedHeaders } from "./manager-choice";
import type { WebBundleTier } from "./extension-web-bundle";
import type { UIConversationKind } from "./extension-wire";

export type UITone = "neutral" | "positive" | "caution" | "danger";

/** Where an extension draws (GET /api/v1/extensions/-/ui, and an extension detail's `ui`). */
export interface UIPlace {
  extension: string;
  /** The extension's name (UI version 2). */
  extension_name?: string;
  id: string;
  title: string;
  placement: "plugin_page" | "launcher_section" | "nav_page" | "overview_card" | "machine_section" | "inbox_item" | "side_panel" | "meetings_section" | string;
  /** compact (a card) or full (a page, a section). */
  size?: "compact" | "full" | string;
  /** A nav_page's icon, from UI_ICONS (the row icons). */
  icon?: string;
  /** The page (nav_page or plugin_page of the same extension) an overview_card opens. */
  opens?: string;
  /** On a nav_page's entry; updated by the extension_ui event. */
  badge?: UIBadge | null;
  /** The connector whose inbox items an inbox_item draws (the items' `source`). */
  connector?: string;
  /** The sidebar group a nav_page goes in unless the user put it elsewhere (#9071), its title in the app's language. */
  group?: { id: string; title: string };
  /** A nav_page's icon color (a named Color), drawn only with Colored sidebar icons (#10822); colorOf reads it. */
  icon_color?: string;
  /** Optional versioned URL of the installed extension's monochrome template nav icon (`assets/nav-icon.png`), when present (#18267). */
  nav_icon_url?: string;
  web_bundle?: { tier: WebBundleTier; entry: string };
  fallback_ui?: string;
  /** The files a button of the page (action.upload) may take from the user (docs/extensions/extensions.md "Files from the user"). */
  upload?: { accept: string[]; max_bytes: number; max_files?: number };
  /** The kinds of conversation whose header offers this side panel (docs/extensions/extensions.md "Opened from a
   *  conversation"); the hub leaves out those the extension may not read. */
  conversations?: UIConversationKind[];
}

export interface UIBadge {
  text: string;
  tone?: UITone;
}

/** Dashboards' reserved id (#15017): the pages the assistant keeps, listed among the extensions' places and drawn at
 *  their path (/api/v1/extensions/-pages/-/ui/{index|pg_…}) by the default manager. */
export const PAGES_UI = "-pages";
/** The Dashboards place itself, the list of pages; every other id of `-pages` is one page (`pg_` and 16 hex). */
export const PAGES_INDEX = "index";

/** The extensions' places of a placement; no placement: every slot's but launcher sections' (nav, overview, machines).
 *  Asks with `pages_overview=1` when Overview cards are in scope so Dashboards watch cards (`-pages`, `g_<hex>`) are
 *  listed for Overview (docs/assistant/dashboards.md "Overview (web)").
 *  `manager`: whose extensions (several managers, docs/assistant/managers.md "Clients"); none: the default's. */
export function uiPlaces(placement: string, launcher?: string, machine?: string, manager?: string): Promise<UIPlace[]> {
  const q = new URLSearchParams(placement ? { placement } : {});
  if (!placement || placement === "overview_card") q.set("pages_overview", "1");
  if (launcher) q.set("launcher", launcher);
  if (machine) q.set("machine", machine);
  q.set("platform", CLIENT_PLATFORM);
  // A slot refresh must start a new read even while the previous list is in flight.
  return api<{ ui?: UIPlace[] }>(`${extRoot()}/-/ui?${q}`, {
    headers: { ...stampedHeaders(manager), "X-Persona-UI-Capabilities": "web_bundle" }, dedupe: !!placement,
  }).then((r) => (Array.isArray(r.ui) ? r.ui.map(placeOf) : []));
}

/** A place as the hub lists it. Strips any legacy full-color `icon_url` field so navigation chrome never renders it (#18267). */
export function placeOf(u: UIPlace & { icon_url?: unknown }): UIPlace {
  const out: UIPlace & { icon_url?: unknown } = { ...u };
  const ext = out.extension ?? "";
  const extName = out.extension_name;
  delete out.icon_url;
  if (typeof out.nav_icon_url !== "string") delete out.nav_icon_url;
  return { ...out, extension: ext, ...(extName ? { extension_name: extName } : {}) };
}

/** The icons UI version 6 adds (docs/extensions/extensions.md "UI version 6"), on a row, a metric, a tile, a row action and a nav_page. */
export const NEW_ICONS_6 = [
  "home", "sofa", "light", "power", "fan", "thermometer", "droplet", "lock", "unlock", "door", "window", "camera", "video", "play",
  "pause", "stop", "speaker", "music", "tv", "plug", "battery", "bolt", "sun", "moon", "cloud", "rain", "snow", "wind", "leaf", "car",
  "location", "robot", "wifi", "shield", "trend_up", "trend_down", "wallet", "bank", "heart", "plus", "minus", "trash", "edit",
  "refresh", "share", "info",
] as const;

/** The fixed icons a row may have (docs/extensions/extensions.md "Declarative UI"): each app draws its own; unknown ones are left out. */
export const ROW_ICONS = [
  "extension", "plugin", "chart", "gauge", "list", "bell", "doc", "calendar", "money", "person", "chat", "mail", "link", "folder",
  "star", "check", "warning", "clock", "tag", "search", "settings", "branch", "commit", "code", "pull_request", "merge", "file",
  // UI version 6: the home's and the markets' meanings
  ...NEW_ICONS_6,
] as const;
export type RowIcon = (typeof ROW_ICONS)[number];

/** A row's icon the web knows; undefined (no icon) for any other. */
export const rowIcon = (name?: string): RowIcon | undefined => ((ROW_ICONS as readonly string[]).includes(name ?? "") ? (name as RowIcon) : undefined);

/** A nav_page's icons (docs/extensions/extensions.md "UI slots"): a row's whole set, the schema's NavIcon (#16281), and `map`;
 *  each app draws its own. `plugin` is `extension` under its name before #1844 (the hub still sends it). */
export const UI_ICONS = [...ROW_ICONS, "map"] as const;
export type UIIcon = (typeof UI_ICONS)[number];

/** An icon the web knows, else extension. */
export const uiIcon = (name?: string): UIIcon => ((UI_ICONS as readonly string[]).includes(name ?? "") ? (name as UIIcon) : "extension");

/** The slots the web draws, besides an extension's own pages in its settings. `side_panel`: a page opened in the
 *  right-hand panel beside any page (docs/extensions/extensions.md "Side panel pages"), kept open across pages.
 *  `meetings_section`: a section on the Meetings page (docs/extensions/extensions.md "UI slots"). */
export const SLOTS = ["nav_page", "overview_card", "machine_section", "inbox_item", "side_panel", "meetings_section"] as const;
export type SlotName = (typeof SLOTS)[number];

/** The places of one placement, in the hub's order; a placement the web does not know is never asked for. */
export const placesOf = (list: readonly UIPlace[], placement: SlotName) => list.filter((u) => u.placement === placement);

/**
 * The extension page that draws an inbox item's body (inbox_item): the one whose connector brought the item in (its
 * `source`). None: the item's own detail.
 */
export const inboxItemPlace = (list: readonly UIPlace[], source?: string): UIPlace | undefined =>
  source ? list.find((u) => u.placement === "inbox_item" && !!u.connector && u.connector === source) : undefined;

/** The extension_ui event: a nav_page's badge changed (null clears it). */
export interface BadgeEvent {
  extension: string;
  id: string;
  badge?: UIBadge | null;
}

/** The list with one badge changed; the same list when nothing did. */
export function applyBadge(list: UIPlace[], ev: BadgeEvent): UIPlace[] {
  const badge = ev.badge && typeof ev.badge.text === "string" && ev.badge.text ? { text: ev.badge.text, ...(ev.badge.tone ? { tone: ev.badge.tone } : {}) } : null;
  let changed = false;
  const out = list.map((u) => {
    if (u.extension !== ev.extension || u.id !== ev.id) return u;
    if ((u.badge?.text ?? "") === (badge?.text ?? "") && (u.badge?.tone ?? "") === (badge?.tone ?? "")) return u;
    changed = true;
    return { ...u, badge };
  });
  return changed ? out : list;
}
