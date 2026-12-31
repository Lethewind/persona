import { canonicalAppURL } from "./compatibility";
import { parse as parseRoute, type Route } from "./router";
// An extension's declarative UI (docs/extensions/extensions.md "Declarative UI"): the extension sends a View (a few fixed kinds of items), the
// web draws it with its own design system, and buttons go back to the extension. No extension code runs here, no extension
// colors, sizes or icons: a tone becomes one of the theme's role colors. The checks match server/internal/extension/ui.go
// (the hub refuses a bad view before it gets here; the web still draws only what it knows). UI version 2
// (docs/extensions/extensions.md "UI slots") adds the slots (nav_page, overview_card, machine_section), chart, stat_grid, segmented,
// refresh_after and the render context; an item type the web does not know is skipped, never a white page. An
// inbox_item (docs/extensions/extensions.md "Inbox items") draws the body of an inbox item from the extension's own connector.
import { api, ApiError, CLIENT_PLATFORM, enc } from "./api";
import { stampedHeaders } from "./manager-choice";
import type { ScopedAssistantClient } from "./scoped-assistant-api";
import { extRoot } from "./extension-api";
import { colorOf } from "./extension-ui-colors";
import { KNOWN_ITEMS } from "./extension-ui-known-items";
import { imageLoadable, isImagePath } from "./extension-ui-v6";
import { readV6 } from "./extension-ui-v6-read";
import { readAction, readPush } from "./extension-ui-read";
import { isHttps } from "./https-url";
import { isObject } from "./is-object";
import type { ConversationIntent, UIConversation, UIParams, View } from "./extension-wire";
import { decodeSettingsPrefill } from "./settings-prefill";
import { currentLanguage, t } from "../i18n";
import type { Comment, Hunk, Thread, TreeEntry } from "./code-view";
import type { UIColor, UIImageSource, UIRowAction, UIRowControl, UISpark, UITile } from "./extension-ui-v6";
import { HEALTH_INTAKE_UI } from "./health-intake-ui";
import { SUBSCRIPTIONS_UI } from "./subscriptions-ui";
import type { BindableBoolean, BindableString, ComponentSpan, CopyAction, GraphEdge, GraphStep, PushPresentation, SceneCamera, SceneLabel, ScenePin, SceneShape, TableComponent } from "./extension-wire";
import type { UITone } from "./extension-ui-slots";
import { TONES, toneOf } from "./extension-tone";
import { isExprCall, isForbiddenProtoKey } from "./view-expr";

export * from "./extension-ui-slots";
// the views' presentation helpers load with the views (extension-ui-presentation.ts); only the tones are read here
export { TONES, toneOf } from "./extension-tone";

/**
 * The UI version the web advertises for extension views, including v18 local form bindings, local copy actions,
 * multi-column form fields with component spans, collapsible sections and sheet navigation, plus v17 chart
 * annotations, dual axes and missing points, v16 header thumbnails, v15 visibility and sortable tables.
 */
export const UI_VERSION = 18;

export interface UIAction {
  id: string;
  /** Words to confirm with first; empty: no confirmation. */
  confirm?: string;
  /** Send every field's value along. */
  submit?: boolean;
  /** A full extension page may open an https URL or a persona session/task target in the app (#14617). */
  open?: string;
  /** UI version 3: open another page of the extension on top of this one, without asking the extension first. */
  push?: UIPush;
  /** UI version 4/14: literal or $expr values, evaluated with the current model only when dispatching. */
  values?: Record<string, BindableString>;
  /** UI version 14: local DataModel mutation map (zero Hub roundtrip). */
  set?: Record<string, unknown>;
  /** Ask the user for files first (the page's UIPlace.upload), upload them, and send the action with them. */
  upload?: boolean;
  /** UI version 18: local clipboard copy action (never triggers an RPC). */
  copy?: CopyAction;
}

/** A page pushed on the navigation stack (docs/extensions/extensions.md "Page navigation"): drawn with this state, by this ui (the same one
 *  when empty); the title shows until its view says its own. */
export interface UIPush {
  state?: string;
  title?: string;
  ui?: string;
  /** UI version 18: present as a full page (default) or a side/bottom sheet. */
  presentation?: PushPresentation;
}

export interface UIChoice {
  value: string;
  title?: string;
}

/** One item of a section; which fields it has depends on `type`. */
export interface UIItem {
  type: "text" | "metric" | "progress" | "row" | "button" | "link" | "field" | "divider" | "chart" | "stat_grid" | "segmented" | "graph" | "map" | string;
  visible?: BindableBoolean;
  /** UI version 18: space in a multi-column section ("auto" takes one column, "full" starts and spans a whole row). */
  span?: ComponentSpan;
  text?: string;
  /** text: body | secondary | caption | code */
  style?: string;
  label?: string;
  value?: string;
  detail?: string;
  tone?: UITone;
  ratio?: number;
  title?: string;
  subtitle?: string;
  badge?: { text: string; tone?: UITone; color?: UIColor };
  action?: UIAction;
  /** button: normal | destructive */
  role?: string;
  url?: string;
  /** field, segmented */
  name?: string;
  /** UI version 18: field local View.model binding key (never on secret fields). */
  bind?: string;
  /** field: text | secret | number | toggle | choice; chart: bar | line */
  kind?: "text" | "secret" | "number" | "toggle" | "choice" | "bar" | "line" | string;
  choices?: UIChoice[];
  placeholder?: string;
  /** chart: its series (the same labels, in the same order), the units of its left and right value axes, bars stacked */
  series?: ChartSeries[];
  unit?: string;
  right_unit?: string;
  reference_lines?: ChartReferenceLine[];
  reference_bands?: ChartReferenceBand[];
  stacked?: boolean;
  /** stat_grid */
  stats?: UIStat[];
  /** UI version 3. Any item: what it is in this view, kept across draws (the list keeps its place, an item its state). */
  key?: string;
  /** row: one of an icon (ROW_ICONS), a picture with initials to fall back on, a thumbnail; header: avatar or thumbnail (v16); empty: also its icon */
  icon?: string;
  avatar?: { url?: string; text?: string; ref?: string; path?: string };
  thumbnail?: { url?: string; aspect?: "square" | "wide" | string; ref?: string; path?: string };
  /** table */
  columns?: { title: string; align?: "start" | "end" | string }[];
  rows?: string[][];
  caption?: string;
  sortable?: TableComponent["sortable"];
  cell_styles?: TableComponent["cell_styles"];
  /** empty: a button to do something about it */
  button?: { title: string; action: UIAction };
  /** UI version 4 (#2951): header */
  badges?: { text: string; tone?: UITone }[];
  facts?: { label?: string; value: string; icon?: string }[];
  /** breadcrumb */
  crumbs?: { title: string; action?: UIAction }[];
  /** file_tree: its entries, the one selected; expand loads a directory given with nothing under it */
  entries?: TreeEntry[];
  selected?: string;
  expand?: UIAction;
  /** code, diff */
  path?: string;
  language?: string;
  start_line?: number;
  highlight?: { start: number; end: number };
  truncated?: boolean;
  load?: UIAction;
  old_path?: string;
  status?: string;
  additions?: number;
  deletions?: number;
  binary?: boolean;
  collapsed?: boolean;
  hunks?: Hunk[];
  threads?: Thread[];
  comment?: UIAction;
  /** comment_thread */
  comments?: Comment[];
  resolved?: boolean;
  reply?: UIAction;
  /** composer */
  buttons?: { title: string; action: UIAction; tone?: UITone }[];
  /** UI version 5 (#3136), diff: hidden lines asked for, viewed marks, generated files, drafts, suggestions */
  context?: UIAction;
  viewed?: boolean;
  mark_viewed?: UIAction;
  revision?: string;
  generated?: boolean;
  similarity?: number;
  draft?: UIAction;
  suggestions?: boolean;
  /** code: a link to lines on the site, {start} and {end} filled in */
  line_url?: string;
  /** UI version 13, code: go to definition, find usages and back (values path, line, column, word, intent) */
  navigate?: UIAction;
  /** UI version 6: image */
  src?: UIImageSource;
  alt?: string;
  fit?: "fill" | "fit" | string;
  no_zoom?: boolean;
  /** image: square | landscape | wide | portrait | auto */
  aspect?: string;
  /** grid, carousel */
  tiles?: UITile[];
  max_columns?: number;
  /** carousel: narrow | regular | wide */
  width?: string;
  /** row: a switch, slider or stepper; its extra actions */
  control?: UIRowControl;
  actions?: UIRowAction[];
  /** row, metric: a small trend line; row, metric, empty: the icon's color */
  spark?: UISpark;
  icon_color?: UIColor;
  /** chart: a donut's words in the hole, a candlestick's rising color */
  center?: string;
  rising?: "green" | "red" | string;
  /** field: date, time, datetime limits */
  earliest?: string;
  latest?: string;
  /** UI version 10 (#9727), graph: its nodes, edges, folds, layout, direction and the node drawn as selected (its id) */
  nodes?: UIGraphNode[];
  edges?: GraphEdge[];
  steps?: GraphStep[];
  folded?: string[];
  layout?: UIGraph["layout"];
  direction?: UIGraph["direction"];
  /** UI version 11: an orthographic 3D scene, drawn by ViewBody11.tsx. */
  camera?: SceneCamera;
  shapes?: SceneShape[];
  labels?: SceneLabel[];
  pins?: ScenePin[];
  /** UI version 12 (#14730, #14998), map: viewport framing, markers, routes, verified https links, static flag and stop list toggle */
  viewport?: UIMapViewport;
  markers?: UIMapMarker[];
  routes?: UIMapRoute[];
  links?: UIMapLink[];
  static?: boolean;
  show_list?: boolean;
}

