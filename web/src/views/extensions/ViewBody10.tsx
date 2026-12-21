// UI version 10 (#9727, docs/extensions/extensions.md "UI version 10"): a view's `graph` drawn as an interactive
// canvas — nodes as DOM buttons on a transformed layer, the edges in one SVG behind them, group frames, fold
// controls, the selected node's ring; drag and wheel pan, pinch and Ctrl/Cmd + wheel and the buttons zoom (25%–200%),
// Fit, and a Full screen overlay with the same canvas. A chunk of its own, loaded with the first view that has a
// graph (ViewBody.tsx), never the first screen or the idle preload. The layout is lib/graph-layout.ts, the shared
// rules in slots; a `layered` graph with groups is placed in bands (lib/graph-bands.ts, #31932), the others multiply
// the slots by the web's node pitch. A walkthrough's steps dim what they are not about and fly the camera to theirs
// (lib/graph-camera.ts); the steps list, the phone's sheet: GraphPanels.tsx; what only this chunk styles: ViewBody10.css.
import { memo, useCallback, useContext, useEffect, useId, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { t } from "../../i18n";
import { layOutGraph } from "../../lib/graph-layout";
import { bandGraph } from "../../lib/graph-bands";
import { around, farFlight, fitView, fly, freeArea, FLY_MS, GLIDE_MS, inSight, reducedMotion, transformOf as cssTransform, type Cover } from "../../lib/graph-camera";
import { cubicPoints, grow, placeLabels, routeGraph, type Box, type RoutedLabel } from "../../lib/graph-route";
import { toneOf, type UIAction, type UIItem, type UIGraphNode } from "../../lib/extension-ui";
import { hue } from "../../lib/extension-ui-v6";
import { openLink, opensInApp } from "../../lib/links";
import { linkHref } from "../../lib/link-more";
import { useLinkManager } from "../../lib/manager-choice";
import { formatDuration } from "../../lib/turns";
import { ownerContext } from "../../lib/extension-owner";
import { useCloseOnBack } from "../../lib/back-close";
import { useGraphNarrowLab } from "../../lib/labs";
import { cx, EASE, IconButton, Spinner } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { useEscapeClose, useModalFocus } from "../../ui/overlay";
import { Badge, gaugePercent, glyphOf } from "./ViewBody6";
import { ROW_ICON } from "./ViewBody";
import { GraphSheet, GraphSteps, stepTitle, type Detent } from "./GraphPanels";
import "./ViewBody10.css";

// The web's node pitch, at the standard text size; the whole of it follows the page's text-size choice
// (--text-scale, small 12/13 and large 14/13, styles.css), as every font does — the graph's node is a size of the
// design system (docs/design/DESIGN_SYSTEM.md, the graph of "UI version 10"), so it grows with the text.
const NODE_W = 224;
const NODE_H = 64;
const PITCH_X = 272;
const PITCH_Y = 92;
// The layer's own margin, so a group's frame and its title never touch the edge.
const MARGIN = 32;
// What a fitted view keeps free around the drawing.
const INSET = 40;
// A group's frame reaches this far above its members (its title) and around them.
const FRAME_PAD = 12;
const CAPTION = 28;
// 0.25 pans and zooms; a compact card's still fitted preview has no floor above this (a big graph fits 200 px;
// iOS calls it graphPreviewMinScale 0.01).
const MIN_ZOOM = 0.25;
const MIN_STILL_ZOOM = 0.01;
const MAX_ZOOM = 2;
// The opening view and Fit go up to 125%: a small graph on a large screen fills more of it (a still preview stays at
// most 100%); a step's camera never zooms past max(100%, the whole graph's fit).
const OPEN_MAX = 1.25;
// Double click on the canvas zooms in this much about the pointer; a drag let go faster than INERTIA_MIN px/ms glides
// on, slowing by INERTIA_DECAY per ms.
const DOUBLE_ZOOM = 1.6;
const INERTIA_MIN = 0.3;
const INERTIA_DECAY = 0.994;
// The inspector floating over a wide canvas covers this much of its trailing side (its width and its margins).
const FLOAT_COVER = 344;
const STEP = 1.25;
const FOLD_SIZE = 24;
const FOLD_CLEARANCE = 4;
const MAX_FOLD_SCALE = 1.35;
// Settings › Labs "Graph cards that fit a phone" (lib/labs.ts GRAPH_NARROW_KEY), only while it is on: a canvas
// narrower than NARROW_W draws a graph without a `direction` top to bottom as a still preview tall enough to read
// (fitted with NARROW_INSET around it, at most NARROW_MAX_SHARE of the window), and Full screen opens it whole when
// that is at least NARROW_FIT_FLOOR; every edge ends in an ARROW-long arrowhead; a node title wraps to two lines.
const NARROW_W = 600;
const NARROW_INSET = 4;
const NARROW_FIT_FLOOR = 0.5;
const NARROW_MAX_SHARE = 0.7;
const PREVIEW_H = 200;
// A card's preview at most this tall (the drawing's proportions at the card's width, from PREVIEW_H).
const CARD_MAX_H = 320;
const ARROW = 6;
// A narrow canvas's node pitch (each client's own token, DESIGN_SYSTEM.md's graph): a node two thirds as wide, so two
// of them side by side fit a phone near full size, with a title of about a dozen characters a line, and a thinner
// margin around the layer.
const NARROW_NODE_W = 152;
const NARROW_PITCH_X = 180;
// Left to right the narrow node keeps the usual 48 px gap to its children: a fold control sits in that gap, and a
// 28 px one would hold it under 24 px on screen below 100% (#31932).
const NARROW_PITCH_RIGHT = 200;
const NARROW_MARGIN = 16;
// The lab draws a top-to-bottom graph's lines and labels through lib/graph-route.ts; a graph with edge labels gets this
// much more row gap for them. LABEL_H is a label's box height (text-submeta on one line), before the text size.
const ROUTE_LABEL_ROOM = 20;
const LABEL_H = 16;
const LABEL_FONT = 11.5;

const clamp = (v: number, min: number, max: number) => Math.min(max, Math.max(min, v));

/** Bounded counter-scale for FoldControl inside the zoomed layer: keeps the control readable around normal zoom
 *  levels without inflating past the node gap at low zoom or growing oversized when zoomed in. */
export function graphFoldScale(zoom: number, gap: number): number {
  const safeZoom = Number.isFinite(zoom) && zoom > 0 ? zoom : 1;
  const maxByGap = Math.max(1, (gap - FOLD_CLEARANCE) / FOLD_SIZE);
  return clamp(1 / safeZoom, 1 / MAX_ZOOM, Math.min(MAX_FOLD_SCALE, maxByGap));
}

/** Screen-space extent of FoldControl past its node edge along the layout axis. */
export function graphFoldReach(zoom: number, gap: number): number {
  const safeZoom = Number.isFinite(zoom) && zoom > 0 ? zoom : 1;
  return (gap / 2 + (FOLD_SIZE / 2) * graphFoldScale(safeZoom, gap)) * safeZoom;
}

/** A node's tone (a role color) as one of the named hues the web's `--hue-*` colors are. */
const TONE_HUE: Record<string, string> = { positive: "green", caution: "orange", danger: "red" };
const nodeColor = (n: UIGraphNode): string | undefined => (n.color ? hue(n.color) : n.tone ? hue(TONE_HUE[toneOf(n.tone)]) : undefined);
const EDGE_COLOR: Record<string, string> = { positive: "var(--green)", caution: "var(--orange)", danger: "var(--red)" };
// The graph-card lab's arrowheads, one marker per stroke an edge can have: the plain hairline ink (the SVG's own
// currentColor), a walkthrough step's accent ink, and the three semantic tones.
const ARROW_FILLS: [string, string][] = [["plain", "currentColor"], ["step", "var(--accent-ink)"], ...Object.entries(EDGE_COLOR)];
const edgeKey = (from: string, to: string) => JSON.stringify([from, to]);

/** A node the control room opens in place: it carries readings, a summary or links. */
const isRichNode = (n: UIGraphNode): boolean => Boolean(n.facts?.length || n.detail || n.links?.length);

/** The clock ladder of the timeline: whole seconds from 15s up to multi-day spans, with a dynamic cap beyond that. */
const STEPS = [15, 60, 300, 900, 3600, 21600, 86400, 604800, 2592000, 31536000];
const pad2 = (n: number) => String(n).padStart(2, "0");
/** A tick as the person's own clock: HH:MM:SS under a minute, HH:MM under a day, YYYY-MM-DD at a day or wider. */
const clockAt = (seconds: number, step: number): string => {
  const d = new Date(seconds * 1000);
  if (step >= 86400) return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
  return step < 60 ? `${pad2(d.getHours())}:${pad2(d.getMinutes())}:${pad2(d.getSeconds())}` : `${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
};

interface CanvasView { x: number; y: number; zoom: number }

/** What a `key` keeps across redraws (docs: the person's pan, zoom and folding; a re-fit only while untouched). */
interface GraphStore { view: CanvasView; moved: boolean; folds: Set<string> | null }

/** Every canvas's persistence, by its owner and its `key`: one entry per owner, so two extensions using the same key
 *  never share what it keeps. Capped, but never at the cost of a canvas that is still mounted: when the cap is hit,
 *  the oldest entry no mounted canvas holds goes first, so a long session cannot evict the key on screen and quietly
 *  undo the person's pan when its states redraw. */
const STORES = new Map<string, GraphStore>();
const STORE_CAP = 128;
/** The store ids the mounted canvases hold now, with how many of them hold each (two canvases can share a key: the
 *  page and a card of the same view). Kept by the canvas itself, so it never lies. */
const HELD = new Map<string, number>();
const evict = () => {
  for (const id of STORES.keys()) if (!HELD.get(id)) {
    STORES.delete(id);
    return;
  }
};
const storeFor = (scope: string, key: string): GraphStore => {
  const id = `${scope}\u0000${key}`;
  let s = STORES.get(id);
  if (s) {
    STORES.delete(id); // touched: the oldest entries evict first
    STORES.set(id, s);
    return s;
  }
  if (STORES.size >= STORE_CAP) evict();
  STORES.set(id, (s = { view: { x: 0, y: 0, zoom: 1 }, moved: false, folds: null }));
  return s;
};
/** Forgets what every key kept (a test's clean slate; the page never calls it). */
export const forgetGraphStores = () => STORES.clear();

const KEY_PAN: Readonly<Record<string, [number, number]>> = {
  ArrowLeft: [48, 0], ArrowRight: [-48, 0], ArrowUp: [0, 48], ArrowDown: [0, -48],
};

/** A node's label, as the doc reads it: the title, then the badge, subtitle, progress, then "under <parent>". */
function nodeLabel(n: UIGraphNode, parentTitle: string | undefined): string {
  const parts = [n.title, n.badge?.text, n.subtitle, n.progress !== undefined ? `${gaugePercent(n.progress)}%` : ""].filter(Boolean);
  if (parentTitle) parts.push(t("extensions-viewbody.graph_under", { title: parentTitle }));
  return parts.join(t("extensions-viewbody.read_sep"));
}

/** The page's text-size choice (ui/look.ts) as a number the canvas multiplies its pitch by; 1 at "Standard". */
function textScaleNow(): number {
  if (typeof window === "undefined") return 1;
  const n = Number.parseFloat(getComputedStyle(document.documentElement).getPropertyValue("--text-scale"));
  return Number.isFinite(n) && n > 0 ? n : 1;
}

// What one node drew the last time this canvas committed it (its fields as they read): a node that is new, or whose
// fields changed since, fades in; one that only moved place does not. The memory is one map per canvas instance, so it
// survives the layer being swapped (opening Full screen replaces the layer element) and dies with the canvas itself.
const drawSig = (n: UIGraphNode, parentTitle: string | undefined): string =>
  JSON.stringify([
    n.title, n.badge?.text ?? "", n.subtitle ?? "", n.progress ?? null, n.tone ?? "", n.color ?? "", n.icon ?? "", n.group ?? "", n.action?.id ?? "",
    n.started_at ?? null, n.ended_at ?? null, n.detail ?? "", n.facts?.length ?? 0, n.links?.map((l) => `${l.title}\u0000${l.url}`) ?? [], parentTitle ?? "",
  ]);

interface NodeProps {
  node: UIGraphNode;
  parentTitle?: string;
  id: string;
  x: number;
  y: number;
  w: number;
  h: number;
  still: boolean;
  busy: string;
  pressable: boolean;
  onPress: (a: UIAction) => void;
  onReveal: (id: string) => void;
  /** The control room's node to open in place, when this node carries readings, a summary or links. */
  rich: boolean;
  onInspect: (id: string) => void;
  /** The view's `selected` node or the control room's pick: drawn with the accent's ring, and read as the current one. */
  selected?: boolean;
  /** In the current step: the accent's border and glow (ViewBody10.css). */
  highlighted?: boolean;
  /** A step is on and this node is not in it: it steps back. */
  dim?: boolean;
  /** The pointer is over this node or its outline row. */
  hover?: boolean;
  onHover?: (id: string | null) => void;
  /** True when the previous committed render of this canvas drew this node differently (or not at all). */
  fade: boolean;
  /** The graph-card lab: the title wraps to two lines instead of one. */
  wrap?: boolean;
  fold?: React.ReactNode;
}

/** One node: a card of the node token's size — the tone or color as a bar on the leading edge and a state dot,
 *  the icon at the start, the title one line with the badge at its end, the subtitle under, progress along the foot.
 *  Module-level and memoized, so a redraw re-renders a node in place instead of remounting all of them (keyboard
 *  focus included). A node without an action is a focusable group, so Tab reaches it too and a screen reader reads
 *  its whole label. The node being pressed stays enabled (as the row's own button, ViewBody's ItemButton): disabling
 *  it would blur it mid-action and the browser would drop the keyboard focus to the page. */
const GraphNode = memo(function GraphNode({ node: n, parentTitle, id, x, y, w, h, still, busy, pressable, onPress, onReveal, rich, onInspect, selected, highlighted, dim, hover, onHover, fade, wrap, fold }: NodeProps) {
  const color = nodeColor(n);
  const glyph = glyphOf(n.icon, ROW_ICON);
  const label = nodeLabel(n, parentTitle);
  const act = still ? undefined : n.action; // a still preview presses nothing: it opens Full screen
  const isBusy = !!act && busy === act.id; // a slow action shows the row's own busy cue: a spinner and aria-busy
  // A rich node opens its inspector instead of pressing: a press on the card is the way in, and the pressable gate
  // waits inside the inspector. The card stays enabled whatever the action (the focused card never drops its focus).
  const inspect = !still && rich;
  const body = (
    <>
      {color && <span aria-hidden className="absolute inset-y-0 left-0 w-[3px] bg-current" style={{ color }} />}
      <span aria-hidden className={cx("flex items-center gap-2", color && "pl-1.5")}>
        {isBusy ? <Spinner size={12} /> : glyph ? <Icon name={glyph} size={14} className="shrink-0" style={color ? { color } : undefined} /> : null}
      </span>
      <span className={cx("flex min-w-0 flex-1 flex-col justify-center gap-0.5 py-1.5", color && "pl-1")}>
        <span className="flex min-w-0 items-center gap-1.5">
          {color && <span aria-hidden className="size-1.5 shrink-0 rounded-full bg-current" style={{ color }} />}
          <span className={cx("min-w-0 flex-1 text-meta font-medium text-ink", wrap ? "line-clamp-2 leading-tight break-words" : "truncate")} title={n.title}>{n.title}</span>
          {n.badge && <Badge badge={n.badge} />}
        </span>
        {n.subtitle && <span className="min-w-0 truncate text-submeta text-ink-3" title={n.subtitle}>{n.subtitle}</span>}
      </span>
      {n.progress !== undefined && (
        <span aria-hidden className="absolute inset-x-0 bottom-0 h-[3px]">
          <span
            className="h-full rounded-r-full transition-[width] duration-500"
            style={{ width: `${gaugePercent(n.progress)}%`, background: color ?? "var(--accent)", transitionTimingFunction: EASE }}
          />
        </span>
      )}
    </>
  );
  // The card fades in only when it is new or its fields changed since the last committed render (a move or a redraw
  // that only changes states does not replay it); reduced motion takes the animation itself away (styles.css).
  const anim = fade ? { animation: `fade-in 200ms ${EASE} both` } : undefined;
  const common = {
    "data-graph-node": id,
    "data-graph-step-node": highlighted || undefined,
    "data-graph-hover": hover || undefined,
    "aria-label": label,
    title: label,
    "aria-current": selected ? ("true" as const) : undefined,
  } as const;
  // a node without an action is picked by a press (its inspector shows its readings and what it joins)
  const pick = !still && !act && !rich;
  return (
    <div
      role="listitem"
      data-graph-at={id}
      data-graph-dim={dim || undefined}
      className="absolute"
      style={{ left: x, top: y, width: w, height: h }}
      onPointerEnter={onHover && (() => onHover(id))}
      onPointerLeave={onHover && (() => onHover(null))}
    >
      {inspect || act ? (
        <button
          type="button"
          {...common}
          disabled={inspect ? false : (!!busy && busy !== act!.id) || !pressable}
          aria-busy={isBusy || undefined}
          onFocus={() => onReveal(id)}
          onClick={inspect ? () => onInspect(id) : () => onPress(act!)}
          className={cx(
            "group flex h-full w-full items-center overflow-hidden rounded-card border border-line bg-surface pl-2.5 pr-2 text-left shadow-card",
            "transition-colors duration-300 enabled:hover:bg-hover focus-visible:z-10 disabled:opacity-60",
          )}
          style={anim}
        >
          {body}
        </button>
      ) : (
        <div
          {...common}
          role="group"
          tabIndex={still ? -1 : 0}
          onFocus={() => onReveal(id)}
          onClick={pick ? () => onInspect(id) : undefined}
          onKeyDown={pick ? (e) => {
            if (e.key !== "Enter" && e.key !== " ") return;
            e.preventDefault();
            onInspect(id);
          } : undefined}
          className="flex h-full w-full items-center overflow-hidden rounded-card border border-line bg-surface pl-2.5 pr-2 shadow-card transition-colors duration-300 focus-visible:outline-2 focus-visible:outline-accent"
          style={anim}
        >
          {body}
        </div>
      )}
      {fold}
    </div>
  );
});

interface FoldProps {
  id: string;
  w: number;
  h: number;
  /** The gap between the node and its children on the side they leave it (pitch − node): the control centres in it. */
  gap: number;
  down: boolean;
  folded: boolean;
  hidden: number;
  onToggle: (id: string) => void;
}

/** The fold control: its own control inside the node's own wrapper, fully beside the node on the side where its
 *  children leave it (right for a right tree, below for a down one) — never over the node, whose badge stays whole —
 *  and never a press of the node. Its counter-scale stays bounded inside the gap so low zoom levels never inflate it
 *  over adjacent cards. Folded, it shows the hidden count: a chip as wide as the count needs (+8 stays the 24 px
 *  circle, +123 grows past it), still centred on the gap. */
const FoldControl = memo(function FoldControl({ id, w, h, gap, down, folded, hidden, onToggle }: FoldProps) {
  const label = folded ? t("extensions-viewbody.graph_show_hidden", { count: hidden }) : t("extensions-viewbody.graph_fold");
  // +NNN at the submeta size with tabular numerals: about 7 px a digit plus the plus and the border's padding
  const wide = folded && hidden >= 100;
  const size = wide ? Math.max(FOLD_SIZE, 14 + String(hidden).length * 7) : FOLD_SIZE;
  return (
    <button
      type="button"
      data-graph-fold={id}
      aria-label={label}
      aria-expanded={!folded}
      title={label}
      onClick={() => onToggle(id)}
      className={cx(
        "touch-hit absolute z-[3] flex items-center justify-center rounded-full border border-line bg-surface text-ink-3 shadow-hairline",
        "transition-colors duration-150 hover:text-ink",
      )}
      style={{
        width: size,
        height: FOLD_SIZE,
        transform: "scale(var(--graph-fold-scale, 1))",
        transformOrigin: "center",
        ...(down ? { left: w / 2 - size / 2, top: h + gap / 2 - FOLD_SIZE / 2 } : { left: w + gap / 2 - size / 2, top: h / 2 - FOLD_SIZE / 2 }),
      }}
    >
      {folded ? (
        <span className="px-1 text-submeta leading-none font-medium tabular-nums">+{hidden}</span>
      ) : (
        <Icon name={down ? "chevron" : "chevronRight"} size={11} stroke={2.4} />
      )}
    </button>
  );
});

/**
 * A view's `graph` (UI version 10): the canvas. On a page it is 70% of the page's visible height (styles.css
 * `graph-canvas`) and the page scrolls around it; `compact` (a card, an overview or an assistant view) draws the
 * still fitted preview (`graph-preview`, 200 px) — a preview is not interactive: pressing it opens the Full screen
 * overlay, which draws the same canvas over the window with its position, zoom and folds, buttons, gestures and node
 * presses. Whose view it is comes from lib/extension-owner.tsx's context (the extension, else the page's own path), so
 * two owners' graphs never share what a key keeps — a context value stays right on a lone re-render, where a module
 * global set by the last render went stale.
 */
export function GraphCanvas({ item, compact, readOnly, busy, onPress, canPress }: {
  item: UIItem;
  compact?: boolean;
  readOnly?: boolean;
  busy: string;
  onPress: (a: UIAction, destructive?: boolean) => void;
  canPress?: (a: UIAction) => boolean;
}) {
  const scoped = useContext(ownerContext) ?? (typeof location !== "undefined" ? location.pathname : "");
  const keyed = !readOnly && typeof item.key === "string" ? item.key : null;
  // A keyless graph keeps its state in this instance alone; a keyed one shares it per owner and key. A still
  // (compact) canvas never reads or writes the shared entry: whatever the person does to a card, the page's own
  // kept view stays as it was.
  const instance = useRef<GraphStore | null>(null);
  if (!instance.current) instance.current = { view: { x: 0, y: 0, zoom: 1 }, moved: false, folds: null };
  const readStore = (): GraphStore => (keyed !== null ? storeFor(scoped, keyed) : instance.current!);
  const storeKey = `${scoped}\u0000${keyed ?? ""}`;
  // This instance's entry is mounted: the store's cap never evicts it (a mounted canvas losing its entry would get a
  // fresh one on the next states-only redraw, which reads moved: false and throws the person's pan away).
  useLayoutEffect(() => {
    if (keyed === null) return;
    HELD.set(storeKey, (HELD.get(storeKey) ?? 0) + 1);
    return () => {
      const left = (HELD.get(storeKey) ?? 1) - 1;
      if (left > 0) HELD.set(storeKey, left);
      else HELD.delete(storeKey);
    };
  }, [storeKey, keyed]);
  // The person's folds for this `key`, kept across redraws (the store); null until they fold or unfold one, when the
  // view's `folded` applies, redraws included. Re-derived when the owner or the key changes: a canvas whose owner
  // changes without a keyed remount (the context value changes) must take the new owner's folds, not keep the old
  // one's — and its toggles then write the new owner's store. Memoized on its inputs, so a parent's re-render alone
  // does not take the layout and its listeners apart (a redraw mid-drag would drop the drag).
  const [personFolds, setPersonFolds] = useState<Set<string> | null>(() => (keyed !== null ? storeFor(scoped, keyed).folds : null));
  useLayoutEffect(() => {
    if (keyed === null) return;
    setPersonFolds((was) => {
      const kept = storeFor(scoped, keyed).folds;
      return was === kept ? was : kept; // no owner or key change: nothing to re-derive
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- scoped and keyed alone say whose folds these are
  }, [scoped, keyed]);
  const savedFolds = useMemo(() => personFolds ?? new Set(item.folded ?? []), [personFolds, item.folded]);
  const [fullOpen, setFull] = useState(false);
  const full = !readOnly && fullOpen;
  // The width the inline canvas was given (measured while Full screen is closed, so opening it never turns the graph
  // around): below NARROW_W it draws the narrow node (#31932). Settings › Labs "Graph cards that fit a phone" adds,
  // while it is on, a narrow card that is a still preview like a compact one, laid out top to bottom when the view
  // sets no direction, its titles on two lines.
  const lab = useGraphNarrowLab();
  const arrowBase = `graph-arrow-${useId().replace(/[^\w-]/g, "")}-`;
  const [boxW, setBoxW] = useState(0);
  const narrowBox = !readOnly && boxW > 0 && boxW < NARROW_W;
  const narrow = lab && narrowBox;
  // Compact previews and read-only evidence fit the drawing without registering canvas interactions.
  const still = Boolean(readOnly || ((compact || narrow) && !full));
  // The walkthrough opens on the whole graph (-1); a step dims what it is not about and brings its own forward.
  const [stepIndex, setStepIndex] = useState(-1);
  const stepCount = readOnly ? 0 : (item.steps?.length ?? 0);
  const activeStepIndex = Math.min(stepIndex, stepCount - 1);
  const activeStep = stepCount && activeStepIndex >= 0 ? item.steps?.[activeStepIndex] : undefined;
  const stepNodes = new Set(activeStep?.nodes);
  const stepEdges = new Set(activeStep?.edges?.map(({ from, to }) => edgeKey(from, to)));
  // The node under the pointer, on the canvas or in the outline: each shows it on the other.
  const [hoverId, setHoverId] = useState<string | null>(null);
  // A step can point inside a folded branch. Open its ancestor paths for this step without saving the change.
  const stepAncestors = useMemo(() => {
    const ancestors = new Set<string>();
    if (!activeStep) return ancestors;
    const parents = new Map<string, string[]>();
    for (const { from, to } of item.edges ?? []) {
      const group = parents.get(to);
      if (group) group.push(from);
      else parents.set(to, [from]);
    }
    const visitParents = (id: string) => {
      for (const parent of parents.get(id) ?? []) {
        if (ancestors.has(parent)) continue;
        ancestors.add(parent);
        visitParents(parent);
      }
    };
    activeStep.nodes?.forEach(visitParents);
    activeStep.edges?.forEach(({ to }) => visitParents(to));
    return ancestors;
  }, [activeStep, item.edges]);
  const folds = useMemo(
    () => stepAncestors.size ? new Set([...savedFolds].filter((id) => !stepAncestors.has(id))) : savedFolds,
    [savedFolds, stepAncestors],
  );
  const stage = useRef<HTMLDivElement>(null);
  // The canvas's outer box is measured: the same full-width block whether it holds the page's canvas, a card's preview
  // or Full screen's placeholder, so the switch between them never changes what it measures.
  const [boxEl, setBoxEl] = useState<HTMLDivElement | null>(null);
  useLayoutEffect(() => {
    if (!boxEl) return;
    const read = () => setBoxW(boxEl.clientWidth);
    read();
    if (typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(read);
    ro.observe(boxEl);
    return () => ro.disconnect();
  }, [boxEl]);
  const box = setBoxEl;
  const layer = useRef<HTMLDivElement>(null);
  const dialog = useRef<HTMLDivElement>(null);
  // The control that opened Full screen: the page's Full screen button, or the compact preview button. Both are
  // replaced while the overlay is over them (the page's canvas is unmounted inside the portal, the preview button
  // becomes a placeholder), so useModalFocus's own returnFocus finds the opener gone and leaves the focus on body; a
  // layout effect after the close gives it back to the control that reopens the overlay.
  const opener = useRef<HTMLButtonElement | null>(null);
  const wasFull = useRef(false);
  if (full) wasFull.current = true;
  useLayoutEffect(() => {
    if (full) return;
    if (!wasFull.current) return;
    wasFull.current = false;
    // a close that moved the focus on purpose keeps it (returnFocus's rule): only a lost focus comes back
    if ((!document.activeElement || document.activeElement === document.body) && opener.current?.isConnected) opener.current.focus({ preventScroll: true });
  }, [full]);
  const view = useRef<CanvasView>({ x: 0, y: 0, zoom: 1 });
  // The person has moved this key's canvas (kept in the store, so a redraw does not mistake it for untouched).
  const moved = useRef(false);
  // The stage element the current bind of the pointer handlers saw: a pointer held over the Full screen switch (its
  // tap replaces the stage) leaves a stale entry in the pointer map, which the next bind drops.
  const boundStage = useRef<HTMLElement | null>(null);
  // The pointers of a drag or pinch in flight: outside the layout effect, which tears down and re-runs on every
  // redraw, so a gesture survives a redraw (states changing while the work runs) instead of losing its points. The
  // entry of a pointer that ends over another element — one finger on the canvas, another tapping a control outside
  // it — is dropped by the next bind (below), so a stale point never pairs with a fresh one into a phantom pinch.
  const pointsRef = useRef(new Map<number, { x: number; y: number }>());
  // What each node read on the last committed render of this canvas: a layer swap (opening Full screen) used to
  // restart it from empty, so every node faded again on the first redraw inside Full screen; a per-instance map
  // keeps the canvas's own memory across the swap. Written only by the commit effect (sigs), never in render.
  const memRef = useRef(new Map<string, string>());
  const controls = useRef<{ zoom: (factor: number) => void; fit: () => void } | null>(null);
  // The node pitch follows the text-size choice (applyLook writes data-text-size on <html> when it changes).
  const [textScale, setTextScale] = useState(textScaleNow);
  useLayoutEffect(() => {
    if (typeof MutationObserver === "undefined") return;
    const mo = new MutationObserver(() => setTextScale(textScaleNow()));
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ["data-text-size"] });
    return () => mo.disconnect();
  }, []);
  const baseW = narrowBox ? NARROW_NODE_W : NODE_W;
  const margin = narrowBox ? NARROW_MARGIN : MARGIN;
  const nodeW = baseW * textScale;
  const nodeH = NODE_H * textScale;
  // The lab's narrow card lays out a graph that sets no direction top to bottom; one that sets it keeps it.
  const direction = item.direction ?? (narrow ? "down" : undefined);
  const down = direction === "down";
  const hasLabels = item.edges?.some((edge) => edge.label);
  // Horizontal annotations need room in the node gap. Vertical annotations sit to the side of the edge.
  const pitchX = ((narrowBox ? (down ? NARROW_PITCH_X : NARROW_PITCH_RIGHT) : PITCH_X) + (hasLabels && !down ? baseW / 2 : 0)) * textScale;
  // A `layered` graph whose nodes have groups is placed in bands (lib/graph-bands.ts); any other top-to-bottom graph
  // runs its lines and labels through lib/graph-route.ts; left to right, the usual curves.
  const banded = (item.layout ?? "tree") === "layered" && (item.nodes ?? []).some((n) => n.group);
  const routed = down && !banded;
  const pitchY = (PITCH_Y + (routed && hasLabels ? ROUTE_LABEL_ROOM : 0)) * textScale;

  // The layout follows from the nodes, edges and folds alone, so a redraw that changes only states keeps every node
  // in place (spec/fixtures/graph-layout/README.md).
  const laid = useMemo(
    () => layOutGraph(
      { nodes: item.nodes ?? [], edges: item.edges, layout: item.layout, direction },
      [...folds],
      still ? { groupByTitle: true } : { maxLeafRows: 6, groupByTitle: true },
    ),
    // eslint-disable-next-line react-hooks/exhaustive-deps -- still is the only reading of `full`/`compact` this takes
    [item.nodes, item.edges, item.layout, direction, folds, still],
  );
  const byId = useMemo(() => Object.fromEntries((item.nodes ?? []).map((n) => [n.id, n])), [item.nodes]);
  const edgesByKey = useMemo(() => new Map(item.edges?.map((edge) => [edgeKey(edge.from, edge.to), edge])), [item.edges]);
  const labelOf = useMemo(
    () => Object.fromEntries(laid.edges.map(([f, to]) => [`${f} ${to}`, edgesByKey.get(edgeKey(f, to))?.label])),
    [laid, edgesByKey],
  );
  // The fold controls' largest sizes (they counter the zoom, bounded by the gap they sit in), for the lines and labels
  // to keep clear of; none on a still preview or where a step has opened the branch.
  // Where a pointer can hover, an open fold control shows only while its node is under it or focused
  // (ViewBody10.css), so only the folded ones (+N) keep their room; on a touch screen every one does.
  const hoverable = useMedia("(hover: hover)");
  const foldSizes = useCallback((gap: number) => {
    const out: Record<string, [number, number]> = {};
    const foldScale = Math.min(MAX_FOLD_SCALE, Math.max(1, (gap - FOLD_CLEARANCE) / FOLD_SIZE));
    for (const id of laid.order) {
      const hidden = laid.folds[id];
      if (still || hidden === undefined || stepAncestors.has(id) || (hoverable && !folds.has(id))) continue;
      const w = folds.has(id) && hidden >= 100 ? Math.max(FOLD_SIZE, 14 + String(hidden).length * 7) : FOLD_SIZE;
      out[id] = [w * foldScale, FOLD_SIZE * foldScale];
    }
    return out;
  }, [laid, still, stepAncestors, folds, hoverable]);
  const bands = useMemo(() => {
    if (!banded || !laid.order.length) return null;
    const index = new Map((item.nodes ?? []).map((n, i) => [n.id, i]));
    return bandGraph({
      nodes: [...laid.order].sort((a, b) => index.get(a)! - index.get(b)!).map((id) => {
        const [x, y] = laid.at[id];
        return { id, group: byId[id]?.group ?? "", layer: down ? y : x, slot: down ? x : y };
      }),
      edges: laid.edges, labels: labelOf, down, nodeW, nodeH, scale: textScale,
      folds: foldSizes(down ? (hasLabels ? 56 : 32) * textScale : (hasLabels ? 64 : 56) * textScale),
      fontPx: LABEL_FONT * textScale, labelH: LABEL_H * textScale, labelMax: nodeW,
    });
  }, [banded, laid, item.nodes, byId, labelOf, down, nodeW, nodeH, textScale, foldSizes, hasLabels]);
  const foldGap = bands ? bands.foldGap : down ? pitchY - nodeH : pitchX - nodeW;
  const baseLh = (laid.size[1] - 1) * pitchY + nodeH + 2 * margin;
  // The lab's top-to-bottom lines and labels (lib/graph-route.ts): lanes outside the nodes may widen (and, under the last
  // row, lengthen) the layer and move every node right by `shift`.
  const route = useMemo(() => {
    if (!routed) return null;
    const boxes: Record<string, Box> = {};
    const depth: Record<string, number> = {};
    for (const id of laid.order) {
      const p = laid.at[id];
      if (!p) continue;
      boxes[id] = { x: p[0] * pitchX + margin, y: p[1] * pitchY + margin, w: nodeW, h: nodeH };
      depth[id] = p[1];
    }
    return routeGraph({
      boxes, depth, edges: laid.edges, folds: foldSizes(foldGap), gap: foldGap, labels: labelOf,
      width: (laid.size[0] - 1) * pitchX + nodeW + 2 * margin, height: baseLh,
      fontPx: LABEL_FONT * textScale, labelH: LABEL_H * textScale, labelMax: nodeW,
    });
  }, [routed, laid, pitchX, pitchY, margin, nodeW, nodeH, foldGap, baseLh, foldSizes, labelOf, textScale]);
  const shift = route?.shift ?? 0;
  const lw = bands?.width ?? route?.width ?? (laid.size[0] - 1) * pitchX + nodeW + 2 * margin;
  const lh = bands?.height ?? route?.height ?? baseLh;

  // The parent each node is read "under": the first edge that names it as a child, in the view's order.
  const parentTitle = useMemo(() => {
    const out: Record<string, string | undefined> = Object.create(null) as Record<string, string | undefined>;
    for (const [from, to] of laid.edges) if (!Object.hasOwn(out, to)) out[to] = byId[from]?.title;
    return out;
  }, [laid, byId]);

  /** The node's place in the layer: its band's box, or slots × the web's pitch plus the layer's margin. */
  const at = useCallback((id: string): [number, number] => {
    const b = bands?.boxes[id];
    if (b) return [b.x, b.y];
    const p = laid.at[id];
    return p ? [p[0] * pitchX + margin + shift, p[1] * pitchY + margin] : [0, 0];
  }, [bands, laid, pitchX, pitchY, margin, shift]);
  const sel = item.selected && Object.hasOwn(laid.at, item.selected) ? item.selected : undefined;

  // ── the control room: the outline, the in-place inspector and the timeline (a page or Full screen, never still) ──
  const linkManager = useLinkManager();
  const [outlineOpen, setOutlineOpen] = useState(true);
  const [timelineOpen, setTimelineOpen] = useState(true);
  const [selectedNodeId, setSelectedNodeId] = useState<string | null>(() => (sel && byId[sel] && isRichNode(byId[sel]) ? sel : null));
  const [inspectorOpen, setInspectorOpen] = useState(() => Boolean(sel && byId[sel] && isRichNode(byId[sel])));
  const [nowSec, setNowSec] = useState(() => Math.floor(Date.now() / 1000));
  const outlineRef = useRef<HTMLDivElement>(null);
  const inspectorRef = useRef<HTMLElement>(null);
  const trackRef = useRef<HTMLDivElement>(null);
  const [trackW, setTrackW] = useState(600);
  // A phone's Full screen draws the canvas whole with a sheet over its foot (GraphPanels.tsx); a wide screen puts the
  // walkthrough down the leading side above the outline.
  const narrowScreen = useMedia("(max-width: 767px)");
  const wideScreen = useMedia("(min-width: 768px)");
  const sheetLayout = full && narrowScreen;
  const inSheet = sheetLayout;
  const [detent, setDetent] = useState<Detent>("peek");
  const [sheetH, setSheetH] = useState(0);
  // A pick whose node a redraw took away or folded out of sight is no pick; otherwise the view's `selected` stays current.
  const activeId = selectedNodeId && Object.hasOwn(laid.at, selectedNodeId) && byId[selectedNodeId] ? selectedNodeId : null;
  const activeSelectedId = activeId ?? sel;
  const activeInspectorNode = inspectorOpen && activeId ? byId[activeId] : undefined;

  // On a phone a picked node's details open the sheet halfway.
  useEffect(() => {
    if (sheetLayout && activeInspectorNode) setDetent((d) => (d === "peek" ? "half" : d));
  }, [sheetLayout, activeInspectorNode]);

  const closeInspector = useCallback(() => {
    const hadFocusInside = typeof document !== "undefined" && !!inspectorRef.current?.contains(document.activeElement);
    setSelectedNodeId(null);
    setInspectorOpen(false);
    if (hadFocusInside) {
      if (full) dialog.current?.focus({ preventScroll: true });
      else stage.current?.focus({ preventScroll: true });
    }
  }, [full]);

  useModalFocus(dialog, full);
  useEscapeClose(full, () => {
    if (activeInspectorNode) closeInspector();
    else setFull(false);
  });
  // Back closes the inspector first, then Full screen before it leaves the page.
  useCloseOnBack(full, () => {
    if (activeInspectorNode) closeInspector();
    else setFull(false);
  });

  // The camera's flight in progress (a new gesture ends it where the transform already is) and what floats over the
  // stage: the inspector over a wide canvas (its trailing side), the phone's sheet (its foot).
  const flight = useRef<() => void>(() => {});
  const sheetCover = useRef(0);
  useEffect(() => () => flight.current(), []);
  const onSheetCover = useCallback((px: number) => {
    sheetCover.current = px;
    setSheetH(px);
  }, []);
  useEffect(() => {
    if (sheetLayout) return;
    sheetCover.current = 0;
    setSheetH(0);
  }, [sheetLayout]);
  const cover = useCallback((): Cover => {
    const out: Cover = {};
    const ins = inspectorRef.current;
    if (ins?.isConnected && typeof getComputedStyle === "function" && getComputedStyle(ins).position === "absolute") out.right = FLOAT_COVER;
    if (sheetCover.current) out.bottom = sheetCover.current;
    return out;
  }, []);

  /** Puts the layer at `next`: at once, or flying there for `ms` (a zoom dip of `dip` on a long way). `touch` counts it
   *  as the person moving the canvas, so a redraw keeps it instead of taking the opening view again. */
  const place = useCallback((next: CanvasView, ms = 0, dip = 0, touch = true) => {
    const pane = layer.current;
    if (!pane) return;
    flight.current();
    const from = view.current;
    view.current = next;
    if (ms) flight.current = fly(pane, from, next, ms, dip);
    else {
      pane.style.transform = cssTransform(next);
      flight.current = () => {};
    }
    pane.style.setProperty("--graph-fold-scale", String(graphFoldScale(next.zoom, foldGap)));
    if (touch) moved.current = true;
    if (still) return; // a still preview never writes the store: the page's kept view stays whatever a card did
    const s = readStore();
    s.view = next;
    s.moved = moved.current;
    // eslint-disable-next-line react-hooks/exhaustive-deps -- readStore closes over keyed/scoped only through the store's own id
  }, [foldGap, still, keyed, scoped]);

  /** Brings a node into sight (outline, inspector, timeline): flies to centre it, unless it is already in sight. */
  const focusNode = useCallback((id: string) => {
    const area = stage.current;
    if (!area || !layer.current) return;
    const w = area.clientWidth;
    const h = area.clientHeight;
    if (!w || !h) return;
    const v = view.current;
    const [nx, ny] = at(id);
    const free = freeArea(w, h, cover());
    if (inSight({ x: nx, y: ny, w: nodeW, h: nodeH }, v, free, 12)) return;
    const cw = lw * v.zoom;
    const ch = lh * v.zoom;
    const next: CanvasView = {
      zoom: v.zoom,
      x: cw <= free.w ? free.x + (free.w - cw) / 2 : clamp(free.x + free.w / 2 - (nx + nodeW / 2) * v.zoom, INSET - cw, w - INSET),
      y: ch <= free.h ? free.y + (free.h - ch) / 2 : clamp(free.y + free.h / 2 - (ny + nodeH / 2) * v.zoom, INSET - ch, h - INSET),
    };
    place(next, FLY_MS, farFlight(v, next, w, h) ? 0.08 : 0);
  }, [at, nodeW, nodeH, lw, lh, cover, place]);

  const inspect = useCallback((id: string) => {
    setSelectedNodeId(id);
    setInspectorOpen(true);
  }, []);

  const timedNodes = useMemo(
    () => laid.order.map((id) => byId[id]).filter((n): n is UIGraphNode => !!n && n.started_at !== undefined),
    [laid, byId],
  );
  const anyRunning = timedNodes.some((n) => n.ended_at === undefined);
  const liveClockNeeded = !still && anyRunning && (timelineOpen || activeInspectorNode?.ended_at === undefined && activeInspectorNode?.started_at !== undefined);
  // The clock runs while an open timeline or an open running-node inspector displays live elapsed time.
  useEffect(() => {
    if (!liveClockNeeded) return;
    const timer = setInterval(() => setNowSec(Math.floor(Date.now() / 1000)), 1000);
    return () => clearInterval(timer);
  }, [liveClockNeeded]);
  useLayoutEffect(() => {
    const el = trackRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(() => setTrackW(el.clientWidth || 600));
    ro.observe(el);
    setTrackW(el.clientWidth || 600);
    return () => ro.disconnect();
  }, [timelineOpen, still, activeInspectorNode]);

  useLayoutEffect(() => {
    const area = stage.current;
    const pane = layer.current;
    if (!area || !pane) return;
    const size = () => ({ w: area.clientWidth, h: area.clientHeight });
    // What the store kept for this key: the person's view, and whether they moved it (a redraw keeps both).
    if (!still) {
      const kept = readStore();
      moved.current = kept.moved;
      if (kept.moved) view.current = kept.view;
    }

    // the callers say whether it is the person's move (moved.current); `ms` glides there (the zoom buttons, Fit)
    const apply = (v: CanvasView, ms = 0) => place(v, ms, 0, false);

    // Keep some of the drawing in reach on each axis; a drawing that fits an axis stays centred on it (in the part of
    // the stage nothing floats over).
    const clampPan = (v: CanvasView): CanvasView => {
      const { w, h } = size();
      const free = freeArea(w, h, cover());
      const cw = lw * v.zoom;
      const ch = lh * v.zoom;
      return {
        zoom: v.zoom,
        x: cw <= free.w ? free.x + (free.w - cw) / 2 : clamp(v.x, INSET - cw, w - INSET),
        y: ch <= free.h ? free.y + (free.h - ch) / 2 : clamp(v.y, INSET - ch, h - INSET),
      };
    };

    const panBy = (dx: number, dy: number) => {
      const v = view.current;
      moved.current = true;
      apply(clampPan({ x: v.x + dx, y: v.y + dy, zoom: v.zoom }));
    };

    const zoomAt = (factor: number, cx: number, cy: number, ms = 0) => {
      const v = view.current;
      const zoom = clamp(v.zoom * factor, still ? MIN_STILL_ZOOM : MIN_ZOOM, MAX_ZOOM);
      if (zoom === v.zoom) return;
      const ratio = zoom / v.zoom;
      moved.current = true;
      apply(clampPan({ x: cx - (cx - v.x) * ratio, y: cy - (cy - v.y) * ratio, zoom }), ms);
    };

    // It opens at a readable scale: when the drawing has to shrink under 65% to fit, it holds at least 75% (so a
    // wide fan-out is legible instead of a speck) and centres on what needs the person — the selected node, else the
    // first node that is running, needs them or is in progress — and otherwise at the fitted scale held to 50%–125%.
    const open = () => {
      const { w: sw, h: sh } = size();
      if (!sw || !sh) return;
      const free = freeArea(sw, sh, cover());
      const [w, h] = [free.w, free.h];
      const fit = Math.min((w - 2 * INSET) / lw, (h - 2 * INSET) / lh);
      // the graph-card lab on a narrow screen: the whole shape when it stays readable, centred, never pinned to a node
      if (narrow && fit >= NARROW_FIT_FLOOR) {
        const zoom = Math.min(fit, 1);
        apply({ x: (w - lw * zoom) / 2, y: (h - lh * zoom) / 2, zoom });
        return;
      }
      const zoom = fit < 0.65 ? clamp(Math.max(fit, 0.75), MIN_ZOOM, MAX_ZOOM) : clamp(fit, 0.5, OPEN_MAX);
      const focusId = sel ?? (fit < 0.65
        ? laid.order.find((id) => {
            const n = byId[id];
            return n && (n.tone === "danger" || n.tone === "caution" || n.badge?.tone === "danger" || n.badge?.tone === "caution"
              || (n.started_at !== undefined && n.ended_at === undefined) || (n.progress !== undefined && n.progress > 0 && n.progress < 1));
          })
        : undefined);
      const origin = focusId
        ? (() => {
            const [sx, sy] = at(focusId);
            return { x: free.x + w / 2 - (sx + nodeW / 2) * zoom, y: free.y + h / 2 - (sy + nodeH / 2) * zoom };
          })()
        : (() => {
            const [rx, ry] = laid.order.length ? at(laid.order[0]) : [margin, margin];
            return { x: free.x + INSET - rx * zoom, y: free.y + INSET - ry * zoom };
          })();
      apply(clampPan({ ...origin, zoom }));
    };

    // Fit shows everything: the page and Full screen from 25% to 125%, a still preview from 1% to 100%, centred.
    // It counts as the person moving the canvas: without it, the next redraw's settled() would see the key untouched
    // and take the opening view again, throwing the person's fit away — on a live graph, one poll later.
    const fit = (floor = MIN_ZOOM, ms = 0) => {
      const { w, h } = size();
      if (!w || !h) return;
      const inset = narrow && still ? NARROW_INSET : INSET;
      if (!still) moved.current = true;
      apply(fitView({ x: 0, y: 0, w: lw, h: lh }, freeArea(w, h, still ? {} : cover()), inset, floor, still ? 1 : OPEN_MAX), ms);
    };

    const settled = () => {
      if (still) fit(MIN_STILL_ZOOM);
      else if (!moved.current) open();
      else apply(clampPan(view.current));
    };

    const local = (e: PointerEvent | WheelEvent): { x: number; y: number } => {
      const r = area.getBoundingClientRect();
      return { x: e.clientX - r.left, y: e.clientY - r.top };
    };
    const stop = (e: Event) => e.stopPropagation();
    // The click a drag that began on a control must swallow: with the stage's pointer capture, the gesture's click is
    // retargeted to the stage, so the control's own one-shot listener never fires. The leftover is taken off at the
    // start of the next gesture on that control (and when the effect rebinds), or it would sit there and eat the next
    // real tap in the capture phase — React's onClick would never run.
    let swallow: { el: Element; stop: (e: Event) => void } | null = null;
    const dropSwallow = () => {
      if (!swallow) return;
      swallow.el.removeEventListener("click", swallow.stop, true);
      swallow = null;
    };

    // A drag let go while still moving glides on and slows (not under Reduce Motion); any new gesture or flight stops
    // it. Its speed is the last moves' (px per ms), forgotten when the pointer rested before it was let go.
    let glide = 0;
    let velocity = { x: 0, y: 0, at: 0 };
    const stopGlide = () => {
      if (glide) cancelAnimationFrame(glide);
      glide = 0;
    };
    const coast = () => {
      if (reducedMotion() || typeof requestAnimationFrame !== "function") return;
      let { x: vx, y: vy } = velocity;
      if (performance.now() - velocity.at > 80 || Math.hypot(vx, vy) < INERTIA_MIN) return;
      let last = performance.now();
      const tick = (now: number) => {
        const dt = Math.min(32, now - last);
        last = now;
        const k = INERTIA_DECAY ** dt;
        vx *= k;
        vy *= k;
        if (Math.hypot(vx, vy) < 0.02) {
          glide = 0;
          return;
        }
        panBy(vx * dt, vy * dt);
        glide = requestAnimationFrame(tick);
      };
      glide = requestAnimationFrame(tick);
    };

    const wheel = (e: WheelEvent) => {
      e.preventDefault(); // the canvas is a pan surface: the wheel never scrolls the page past it
      stopGlide();
      const unit = e.deltaMode === 1 ? 16 : e.deltaMode === 2 ? area.clientHeight : 1;
      if (e.ctrlKey || e.metaKey) {
        const p = local(e);
        zoomAt(Math.exp(clamp(-e.deltaY * unit * 0.004, -1, 1)), p.x, p.y);
      } else {
        panBy(-e.deltaX * unit, -e.deltaY * unit);
      }
    };

    // Drag pans; two pointers pinch around their centre (the point between them stays put). A press that starts on a
    // node (or any control) stays that control's press — the drag takes over only once the pointer moves 4 px, and
    // dragging never presses the node under it. The pointers live in a ref, not the effect: the effect re-runs on every
    // redraw (a new `laid`), and a map reborn empty would silently kill a drag or pinch that a live graph's state
    // change interrupted mid-gesture — exactly the case this canvas exists for.
    const points = pointsRef.current;
    // A pointer left over from the element this canvas last bound (one finger stayed down over the Full screen
    // switch, whose tap replaces the stage) must not pair with a fresh one into a phantom pinch: drop everything
    // this new bind did not see go down.
    if (boundStage.current !== area) points.clear();
    boundStage.current = area;
    const gesture = (ps: Map<number, { x: number; y: number }>) => {
      const [a, b] = ps.values();
      if (!a) return undefined;
      if (!b) return { cx: a.x, cy: a.y, d: 0 };
      return { cx: (a.x + b.x) / 2, cy: (a.y + b.y) / 2, d: Math.hypot(a.x - b.x, a.y - b.y) };
    };
    const down = (e: PointerEvent) => {
      if (e.button !== 0 || points.size >= 2) return;
      stopGlide();
      velocity = { x: 0, y: 0, at: 0 };
      // a fresh press on the control whose leftover this canvas still carries takes the leftover off first: its
      // gesture is over, and the press that begins now is this control's own press (swallowed only if it pans)
      if (swallow && (e.target as Element | null)?.closest("button, a, input, select, textarea") === swallow.el) dropSwallow();
      points.set(e.pointerId, local(e));
    };
    const move = (e: PointerEvent) => {
      const p = points.get(e.pointerId);
      if (!p) return;
      const at = local(e);
      const onControl = (e.target as Element | null)?.closest("button, a, input, select, textarea") ?? null;
      const dragging = area.hasPointerCapture(e.pointerId);
      // a control's own press stays its own until the pointer really moves (4 px) and the drag takes it over
      if (!dragging && onControl && Math.hypot(at.x - p.x, at.y - p.y) < 4) return;
      if (!dragging) {
        area.setPointerCapture(e.pointerId);
        // the drag begins on a control: swallow its click rather than press it as well. With the capture the click
        // lands on the stage, not the control, so the swallow is taken off by the next down on it — never left to
        // eat the next real tap.
        if (onControl) {
          dropSwallow();
          onControl.addEventListener("click", stop, { capture: true, once: true });
          swallow = { el: onControl, stop };
        }
      }
      const before = gesture(points)!;
      points.set(e.pointerId, at);
      const after = gesture(points)!;
      if (before.d > 0 && after.d > 0) {
        // the point between the fingers stays put: zoom about it, then carry it with the fingers
        zoomAt(after.d / before.d, before.cx, before.cy);
      }
      panBy(after.cx - before.cx, after.cy - before.cy);
      if (after.d === 0) {
        const now = performance.now();
        const dt = Math.max(1, now - (velocity.at || now - 16));
        const k = Math.min(1, dt / 50); // the newest move weighs more, the older ones fade
        velocity = { x: velocity.x * (1 - k) + ((after.cx - before.cx) / dt) * k, y: velocity.y * (1 - k) + ((after.cy - before.cy) / dt) * k, at: now };
      }
    };
    const end = (e: PointerEvent) => {
      const dragged = points.has(e.pointerId) && points.size === 1 && area.hasPointerCapture?.(e.pointerId);
      points.delete(e.pointerId);
      if (dragged && e.type === "pointerup") coast();
      // the gesture is over: what its click swallows (dispatched right after pointerup in the same task) is settled,
      // so the leftover listener comes off in the next task — never left to eat the next real tap
      if (swallow) setTimeout(dropSwallow, 0);
    };

    // With the canvas focused (not a node of it): the arrows pan, + / - zoom, 0 fits.
    const key = (e: KeyboardEvent) => {
      if (e.metaKey || e.ctrlKey || e.altKey || e.target !== area) return;
      const pan = KEY_PAN[e.key];
      const { w, h } = size();
      if (pan) (e.preventDefault(), panBy(pan[0], pan[1]));
      else if (e.key === "+" || e.key === "=") (e.preventDefault(), zoomAt(STEP, w / 2, h / 2));
      else if (e.key === "-" || e.key === "_") (e.preventDefault(), zoomAt(1 / STEP, w / 2, h / 2));
      else if (e.key === "0") (e.preventDefault(), fit());
    };

    // Double click on the canvas itself (not a node or a control) zooms in about the pointer.
    const doubleClick = (e: MouseEvent) => {
      if ((e.target as Element | null)?.closest("button, a, input, [data-graph-node], [data-graph-fold]")) return;
      const p = local(e as PointerEvent);
      zoomAt(DOUBLE_ZOOM, p.x, p.y, GLIDE_MS);
    };

    controls.current = {
      zoom: (factor: number) => zoomAt(factor, area.clientWidth / 2, area.clientHeight / 2, GLIDE_MS),
      fit: () => fit(MIN_ZOOM, GLIDE_MS),
    };
    settled();
    const resized = () => settled();
    const observer = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(resized);
    observer?.observe(area);
    if (!still) {
      area.addEventListener("wheel", wheel, { passive: false });
      area.addEventListener("pointerdown", down);
      // A drag that leaves the canvas keeps panning: the outline and the inspector sit right beside it, and the
      // move, up and cancel were once the area's own, so crossing into the outline on the first step ended the
      // gesture and left its point behind (the next hover then panned). The document listens instead; the points
      // map, which only has an entry between down and up, still gates them to a real drag.
      document.addEventListener("pointermove", move);
      document.addEventListener("pointerup", end);
      document.addEventListener("pointercancel", end);
      area.addEventListener("lostpointercapture", end);
      area.addEventListener("keydown", key);
      area.addEventListener("dblclick", doubleClick);
    }
    return () => {
      observer?.disconnect();
      stopGlide();
      controls.current = null;
      dropSwallow(); // a leftover swallow never outlives this bind: a rebind's first tap must press
      if (!still) {
        area.removeEventListener("wheel", wheel);
        area.removeEventListener("pointerdown", down);
        document.removeEventListener("pointermove", move);
        document.removeEventListener("pointerup", end);
        document.removeEventListener("pointercancel", end);
        area.removeEventListener("lostpointercapture", end);
        area.removeEventListener("keydown", key);
        area.removeEventListener("dblclick", doubleClick);
      }
    };
    // laid changes when the view is drawn again or a fold is toggled; the person's view survives it in `view`.
    // eslint-disable-next-line react-hooks/exhaustive-deps -- readStore closes over keyed/scoped only through the store's own id
  }, [laid, still, full, storeKey, keyed, at, sel, byId, nodeW, nodeH, lw, lh, foldGap, narrow, place, cover]);

  // A node the keyboard focuses is panned into view. It does not count as the person moving the canvas (an untouched
  // key still re-fits), but the shift itself is kept: without it, the next redraw of an untouched key would take the
  // opening view again and undo the scroll-into-view, dropping the focused node out of the visible area.
  const reveal = useCallback((id: string) => {
    const area = stage.current;
    const pane = layer.current;
    if (!area || !pane) return;
    const w = area.clientWidth;
    const h = area.clientHeight;
    if (!w || !h) return;
    const v = view.current;
    const [nx, ny] = at(id);
    const sx = v.x + nx * v.zoom;
    const sy = v.y + ny * v.zoom;
    const nw = nodeW * v.zoom;
    const nh = nodeH * v.zoom;
    const reach = graphFoldReach(v.zoom, foldGap);
    const dx = sx < 12 ? 12 - sx : sx + nw > w - 12 - (down ? 0 : reach) ? w - 12 - (down ? 0 : reach) - nw - sx : 0;
    const dy = sy < 12 ? 12 - sy : sy + nh > h - 12 - (down ? reach : 0) ? h - 12 - (down ? reach : 0) - nh - sy : 0;
    if (dx || dy) {
      flight.current();
      const next = { x: v.x + dx, y: v.y + dy, zoom: v.zoom };
      view.current = next;
      pane.style.transform = `translate(${next.x}px, ${next.y}px) scale(${next.zoom})`;
      pane.style.setProperty("--graph-fold-scale", String(graphFoldScale(next.zoom, foldGap)));
      if (!still) {
        const s = readStore();
        s.view = next; // kept without marking the person's move: an untouched key still re-fits on a resize
      }
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- readStore closes over keyed/scoped only through the store's own id
  }, [at, nodeW, nodeH, foldGap, down, still, keyed, scoped]);

  // A step brings its own nodes into sight: the camera flies to them (FLY_MS) unless they are already in sight, its
  // zoom held between the whole graph's fit and max(100%, that fit) — on a phone at least 80%, so they stay readable.
  // The whole graph again (-1) flies back to the fit. Reduce Motion jumps (lib/graph-camera.ts).
  const stepSeen = useRef(activeStepIndex);
  useEffect(() => {
    if (stepSeen.current === activeStepIndex) return;
    stepSeen.current = activeStepIndex;
    const area = stage.current;
    if (still || !area) return;
    const w = area.clientWidth;
    const h = area.clientHeight;
    if (!w || !h) return;
    const free = freeArea(w, h, cover());
    const whole = fitView({ x: 0, y: 0, w: lw, h: lh }, free, INSET, MIN_ZOOM, OPEN_MAX);
    const v = view.current;
    if (!activeStep) {
      place(whole, FLY_MS, farFlight(v, whole, w, h) ? 0.08 : 0);
      return;
    }
    const ids = [...(activeStep.nodes ?? []), ...(activeStep.edges ?? []).flatMap(({ from, to }) => [from, to])].filter((id) => Object.hasOwn(laid.at, id));
    const target = around(ids.map((id) => {
      const [x, y] = at(id);
      return { x, y, w: nodeW, h: nodeH };
    }));
    if (!target || inSight(target, v, free, 24)) return;
    const floor = Math.max(whole.zoom, sheetCover.current ? 0.8 : 0);
    const next = fitView(target, free, 48, Math.min(floor, Math.max(1, whole.zoom)), Math.max(1, whole.zoom));
    place(next, FLY_MS, farFlight(v, next, w, h) ? (sheetCover.current ? 0.12 : 0.08) : 0);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the step alone moves the camera; the rest is read as it is then
  }, [activeStepIndex]);

  const toggle = useCallback((id: string) => {
    const next = new Set(savedFolds);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    readStore().folds = next; // the person's choice, kept for this key (or this instance)
    setPersonFolds(next);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- keyed and scoped say whose store it writes
  }, [savedFolds, keyed, scoped]);
  // What each node read on the previous committed render: the fade is computed against it, and this render's own
  // signatures are committed after it (a useLayoutEffect), never during — a render must not write the memory it
  // reads, or StrictMode's discarded render leaves no fade on the committed one (and the double-invoked render reads
  // the signatures it just wrote). Committed here, so it also survives the layer swap (opening Full screen): the map
  // belongs to this canvas instance, not to the layer element.
  const sigs = useMemo(() => {
    const out = new Map<string, string>();
    for (const id of laid.order) out.set(id, drawSig(byId[id] as UIGraphNode, parentTitle[id]));
    return out;
  }, [laid, byId, parentTitle]);
  // Which nodes fade in: those the previous committed render drew differently (or not at all). Kept for as long as the
  // signatures stay the same, so a render that changes nothing they read (the canvas measuring its box right after it
  // mounts, a hover) does not take the fade away halfway.
  const fading = useMemo(() => {
    const out = new Set<string>();
    for (const [id, sig] of sigs) {
      const was = memRef.current.get(id);
      if (was === undefined || was !== sig) out.add(id);
    }
    return out;
  }, [sigs]);
  const fadeOf = (id: string): boolean => fading.has(id);
  useLayoutEffect(() => {
    memRef.current = sigs;
  }, [sigs]);
  // A step dims what it is not about; the picked node (or the one under the pointer) brings its own edges forward.
  const dimming = Boolean(activeStep);
  const nearId = hoverId ?? activeSelectedId ?? null;
  const nodes = (
    // the canvas reads as a list of its visible nodes in reading order; each listitem wraps its node and its own fold
    <div role="list" className="absolute top-0 left-0">
      {laid.order.map((id) => {
        const n = byId[id] as UIGraphNode;
        const [x, y] = at(id);
        const act = still ? undefined : n.action;
        const pressable = !!act && (canPress ? canPress(act) : true);
        const folded = folds.has(id);
        const hidden = laid.folds[id];
        const needsFold = !still && hidden !== undefined && !stepAncestors.has(id);
        return (
          <GraphNode
            key={id}
            node={n}
            parentTitle={parentTitle[id]}
            id={id}
            x={x}
            y={y}
            w={nodeW}
            h={nodeH}
            still={still}
            busy={busy}
            pressable={pressable}
            onPress={onPress}
            onReveal={reveal}
            rich={isRichNode(n)}
            onInspect={inspect}
            selected={id === activeSelectedId}
            highlighted={stepNodes.has(id)}
            dim={dimming && !stepNodes.has(id)}
            hover={hoverId === id}
            onHover={still ? undefined : setHoverId}
            fade={fadeOf(id)}
            wrap={lab}
            fold={needsFold ? <FoldControl id={id} w={nodeW} h={nodeH} gap={foldGap} down={down} folded={folded} hidden={hidden} onToggle={toggle} /> : undefined}
          />
        );
      })}
    </div>
  );

  // The group frames: a band's own (one per group), else one around each run of a group's members the slots put side
  // by side; each with its title's box, which the labels keep off.
  const frameBoxes = useMemo(() => {
    if (bands) return bands.frames.map((f) => ({ group: f.group, x: f.x, y: f.y, w: f.w, h: f.h, title: f.title }));
    return laid.frames.map((f) => {
      const xs = f.members.map((m) => at(m)[0]);
      const ys = f.members.map((m) => at(m)[1]);
      const x = Math.min(...xs) - FRAME_PAD;
      const y = Math.min(...ys) - CAPTION;
      const w = Math.max(...xs) + nodeW - Math.min(...xs) + 2 * FRAME_PAD;
      const h = Math.max(...ys) + nodeH - Math.min(...ys) + FRAME_PAD + CAPTION;
      return { group: f.group, x, y, w, h, title: { x: x + 12, y: y + 6, w: Math.min(w - 24, f.group.length * LABEL_FONT * textScale), h: LABEL_H * textScale } };
    });
  }, [bands, laid, at, nodeW, nodeH, textScale]);

  const edgeDrawing = laid.edges.map(([from, to], i) => {
    const key = edgeKey(from, to);
    const edge = edgesByKey.get(key);
    const [fx, fy] = at(from);
    const [tx, ty] = at(to);
    const [sx, sy, ex, ey] = down
      ? [fx + nodeW / 2, fy + nodeH, tx + nodeW / 2, ty]
      : [fx + nodeW, fy + nodeH / 2, tx, ty + nodeH / 2];
    const k = Math.max(24, down ? (ey - sy) / 2 : (ex - sx) / 2);
    const path = bands ? bands.edges[i].d : route ? route.edges[i].d : down ? `M${sx} ${sy} C${sx} ${sy + k}, ${ex} ${ey - k}, ${ex} ${ey}` : `M${sx} ${sy} C${sx + k} ${sy}, ${ex - k} ${ey}, ${ex} ${ey}`;
    const control: [[number, number], [number, number], [number, number], [number, number]] = down
      ? [[sx, sy], [sx, sy + k], [ex, ey - k], [ex, ey]]
      : [[sx, sy], [sx + k, sy], [ex - k, ey], [ex, ey]];
    return { key, edge, from, to, path, control };
  });
  // The labels: where the bands or the router put them; on the curves, beside their own curve by the same rule
  // (lib/graph-route.ts placeLabels), clear of the nodes, the fold controls and the frames' titles.
  const curveLabels = useMemo((): RoutedLabel[] => {
    if (bands || route || !laid.edges.some(([f, to]) => labelOf[`${f} ${to}`])) return [];
    const blocked: Box[] = [...frameBoxes.map((f) => grow(f.title, 2))];
    for (const id of laid.order) {
      const [x, y] = at(id);
      blocked.push(grow({ x, y, w: nodeW, h: nodeH }, 2));
    }
    for (const [id, [w, h]] of Object.entries(foldSizes(foldGap))) {
      const [x, y] = at(id);
      blocked.push(down ? { x: x + nodeW / 2 - w / 2, y: y + nodeH + foldGap / 2 - h / 2, w, h } : { x: x + nodeW + foldGap / 2 - w / 2, y: y + nodeH / 2 - h / 2, w, h });
    }
    return placeLabels({
      edges: edgeDrawing.map(({ from, to, control }) => ({ from, to, points: cubicPoints(control) })), blocked,
      width: lw, height: lh, labels: labelOf, fontPx: LABEL_FONT * textScale, labelH: LABEL_H * textScale, labelMax: nodeW,
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- edgeDrawing follows from laid and at
  }, [bands, route, laid, labelOf, frameBoxes, at, nodeW, nodeH, foldSizes, foldGap, down, lw, lh, textScale]);
  const labels = bands?.labels ?? route?.labels ?? curveLabels;
  const touches = (from: string, to: string) => nearId !== null && (from === nearId || to === nearId);

  const edgeLayer = (
    <svg aria-hidden className="absolute top-0 left-0 text-ink-3" width={lw} height={lh} viewBox={`0 0 ${lw} ${lh}`}>
      <defs>
        {ARROW_FILLS.map(([name, fill]) => (
          <marker key={name} id={arrowBase + name} viewBox={`0 0 ${ARROW} ${ARROW}`} refX={ARROW} refY={ARROW / 2} markerWidth={ARROW} markerHeight={ARROW} markerUnits="userSpaceOnUse" orient="auto">
            <path d={`M0 0L${ARROW} ${ARROW / 2}L0 ${ARROW}Z`} fill={fill} />
          </marker>
        ))}
      </defs>
      {edgeDrawing.map(({ key, edge, from, to, path }) => {
        const highlighted = stepEdges.has(key);
        const tone = toneOf(edge?.tone);
        return (
          <path
            // a step's edge is drawn anew on each step, so it draws itself in again
            key={highlighted ? `${key}\u0000${activeStepIndex}` : key}
            data-graph-edge={`${from} ${to}`}
            data-graph-step-edge={highlighted || undefined}
            data-graph-draw={highlighted || undefined}
            data-graph-dim={dimming && !highlighted ? "" : undefined}
            data-graph-near={touches(from, to) || undefined}
            pathLength={highlighted ? 1 : undefined}
            d={path}
            fill="none"
            stroke={EDGE_COLOR[tone] ?? (highlighted ? "var(--accent-ink)" : "currentColor")}
            strokeWidth={highlighted ? 2.25 : 1}
            markerEnd={`url(#${arrowBase}${EDGE_COLOR[tone] ? tone : highlighted ? "step" : "plain"})`}
          />
        );
      })}
    </svg>
  );

  const canvas = (
    <div
      ref={stage}
      role="group"
      aria-label={t("extensions-viewbody.graph")}
      tabIndex={still ? -1 : 0}
      data-graph-stage=""
      className={cx(
        // the lab's still preview lets a swipe that starts on it scroll the chat (no touch-none, and no overscroll-none,
        // which would keep the swipe from chaining past this overflow-hidden box); everywhere else the canvas pans
        "relative h-full w-full", !(lab && still) && "touch-none", "overflow-hidden", !(lab && still) && "overscroll-none",
        "select-none rounded-card focus-visible:outline-2 focus-visible:outline-accent",
        !still && "cursor-grab active:cursor-grabbing",
      )}
    >
      <div ref={layer} data-graph-layer="" className="absolute top-0 left-0 origin-top-left" style={{ width: lw, height: lh }}>
        {/* a group's frame: a quiet fill behind its members with its title in its top corner */}
        {frameBoxes.map((f, i) => {
          const inStep = !dimming || laid.order.some((id) => byId[id]?.group === f.group && stepNodes.has(id));
          return (
            <div key={i} data-graph-frame={f.group} data-graph-dim={inStep ? undefined : ""} className="absolute rounded-card bg-inset" style={{ left: f.x, top: f.y, width: f.w, height: f.h }}>
              {/* the frame's title reads out (a group is part of the drawing, not decoration); the fill behind the
                  members is the div itself, clipped to the frame's box */}
              <span className={cx("absolute top-1.5 left-3 text-submeta", bands ? "font-medium text-ink-2" : "text-ink-3")}>{f.group}</span>
            </div>
          );
        })}
        {/* the edges over the frames, so a line across a group stays readable */}
        {edgeLayer}
        {labels.map(({ from, to, text, box: spot, align }) => {
          // on the spot found beside its own edge, one line, cut with an ellipsis when the spot is narrower than the
          // text; with no spot at all it only reads out
          const highlighted = stepEdges.has(edgeKey(from, to));
          return (
            <span
              key={edgeKey(from, to)}
              data-graph-edge-label={`${from} ${to}`}
              data-graph-label-hidden={spot ? undefined : ""}
              data-graph-dim={dimming && !highlighted ? "" : undefined}
              data-graph-near={touches(from, to) || undefined}
              title={spot ? text : undefined}
              className={cx(
                "pointer-events-none absolute truncate rounded-full bg-surface px-1 text-submeta shadow-hairline",
                highlighted ? "text-accent-ink" : "text-ink-2",
                align === "right" ? "text-right" : align === "center" ? "text-center" : "text-left", !spot && "sr-only",
              )}
              style={spot ? { left: spot.x, top: spot.y, width: spot.w, height: spot.h, lineHeight: `${spot.h - 2}px` } : undefined}
            >
              <span className="sr-only">{t("extensions-viewbody.graph_edge_between", { from: byId[from]?.title ?? from, to: byId[to]?.title ?? to })} </span>{text}
            </span>
          );
        })}
        {activeSelectedId && (() => {
          const [x, y] = at(activeSelectedId);
          return <span aria-hidden data-graph-selected="" className="pointer-events-none absolute z-[1] rounded-[calc(var(--radius-card)+2px)] shadow-[0_0_0_2px_var(--accent)]" style={{ left: x - 2, top: y - 2, width: nodeW + 4, height: nodeH + 4 }} />;
        })()}
        {nodes}
      </div>
    </div>
  );

  // ── the outline: the visible nodes as a navigable list, with j / k / arrows / Enter / Escape ──
  // A banded graph lists each group once (its members in reading order, no indent: in a layered graph the depth of the
  // first visit says nothing); any other graph keeps the reading order, a tree indented by depth with guides.
  const outlineRows = useMemo(() => {
    const rows: { id: string; group?: string; depth: number }[] = [];
    if (bands) {
      const done = new Set<string>();
      for (const id of laid.order) {
        const g = byId[id]?.group;
        if (!g) rows.push({ id, depth: 0 });
        else if (!done.has(g)) {
          done.add(g);
          laid.order.filter((m) => byId[m]?.group === g).forEach((m, i) => rows.push({ id: m, group: i === 0 ? g : undefined, depth: 0 }));
        }
      }
      return rows;
    }
    const tree = (item.layout ?? "tree") === "tree";
    laid.order.forEach((id, i) => {
      const g = byId[id]?.group;
      const previous = i > 0 ? byId[laid.order[i - 1]] : undefined;
      rows.push({ id, group: g && g !== previous?.group ? g : undefined, depth: tree ? Math.min(laid.depth[id] ?? 0, 6) : 0 });
    });
    return rows;
  }, [bands, laid, byId, item.layout]);
  const outlineOrder = useMemo(() => outlineRows.map((r) => r.id), [outlineRows]);
  // A pick from the outline: a node with readings, or one without an action, opens its inspector.
  const opensInspector = (n: UIGraphNode | undefined) => !!n && (isRichNode(n) || !n.action);

  const outlineKey = (e: React.KeyboardEvent) => {
    const target = e.target as HTMLElement | null;
    if (e.nativeEvent.isComposing || e.metaKey || e.ctrlKey || e.altKey || target?.closest?.("input, textarea, select, [contenteditable='true']")) return;
    const order = outlineOrder;
    if (!order.length) return;
    // Walk from the row the person is on when they are on one, else from the pick (so j / k after a focus starts where
    // the focus is, not where an older selection was — the e2e focuses the first row before pressing).
    const focusedRow = typeof document !== "undefined" ? (document.activeElement as HTMLElement | null)?.getAttribute?.("data-graph-outline-node") : null;
    const current = focusedRow && order.includes(focusedRow) ? order.indexOf(focusedRow) : activeSelectedId ? order.indexOf(activeSelectedId) : -1;
    const pick = (id: string) => {
      setSelectedNodeId(id);
      focusNode(id);
      if (opensInspector(byId[id])) setInspectorOpen(true);
      const row = [...(outlineRef.current?.querySelectorAll<HTMLElement>("[data-graph-outline-node]") ?? [])].find((el) => el.dataset.graphOutlineNode === id);
      row?.focus();
    };
    if (e.key === "j" || e.key === "ArrowDown") {
      e.preventDefault();
      pick(order[Math.min(order.length - 1, current + 1)]);
    } else if (e.key === "k" || e.key === "ArrowUp") {
      e.preventDefault();
      pick(order[Math.max(0, current - 1)]);
    } else if (e.key === "Escape") {
      if (activeId !== null || activeInspectorNode) {
        e.preventDefault();
        e.stopPropagation();
        closeInspector();
      }
    } else if (e.key === "Enter") {
      const targetId = focusedRow && Object.hasOwn(laid.at, focusedRow) && byId[focusedRow] ? focusedRow : activeId;
      const cur = targetId ? byId[targetId] : undefined;
      if (!cur) return;
      e.preventDefault();
      setSelectedNodeId(targetId);
      if (opensInspector(cur)) setInspectorOpen(true);
      if (cur.links?.length) {
        if (full && opensInApp(cur.links[0].url)) setFull(false);
        openLink(cur.links[0].url, cur.links[0].title, linkManager);
      } else if (cur.action && (canPress ? canPress(cur.action) : true)) {
        onPress(cur.action);
      }
    }
  };

  const outlineList = (
    <div ref={outlineRef} data-graph-outline="" tabIndex={0} onKeyDown={outlineKey} className="min-h-0 flex-1 overflow-y-auto py-1 outline-none focus-visible:outline-2 focus-visible:outline-accent">
      {outlineRows.map(({ id, group, depth }) => {
        const n = byId[id] as UIGraphNode;
        const color = nodeColor(n);
        return (
          <div key={id}>
            {group && <div className="graph-outline-group">{group}</div>}
            <button
              type="button"
              data-graph-outline-node={id}
              data-graph-hover={hoverId === id || undefined}
              onPointerEnter={() => setHoverId(id)}
              onPointerLeave={() => setHoverId(null)}
              onClick={() => {
                focusNode(id);
                setSelectedNodeId(id);
                if (opensInspector(n)) setInspectorOpen(true);
                else if (n.action && (canPress ? canPress(n.action) : true)) onPress(n.action);
              }}
              className={cx(
                "relative flex w-full items-center gap-1.5 py-1 pr-2 text-left transition-colors hover:bg-hover",
                id === activeSelectedId && "bg-hover",
              )}
              style={{ paddingLeft: 12 + depth * 12 }}
            >
              {Array.from({ length: depth }, (_, k) => <span key={k} aria-hidden className="graph-outline-guide" style={{ left: 14 + k * 12 }} />)}
              <span aria-hidden className="size-1.5 shrink-0 rounded-full" style={{ background: color ?? "var(--ink-3)" }} />
              <span className={cx("min-w-0 flex-1 truncate text-submeta text-ink", id === activeSelectedId && "font-medium")} title={n.title}>{n.title}</span>
              {n.badge && <Badge badge={n.badge} />}
              {stepNodes.has(id) && <span aria-hidden className="graph-outline-dot" />}
            </button>
          </div>
        );
      })}
    </div>
  );
  const outlineHead = (
    <div className="flex shrink-0 items-center gap-2 border-b border-line px-3 py-2">
      <span className="min-w-0 flex-1 truncate text-meta font-semibold text-ink">{t("extensions-viewbody.graph_outline")}</span>
      <span className="shrink-0 text-submeta text-ink-3 tabular-nums">{laid.order.length}</span>
      <button
        type="button"
        data-graph-outline-toggle=""
        aria-expanded={true}
        aria-label={t("extensions-viewbody.graph_outline")}
        title={t("extensions-viewbody.graph_outline")}
        onClick={() => setOutlineOpen(false)}
        className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
      >
        <Icon name="chevronLeft" size={13} />
      </button>
    </div>
  );

  // ── the in-place inspector: the picked node's readings, summary, links and action; what it joins (each a way to
  // that node) and the steps it is in; its fold. Over a wide canvas it floats on the trailing side (ViewBody10.css),
  // below a narrow page's canvas it stacks, in a phone's Full screen it is the sheet's content. ──
  const inspectorId = activeInspectorNode ? activeId! : null;
  const joins = inspectorId ? laid.edges.filter(([f, to]) => f === inspectorId || to === inspectorId) : [];
  const inSteps = inspectorId ? (item.steps ?? []).map((st, i) => (st.nodes?.includes(inspectorId) ? i : -1)).filter((i) => i >= 0) : [];
  const goTo = (id: string) => {
    setSelectedNodeId(id);
    setInspectorOpen(opensInspector(byId[id]));
    focusNode(id);
  };
  const inspector = activeInspectorNode && (
    <aside
      ref={inspectorRef}
      data-graph-inspector=""
      aria-label={t("extensions-viewbody.graph_inspector")}
      onKeyDown={(e) => {
        if (e.key !== "Escape") return;
        e.preventDefault();
        e.stopPropagation();
        closeInspector();
      }}
      className={inSheet ? "flex flex-col" : "graph-inspector-pane flex max-h-56 shrink-0 flex-col overflow-y-auto border-t border-line bg-surface md:h-full md:max-h-full md:w-[284px] md:border-t-0 md:border-l"}
    >
      <div className={cx("flex items-start gap-1.5 bg-surface py-2", inSheet ? "px-1" : "sticky top-0 border-b border-line px-3")}>
        <span aria-hidden className="mt-1.5 size-1.5 shrink-0 rounded-full" style={{ background: nodeColor(activeInspectorNode) ?? "var(--ink-3)" }} />
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          {activeInspectorNode.group && <span className="graph-inspector-caption">{activeInspectorNode.group}</span>}
          <div className="flex min-w-0 items-center gap-1.5">
            <span className="min-w-0 flex-1 text-meta font-semibold break-words text-ink">{activeInspectorNode.title}</span>
            {activeInspectorNode.badge && <Badge badge={activeInspectorNode.badge} />}
          </div>
          {activeInspectorNode.subtitle && <span className="text-submeta break-words text-ink-3">{activeInspectorNode.subtitle}</span>}
        </div>
        <button
          type="button"
          data-graph-inspector-close=""
          aria-label={t("extensions-viewbody.graph_close")}
          title={t("extensions-viewbody.graph_close")}
          onClick={closeInspector}
          className="touch-hit flex size-6 shrink-0 items-center justify-center rounded-control text-ink-3 transition-colors hover:bg-hover hover:text-ink"
        >
          <Icon name="x" size={13} />
        </button>
      </div>
      <div key={inspectorId} className="graph-inspector-body">
      {(activeInspectorNode.facts?.length || activeInspectorNode.started_at !== undefined) && (
        <div className="grid grid-cols-2 gap-1.5 px-3 py-2">
          {activeInspectorNode.facts?.map((f, i) => {
            const fg = glyphOf(f.icon, ROW_ICON);
            return (
              <div key={i} className="min-w-0 rounded-lg bg-inset px-2.5 py-1.5">
                {f.label && (
                  <div className="flex items-center gap-1 truncate text-submeta text-ink-3">
                    {fg && <Icon name={fg} size={11} className="shrink-0" />}
                    <span className="truncate">{f.label}</span>
                  </div>
                )}
                <div className="flex items-center gap-1 text-submeta font-medium break-words text-ink tabular-nums">
                  {!f.label && fg && <Icon name={fg} size={11} className="shrink-0 text-ink-3" />}
                  <span className="break-words">{f.value}</span>
                </div>
              </div>
            );
          })}
          {activeInspectorNode.started_at !== undefined && (
            <div className="min-w-0 rounded-lg bg-inset px-2.5 py-1.5">
              <div className="truncate text-submeta text-ink-3">{t(activeInspectorNode.ended_at === undefined ? "extensions-viewbody.graph_running" : "extensions-viewbody.graph_timeline")}</div>
              <div className="text-submeta font-medium break-words text-ink tabular-nums">{formatDuration((activeInspectorNode.ended_at ?? Math.max(nowSec, activeInspectorNode.started_at)) - activeInspectorNode.started_at)}</div>
            </div>
          )}
        </div>
      )}
      {activeInspectorNode.detail && (
        <p className="mx-3 my-2 rounded-card bg-inset px-3 py-2 text-submeta leading-relaxed break-words whitespace-pre-wrap text-ink-2 select-text">{activeInspectorNode.detail}</p>
      )}
      {!!activeInspectorNode.links?.length && (
        <div className="flex min-w-0 flex-col gap-0.5 px-3 py-2">
          <span className="text-submeta font-medium text-ink-3">{t("extensions-viewbody.graph_links")}</span>
          {activeInspectorNode.links.map((l) => (
            <a
              key={`${l.title}\u0000${l.url}`}
              data-graph-inspector-link=""
              href={linkHref(l.url)}
              target="_blank"
              rel="noreferrer noopener"
              title={l.url}
              onClick={(e) => {
                if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey) return;
                e.preventDefault();
                if (full && opensInApp(l.url)) setFull(false);
                openLink(l.url, l.title, linkManager);
              }}
              className="flex min-w-0 items-center gap-1 rounded-control px-1.5 py-1 text-submeta font-medium text-accent-ink transition-colors hover:bg-hover"
            >
              <span className="min-w-0 flex-1 truncate">{l.title}</span>
              <Icon name="external" size={12} className="shrink-0" />
            </a>
          ))}
        </div>
      )}
      {activeInspectorNode.action && (
        <div className="px-3 pb-3">
          <button
            type="button"
            data-graph-inspector-action=""
            disabled={(!!busy && busy !== activeInspectorNode.action.id) || !(canPress ? canPress(activeInspectorNode.action) : true)}
            aria-busy={busy === activeInspectorNode.action.id || undefined}
            onClick={() => onPress(activeInspectorNode.action!)}
            className="inline-flex h-8 w-full items-center justify-center gap-1.5 rounded-control bg-ink px-3 text-label font-medium text-surface transition-colors enabled:hover:opacity-90 disabled:opacity-45"
          >
            {busy === activeInspectorNode.action.id && <Spinner size={12} />}
            {t("extensions-viewbody.graph_open_action")}
          </button>
        </div>
      )}
      {joins.length > 0 && (
        <div className="graph-connections" role="group" aria-label={t("extensions-viewbody.graph_connections")}>
          {joins.map(([f, to]) => {
            const other = f === inspectorId ? to : f;
            const label = edgesByKey.get(edgeKey(f, to))?.label;
            const title = byId[other]?.title ?? other;
            return (
              <button
                key={`${f}\u0000${to}`}
                type="button"
                data-graph-inspector-edge={`${f} ${to}`}
                aria-label={[t(f === inspectorId ? "extensions-viewbody.graph_to" : "extensions-viewbody.graph_from", { title }), label].filter(Boolean).join(t("extensions-viewbody.read_sep"))}
                onClick={() => goTo(other)}
                onPointerEnter={() => setHoverId(other)}
                onPointerLeave={() => setHoverId(null)}
                className="graph-connection"
              >
                <Icon name={f === inspectorId ? "arrowDown" : "arrowUp"} size={12} className="shrink-0" />
                <span className="graph-connection-title">{title}</span>
                {label && <span className="graph-connection-label">{label}</span>}
              </button>
            );
          })}
        </div>
      )}
      {(inSteps.length > 0 || laid.folds[inspectorId!] !== undefined) && (
        <div className="graph-inspector-steps">
          {inSteps.length > 0 && <span className="graph-inspector-caption">{t("extensions-viewbody.graph_steps")}</span>}
          {inSteps.map((i) => (
            <button
              key={i}
              type="button"
              data-graph-inspector-step={i}
              aria-label={stepTitle(item.steps![i].title, i)}
              aria-current={i === activeStepIndex ? "step" : undefined}
              onClick={() => setStepIndex(i)}
              className={cx("graph-step-chip", i === activeStepIndex && "graph-step-chip-on")}
            >
              {i + 1}
            </button>
          ))}
          {laid.folds[inspectorId!] !== undefined && !still && !stepAncestors.has(inspectorId!) && (
            <button
              type="button"
              data-graph-inspector-fold=""
              onClick={() => toggle(inspectorId!)}
              className="ml-auto flex items-center gap-1 rounded-control px-1.5 py-1 text-submeta font-medium text-accent-ink transition-colors hover:bg-hover"
            >
              {folds.has(inspectorId!) ? t("extensions-viewbody.graph_show_hidden", { count: laid.folds[inspectorId!] }) : t("extensions-viewbody.graph_fold")}
            </button>
          )}
        </div>
      )}
      </div>
    </aside>
  );

  // ── the timeline: each timed node a bar against the real clock ──
  const starts = timedNodes.map((n) => n.started_at!);
  const minStart = timedNodes.length ? Math.min(...starts) : 0;
  const maxEnd = timedNodes.length ? Math.max(...timedNodes.map((n) => Math.max(n.started_at!, n.ended_at ?? Math.max(nowSec, n.started_at!)))) : 1;
  const span = Math.max(1, maxEnd - minStart);
  const perTick = Math.max(2, Math.floor(trackW / 84));
  const step = STEPS.find((s) => span / s <= perTick) ?? Math.max(STEPS[STEPS.length - 1], Math.ceil(span / perTick));
  const ticks: number[] = [];
  for (let tick = Math.ceil(minStart / step) * step; tick <= maxEnd && ticks.length < perTick + 4; tick += step) ticks.push(tick);
  if (!ticks.length) ticks.push(minStart, maxEnd);

  const timeline = timedNodes.length > 0 && (
    <div data-graph-timeline="" className="shrink-0 border-t border-line bg-surface">
      <button
        type="button"
        data-graph-timeline-toggle=""
        aria-expanded={timelineOpen}
        onClick={() => setTimelineOpen((open) => !open)}
        className="flex w-full items-center gap-1.5 px-3 py-1.5 text-left"
      >
        <Icon name="chevron" size={12} className={cx("shrink-0 text-ink-3 transition-transform", !timelineOpen && "-rotate-90")} />
        <span className="text-submeta font-medium text-ink-2">{t("extensions-viewbody.graph_timeline")}</span>
        <span className="ml-auto text-submeta text-ink-3 tabular-nums">{`${timedNodes.length} · ${formatDuration(span)}`}</span>
      </button>
      {timelineOpen && (
        <div className="max-h-40 overflow-y-auto pb-1">
          <div className="flex items-end gap-1.5 px-3">
            <span className="w-[148px] shrink-0 @min-[60rem]:w-[200px]" />
            <div ref={trackRef} className="relative h-5 flex-1">
              {ticks.map((tick, i) => (
                <span
                  key={i}
                  data-graph-timeline-tick=""
                  className="absolute bottom-0 -translate-x-1/2 text-submeta text-ink-3 tabular-nums"
                  style={{ left: `${((tick - minStart) / span) * 100}%` }}
                >
                  {clockAt(tick, step)}
                </span>
              ))}
            </div>
          </div>
          {timedNodes.map((n) => {
            const start = n.started_at!;
            const end = n.ended_at ?? Math.max(nowSec, start);
            const color = nodeColor(n) ?? (n.badge?.color ? hue(n.badge.color) : n.badge?.tone ? hue(TONE_HUE[toneOf(n.badge.tone)]) : "var(--accent)");
            return (
              <button
                key={n.id}
                type="button"
                data-graph-timeline-row={n.id}
                onClick={() => {
                  focusNode(n.id);
                  setSelectedNodeId(n.id);
                  setInspectorOpen(true);
                }}
                className={cx("flex w-full items-center gap-1.5 px-3 text-left transition-colors hover:bg-hover", activeId === n.id && "bg-hover")}
              >
                <span className="flex w-[148px] shrink-0 items-center gap-1.5 @min-[60rem]:w-[200px]">
                  <span aria-hidden className="size-1.5 shrink-0 rounded-full" style={{ background: color }} />
                  <span className="min-w-0 flex-1 truncate text-submeta text-ink" title={n.title}>{n.title}</span>
                </span>
                <span className="relative h-6 flex-1">
                  {ticks.map((tick, i) => (
                    <span key={i} aria-hidden className="absolute inset-y-0 border-l border-line" style={{ left: `${((tick - minStart) / span) * 100}%` }} />
                  ))}
                  <span
                    data-graph-timeline-bar={n.id}
                    className="absolute top-1/2 h-2.5 -translate-y-1/2 rounded-xs"
                    style={{ left: `${((start - minStart) / span) * 100}%`, width: `max(4px, ${((end - start) / span) * 100}%)`, background: color }}
                  />
                </span>
              </button>
            );
          })}
        </div>
      )}
    </div>
  );

  const zoomOut = () => controls.current?.zoom(1 / STEP);
  const zoomIn = () => controls.current?.zoom(STEP);
  const fitAll = () => controls.current?.fit();
  const buttons = sheetLayout ? (
    // a phone's Full screen: one above the other, riding the sheet's top edge
    <div className="graph-zoom-stack" style={{ bottom: sheetH + 12 }}>
      <IconButton icon="plus" label={t("extensions-viewbody.graph_zoom_in")} size={40} onClick={zoomIn} />
      <IconButton icon="minus" label={t("extensions-viewbody.graph_zoom_out")} size={40} onClick={zoomOut} />
      <IconButton icon="fit" label={t("extensions-viewbody.graph_fit")} size={40} onClick={fitAll} />
    </div>
  ) : (
    <div className="absolute right-3 bottom-3 z-[2] flex items-center gap-0.5 rounded-[12px] border border-line bg-surface/90 p-1 shadow-card backdrop-blur">
      <IconButton icon="minus" label={t("extensions-viewbody.graph_zoom_out")} size={32} onClick={zoomOut} />
      <IconButton icon="plus" label={t("extensions-viewbody.graph_zoom_in")} size={32} onClick={zoomIn} />
      <IconButton icon="fit" label={t("extensions-viewbody.graph_fit")} size={32} onClick={fitAll} />
      {!full && <IconButton icon="expand" label={t("extensions-viewbody.graph_full_screen")} size={32} buttonRef={opener} onClick={() => setFull(true)} />}
    </div>
  );

  // The walkthrough: down the leading side above the outline on a wide screen, one row above a narrow page's canvas,
  // the head of a phone's sheet. A screen reader hears the step, its nodes and its edges when it changes.
  const steps = item.steps ?? [];
  const stepStatus = activeStep
    ? [
        stepTitle(activeStep.title, activeStepIndex),
        activeStep.detail,
        ...activeStep.nodes?.map((id) => byId[id]?.title) ?? [],
        ...activeStep.edges?.map(({ from, to }) => t("extensions-viewbody.graph_edge_between", { from: byId[from]?.title ?? from, to: byId[to]?.title ?? to })) ?? [],
      ].filter(Boolean).join(t("extensions-viewbody.read_sep"))
    : t("extensions-viewbody.graph_overview");
  const pickStep = (i: number) => setStepIndex(Math.max(-1, Math.min(stepCount - 1, i)));
  const outlineShown = outlineOpen && laid.order.length >= 2;
  const panelSteps = stepCount > 0 && wideScreen && outlineShown;
  const stepsBar = stepCount > 0 && !panelSteps && !sheetLayout && (
    <GraphSteps steps={steps} index={activeStepIndex} onPick={pickStep} variant="bar" status={stepStatus} />
  );

  const outline = (
    <aside
      data-graph-outline-pane=""
      className="hidden w-[208px] shrink-0 flex-col border-r border-line bg-surface md:flex md:h-full @min-[60rem]:w-[260px] @min-[80rem]:w-[300px]"
    >
      {panelSteps && <GraphSteps steps={steps} index={activeStepIndex} onPick={pickStep} variant="panel" status={stepStatus} />}
      {outlineHead}
      {outlineList}
    </aside>
  );

  // The page and Full screen share the control room: the outline | canvas workspace above the timeline, the inspector
  // floating over a wide canvas (stacked under a narrow one). When an open timeline sits below the page canvas, the
  // upper workspace yields part of the viewport height so the outline, canvas and timeline fit above the fold.
  const canvasBandClass = full ? "min-h-[180px] md:h-full" : timedNodes.length > 0 && timelineOpen ? "graph-canvas-timed" : "graph-canvas";
  const escapeInspector = (e: React.KeyboardEvent) => {
    if (e.key !== "Escape" || !activeInspectorNode) return;
    e.preventDefault();
    e.stopPropagation();
    closeInspector();
  };
  const room = sheetLayout ? (
    // a phone's Full screen: the canvas fills it; the sheet holds the walkthrough, every node and a node's details
    <div className="@container relative h-full w-full overflow-hidden rounded-card border border-line bg-surface" onKeyDown={escapeInspector}>
      <div className="absolute inset-0">{canvas}</div>
      {buttons}
      <GraphSheet detent={detent} onDetent={setDetent} onCover={onSheetCover}>
        {activeInspectorNode ? inspector : (
          <>
            {stepCount > 0 && <GraphSteps steps={steps} index={activeStepIndex} onPick={pickStep} variant="sheet" status={stepStatus} open={detent !== "peek"} />}
            {stepCount === 0 && (
              <div className="graph-steps-head">
                <span className="graph-steps-now">{t("extensions-viewbody.graph_outline")}</span>
                <span className="graph-panel-count">{laid.order.length}</span>
              </div>
            )}
            {detent !== "peek" && laid.order.length >= 2 && (
              <>
                <div className="graph-outline-group">{t("extensions-viewbody.graph_all_nodes")}</div>
                {outlineList}
              </>
            )}
            {detent !== "peek" && timeline}
          </>
        )}
      </GraphSheet>
    </div>
  ) : (
    <div
      className={cx(
        "@container",
        full ? "flex h-full min-h-0 w-full flex-col overflow-hidden rounded-card border border-line bg-surface" : "graph-shell relative flex w-full flex-col",
      )}
      onKeyDown={escapeInspector}
    >
      {stepsBar}
      <div className={cx("relative flex w-full flex-col md:flex-row", full ? "min-h-0 flex-1" : timedNodes.length > 0 && timelineOpen ? "md:graph-canvas-timed" : "md:graph-canvas")}>
        {outlineShown && <div className="contents">{outline}</div>}
        {/* on the inline page the band keeps its own height in the stacked (column) layout; in Full screen flex-1 shares the modal */}
        <div className={cx("relative min-w-0 w-full flex-1", !full && "max-md:flex-none", canvasBandClass)}>
          {canvas}
          {!outlineOpen && laid.order.length >= 2 && (
            <button
              type="button"
              data-graph-outline-toggle=""
              aria-expanded={false}
              aria-label={t("extensions-viewbody.graph_outline")}
              title={t("extensions-viewbody.graph_outline")}
              onClick={() => setOutlineOpen(true)}
              className="touch-hit absolute top-3 left-3 z-[2] hidden size-8 items-center justify-center rounded-full border border-line bg-surface/90 text-ink-3 shadow-card backdrop-blur transition-colors hover:text-ink md:flex"
            >
              <Icon name="list" size={14} />
            </button>
          )}
          {buttons}
        </div>
        {inspectorOpen && inspector}
      </div>
      {timeline}
    </div>
  );

  // The lab's narrow preview: tall enough to show the whole graph at the width it has (up to NARROW_MAX_SHARE of the
  // window, never under the 200 px preview), so it opens readable instead of as a 200 px speck.
  const previewH = (() => {
    if (!narrow) return undefined;
    const w = boxW - 32; // the preview's px-4
    const most = Math.max(PREVIEW_H, Math.round((typeof window === "undefined" ? 800 : window.innerHeight) * NARROW_MAX_SHARE));
    const zoom = Math.min(1, (w - 2 * NARROW_INSET) / lw, (most - 2 * NARROW_INSET) / lh);
    return Math.round(clamp(lh * zoom + 2 * NARROW_INSET, PREVIEW_H, most));
  })();
  // Any other card's preview takes the drawing's own proportions at the card's width, from 200 to 320 px tall.
  const cardH = !narrow && boxW > 0 ? Math.round(clamp(((boxW - 32) * lh) / lw, PREVIEW_H, CARD_MAX_H)) : undefined;
  const previewSize = previewH ? { height: previewH } : cardH ? { height: cardH } : undefined;

  if (readOnly) {
    return (
      <div className="px-4 py-3">
        <div className="graph-preview overflow-hidden rounded-card">{canvas}</div>
      </div>
    );
  }
  if (full) {
    return (
      <>
        {/* the page keeps the card's height while the overlay is over it, so it does not jump when it closes */}
        {(compact || narrow) && (
          <div ref={box} aria-hidden className="px-4 py-3" data-graph-narrow={narrow || undefined}>
            <div className={previewH ? undefined : "graph-preview"} style={previewSize} />
          </div>
        )}
        {createPortal(
          <div
            ref={dialog}
            role="dialog"
            aria-modal="true"
            aria-label={t("extensions-viewbody.graph")}
            tabIndex={-1}
            className="fixed inset-0 z-50 flex flex-col p-2 outline-none sm:p-4" style={{ background: "var(--page)" }}
          >
            <div className="flex shrink-0 justify-end">
              <IconButton icon="x" label={t("extensions-viewbody.graph_close")} size={36} onClick={() => setFull(false)} />
            </div>
            <div className="relative min-h-0 flex-1">{room}</div>
          </div>,
          document.body,
        )}
      </>
    );
  }
  if (compact || narrow) {
    return (
      <div ref={box} className="px-4 py-3" data-graph-narrow={narrow || undefined}>
        <button
          type="button"
          ref={opener}
          aria-label={t("extensions-viewbody.graph_full_screen")}
          title={t("extensions-viewbody.graph_full_screen")}
          onClick={() => setFull(true)}
          // the narrow preview keeps the nodes' own start alignment (a button would centre their text)
          className={cx(previewH ? "block text-left" : "graph-preview block", "relative w-full cursor-zoom-in overflow-hidden rounded-card")}
          style={previewSize}
        >
          {canvas}
          {/* how many steps the walkthrough has, and that it opens: the walkthrough itself is in Full screen */}
          {stepCount > 0 && (
            <span aria-hidden className="graph-preview-chip">
              <Icon name="play" size={10} />
              {t("extensions-viewbody.graph_steps_count", { count: stepCount })}
            </span>
          )}
          <span aria-hidden className="graph-preview-open"><Icon name="expand" size={13} /></span>
        </button>
      </div>
    );
  }
  return <div ref={box} className="w-full">{room}</div>;
}

/** A media query's answer, kept current. */
function useMedia(query: string): boolean {
  return useSyncExternalStore(
    (changed) => {
      const m = typeof window !== "undefined" ? window.matchMedia?.(query) : undefined;
      m?.addEventListener?.("change", changed);
      return () => m?.removeEventListener?.("change", changed);
    },
    () => typeof window !== "undefined" && !!window.matchMedia?.(query).matches,
    () => false,
  );
}