/** A view's tabs on top (UI version 4): choosing one sends {name: value} (with the search's q) at once. */
export interface UITabs {
  name: string;
  value: string;
  items: { value: string; title?: string; badge?: string }[];
  action: UIAction;
}

/** A view's search box (UI version 3): what the user types goes to the extension as `q`, 0.3 s after they stop. */
export interface UISearch {
  placeholder?: string;
  value?: string;
  action: UIAction;
}

/** A view's filter next to its search box: one of a few, sent as `{name: value}` (with the search's `q`) at once. */
export interface UIFilter {
  name: string;
  title?: string;
  choices: UIChoice[];
  value?: string;
  action: UIAction;
}

/** A section's last line: more of the same, asked for when it scrolls into view (once) or when pressed. */
export interface UIMore {
  title?: string;
  action: UIAction;
}

/** One line, or one color of bars; no tone: the web's own series colors, in order. */
export interface ChartSeries {
  name?: string;
  tone?: UITone;
  /** UI version 6: a named color in place of the series palette */
  color?: UIColor;
  /** UI version 17: this series' own kind and value axis; omitted inherits the chart's kind and uses the left axis. */
  kind?: "bar" | "line" | "area";
  axis?: "left" | "right";
  points: ChartPoint[];
}

export interface ChartReferenceLine {
  value: number;
  label?: string;
  tone?: UITone;
  axis?: "left" | "right";
}

export interface ChartReferenceBand {
  from: number;
  to: number;
  label?: string;
  tone?: UITone;
  axis?: "left" | "right";
}

/** A value at a label; `display` is how to write it ("¥1.20"), else the web writes the value with the chart's unit. */
export interface ChartPoint {
  label: string;
  value: number;
  display?: string;
  /** UI version 17: no reading here; value is ignored and the chart leaves a gap. */
  missing?: boolean;
  /** UI version 6, candlestick: the day's open, high, low, close (value is the close) and volume */
  open?: number;
  high?: number;
  low?: number;
  close?: number;
  volume?: number;
}

/** One number of a stat_grid; the tone colors its detail. */
export interface UIStat {
  label: string;
  value: string;
  detail?: string;
  tone?: UITone;
  /** UI version 6 */
  spark?: UISpark;
}

// ── UI version 10: a graph ───────────────────────────────

/** One label/value reading of a node's inspector (UI version 10). */
export interface UIFact {
  label?: string;
  value: string;
  icon?: string;
}

/** One https link of a node's inspector (UI version 10): a title and a credential-free https url. */
export interface UIGraphNodeLink {
  title: string;
  url: string;
}

/** Only a credential-free https url opens from a node's inspector. */
export const isGraphLink = isHttps;

/** One node of a graph (UI version 10, #9727): a box with a title, a state line, a badge, an icon and a progress bar. */
export interface UIGraphNode {
  id: string;
  title: string;
  subtitle?: string;
  badge?: { text: string; tone?: UITone; color?: UIColor };
  /** A role color (never with color): colors the node's edge bar and state dot, never its text. */
  tone?: UITone;
  /** A named color (never with tone). */
  color?: UIColor;
  icon?: string;
  /** A thin bar along the node's foot, 0 to 1. */
  progress?: number;
  group?: string;
  action?: UIAction;
  /** Unix seconds when the node started and ended; ended is omitted while it is still running. */
  started_at?: number;
  ended_at?: number;
  /** Short label/value readings shown in the node's inspector. */
  facts?: UIFact[];
  /** A plain-text summary, verifier feedback or an error, shown in the node's inspector. */
  detail?: string;
  /** Session and verifier links shown in the node's inspector. */
  links?: UIGraphNodeLink[];
}

/** A graph component (UI version 10): nodes joined by edges, laid out by the app (lib/graph-layout.ts). */
export interface UIGraph {
  /** Keeps the person's pan, zoom and folding across redraws of the page. */
  key?: string;
  nodes: UIGraphNode[];
  edges: GraphEdge[];
  steps?: GraphStep[];
  layout?: "tree" | "layered" | string;
  direction?: "right" | "down" | string;
  /** A node's id: drawn as selected, and the canvas opens centred on it. */
  selected?: string;
  /** The ids of nodes whose children start folded; the person's own folds for this key take over. */
  folded?: string[];
}

// ── UI version 12: a map ────────────────────────────────

export const MAP_MARKER_CAP = 100;
export const MAP_ROUTE_CAP = 8;
export const MAP_POINT_CAP = 2000;
export const MAP_LINK_CAP = 6;

const MAP_MARKER_KINDS: readonly string[] = ["origin", "destination", "waypoint", "pin", "user"];
const MAP_TRAVEL_MODES: readonly string[] = ["driving", "walking", "transit", "cycling"];

export type UIMapMarkerKind = "origin" | "destination" | "waypoint" | "pin" | "user";
export type UIMapTravelMode = "driving" | "walking" | "transit" | "cycling";

export interface UIMapCoordinate {
  lat: number;
  lon: number;
}

export interface UIMapViewport {
  center: UIMapCoordinate;
  span_lat?: number;
  span_lon?: number;
}

export interface UIMapMarker {
  id: string;
  lat: number;
  lon: number;
  kind?: UIMapMarkerKind;
  label: string;
  subtitle?: string;
  detail?: string;
  icon?: string;
  tone?: UITone;
  color?: UIColor;
  action?: UIAction;
}

export interface UIMapRoute {
  id: string;
  label?: string;
  mode?: UIMapTravelMode;
  distance_meters?: number;
  duration_seconds?: number;
  summary?: string;
  selected?: boolean;
  tone?: UITone;
  color?: UIColor;
  points: UIMapCoordinate[];
}

export interface UIMapLink {
  title: string;
  url: string;
}

export interface UIMap {
  key?: string;
  title?: string;
  alt: string;
  caption?: string;
  aspect?: string;
  viewport?: UIMapViewport;
  markers?: UIMapMarker[];
  routes?: UIMapRoute[];
  links?: UIMapLink[];
  static?: boolean;
  show_list?: boolean;
}

export interface UISection {
  title?: string;
  footer?: string;
  visible?: BindableBoolean;
  items: UIItem[];
  key?: string;
  more?: UIMore;
  /** UI version 4: in a split view, side is the column at the start (the file tree) */
  pane?: "main" | "side" | string;
  /** UI version 8: in a columns view, full takes the whole row */
  span?: "full" | string;
  /** UI version 8: an icon before the title (from the row icons), in its color */
  icon?: string;
  icon_color?: UIColor;
  /** UI version 8: a link beside the title */
  link?: UISectionLink;
  /** UI version 8: how many rows or fields (UI v18) sit side by side on a wide screen (2 or 3; absent, one) */
  columns?: number;
  /** UI version 18: allow local expand/collapse of this section. */
  collapsible?: boolean;
  /** UI version 18: initial collapsed state when collapsible is true (default expanded). */
  collapsed?: boolean;
}

/** A link beside a section's title (UI version 8): pressed, it does its action like a row's. */
export interface UISectionLink {
  title: string;
  action: UIAction;
}

/** A card's page without its leading section keyed `status`: the line a pinned card's count row says instead (#23000).
 *  A `status` section anywhere else stays. */
export function withoutLeadingStatus(view: UIView): UIView {
  return view.sections[0]?.key === "status" ? { ...view, sections: view.sections.slice(1) } : view;
}

export interface UIView extends Pick<View, "no_cache"> {
  title?: string;
  sections: UISection[];
  /** The extension's own, sent back as it is. */
  state?: string;
  /** Draw again after this many seconds while on screen (30 at least, a day at most; 0 never). */
  refresh_after?: number;
  search?: UISearch;
  filter?: UIFilter;
  /** UI version 4 */
  tabs?: UITabs;
  /** UI version 4: split; 8: columns */
  layout?: "stack" | "split" | "columns" | string;
  /** UI version 5: the pending review's bar */
  review?: UIReview;
  /** UI version 14: bounded client-local reactive DataModel. */
  model?: Record<string, unknown>;
  /** UI version 14: preferred display mode ("inline" | "side_panel" | "fullscreen"). */
  display_mode?: "inline" | "side_panel" | "fullscreen" | string;
}

/** The pending review (UI version 5): how many drafts, a summary sent as name with the button pressed, discard. */
export interface UIReview {
  count: number;
  name: string;
  placeholder?: string;
  buttons: { title: string; action: UIAction; tone?: UITone }[];
  discard?: UIAction;
  /** The summary already written (a session review whose send failed, #151); not sent by extensions. */
  value?: string;
}

/** What a button's press answered: a new view, a word, a link; nothing at all: draw again. */
export interface UIActionResult {
  view?: UIView;
  conversation?: ConversationIntent;
  toast?: string;
  open_url?: string;
  /** UI version 3: open another page (a saved form's detail), or go back a page (the one below is drawn again). */
  push?: UIPush;
  pop?: boolean;
  /** UI version 5: lines of a file a diff's context asked for; components in place of those with the same key */
  lines?: { path: string; side?: string; start: number; lines: string[]; total?: number };
  items?: UIItem[];
}

/** Where a view is drawn: the launcher (launcher_section), the machine (machine_section), the inbox item (inbox_item), the size (a card). */
export interface UIContext {
  conversationPanel?: boolean;
  launcher?: string;
  machine?: string;
  item?: string;
  size?: "compact" | "full";
  /** The conversation a side panel is shown beside (lib/shown-conversation.ts). */
  conversation?: UIConversation;
  /** The assistant's name as the composer shows it ("Ask {name}…"), sent only to the manager's own subscription pages,
   *  which name their Set Up with … after it (docs/extensions/subscriptions.md "Pages"). */
  assistant?: string;
}

/** What the web says with every render and action (docs/extensions/extensions.md "Context"): time zone, language, platform, UI version. */
export interface UIContextSent extends Omit<UIContext, "conversationPanel"> {
  conversation_presentations?: UIParams["conversation_presentations"];
  tz?: string;
  locale?: string;
  platform: "web" | "desktop";
  ui_version: number;
  /** Component types in the current UI version that the web client does not render. */
  unsupported?: string[];
}

/** The context sent: the place's, with the browser's time zone and the app's language. */
export function uiContext(context?: UIContext): UIContextSent {
  let tz: string | undefined;
  try {
    tz = Intl.DateTimeFormat().resolvedOptions().timeZone || undefined;
  } catch {
    tz = undefined;
  }
  const locale = currentLanguage() || undefined;
  // REST headers identify the Web renderer. Keep the desktop surface hint in
  // the existing render context for compatibility with older hubs and pages.
  const platform = typeof window !== "undefined" && window.personaDesktop ? "desktop" : CLIENT_PLATFORM;
  const out: UIContextSent = { platform, ui_version: UI_VERSION };
  if (context?.conversationPanel) out.conversation_presentations = ["panel"];
  if (tz) out.tz = tz;
  if (locale) out.locale = locale;
  if (context?.launcher) out.launcher = context.launcher;
  if (context?.machine) out.machine = context.machine;
  if (context?.item) out.item = context.item;
  if (context?.size) out.size = context.size;
  if (context?.assistant) out.assistant = context.assistant;
  if (context?.conversation) out.conversation = context.conversation;
  return out;
}

// ── the hub ─────────────────────────────────────────────

// The manager's own pages are drawn and pressed like an extension's page under a reserved id (ids never start with "-"):
// where each is asked. The health pages (#13176) name the health space, which stays the default manager's whichever
// assistant the Persona page shows (lib/manager-choice.ts `managerHeaderFor` adds none to a request with `space=`).
const RESERVED_UI_PATHS: Record<string, string> = {
  [SUBSCRIPTIONS_UI]: "/subscriptions/-/ui",
  [HEALTH_INTAKE_UI]: "/assistant/health/intake/ui?space=health",
};
/** Whether `extension` is one of the manager's own pages: drawn over HTTP only, never as an extension's. */
export const isReservedUI = (extension: string): boolean => Object.hasOwn(RESERVED_UI_PATHS, extension);
/** Whether `extension` is a manager's own id (it starts with "-", which no extension's can): its pages are drawn over
 *  HTTP only and never open the native UI stream, the reserved ids above and those asked at the extensions' own path
 *  alike (Dashboards' `-pages`, #15017; the hub answers the stream's open for them with `negotiation`). */
export const httpOnlyUI = (extension: string): boolean => extension.startsWith("-");
/** The hello feature of a hub whose default manager has Dashboards: Settings › Assistant shows their switch. */
export const ASSISTANT_PAGES_FEATURE = "assistant_pages";
export const uiPath = (extension: string, ui: string) =>
  (isReservedUI(extension) ? RESERVED_UI_PATHS[extension] : undefined) ?? `${extRoot()}/${enc(extension)}/-/ui/${enc(ui)}`;

/** Draws the view (no action). A view that does not read at all is an error; unknown items are left out. */
function requestUI<T>(path: string, json: unknown, manager?: string, client?: ScopedAssistantClient) {
  const mutation = { method: "POST", json } as const;
  // A space-scoped page (the Health intake's `?space=health`) is that space's own, whichever assistant is shown:
  // stamping a manager makes the hub refuse it (lib/manager-choice.ts `managerHeaderFor` leaves such requests bare too).
  return client ? client.request<T>(path, mutation) : api<T>(path, { ...mutation, headers: stampedHeaders(/[?&]space=/.test(path) ? undefined : manager) });
}

export const renderUI = (extension: string, ui: string, context?: UIContext, state?: string, manager?: string, client?: ScopedAssistantClient) =>
  requestUI<{ view: unknown }>(uiPath(extension, ui), { context: uiContext(context), ...(state ? { state } : {}) }, manager, client).then((r) => readView(r.view));

/** A press of a button (or a row): the action's id, the view's state, and the fields' values when it submits. */
export const actUI = (extension: string, ui: string, action: string, opts: {
  context?: UIContext; state?: string; values?: Record<string, string>; manager?: string; client?: ScopedAssistantClient;
  /** The finished uploads of an action with upload (lib/extension-upload.ts). */
  uploads?: string[];
} = {}) =>
  requestUI<UIActionResult>(uiPath(extension, ui), {
    context: uiContext(opts.context), ...(opts.state ? { state: opts.state } : {}), action, ...(opts.values ? { values: opts.values } : {}),
    ...(opts.uploads?.length ? { uploads: opts.uploads } : {}),
  }, opts.manager, opts.client).then((r) => ({
    ...r,
    view: r.view ? readView(r.view) : undefined,
    // UI version 5: components in place, read as a view's are
    items: Array.isArray(r.items) ? readView({ sections: [{ items: r.items }] }).sections[0]?.items.filter((it) => it.key) : undefined,
  }));

/**
 * A section declined this gateway, or the hub found no view for this client.
 * Embedded sections are hidden and full pages show the reason.
 */
export const isUnsupported = (e: unknown): e is ApiError & { status: 404; code: "unsupported" | "unsupported_client" } =>
  e instanceof ApiError && e.status === 404 && (e.code === "unsupported" || e.code === "unsupported_client");

// ── reading a view ──────────────────────────────────────

/** The fields of a view, by name, as they start: what the extension filled in (never a secret's), toggles "true" / "false". */
export function fieldValues(view: UIView | null | undefined): Record<string, string> {
  const out: Record<string, string> = {};
  for (const s of view?.sections ?? []) {
    for (const it of s.items ?? []) {
      if (it.type !== "field" || !it.name) continue;
      if (it.kind === "secret") out[it.name] = "";
      else if (it.kind === "toggle") out[it.name] = it.value === "true" ? "true" : "false";
      else if (it.kind === "choice") out[it.name] = it.value ?? it.choices?.[0]?.value ?? "";
      else if (it.kind === "multichoice") out[it.name] = it.value ?? "[]";
      else out[it.name] = it.value ?? "";
    }
    // a segmented is a field chosen at once: a submitting button sends its choice too
    for (const it of s.items ?? []) {
      if (it.type === "segmented" && it.name) out[it.name] = it.value ?? it.choices?.[0]?.value ?? "";
    }
  }
  return out;
}

/** The values a submitting button sends: every field of the view, in the order drawn. */
export function submitValues(view: UIView | null | undefined, values: Record<string, string>): Record<string, string> {
  const start = fieldValues(view);
  const out: Record<string, string> = {};
  for (const k of Object.keys(start)) out[k] = values[k] ?? start[k];
  return out;
}

/**
 * What to do after a press: the view to show (new, or "reload" to draw again), a word to say, a link to open; `source`:
 * open the inbox item's own source page (an inbox_item's open_url persona://inbox/<item>/source, for the item it is
 * drawn for); `settings`: an intent to open its own settings, with optional prefill. The host owns the destination.
 * `ask`: the text for the assistant's main conversation (open_url persona://ask?text=…), taken only from the manager's
 * own subscription pages (`extension` SUBSCRIPTIONS_UI, docs/extensions/subscriptions.md "Pages"); `compose`: the text
 * of one of this extension's own quick prompts, to prefill a new conversation without sending it
 * (open_url persona://compose?prompt=<id>&text=<text>, docs/extensions/extensions.md "Declarative UI").
 */
export function outcome(
  r: UIActionResult,
  item?: string,
  extension?: string,
): { view?: UIView; items?: UIItem[]; reload: boolean; toast?: string; url?: string; source?: true; settings?: ExtensionSettingsIntent; ask?: string; compose?: string; track?: Route; push?: UIPush; pop?: true } {
  const url = r.open_url && isHttps(r.open_url) ? r.open_url : undefined;
  const track = r.open_url ? extensionTrackRoute(r.open_url) : undefined;
  const source = !!item && !!r.open_url && inboxSourceItem(r.open_url) === item;
  const settings = r.open_url && extension ? extensionSettingsIntent(r.open_url, extension) : undefined;
  const phone = !!r.open_url && isPhoneSettingsURL(r.open_url);
  const ask = extension === SUBSCRIPTIONS_UI && r.open_url ? askText(r.open_url) : undefined;
  const compose = r.open_url ? composeText(r.open_url) : undefined;
  const push = readPush(r.push);
  const pop = r.pop === true && !push;
  return {
    view: r.view,
    ...(r.items?.length ? { items: r.items } : {}),
    // UI version 5: lines for a diff, or components in place, say enough
    reload: !r.view && !r.toast && !r.open_url && !push && !pop && !r.items?.length && !r.lines,
    // The web has no phone settings page: say where it is instead of the extension's own toast.
    toast: phone ? phoneSettingsNote() : r.toast || undefined,
    url,
    ...(source ? { source: true as const } : {}),
    ...(settings ? { settings } : {}),
    ...(ask ? { ask } : {}),
    ...(compose ? { compose } : {}),
    ...(track ? { track } : {}),
    ...(push ? { push } : {}),
    ...(pop ? { pop: true as const } : {}),
  };
}

/** A space conversation handed back to the app. Only this narrow, read-only
 * navigation contract is accepted; an extension cannot choose another route. */
export function extensionTrackRoute(link: string): Route | undefined {
  const match = /^persona:\/\/tracks\/([^/?#]+)\/([^/?#]+)\/([^/?#]+)$/.exec(canonicalAppURL(link));
  if (!match) return undefined;
  const parts = match.slice(1);
  if (parts[1] === "health") return undefined;
  const route = parseRoute(`persona/${encodeURIComponent(parts[2])}`, `?machine=${encodeURIComponent(parts[0])}`);
  return route.name === "persona" && route.sid && route.mid ? route : undefined;
}

/** The text of a persona://ask?text=… link (an older name's scheme too, as other in-app links); undefined for any other
 *  link or an empty text. At most 8000 characters: the pages name a source, they don't carry its content. */
export function askText(link: string): string | undefined {
  const c = canonicalAppURL(link);
  if (!c.startsWith("persona://ask?")) return undefined;
  const text = new URLSearchParams(c.slice("persona://ask?".length)).get("text") ?? "";
  return text.trim() && text.length <= 8000 ? text : undefined;
}

/** The text of a persona://compose?prompt=<id>&text=<text> link (an older name's scheme too), or undefined. The hub
 *  has already checked that both match one of this extension's own quick prompts; the page only reads the text. */
export function composeText(link: string): string | undefined {
  const c = canonicalAppURL(link);
  let u: URL;
  try {
    u = new URL(c);
  } catch {
    return undefined;
  }
  if (u.protocol !== "persona:" || u.username || u.password || u.host.toLowerCase() !== "compose" || (u.pathname !== "" && u.pathname !== "/") || u.hash) return undefined;
  const params = u.searchParams;
  if ([...params.keys()].sort().join(",") !== "prompt,text") return undefined;
  const id = params.get("prompt") ?? "", text = params.get("text") ?? "";
  if (!id.trim() || id.length > 64 || /\s/.test(id)) return undefined;
  return text.trim() && [...text].length <= 8000 ? text : undefined;
}

/** How deep the pages pushed on one another go (docs/extensions/extensions.md "Page navigation"): a push past it replaces the top one. */
export const MAX_STACK = 8;

/** One page of the navigation stack: drawn by `ui` with `state`; `title` until the view says its own. */
export interface UIPage {
  ui: string;
  state?: string;
  title?: string;
  presentation?: PushPresentation;
}

/** The stack after a push from the top page of `ui`. */
export function pushPage(stack: readonly UIPage[], push: UIPush, ui: string): UIPage[] {
  const page: UIPage = {
    ui: push.ui || ui,
    ...(push.state !== undefined ? { state: push.state } : {}),
    ...(push.title ? { title: push.title } : {}),
    ...(push.presentation ? { presentation: push.presentation } : {}),
  };
  const out = [...stack, page];
  return out.length > MAX_STACK ? [...out.slice(0, MAX_STACK - 1), page] : out;
}

/**
 * The item an inbox item's source link names (persona://inbox/<item>/source, the id escaped as one path segment, as
 * docs/extensions/extensions.md "Inbox items" says); undefined for any other link.
 */
export function inboxSourceItem(url: string): string | undefined {
  const m = /^persona:\/\/inbox\/([^/?#]+)\/source$/.exec(canonicalAppURL(url));
  if (!m) return undefined;
  try {
    return decodeURIComponent(m[1]);
  } catch {
    return undefined;
  }
}

export type ExtensionSettingsIntent = { prefill?: string };

/** The phone's own settings (extension.PhoneSettingsURL on the hub), matched exactly as the hub allows it. */
export const PHONE_SETTINGS_URL = "persona://settings/connectors/phone";

/** Whether an action's link is the phone's own settings. Any look-alike (a slash, query, other case) is not. */
export function isPhoneSettingsURL(url: string): boolean {
  return url === PHONE_SETTINGS_URL;
}

/** What the web says for that link: the page is on the Android phone, not here. */
export function phoneSettingsNote(): string {
  return t("lib-extension-ui.phone_settings_on_android");
}

/** The extension can propose values for its own settings. The workbench supplies its assistant and extension IDs. */
export function extensionSettingsIntent(url: string, extension: string): ExtensionSettingsIntent | undefined {
  const m = /^persona:\/\/settings\/extensions\/([^/?#]+)(?:\?([^#]*))?$/.exec(canonicalAppURL(url));
  if (!m) return undefined;
  let id: string;
  try {
    id = decodeURIComponent(m[1]);
  } catch {
    return undefined;
  }
  if (!id || id !== extension || id.startsWith("-") || id.includes("/")) return undefined;
  if (!m[2]) return {};
  if (!m[2].startsWith("set=") || /[&;#]/.test(m[2])) return undefined;
  const set = new URLSearchParams(m[2]).get("set");
  return set && decodeSettingsPrefill(set) ? { prefill: set } : undefined;
}

// ── reading what the hub sent (UI version 2) ─────────────

/** The item types the web draws; any other is skipped (an extension newer than the web). */
export { KNOWN_ITEMS } from "./extension-ui-known-items";

/** An item the web can draw: a known type with what it needs to be drawn at all (a chart with points, a grid with stats). */
function drawable(it: unknown): it is UIItem {
  if (!isObject(it) || typeof it.type !== "string" || !KNOWN_ITEMS.includes(it.type)) return false;
  switch (it.type) {
    case "chart": {
      const series = it.series;
      const cartesian = it.kind === "bar" || it.kind === "line" || it.kind === "area";
      const pointReadable = (p: unknown) => {
        if (!isObject(p)) return false;
        if (typeof p.value === "number" && Number.isFinite(p.value)) return true;
        // UI v17 permits a missing reading to omit value; readChart17 fills its compatibility zero after this gate.
        return cartesian && p.missing === true && p.value === undefined;
      };
      return Array.isArray(series) && series.length > 0 && series.every((s) => isObject(s) && Array.isArray(s.points) && s.points.length > 0 && s.points.every(pointReadable));
    }
    case "stat_grid":
      return Array.isArray(it.stats) && it.stats.length > 0 && it.stats.every(isObject);
    case "segmented":
      return typeof it.name === "string" && !!it.name && isObject(it.action) && Array.isArray(it.choices) && it.choices.length > 0;
    case "markdown":
      return typeof it.text === "string";
    case "table":
      return Array.isArray(it.columns) && it.columns.length > 0 && it.columns.every((c) => isObject(c) && typeof c.title === "string") && Array.isArray(it.rows) && it.rows.every(Array.isArray);
    case "empty":
    case "header":
      return typeof it.title === "string" && !!it.title;
    case "breadcrumb":
      return Array.isArray(it.crumbs) && it.crumbs.length > 0 && it.crumbs.every((c) => isObject(c) && typeof c.title === "string");
    case "file_tree":
      return Array.isArray(it.entries) && it.entries.every((e) => isObject(e) && typeof e.path === "string");
    case "code":
      return typeof it.text === "string";
    case "diff":
      return typeof it.path === "string" && (it.hunks === undefined || (Array.isArray(it.hunks) && it.hunks.every((h) => isObject(h) && Array.isArray(h.lines) && h.lines.every((l) => typeof l === "string"))));
    case "comment_thread":
      return Array.isArray(it.comments) && it.comments.every((c) => isObject(c) && typeof c.author === "string");
    case "composer":
      return typeof it.name === "string" && !!it.name && Array.isArray(it.buttons) && it.buttons.some((b) => isObject(b) && readAction(b.action));
    // UI version 6: a picture that can be loaded (https, or the hub's own path), tiles with titles
    case "image":
      return imageLoadable(it.src as UIImageSource | undefined) && typeof it.alt === "string" && !!it.alt;
    case "grid":
    case "carousel":
      return Array.isArray(it.tiles) && it.tiles.some((t) => isObject(t) && typeof t.title === "string" && !!t.title);
    // UI version 10: a graph with nodes that read at all; the rest of the reading is readGraph's
    case "graph":
      return Array.isArray(it.nodes) && it.nodes.some((n: Record<string, unknown>) => isObject(n) && typeof n.id === "string" && typeof n.title === "string" && !!n.title);
    // UI version 11: a scene with a description and shapes that can be drawn
    case "scene":
      return typeof it.alt === "string" && !!it.alt && Array.isArray(it.shapes) && it.shapes.length > 0;
    // UI version 12: an interactive map with required alt text and valid geometry
    case "map":
      return Boolean(readMap(it));
    // UI version 14: reactive visual primitives & local controls
    case "cell_strip":
      return Array.isArray(it.cells) && it.cells.length > 0 && it.cells.every(isObject);
    case "matrix_grid":
      return typeof it.columns === "number" && it.columns >= 1 && Array.isArray(it.cells) && it.cells.length > 0;
    case "diagram":
      return typeof it.alt === "string" && !!it.alt && Array.isArray(it.view_box) && it.view_box.length === 4 && Array.isArray(it.nodes) && it.nodes.length > 0;
    case "formula":
      return Array.isArray(it.terms) && it.terms.length > 0;
    case "control_bar":
      return (it.kind === "pills" || it.kind === "slider") && typeof it.bind === "string" && !!it.bind;
    default:
      return true;
  }
}

/**
 * The view as the web draws it: items it does not know left out, a section they emptied gone (one with a footer
 * stays), like the hub does for an older app. Only a view that does not read at all is an error.
 */
/** `html`: keep html components (an assistant card that runs them, #4215); an extension's view never draws one. */
export function readView(raw: unknown, opts: { html?: boolean } = {}): UIView {
  if (!isObject(raw) || !Array.isArray(raw.sections)) throw new Error(t("lib-extension-ui.unreadable_view"));
  const sections: UISection[] = [];
  // an html component's own checks are the card's (ui/HtmlCard.tsx)
  const keeps = (it: unknown): it is UIItem => drawable(it) || (!!opts.html && (it as UIItem)?.type === "html");
  for (const s of raw.sections) {
    if (!isObject(s)) continue;
    const items = Array.isArray(s.items) ? s.items : [];
    const kept = items.filter(keeps).map(readItem);
    const footer = typeof s.footer === "string" ? s.footer : undefined;
    const more = isObject(s.more) && readAction(s.more.action) ? { ...(typeof s.more.title === "string" && s.more.title ? { title: s.more.title } : {}), action: readAction(s.more.action)! } : undefined;
    if (items.length > 0 && kept.length === 0 && !footer && !more) continue;
    sections.push({
      ...(typeof s.title === "string" ? { title: s.title } : {}),
      ...(footer ? { footer } : {}),
      ...(typeof s.visible === "boolean" || isExprCall(s.visible) ? { visible: s.visible } : {}),
      items: kept,
      ...(typeof s.key === "string" && s.key ? { key: s.key } : {}),
      ...(more ? { more } : {}),
      ...(s.pane === "side" ? { pane: "side" } : {}),
      ...readSection8(s),
    });
  }
  const view: UIView = { sections };
  if (typeof raw.title === "string") view.title = raw.title;
  if (typeof raw.state === "string") view.state = raw.state;
  if (typeof raw.no_cache === "boolean") view.no_cache = raw.no_cache;
  if (typeof raw.refresh_after === "number") view.refresh_after = raw.refresh_after;
  if (isObject(raw.model)) view.model = raw.model;
  if (raw.display_mode === "inline" || raw.display_mode === "side_panel" || raw.display_mode === "fullscreen") {
    view.display_mode = raw.display_mode;
  }
  if (isObject(raw.search) && readAction(raw.search.action)) {
    view.search = {
      action: readAction(raw.search.action)!,
      ...(typeof raw.search.placeholder === "string" ? { placeholder: raw.search.placeholder } : {}),
      ...(typeof raw.search.value === "string" ? { value: raw.search.value } : {}),
    };
  }
  if (raw.layout === "split" || raw.layout === "columns") view.layout = raw.layout;
  const tb = raw.tabs;
  if (isObject(tb) && typeof tb.name === "string" && tb.name && readAction(tb.action) && Array.isArray(tb.items)) {
    const items = tb.items.flatMap((i) =>
      isObject(i) && typeof i.value === "string" && i.value
        ? [{ value: i.value, ...(typeof i.title === "string" ? { title: i.title } : {}), ...(typeof i.badge === "string" && i.badge ? { badge: i.badge } : {}) }]
        : [],
    );
    if (items.length > 1) view.tabs = { name: tb.name, value: typeof tb.value === "string" ? tb.value : items[0].value, items, action: readAction(tb.action)! };
  }
  // UI version 5: the pending review's bar
  const rv = raw.review;
  if (isObject(rv) && typeof rv.name === "string" && rv.name && Array.isArray(rv.buttons)) {
    const buttons = rv.buttons.flatMap((b) => (isObject(b) && typeof b.title === "string" && readAction(b.action) ? [{ title: b.title, action: readAction(b.action)!, ...(typeof b.tone === "string" ? { tone: b.tone as UITone } : {}) }] : []));
    if (buttons.length)
      view.review = {
        count: typeof rv.count === "number" && rv.count > 0 ? Math.floor(rv.count) : 0,
        name: rv.name,
        buttons,
        ...(typeof rv.placeholder === "string" ? { placeholder: rv.placeholder } : {}),
        ...(readAction(rv.discard) ? { discard: readAction(rv.discard) } : {}),
      };
  }
  const f = raw.filter;
  if (isObject(f) && typeof f.name === "string" && f.name && readAction(f.action) && Array.isArray(f.choices)) {
    const choices = f.choices.filter((c): c is UIChoice => isObject(c) && typeof c.value === "string");
    if (choices.length > 1) {
      view.filter = {
        name: f.name,
        choices,
        action: readAction(f.action)!,
        ...(typeof f.title === "string" ? { title: f.title } : {}),
        ...(typeof f.value === "string" ? { value: f.value } : {}),
      };
    }
  }
  return view;
}

/** A section's fields of UI version 8 & 18: span, icon and icon color, link, columns, and collapsible fold state. */
function readSection8(s: Record<string, unknown>): Partial<UISection> {
  const out: Partial<UISection> = {};
  for (const k of ["span", "icon", "icon_color"]) if (typeof s[k] === "string" && s[k]) (out as Record<string, unknown>)[k] = s[k];
  if (typeof s.columns === "number" && s.columns > 1) out.columns = Math.min(3, Math.floor(s.columns));
  if (s.collapsible === true) {
    out.collapsible = true;
    if (typeof s.collapsed === "boolean") out.collapsed = s.collapsed;
  }
  const l = s.link;
  if (isObject(l) && typeof l.title === "string" && l.title && readAction(l.action)) out.link = { title: l.title, action: readAction(l.action)! };
  return out;
}

/**
 * A graph as the web draws it (UI version 10, #9727): the hub has already checked the ids, edges and folds; what does
 * not read here is left out node by node, never drawn half. An edge whose ends are both kept stays; a `selected` or a
 * `folded` id that is gone is dropped. The tone and the color are kept as sent (never both; the drawing holds a
 * progress to 0–1 and leaves an unknown color or icon out).
 */
export function readGraph(raw: unknown): UIGraph | undefined {
  if (!isObject(raw) || !Array.isArray(raw.nodes)) return undefined;
  const byId = new Map<string, UIGraphNode>();
  for (const n of raw.nodes) {
    if (!isObject(n) || typeof n.id !== "string" || !n.id || typeof n.title !== "string" || !n.title) continue;
    const node: UIGraphNode = { id: n.id, title: n.title };
    if (typeof n.subtitle === "string") node.subtitle = n.subtitle;
    if (isObject(n.badge) && typeof n.badge.text === "string" && n.badge.text)
      node.badge = { text: n.badge.text, ...(typeof n.badge.tone === "string" ? { tone: toneOf(n.badge.tone as string) } : {}), ...(colorOf(n.badge.color as string) ? { color: colorOf(n.badge.color as string)! } : {}) };
    if (TONES.includes(n.tone as string)) node.tone = n.tone as UITone;
    if (colorOf(n.color as string)) node.color = colorOf(n.color as string)!;
    if (typeof n.icon === "string") node.icon = n.icon;
    if (typeof n.progress === "number" && Number.isFinite(n.progress)) node.progress = n.progress;
    if (typeof n.group === "string" && n.group) node.group = n.group;
    // UI version 10's inspector fields: the timing, the readings, the summary and the links, each as it reads.
    // Character bounds count Unicode code points (Array.from), matching the hub's utf8.RuneCountInString.
    const runeLen = (s: string) => Array.from(s).length;
    const runeSlice = (s: string, max: number) => Array.from(s).slice(0, max).join("");
    if (typeof n.started_at === "number" && Number.isFinite(n.started_at) && n.started_at >= 0) node.started_at = n.started_at;
    if (typeof n.ended_at === "number" && Number.isFinite(n.ended_at) && n.ended_at >= 0 && (node.started_at === undefined || n.ended_at >= node.started_at)) node.ended_at = n.ended_at;
    if (Array.isArray(n.facts)) {
      const facts = n.facts
        .filter((f): f is Record<string, unknown> => isObject(f) && typeof f.value === "string" && !!f.value && runeLen(f.value) <= 2000)
        .slice(0, 8)
        .map((f) => ({
          ...(typeof f.label === "string" && runeLen(f.label) <= 200 ? { label: f.label } : {}),
          value: f.value as string,
          ...(typeof f.icon === "string" ? { icon: f.icon } : {}),
        }));
      if (facts.length) node.facts = facts;
    }
    if (typeof n.detail === "string" && n.detail.length > 0) node.detail = runeSlice(n.detail, 2000);
    if (Array.isArray(n.links)) {
      const links = n.links
        .filter(
          (l): l is Record<string, unknown> =>
            isObject(l) && typeof l.title === "string" && !!l.title && runeLen(l.title) <= 80 && typeof l.url === "string" && runeLen(l.url) <= 2000 && isGraphLink(l.url),
        )
        .slice(0, 8)
        .map((l) => ({ title: l.title as string, url: l.url as string }));
      if (links.length) node.links = links;
    }
    const action = readAction(n.action);
    if (action) node.action = action;
    byId.set(node.id, node);
  }
  if (!byId.size) return undefined;
  const edges: GraphEdge[] = [];
  for (const e of Array.isArray(raw.edges) ? raw.edges : []) {
    if (!isObject(e) || typeof e.from !== "string" || typeof e.to !== "string") continue;
    if (e.from === e.to || !byId.has(e.from) || !byId.has(e.to)) continue;
    if (edges.some((x) => x.from === e.from && x.to === e.to)) continue;
    edges.push({
      from: e.from,
      to: e.to,
      ...(typeof e.label === "string" && e.label.trim() && { label: Array.from(e.label).slice(0, 40).join("") }),
      ...(typeof e.tone === "string" && TONES.includes(e.tone) && { tone: toneOf(e.tone) }),
    });
  }
  const out: UIGraph = { nodes: [...byId.values()], edges };
  if (Array.isArray(raw.steps)) {
    const steps: GraphStep[] = [];
    for (const step of raw.steps.slice(0, 20)) {
      if (!isObject(step) || typeof step.title !== "string" || !step.title.trim()) continue;
      const nodes = Array.isArray(step.nodes)
        ? step.nodes.slice(0, 60).filter((id): id is string => typeof id === "string" && byId.has(id))
        : undefined;
      const stepEdges = Array.isArray(step.edges)
        ? step.edges.slice(0, 120)
          .flatMap((ref) => {
            if (!isObject(ref) || typeof ref.from !== "string" || typeof ref.to !== "string") return [];
            return edges.some((edge) => edge.from === ref.from && edge.to === ref.to) ? [{ from: ref.from, to: ref.to }] : [];
          })
        : undefined;
      steps.push({
        title: Array.from(step.title).slice(0, 120).join(""),
        ...(typeof step.detail === "string" && { detail: Array.from(step.detail).slice(0, 500).join("") }),
        nodes,
        edges: stepEdges,
      });
    }
    if (steps.length) out.steps = steps;
  }
  if (typeof raw.key === "string" && raw.key) out.key = raw.key;
  if (raw.layout === "tree" || raw.layout === "layered") out.layout = raw.layout;
  if (raw.direction === "right" || raw.direction === "down") out.direction = raw.direction;
  if (typeof raw.selected === "string" && byId.has(raw.selected)) out.selected = raw.selected;
  if (Array.isArray(raw.folded)) out.folded = raw.folded.filter((f) => typeof f === "string" && byId.has(f));
  return out;
}

const isMapCoord = (c: unknown): c is UIMapCoordinate =>
  isObject(c) &&
  typeof c.lat === "number" && Number.isFinite(c.lat) && c.lat >= -90 && c.lat <= 90 &&
  typeof c.lon === "number" && Number.isFinite(c.lon) && c.lon >= -180 && c.lon <= 180;

/**
 * Validates and normalizes a UI version 12 `map` component matching sdk/go/wire/viewcheck12.go:
 * required `alt`, at least one valid geometry source (`viewport`, `markers`, or `routes`), WGS-84 bounds,
 * unique IDs, mutually exclusive `tone` / `color`, route point caps, and credential-free https links.
 */
export function readMap(raw: unknown): UIMap | undefined {
  if (!isObject(raw) || typeof raw.alt !== "string" || !raw.alt.trim()) return undefined;
  const runeLen = (s: string) => Array.from(s).length;
  const runeSlice = (s: string, max: number) => Array.from(s).slice(0, max).join("");

  let viewport: UIMapViewport | undefined;
  if (isObject(raw.viewport) && isMapCoord(raw.viewport.center)) {
    const vp: UIMapViewport = { center: { lat: raw.viewport.center.lat, lon: raw.viewport.center.lon } };
    if (typeof raw.viewport.span_lat === "number" && Number.isFinite(raw.viewport.span_lat) && raw.viewport.span_lat >= 0.0001 && raw.viewport.span_lat <= 180) {
      vp.span_lat = raw.viewport.span_lat;
    }
    if (typeof raw.viewport.span_lon === "number" && Number.isFinite(raw.viewport.span_lon) && raw.viewport.span_lon >= 0.0001 && raw.viewport.span_lon <= 360) {
      vp.span_lon = raw.viewport.span_lon;
    }
    viewport = vp;
  }

  const markers: UIMapMarker[] = [];
  const markerIds = new Set<string>();
  for (const m of Array.isArray(raw.markers) ? raw.markers : []) {
    if (markers.length >= MAP_MARKER_CAP) break;
    if (!isObject(m) || typeof m.id !== "string" || !m.id || runeLen(m.id) > 128 || markerIds.has(m.id)) continue;
    if (!isMapCoord(m) || typeof m.label !== "string" || !m.label.trim()) continue;
    markerIds.add(m.id);
    const tone = typeof m.tone === "string" && TONES.includes(m.tone) ? (m.tone as UITone) : undefined;
    const color = !tone ? colorOf(m.color as string) : undefined;
    const marker: UIMapMarker = {
      id: m.id,
      lat: m.lat,
      lon: m.lon,
      label: runeSlice(m.label, 200),
      ...(typeof m.kind === "string" && MAP_MARKER_KINDS.includes(m.kind) ? { kind: m.kind as UIMapMarkerKind } : {}),
      ...(typeof m.subtitle === "string" && m.subtitle ? { subtitle: runeSlice(m.subtitle, 200) } : {}),
      ...(typeof m.detail === "string" && m.detail ? { detail: runeSlice(m.detail, 2000) } : {}),
      ...(typeof m.icon === "string" && m.icon ? { icon: m.icon } : {}),
      ...(tone ? { tone } : {}),
      ...(color ? { color } : {}),
      ...(readAction(m.action) ? { action: readAction(m.action) } : {}),
    };
    markers.push(marker);
  }

  const routes: UIMapRoute[] = [];
  const routeIds = new Set<string>();
  let totalPoints = 0;
  for (const r of Array.isArray(raw.routes) ? raw.routes : []) {
    if (routes.length >= MAP_ROUTE_CAP) break;
    if (!isObject(r) || typeof r.id !== "string" || !r.id || runeLen(r.id) > 128 || routeIds.has(r.id)) continue;
    if (!Array.isArray(r.points) || r.points.length < 2 || !r.points.every(isMapCoord)) continue;
    if (totalPoints + r.points.length > MAP_POINT_CAP) continue;
    routeIds.add(r.id);
    totalPoints += r.points.length;
    const tone = typeof r.tone === "string" && TONES.includes(r.tone) ? (r.tone as UITone) : undefined;
    const color = !tone ? colorOf(r.color as string) : undefined;
    const route: UIMapRoute = {
      id: r.id,
      points: r.points.map((p) => ({ lat: p.lat, lon: p.lon })),
      ...(typeof r.label === "string" && r.label ? { label: runeSlice(r.label, 200) } : {}),
      ...(typeof r.mode === "string" && MAP_TRAVEL_MODES.includes(r.mode) ? { mode: r.mode as UIMapTravelMode } : {}),
      ...(typeof r.distance_meters === "number" && Number.isFinite(r.distance_meters) && r.distance_meters >= 0 && r.distance_meters <= 100_000_000
        ? { distance_meters: Math.round(r.distance_meters) } : {}),
      ...(typeof r.duration_seconds === "number" && Number.isFinite(r.duration_seconds) && r.duration_seconds >= 0 && r.duration_seconds <= 100_000_000
        ? { duration_seconds: Math.round(r.duration_seconds) } : {}),
      ...(typeof r.summary === "string" && r.summary ? { summary: runeSlice(r.summary, 200) } : {}),
      ...(r.selected === true ? { selected: true } : {}),
      ...(tone ? { tone } : {}),
      ...(color ? { color } : {}),
    };
    routes.push(route);
  }

  if (!viewport && !markers.length && !routes.length) return undefined;

  const links: UIMapLink[] = [];
  if (Array.isArray(raw.links)) {
    for (const l of raw.links) {
      if (links.length >= MAP_LINK_CAP) break;
      if (
        isObject(l) &&
        typeof l.title === "string" && runeLen(l.title.trim()) >= 1 && runeLen(l.title) <= 80 &&
        typeof l.url === "string" && runeLen(l.url) >= 1 && runeLen(l.url) <= 2000 &&
        l.url.trim() === l.url && isGraphLink(l.url)
      ) {
        links.push({ title: l.title, url: l.url });
      }
    }
  }

  return {
    alt: runeSlice(raw.alt, 500),
    ...(typeof raw.key === "string" && raw.key ? { key: runeSlice(raw.key, 128) } : {}),
    ...(typeof raw.title === "string" && raw.title ? { title: runeSlice(raw.title, 2000) } : {}),
    ...(typeof raw.caption === "string" && raw.caption ? { caption: runeSlice(raw.caption, 2000) } : {}),
    ...(typeof raw.aspect === "string" && raw.aspect ? { aspect: raw.aspect } : {}),
    ...(viewport ? { viewport } : {}),
    ...(markers.length ? { markers } : {}),
    ...(routes.length ? { routes } : {}),
    ...(links.length ? { links } : {}),
    ...(typeof raw.static === "boolean" ? { static: raw.static } : {}),
    ...(typeof raw.show_list === "boolean" ? { show_list: raw.show_list } : {}),
  };
}

function readThumbnail(raw: unknown): UIItem["thumbnail"] {
  if (!isObject(raw)) return undefined;
  const url = typeof raw.url === "string" && isHttps(raw.url) ? raw.url : undefined;
  const ref = typeof raw.ref === "string" && raw.ref ? raw.ref : undefined;
  const path = typeof raw.path === "string" && isImagePath(raw.path) ? raw.path : undefined;
  if (!url && !ref && !path) return undefined;
  const aspect = raw.aspect === "wide" || raw.aspect === "square" ? raw.aspect : undefined;
  return { ...(url ? { url } : {}), ...(ref ? { ref } : {}), ...(path ? { path } : {}), ...(aspect ? { aspect } : {}) };
}

/** Defensive v17 reading for both extension Views and fenced persona-view cards. Unknown optional fields degrade away. */
function readChart17(out: UIItem, raw: Record<string, unknown>): void {
  const supported = out.kind === "bar" || out.kind === "line" || out.kind === "area";
  out.series = (out.series ?? []).map((series) => {
    const copy = { ...series };
    if (supported && (series.kind === "bar" || series.kind === "line" || series.kind === "area")) copy.kind = series.kind;
    else delete copy.kind;
    if (supported && (series.axis === "left" || series.axis === "right")) copy.axis = series.axis;
    else delete copy.axis;
    copy.points = series.points.map((point) => {
      const p = { ...point };
      if (supported && p.missing === true && p.value === undefined) p.value = 0;
      if (supported && typeof p.missing === "boolean") return p;
      delete p.missing;
      return p;
    });
    return copy;
  });
  if (!supported) {
    delete out.reference_lines;
    delete out.reference_bands;
    delete out.right_unit;
    return;
  }
  if (typeof raw.right_unit === "string") out.right_unit = raw.right_unit;
  else delete out.right_unit;
  const axis = (value: unknown): "left" | "right" | undefined => value === "left" || value === "right" ? value : undefined;
  if (Array.isArray(raw.reference_lines)) {
    out.reference_lines = raw.reference_lines.slice(0, 8).flatMap((line) => {
      if (!isObject(line) || typeof line.value !== "number" || !Number.isFinite(line.value)) return [];
      const a = axis(line.axis);
      return [{
        value: line.value,
        ...(typeof line.label === "string" ? { label: line.label } : {}),
        ...(typeof line.tone === "string" ? { tone: toneOf(line.tone) } : {}),
        ...(a ? { axis: a } : {}),
      }];
    });
  } else delete out.reference_lines;
  if (Array.isArray(raw.reference_bands)) {
    out.reference_bands = raw.reference_bands.slice(0, 6).flatMap((band) => {
      if (!isObject(band) || typeof band.from !== "number" || !Number.isFinite(band.from) || typeof band.to !== "number" || !Number.isFinite(band.to) || band.from >= band.to) return [];
      const a = axis(band.axis);
      return [{
        from: band.from,
        to: band.to,
        ...(typeof band.label === "string" ? { label: band.label } : {}),
        ...(typeof band.tone === "string" ? { tone: toneOf(band.tone) } : {}),
        ...(a ? { axis: a } : {}),
      }];
    });
  } else delete out.reference_bands;
}

/** An item with its actions read; an empty's button (`action: {title, action}`) under `button`. */
function readItem(it: UIItem): UIItem {
  const raw = it as unknown as Record<string, unknown>;
  const span = raw.span === "auto" || raw.span === "full" ? raw.span : undefined;
  if (it.type === "empty") {
    const b = raw.button ?? raw.action;
    const out: UIItem = { ...it, action: undefined, button: undefined };
    if (span) out.span = span;
    else delete out.span;
    if (isObject(b) && typeof b.title === "string" && readAction(b.action)) out.button = { title: b.title, action: readAction(b.action)! };
    return out;
  }
  const out: UIItem = { ...it };
  if (span) out.span = span;
  else delete out.span;
  if (it.type === "field") {
    const bind = typeof raw.bind === "string" ? raw.bind : "";
    const bindLen = Array.from(bind).length;
    if (it.kind !== "secret" && bindLen >= 1 && bindLen <= 64 && !isForbiddenProtoKey(bind)) out.bind = bind;
    else delete out.bind;
  }
  if (it.type === "chart") readChart17(out, raw);
  if (it.type === "header") {
    // UI version 16: header.thumbnail is mutually exclusive with header.avatar.
    if (isObject(raw.avatar)) {
      delete out.thumbnail;
    } else if ("thumbnail" in raw) {
      const thumbnail = readThumbnail(raw.thumbnail);
      if (thumbnail) out.thumbnail = thumbnail;
      else delete out.thumbnail;
    }
  }
  if (isObject(raw.action)) out.action = readAction(raw.action);
  // UI version 10: a graph's nodes, edges and folds, read as a view's actions are
  if (it.type === "graph") {
    const graph = readGraph(raw);
    if (graph) out.nodes = graph.nodes as unknown as UIItem["nodes"];
    else delete out.nodes;
    out.edges = graph?.edges;
    out.steps = graph?.steps;
    out.folded = graph?.folded as unknown as UIItem["folded"];
    if (graph?.layout) out.layout = graph.layout as UIItem["layout"];
    else delete out.layout;
    if (graph?.direction) out.direction = graph.direction as unknown as UIItem["direction"];
    else delete out.direction;
    if (graph?.selected) out.selected = graph.selected;
    else delete out.selected;
  }
  // UI version 11: a scene's pins carry the same checked actions as rows and tiles.
  if (it.type === "scene" && Array.isArray(raw.pins)) {
    out.pins = raw.pins.filter(isObject).map((pin) => ({ ...pin, action: readAction(pin.action) })) as ScenePin[];
  }
  if (it.type === "map") {
    const map = readMap(raw);
    if (map) {
      out.alt = map.alt;
      if (map.key !== undefined) out.key = map.key; else delete out.key;
      if (map.title !== undefined) out.title = map.title; else delete out.title;
      if (map.caption !== undefined) out.caption = map.caption; else delete out.caption;
      if (map.aspect !== undefined) out.aspect = map.aspect; else delete out.aspect;
      if (map.viewport !== undefined) out.viewport = map.viewport; else delete out.viewport;
      if (map.markers !== undefined) out.markers = map.markers; else delete out.markers;
      if (map.routes !== undefined) out.routes = map.routes; else delete out.routes;
      if (map.links !== undefined) out.links = map.links; else delete out.links;
      if (map.static !== undefined) out.static = map.static; else delete out.static;
      if (map.show_list !== undefined) out.show_list = map.show_list; else delete out.show_list;
    }
  }
  // UI version 4: the other places an action sits, each read the same way
  for (const k of ["expand", "load", "comment", "reply", "context", "mark_viewed", "draft", "navigate"] as const) if (k in raw) out[k] = readAction(raw[k]);
  // UI version 6: a row's control and extra actions, a grid's or a carousel's tiles
  readV6(out as unknown as Record<string, unknown>, raw);
  if ("line_url" in raw && !isHttps(String(raw.line_url).replaceAll("{start}", "1").replaceAll("{end}", "1"))) delete out.line_url;
  if (Array.isArray(raw.crumbs)) out.crumbs = (raw.crumbs as Record<string, unknown>[]).map((c) => ({ title: String(c.title), ...(readAction(c.action) ? { action: readAction(c.action) } : {}) }));
  if (Array.isArray(raw.buttons))
    out.buttons = (raw.buttons as unknown[]).flatMap((b) => (isObject(b) && typeof b.title === "string" && readAction(b.action) ? [{ title: b.title, action: readAction(b.action)!, ...(typeof b.tone === "string" ? { tone: b.tone as UITone } : {}) }] : []));
  if (Array.isArray(raw.threads))
    out.threads = (raw.threads as unknown[]).flatMap((th) => (isObject(th) && Array.isArray(th.comments) && typeof th.line === "number" ? [{ ...(th as unknown as Thread), reply: readAction(th.reply), resolve: readAction(th.resolve) }] : []));
  return out;
}

/** How long until a view is drawn again, in ms: refresh_after held to 30 s … a day; 0 never. */
export function refreshDelay(view: UIView | null | undefined): number {
  const s = view?.refresh_after;
  if (typeof s !== "number" || !Number.isFinite(s) || s <= 0) return 0;
  return Math.min(86400, Math.max(30, s)) * 1000;
}
