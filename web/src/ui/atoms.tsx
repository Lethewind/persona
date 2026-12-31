import { Suspense, useContext, useEffect, useId, useLayoutEffect, useRef, useState, type ComponentType } from "react";
import { createPortal } from "react-dom";
import { t } from "../i18n";
import type { StatusMarkState } from "../lib/types";
import { Icon, type IconName } from "./icons";
import { StatusMark } from "./StatusMark";
import type { ToastLiftProps } from "./toast-lift";
import { collapseMounted } from "../lib/disclosure";
import { foldAllSeq, FoldMissed, type FoldRegion } from "../lib/fold-all";
import { FeedbackGate, offlineNow } from "../lib/feedback";
import { useCloseOnBack } from "../lib/back-close";
import { BUSY_MOTION, spinStyle } from "../lib/busy-motion";
import { composing } from "../lib/send-history";
import { keyboardFrame } from "../lib/viewport";
import { prefersReducedMotion } from "./stream/motion";
import { accelLabel, activation, edge, enabled, keyIntent, renameCommit, rowLabel, type MenuItem } from "./menu-model";
import { focusables, NARROW_QUERY, placeMenu, placeSubmenu, SHEET_QUERY, useEscapeClose, useMedia, useModalFocus, type MenuPlace } from "./overlay";
import { STATE_LABEL, stateName } from "../lib/state-labels";

export const EASE = "cubic-bezier(0.23, 1, 0.32, 1)";

/** Fold content and chevrons share the sidebar's direction-specific motion. */
export function foldMotion(open: boolean) {
  return open ? "fold-open" : "fold-close";
}

export function SidebarFoldChevron({ open, size = 10, stroke = 2.4, className = "transition-transform" }: {
  open: boolean; size?: number; stroke?: number; className?: string;
}) {
  return <Icon name="chevron" size={size} stroke={stroke} className={cx(className, foldMotion(open))}
    style={{ transform: open ? "none" : "rotate(-90deg)" }} />;
}

/** Spread on a field holding a secret that is not this site's password (a key, a computer's password): no spell check,
 *  and the 1Password, LastPass and Bitwarden extensions leave it alone. The field sets its own `autoComplete`. */
export const SECRET_INPUT = { spellCheck: false, "data-1p-ignore": true, "data-lpignore": "true", "data-bwignore": true } as const;

export function cx(...c: (string | false | null | undefined)[]) {
  return c.filter(Boolean).join(" ");
}

/** A bare font-size utility (`text-xs`, `text-meta`, an arbitrary px or rem size, with an optional `/leading`), not a color (`text-ink`)
 *  nor one behind a variant (`sm:text-sm`). */
const TEXT_SIZE_CLASS = /(?:^|\s)!?text-(?:xs|sm|base|lg|[2-9]?xl|body|meta|label|submeta|tree-row|card-title|\[(?:length:)?\d+(?:\.\d+)?(?:px|rem|em)\])(?:\/\S+)?(?=\s|$)/;

/** Whether `className` names its own font size. */
export function hasTextSize(className: string | undefined): boolean {
  return Boolean(className) && TEXT_SIZE_CLASS.test(className!);
}

/** `base` unless the caller's `className` names its own size: joined, both would apply and the stylesheet's order, not
 *  the caller, would decide which one wins. */
export function textSize(base: string, className: string | undefined): string {
  return hasTextSize(className) ? "" : base;
}

/** The light that passes over a `chat-shimmer` label (styles.css): last in the label, with the label's own words. */
export function ShimmerBand({ text }: { text: string }) {
  return <span aria-hidden className="chat-shimmer-band" data-text={text} />;
}

// A light sweep across a label: work in progress. Reuses the compositor-only `.chat-shimmer` + `ShimmerBand`
// transforms so loading and preparing labels never restyle or paint on the main thread 60 times a second.
export function Shimmer({ children, className = "" }: { children: React.ReactNode; className?: string }) {
  const text = typeof children === "string" || typeof children === "number" ? String(children) : null;
  return (
    <span className={cx("inline-block max-w-full text-ink-3", text !== null && "chat-shimmer", className)}>
      {children}
      {text !== null && <ShimmerBand text={text} />}
    </span>
  );
}

const CHEVRON = Array.from({ length: 9 }, (_, i) => {
  const r = Math.floor(i / 3),
    c = i % 3;
  return (c + Math.abs(r - 1)) * 90;
});

// Beautiful UI's pixel-grid loader (the "Drive" variant).
export function PixelGrid({ className = "" }: { className?: string }) {
  return (
    <span aria-hidden className={`grid shrink-0 grid-cols-[repeat(3,4px)] gap-[1.5px] ${className}`}>
      {CHEVRON.map((d, i) => (
        <span key={i} className={`size-[4px] rounded-[1px] bg-ink ${BUSY_MOTION}`} style={{ opacity: 0.15, animation: `pixel-on 650ms ease-in-out ${d}ms infinite` }} />
      ))}
    </span>
  );
}

export function useNow(every = 1000, on = true) {
  const [now, setNow] = useState(Date.now());
  useEffect(() => {
    if (!on) return;
    const t = setInterval(() => setNow(Date.now()), every);
    return () => clearInterval(t);
  }, [every, on]);
  return now;
}

// role=status: a polite live region, so a screen reader reads the label when the loader appears
export function Loading({ label = t("common.loading") }: { label?: string }) {
  return (
    <div role="status" className="flex items-center gap-2.5">
      <PixelGrid />
      <Shimmer className="text-meta font-medium">{label}</Shimmer>
    </div>
  );
}

/** A whole page or pane still loading: Loading in the middle of the room it fills (`className` sizes it, the parent's
 *  height by default), shown only if loading takes a moment, so a quick load does not flash it. */
export function PageLoading({ className = "h-full" }: { className?: string }) {
  return (
    <div className={cx("flex items-center justify-center", className)} style={{ animation: "fade-in 150ms ease-out 250ms both" }}>
      <Loading />
    </div>
  );
}

/** A state as a word in a pill; `awaiting`: seen and awaiting the user's reply, a quiet pending mark (#5096). */
export function StatePill({ state, awaiting = false, waiting = false, dot = true }: { state: StatusMarkState; awaiting?: boolean; /** working only on background commands that wait (#6045) */ waiting?: boolean; /** false beside a dot that already says the state (an Agent's header, #3956): the words alone */ dot?: boolean }) {
  const tone: Record<StatusMarkState, string> = {
    needs_you: "bg-field text-status-needs-ink",
    working: "bg-field text-orange",
    done: "bg-green-tint text-green",
    error: "bg-danger-wash text-red",
    unread: "bg-green-tint text-green",
    idle: "bg-field text-ink-2",
    offline: "bg-field text-ink-3",
    unknown: "bg-field text-ink-3",
  };
  const reply = awaiting && state === "idle";
  const bg = waiting && state === "working";
  return (
    <span className={`inline-flex min-h-5 shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full px-2 py-0.5 text-submeta leading-tight font-medium ${reply ? "bg-field text-green" : bg ? "bg-field text-ink-2" : tone[state]}`} data-bg-waiting={bg || undefined} data-state-pill="">
      {dot && (state === "working" || state === "needs_you") && <StatusMark state={state} size="sm" label={false} waiting={bg} />}
      {reply ? stateName("awaits_reply") : bg ? stateName("bg_waiting") : STATE_LABEL[state]}
    </span>
  );
}

export function IconButton({
  icon,
  label,
  title = label,
  onClick,
  onKeyDown,
  active,
  size = 28,
  className = "",
  disabled,
  iconSize = 15,
  pressed,
  "aria-haspopup": hasPopup,
  buttonRef,
  testId,
}: {
  icon: IconName;
  label: string;
  title?: string | null;
  onClick?: (e: React.MouseEvent<HTMLElement>) => void;
  onKeyDown?: React.KeyboardEventHandler<HTMLButtonElement>;
  active?: boolean;
  size?: number;
  className?: string;
  disabled?: boolean;
  iconSize?: number;
  /** A button that turns a mode on and off (Overview's Arrange cards): whether it is on (aria-pressed, drawn as `active`). */
  pressed?: boolean;
  "aria-haspopup"?: React.AriaAttributes["aria-haspopup"];
  /**
   * Registered Core UI placement wire ID. Accepted so call sites can attribute the control to its projection entry;
   * the governance extractor reads it on the <IconButton> JSX node itself, so it is not forwarded to the DOM here.
   */
  "data-ui-placement"?: string;
  /** The button itself (not forwarded through `ref`: these buttons are plain, and a named prop keeps the call sites explicit). */
  buttonRef?: React.Ref<HTMLButtonElement>;
  testId?: string;
}) {
  return (
    <button
      type="button"
      ref={buttonRef}
      data-testid={testId}
      aria-label={label}
      aria-pressed={pressed}
      aria-haspopup={hasPopup}
      title={title ?? undefined}
      disabled={disabled}
      onClick={onClick}
      onKeyDown={onKeyDown}
      className={cx(
        "button-press touch-hit flex shrink-0 items-center justify-center rounded-[8px] enabled:active:scale-[0.94] disabled:opacity-40",
        active || pressed ? "bg-hover text-ink" : "text-ink-3 enabled:hover:bg-hover enabled:hover:text-ink",
        className,
      )}
      style={{ width: size, height: size }}
    >
      <Icon name={icon} size={iconSize} />
    </button>
  );
}

type BtnTone = "primary" | "secondary" | "quiet" | "danger" | "accent";

/** Omit default horizontal padding sides explicitly overridden in `className`, since joined Tailwind utilities resolve by stylesheet order. */
function buttonHorizontalPadding(className: string): string {
  if (/(?:^|\s)!?px?-/.test(className)) return "";
  const hasLeft = /(?:^|\s)!?pl-/.test(className);
  const hasRight = /(?:^|\s)!?pr-/.test(className);
  if (!hasLeft && !hasRight) return "px-3";
  if (!hasLeft) return "pl-3";
  if (!hasRight) return "pr-3";
  return "";
}

export function Button({
  children,
  tone = "secondary",
  onClick,
  disabled,
  type = "button",
  className = "",
  icon,
  busy,
  title,
  href,
  expanded,
  "aria-pressed": pressed,
  testId,
  size,
  ref,
  ...aria
}: {
  children: React.ReactNode;
  tone?: BtnTone;
  onClick?: (e: React.MouseEvent<HTMLElement>) => void;
  disabled?: boolean;
  type?: "button" | "submit";
  className?: string;
  icon?: IconName;
  busy?: boolean;
  title?: string;
  /** Opens this in a new tab, as a link (noopener, noreferrer: the page gets no handle on this one, nor its address). */
  href?: string;
  /** A button that shows or hides something: whether it is shown (aria-expanded). */
  expanded?: boolean;
  /** A toggle: whether it is on (aria-pressed). */
  "aria-pressed"?: boolean;
  /** The id of what it shows or hides. */
  "aria-controls"?: string;
  "aria-haspopup"?: React.AriaAttributes["aria-haspopup"];
  /** The id of text that describes this button to screen readers. */
  "aria-describedby"?: string;
  /** A fuller name for screen readers, starting with the visible words, as "Show 2 more in Export". */
  "aria-label"?: string;
  /** The caller's own data-* attributes (a test's or a style's hook), kept on the button. */
  [key: `data-${string}`]: string | boolean | undefined;
  /** `data-testid`, for the tests and screenshot scripts that press it. */
  testId?: string;
  /** "sm": 28 px tall with 12 px (`text-label`) words (a row of actions inside a card, as the error notice's); otherwise
   *  32 px and 13 px (`text-meta`). A font size in `className` replaces the base one; a height in it does not win over
   *  the base height: those classes are joined, not merged, and the stylesheet's order decides. */
  size?: "sm";
  /** The button, for a page that hands the focus back to it (not the link's: `href` draws an <a>). */
  ref?: React.Ref<HTMLButtonElement>;
}) {
  const base = cx("button-press inline-flex shrink-0 items-center justify-center gap-1.5 whitespace-nowrap rounded-control py-1 font-medium", textSize(size === "sm" ? "text-label" : "text-meta", className), buttonHorizontalPadding(className), size === "sm" ? "min-h-7" : "min-h-8");
  if (href && !disabled && !busy) {
    // an <a> is never :enabled, so the link has its own hover / press
    const links: Record<BtnTone, string> = {
      primary: "bg-ink text-surface hover:opacity-90",
      accent: "bg-accent-ink text-surface hover:brightness-105",
      secondary: "bg-surface text-ink shadow-btn hover:bg-hover",
      quiet: "text-ink-2 hover:bg-hover hover:text-ink",
      danger: "bg-danger-fill text-white hover:brightness-105",
    };
    return (
      <a href={href} target="_blank" rel="noopener noreferrer" title={title} data-testid={testId} onClick={onClick} className={cx(base, "active:scale-[0.96]", links[tone], className)}>
        {icon ? <Icon name={icon} size={14} stroke={2.1} /> : null}
        {children}
      </a>
    );
  }
  const tones: Record<BtnTone, string> = {
    // dark: bg-ink (#f5f5f7) at 45% opacity over a dark surface reads as a bright gray block, so disabled primary drops to a muted dark fill
    primary: "bg-ink text-surface enabled:hover:opacity-90 dark:disabled:bg-hover-2 dark:disabled:text-ink-3 dark:disabled:shadow-hairline dark:disabled:opacity-70",
    accent: "bg-accent-ink text-surface enabled:hover:brightness-105",
    // dark: at 45% the ring and the light label still read as a button you can press, so a disabled one drops both
    secondary: "bg-surface text-ink shadow-btn enabled:hover:bg-hover dark:disabled:bg-transparent dark:disabled:text-ink-3 dark:disabled:shadow-hairline",
    quiet: "text-ink-2 enabled:hover:bg-hover enabled:hover:text-ink",
    danger: "bg-danger-fill text-white enabled:hover:brightness-105",
  };
  return (
    <button
      {...aria}
      ref={ref}
      type={type}
      title={title}
      disabled={disabled || busy}
      // the spinner is aria-hidden, so without this a busy button just reads as disabled
      aria-busy={busy || undefined}
      aria-expanded={expanded}
      aria-pressed={pressed}
      data-testid={testId}
      onClick={onClick}
      className={cx(
        base,
        "enabled:active:scale-[0.96] disabled:opacity-45",
        tones[tone],
        className,
      )}
    >
      {busy ? <Spinner /> : icon ? <Icon name={icon} size={14} stroke={2.1} /> : null}
      {children}
    </button>
  );
}

export function Spinner({ size = 12 }: { size?: number }) {
  return (
    <span
      aria-hidden
      className={`inline-block shrink-0 rounded-full border-[1.5px] border-line-strong border-t-ink-2 ${BUSY_MOTION}`}
      style={{ width: size, height: size, ...spinStyle(700) }}
    />
  );
}

/** `outline`: a pill lighter than the filled ones, for a label that names something else (a row's source conversation,
 *  a direction) rather than a state of its own; it carries no colour of its own, so what it says gives it one (#24888). */
export type PillTone = "accent" | "green" | "red" | "orange" | "outline";

/** The pill's size, shape and tone, without its display. Exported for the pills that are controls (a row's source
 *  label, a fold's count), which draw it on their own element instead of nesting a span inside a button; everything
 *  else uses `Pill`, so there is one pill in the product and not one per view. */
export function pillClass({ tone, size, wrap }: { tone?: PillTone; size?: "sm"; wrap?: boolean } = {}): string {
  return cx(
    "items-center rounded-full text-submeta font-medium",
    size === "sm" ? "px-1" : "px-1.5",
    wrap ? "min-h-5 max-w-full whitespace-normal break-words py-0.5 leading-tight" : "min-h-5 shrink-0 whitespace-nowrap py-0.5 leading-tight",
    tone === "accent" ? "bg-accent-tint text-accent-ink" : tone === "green" ? "bg-green-tint text-green" : tone === "red" ? "bg-red-tint text-red" : tone === "orange" ? "bg-orange-tint text-orange" : tone === "outline" ? "border border-line" : "bg-inset text-ink-2 shadow-hairline",
  );
}

/** `animated`: crossfade tone changes (#2757). `wrap`: keep long explanatory chips inside a narrow row.
 *  `className`: only the room the row gives it (how much width it may take, whether it is cut). */
export function Pill({ children, tone, animated, wrap, size, className, title, ...rest }: { children: React.ReactNode; tone?: PillTone; animated?: boolean; wrap?: boolean; size?: "sm"; className?: string; title?: string } & { [key: `data-${string}`]: string | undefined }) {
  return (
    <span
      {...rest}
      title={title}
      style={animated ? { transitionTimingFunction: EASE } : undefined}
      className={cx(
        animated && "transition-[background-color,color,box-shadow] duration-300",
        "inline-flex",
        pillClass({ tone, size, wrap }),
        className,
      )}
    >
      {children}
    </span>
  );
}

/** An on / off switch (role=switch): the knob slides over 200 ms with the design system's ease (reduced motion: at once).
 *  Settings' rows, and the chat's and "New agent"'s ultracode switch (#3428). `className`: added to the track (a place
 *  that needs its grayed state drawn more clearly); without it the switch is as before. */
/** The one on/off switch, iOS-style (#3675): a green or grey track and a white knob with a soft shadow and no ring
 *  (`--switch-on`, `--switch-off`, `--shadow-knob`). The `switch` class gives it a pill-shaped ring on keyboard focus only. */
export function Switch({ on, onChange, disabled, label, className, describedBy, title, testId, "data-ui-placement": dataUiPlacement }: { on: boolean; onChange: (on: boolean) => void; disabled?: boolean; label: string; className?: string; describedBy?: string; title?: string; testId?: string; "data-ui-placement"?: string }) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={on}
      aria-label={label}
      aria-describedby={describedBy}
      title={title}
      data-testid={testId}
      disabled={disabled}
      {...(dataUiPlacement ? { "data-ui-placement": dataUiPlacement } : {})}
      onClick={() => onChange(!on)}
      className={cx("switch touch-hit relative inline-flex h-[22px] w-[38px] shrink-0 items-center rounded-full transition-colors duration-100 disabled:opacity-50", on ? "bg-switch-on" : "bg-switch-off", className)}
    >
      <span aria-hidden className="absolute left-[2px] size-[18px] rounded-full bg-white shadow-knob transition-transform duration-100" style={{ transform: on ? "translateX(16px)" : "none", transitionTimingFunction: "var(--ease-out-strong)" }} />
    </button>
  );
}

export function Kbd({ children }: { children: React.ReactNode }) {
  return <kbd className="inline-flex h-4.5 min-w-4.5 items-center justify-center rounded-[5px] bg-surface px-1 font-sans text-submeta leading-none text-ink-3 shadow-hairline">{children}</kbd>;
}

// Height-animating disclosure (grid 0fr → 1fr), the expand grammar every Beautiful UI trace uses.
/** Folds its children up and down: the grid's row runs between 0fr and 1fr in CSS (no heights measured in JS), with
 *  a fade. `lazy`: the children mount when it opens and stay while it closes, so they go down with the height instead of
 *  vanishing, then unmount (a long trace costs nothing while folded). Once closed, the content is inert. A chat list holds
 *  the clicked row still while the height runs (`anchoredScroll`, #1124). `clipClassName` goes on the box that clips the
 *  children: padding there is room for what they draw outside themselves (a ring, a shadow) and stays while closed.
 *  `min-w-0`: the grid's implicit column's `auto` minimum is the item's content-based minimum, so one child that cannot
 *  break (a long URL) would widen the whole grid past its column — the Inbox list then scrolls sideways (#3262).
 *  A sidebar fold is lazy unless it says otherwise: a folded group holds no rows, so the sidebar costs what is open,
 *  not every Agent (with 400 Agents its folded groups kept about 8,800 elements, laid out on every page switch). The
 *  groups in it then miss a "Collapse / Expand all" while it is folded; opened, it has them take the last one
 *  (`FoldMissed`, lib/fold-all.ts, #7440). */
export function Collapse({ open, children, className = "", clipClassName = "", lazy: lazyProp, unclipped = false, sidebarFold = false, onSettled }: { open: boolean; children: React.ReactNode; className?: string; clipClassName?: string; lazy?: boolean; /** Once open and still, the content isn't clipped: sticky headers inside it stick to the scroller, not to this box. */ unclipped?: boolean; /** Sidebar groups fold by clipping fully visible content, with the shared sidebar timing; lazy by default. */ sidebarFold?: boolean; /** Called once a fold transition settles (via transitionend or its fallback timer). */ onSettled?: (open: boolean) => void }) {
  const lazy = lazyProp ?? sidebarFold;
  const [moving, setMoving] = useState(false);
  const mounted = collapseMounted(lazy, open, moving && !open);
  const missed = useFoldRegion(lazy && sidebarFold, !mounted);
  // A lazy one's new content is laid out at 0fr first and the row opens a frame later: a long trace's first layout
  // would otherwise land inside the transition, which then starts most of the way open.
  const [laidOut, setLaidOut] = useState(open || !lazy);
  const [was, setWas] = useState(open);
  if (was !== open) {
    // adjusted while rendering: the first frame of the change already has the content (opening) or keeps it (closing)
    setWas(open);
    setMoving(true);
    if (open && lazy && !moving) setLaidOut(false);
  }
  const settle = () => setMoving(false);
  const onSettledRef = useRef(onSettled);
  onSettledRef.current = onSettled;
  const wasMoving = useRef(false);
  useEffect(() => {
    if (wasMoving.current && !moving) onSettledRef.current?.(open);
    wasMoving.current = moving;
  }, [moving, open]);
  useEffect(() => {
    if (!moving) return;
    const t = setTimeout(settle, 450); // transitionend may not come (hidden tab, interrupted, no change in height)
    return () => clearTimeout(t);
  }, [moving, open]);
  useEffect(() => {
    if (!open || laidOut) return;
    const f = requestAnimationFrame(() => setLaidOut(true));
    return () => cancelAnimationFrame(f);
  }, [open, laidOut]);
  const shown = open && laidOut;
  const clip = unclipped && shown && !moving ? "" : "overflow-clip [contain:layout_paint]";
  return (
    <div
      className={cx("grid", foldMotion(open), sidebarFold && clip, className)}
      style={{
        gridTemplateRows: shown ? "1fr" : "0fr",
        opacity: sidebarFold || shown ? 1 : 0,
        transitionProperty: sidebarFold ? "grid-template-rows" : "grid-template-rows,opacity",
        willChange: moving ? (sidebarFold ? "grid-template-rows" : "opacity") : undefined,
      }}
      onTransitionEnd={(e) => e.target === e.currentTarget && e.propertyName === "grid-template-rows" && settle()}
      // inert once closed, not while it closes: switching a long trace inert is a full style pass (34 ms for 650 steps)
      inert={(!open && !moving) || undefined}
    >
      {/* overflow-clip rather than overflow-hidden: the collapsing track is still masked, but clip does not create a
          scroll container, so a sticky code head inside a fold sticks to the outer scroller instead of this box (#25169). */}
      <div className={`min-h-0 min-w-0 ${sidebarFold ? "" : clip} ${clipClassName}`}>{mounted && (missed ? <FoldMissed.Provider value={missed}>{children}</FoldMissed.Provider> : children)}</div>
    </div>
  );
}

/** A sidebar fold's place for the "Collapse / Expand all" its groups miss while it holds none (lib/fold-all.ts): from
 *  when it dropped them (or from what the place around it missed), until they mount again and have read it. None for a
 *  fold that keeps its children. */
function useFoldRegion(on: boolean, hidden: boolean): FoldRegion | null {
  const around = useContext(FoldMissed);
  const [region] = useState<FoldRegion>(() => ({ since: around.since ?? (hidden ? foldAllSeq() : null) }));
  useEffect(() => {
    if (!on) return;
    if (!hidden) region.since = null;
    else region.since ??= foldAllSeq();
  }, [on, hidden, region]);
  return on ? region : null;
}

// ── popover menu with a gliding highlight ───────────────

export type { MenuItem };

/** How long a row's "Close" confirmation waits for the second choice before it asks no more. */
const CONFIRM_MS = 4000;

const errMessage = (e: unknown) => (e instanceof Error ? e.message : String(e));

/** One open submenu: its rows (loaded when they come from a function), the row that opened it and where that row is. */
interface Sub {
  from: string;
  items: MenuItem[];
  rect: { left: number; right: number; top: number; bottom: number };
  loading?: boolean;
  error?: string;
}

/** A menu next to its anchor (a button, or a row's ⋯), or at the pointer (`point`, a right click). ↑ ↓ move, → opens a
 *  submenu and ← goes back, Enter chooses, Esc closes, Tab closes it and moves on, a row's letter chooses it, ⌫
 *  chooses the close action. A row can ask again before it runs (`confirm`), turn into an input (`rename`), open a
 *  submenu (`children`) or show its work and failure inside the menu (`inline`). A menu without those keys is the
 *  plain one it always was. */
export function Menu({
  items,
  anchor,
  point,
  onClose,
  align = "left",
  side = "bottom",
  width = 208,
  maxHeight,
  header,
  search,
  topSlot,
  embedded,
  headerAsWritten = false,
  focusScoped = false,
  container,
  beforeBackClose,
}: {
  items: MenuItem[];
  anchor: HTMLElement | null;
  /** Opens at this pointer position instead of next to `anchor`. */
  point?: { x: number; y: number };
  onClose: () => void;
  align?: "left" | "right";
  side?: "top" | "bottom";
  width?: number;
  /** Caps the menu's height in px; the list scrolls inside it and placement bounds it further by the room on its side. */
  maxHeight?: number;
  header?: string;
  search?: React.ReactNode;
  /** Optional interactive content shown above menu rows without suppressing menu focus. */
  topSlot?: React.ReactNode;
  /** Accessible name for a flat radio group. Its containing sheet owns placement, dismissal and focus. */
  embedded?: string;
  /** The header is or holds a name (a space's, a tab's, a worktree's): drawn as written. A label header is drawn in
   *  capitals, which would rewrite the name ("weather" as "WEATHER"). */
  headerAsWritten?: boolean;
  /** Only this menu and its trigger own its keyboard actions (terminal toolbar). */
  focusScoped?: boolean;
  /** Where the menu is put instead of the page's body: a full-screen layer above the menus' own (the image editor),
   *  whose look (its `dark`) the menu then takes. */
  container?: Element | null;
  /** A pending overlay's Back entry to release before this menu registers its own (lazy takeover). */
  beforeBackClose?: () => void;
}) {
  const id = useId();
  const [openPath, setSubs] = useState<Sub[]>([]); // one parent key per open submenu
  const [activeKeys, setActiveKeys] = useState<(string | undefined)[]>([]);
  const [confirming, setConfirming] = useState<string | null>(null);
  const [renaming, setRenaming] = useState<string | null>(null);
  const [busy, setBusy] = useState<string | null>(null);
  const [failure, setFailure] = useState<{ depth: number; text: string } | null>(null);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const asking = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const loads = useRef(0);
  const rows = useRef<(HTMLElement | null)[][]>([]);
  const panelEls = useRef<(HTMLDivElement | null)[]>([]);
  // The highlight last moved by a key, not the pointer: a row it lands on past a cut edge is scrolled into view
  const keyed = useRef(false);
  // What had the focus as the menu opened (its button, a row's ⋯), read on the first render, before a row can take it.
  const [opener] = useState(() => {
    const el = document.activeElement as HTMLElement | null;
    return el && el !== document.body ? el : null;
  });
  // On a narrow screen Back closes the menu first, like the drawer and the sheets, instead of leaving the page (#5132).
  // A row that opens a sheet or a panel takes the menu's entry over (back-close reuses an entry closed a tick before).
  useCloseOnBack(!embedded, onClose, useMedia(NARROW_QUERY), 0, beforeBackClose);

  // Array children can change while open (for example, a chat review becomes available).
  // Follow the parent keys through the current inventory. Only a lazy loader owns a snapshot.
  const levels = [items];
  for (const sub of openPath) {
    const children = levels[levels.length - 1].find((item) => item.key === sub.from)?.children;
    if (!children) break;
    levels.push(typeof children === "function" ? sub.items : children);
  }
  const subs = openPath.slice(0, levels.length - 1);
  if (subs.length !== openPath.length) {
    setSubs(subs);
    setActiveKeys(activeKeys.slice(0, levels.length));
  }
  // the key handler is registered once and reads this: what the menu is now
  const actives = levels.map((level, depth) => level.findIndex((item) => item.key === activeKeys[depth]));
  // A field that keeps the typing (a combobox or a text box) owns the focus and names the highlighted row on itself, as
  // its role allows; the menu panel that supports aria-activedescendant is not focused there. Read the row id after every
  // commit so a newly opened submenu is covered, and restore the field's own value when it clears or closes.
  const keepsTyping = keepsTypingFocus(opener ?? anchor);
  useLayoutEffect(() => {
    const owner = opener ?? anchor;
    if (!owner || !keepsTypingFocus(owner)) return;
    const active = rows.current[openPath.length]?.[actives[openPath.length] ?? -1]?.id;
    if (!active) return;
    const previous = owner.getAttribute("aria-activedescendant");
    owner.setAttribute("aria-activedescendant", active);
    return () => {
      if (previous === null) owner.removeAttribute("aria-activedescendant");
      else owner.setAttribute("aria-activedescendant", previous);
    };
  });
  const live = useRef({ levels, actives, subs, confirming, renaming, busy, embedded });
  live.current = { levels, actives, subs, confirming, renaming, busy, embedded };
  const onCloseRef = useRef(onClose);
  onCloseRef.current = onClose;
  const closedDetachedAnchor = useRef<HTMLElement | null>(null);
  const closeForDetachedAnchor = () => {
    if (embedded || point || !anchor || anchor.isConnected) return;
    if (closedDetachedAnchor.current === anchor) return;
    closedDetachedAnchor.current = anchor;
    onCloseRef.current();
  };
  useLayoutEffect(() => {
    if (anchor?.isConnected) closedDetachedAnchor.current = null;
    else closeForDetachedAnchor();
  });

  const setActive = (depth: number, index: number) => {
    const it = live.current.levels[depth]?.[index];
    setActiveKeys((keys) => {
      const next = keys.slice(0, depth);
      next[depth] = it?.key;
      return next;
    });
    // moving to another row takes the question back; the pointer leaving (-1) does not: a finger lifting off sends that
    if (index >= 0 && it?.key !== live.current.confirming) setConfirming(null);
  };
  const closeSubsTo = (depth: number) => {
    if (live.current.subs.length > depth) ++loads.current;
    setSubs((s) => (s.length > depth ? s.slice(0, depth) : s));
    setActiveKeys((a) => (a.length > depth + 1 ? a.slice(0, depth + 1) : a));
  };
  const openSub = (depth: number, index: number, focus: boolean) => {
    const { levels: ls, subs: open } = live.current;
    const it = ls[depth]?.[index];
    const el = rows.current[depth]?.[index];
    if (!it?.children || !el) return;
    if (open[depth]?.from === it.key) {
      if (focus && live.current.actives[depth + 1] < 0) setActive(depth + 1, edge(ls[depth + 1], false));
      return;
    }
    const r = el.getBoundingClientRect();
    const rect = { left: r.left, right: r.right, top: r.top, bottom: r.bottom };
    const token = ++loads.current;
    const put = (sub: Sub) => {
      setSubs((s) => [...s.slice(0, depth), sub]);
      setActiveKeys((a) => [...a.slice(0, depth), it.key, focus ? sub.items.find(enabled)?.key : undefined]);
    };
    setFailure(null);
    if (typeof it.children !== "function") return put({ from: it.key, items: it.children, rect });
    put({ from: it.key, items: [], rect, loading: true });
    const settle = (patch: Partial<Sub>) => {
      if (loads.current !== token) return; // another row's submenu has replaced it since
      setSubs((s) => s.map((x, d) => (d === depth ? { ...x, ...patch, loading: false } : x)));
      if (focus && patch.items) {
        const first = patch.items.find(enabled)?.key;
        setActiveKeys((a) => a[depth] === it.key && a.length > depth + 1 ? [...a.slice(0, depth + 1), first] : a);
      }
    };
    (it.children as () => Promise<MenuItem[]>)().then((list) => settle({ items: list }), (e) => settle({ error: errMessage(e) }));
  };

  // A click on a row focuses that row, and the row is gone once the menu closes: a Dialog the row opens notes it as
  // where the focus goes back, and closing it left the focus on body. From the keyboard the focus never left the
  // menu's button (the highlight is drawn), so give it back there first: to the opener, else the anchor, else the
  // anchor's first control (a sidebar row whose ⋯ shows only under the pointer). Only when the focus is still ours:
  // in this menu, or lost to body.
  const handBack = () => {
    const active = document.activeElement;
    const ours = !active || active === document.body || active.closest("[data-menu]")?.getAttribute("data-menu") === id;
    if (!ours) return;
    for (const el of [opener, anchor, ...(anchor ? focusables(anchor) : [])]) {
      if (!el?.isConnected) continue;
      el.focus({ preventScroll: true });
      if (document.activeElement === el) return;
    }
  };
  const run = async (depth: number, it: MenuItem) => {
    setConfirming(null);
    setFailure(null);
    handBack();
    if (!it.inline) {
      void it.onSelect();
      if (!it.submenu && !it.keepOpen) onClose();
      return;
    }
    setBusy(it.key);
    try {
      await it.onSelect();
      onClose();
    } catch (e) {
      setFailure({ depth, text: errMessage(e) });
      setBusy(null);
    }
  };
  const choose = (depth: number, index: number, focus: boolean) => {
    const { levels: ls, confirming: asked, busy: working } = live.current;
    const it = ls[depth]?.[index];
    if (working) return;
    switch (activation(it, asked)) {
      case "children":
        return openSub(depth, index, focus);
      case "rename":
        setFailure(null);
        return setRenaming(it!.key);
      case "confirm":
        setFailure(null);
        setConfirming(it!.key);
        clearTimeout(asking.current);
        asking.current = setTimeout(() => setConfirming(null), CONFIRM_MS); // the question lapses if nobody answers
        return;
      case "run":
        return void run(depth, it!);
    }
  };
  const commitRename = async (depth: number, it: MenuItem, name: string) => {
    setBusy(it.key);
    setFailure(null);
    try {
      await it.rename!.commit(name);
      handBack(); // the input had it
      onClose();
    } catch (e) {
      setFailure({ depth, text: errMessage(e) });
      setBusy(null);
    }
  };
  const hover = (depth: number, index: number) => {
    clearTimeout(timer.current);
    const { levels: ls, subs: open } = live.current;
    const it = ls[depth]?.[index];
    if (!enabled(it)) return;
    keyed.current = false;
    setActive(depth, index);
    // a submenu opens (and the one beside it closes) a moment after the pointer settles on a row, so a pointer
    // crossing rows on its way to the submenu does not swap it
    if (it.children) timer.current = setTimeout(() => openSub(depth, index, false), 100);
    else if (open.length > depth) timer.current = setTimeout(() => closeSubsTo(depth), 100);
  };
  useEffect(() => () => {
    clearTimeout(timer.current);
    clearTimeout(asking.current);
  }, []);

  useEffect(() => {
    // pointerdown, not mousedown: lifting the finger after a long press that opened the menu sends a compatibility
    // mousedown at the finger, outside the menu, which closed it at once. A tap outside still closes it.
    const down = (e: PointerEvent) => {
      if (live.current.embedded) return;
      // A pointer target may be window/document, not an Element: only an actual Node can go to contains.
      const t = e.target;
      if ((t instanceof Element && t.closest(`[data-menu="${CSS.escape(id)}"]`)) || (t instanceof Node && anchor?.contains(t))) return;
      onClose();
    };
    const key = (e: KeyboardEvent) => {
      const { levels: ls, actives: act, subs: open, renaming: renamed } = live.current;
      if (composing(e) || renamed) return; // an input in the menu takes its own keys
      const t = e.target;
      const el = t instanceof Element ? t : null;
      if (live.current.embedded) {
        // Leave Tab, activation, typing and dismissal to the surrounding form.
        if (!el || el.closest("[data-menu]")?.getAttribute("data-menu") !== id) return;
        const index = rows.current[0]?.indexOf(el as HTMLElement) ?? -1;
        const move = keyIntent(e, ls[0], index, 0);
        if (move.type === "move") {
          e.preventDefault();
          rows.current[0]?.[move.index]?.focus();
        }
        return;
      }
      if (focusScoped && t !== anchor && el?.closest("[data-menu]")?.getAttribute("data-menu") !== id) return;
      const typing = Boolean(el && (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.tagName === "SELECT" || (el as HTMLElement).isContentEditable));
      // a field elsewhere on the page keeps its letters and its Backspace
      if (typing && (e.key.length === 1 || e.key === "Backspace" || e.key === "Delete")) return;
      if (t instanceof HTMLInputElement && t.closest("[data-menu-search]") &&
          (e.key === "Home" || e.key === "End" || (e.key === "Escape" && t.value))) return;
      const inTopSlot = Boolean(el?.closest("[data-menu-top-slot]"));
      if (inTopSlot && (e.key === "Enter" || e.key === " ")) return;
      const depth = open.length;
      const intent = keyIntent(e, ls[depth], act[depth] ?? -1, depth);
      if (intent.type === "none") return;
      if (intent.type === "leave") {
        // the focus is on the menu's button (the highlight is drawn), so the browser's Tab goes on from there; not
        // stopped either, so a Dialog the menu sits in still keeps Tab inside
        handBack();
        return onClose();
      }
      e.preventDefault();
      e.stopPropagation();
      keyed.current = true;
      if (intent.type === "close") {
        handBack(); // a row the pointer chose to confirm may have it
        onClose();
      } else if (intent.type === "back") {
        if (inTopSlot) focusKeepingSelection(panelEls.current[depth] ?? null);
        closeSubsTo(depth - 1);
      } else if (intent.type === "move") {
        if (inTopSlot) focusKeepingSelection(panelEls.current[depth] ?? null);
        setActive(depth, intent.index);
      } else choose(depth, intent.index, true);
    };
    addEventListener("pointerdown", down);
    addEventListener("keydown", key, true);
    return () => {
      removeEventListener("pointerdown", down);
      removeEventListener("keydown", key, true);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- the handlers read `live`; only the menu's anchor and close change them
  }, [anchor, onClose, id, focusScoped]);

  const inSidePanel = Boolean(anchor?.closest?.("[data-side-panel]"));
  const panelProps = (depth: number) => ({
    id,
    depth,
    inSidePanel,
    items: levels[depth],
    active: actives[depth] ?? -1,
    confirming,
    renaming,
    busy,
    failure: failure?.depth === depth ? failure.text : undefined,
    rows: (list: (HTMLElement | null)[]) => {
      rows.current[depth] = list;
    },
    onPanel: (el: HTMLDivElement | null) => {
      panelEls.current[depth] = el;
    },
    onTopSlotFocus: () => setActive(depth, -1),
    keyed,
    onHover: (i: number) => hover(depth, i),
    onEnter: () => clearTimeout(timer.current),
    onLeave: () => live.current.subs.length <= depth && setActive(depth, -1),
    onChoose: (i: number) => choose(depth, i, false),
    onRename: (it: MenuItem, name: string) => void commitRename(depth, it, name),
    onCancelRename: () => {
      // The input had the focus: it goes back to what opened the menu, the menu stays open with its Rename row
      // highlighted, and the next key is the menu's (Enter renames again, the arrows go on from it, Esc closes)
      const index = live.current.levels[depth]?.findIndex((it) => it.key === live.current.renaming) ?? -1;
      handBack();
      setRenaming(null);
      setFailure(null);
      keyed.current = true;
      if (index >= 0) setActive(depth, index);
    },
  });

  const panels = (
    <>
      <MenuPanel {...panelProps(0)} embedded={embedded} takeFocus={!embedded && !search && !keepsTyping && subs.length === 0} place={{ anchor, point, align, side, width, maxHeight }} onAnchorLost={closeForDetachedAnchor} header={header} search={search} topSlot={topSlot} headerAsWritten={headerAsWritten} />
      {subs.map((s, i) => (
        <MenuPanel key={`${s.from}-${i}`} {...panelProps(i + 1)} takeFocus={!keepsTyping && i === subs.length - 1} place={{ rect: s.rect, width }} loading={s.loading} loadError={s.error} />
      ))}
    </>
  );
  return embedded ? panels : createPortal(panels, container ?? document.body);
}

/** The edge a placed menu grows from, next to what opened it, and the 2 px it comes in from (pop-in's `--pop-dy`):
 *  above its opener it comes up from its bottom edge, below it down from its top; a submenu from the side its row is
 *  on; otherwise from the side its opener's edge lines up with. */
export function growFrom(at: { left: number; top: number; width: number }, height: number, opener: { left: number; right: number; top: number }, submenu = false): { origin: string; dy: string } {
  const above = !submenu && at.top + height <= opener.top + 1;
  const right = submenu ? at.left < opener.left : Math.abs(at.left + at.width - opener.right) < Math.abs(at.left - opener.left);
  return { origin: `${above ? "bottom" : "top"} ${right ? "right" : "left"}`, dy: above ? "2px" : "-2px" };
}

/** The height of the fade a cut menu draws at an edge with more rows beyond it (`data-menu-more`, h-6). */
const MENU_FADE = 24;

/** Scrolls `box` (a menu) the least that shows `row` whole, clear of the fade at the edge it was past. */
function reveal(box: HTMLElement, row: HTMLElement) {
  if (box.scrollHeight <= box.clientHeight) return;
  const b = box.getBoundingClientRect();
  const r = row.getBoundingClientRect();
  if (r.top < b.top + MENU_FADE) box.scrollTop = Math.max(0, box.scrollTop - (b.top + MENU_FADE - r.top));
  else if (r.bottom > b.bottom - MENU_FADE) box.scrollTop = Math.min(box.scrollHeight - box.clientHeight, box.scrollTop + r.bottom - (b.bottom - MENU_FADE));
}

type Place =
  | { anchor: HTMLElement | null; point?: { x: number; y: number }; align: "left" | "right"; side: "top" | "bottom"; width: number; maxHeight?: number; rect?: undefined }
  | { rect: { left: number; right: number; top: number; bottom: number }; width: number; maxHeight?: number };

/** The trigger keeps the DOM focus only when it takes the typing: an input, a textarea, an editable, or a field that says
 *  it is a combobox, a textbox or a searchbox. All of those carry an implicit or explicit role (textbox, searchbox,
 *  combobox) that honors aria-activedescendant. Any other trigger (a plain button, a row's ⋯) hands the focus to the menu. */
function keepsTypingFocus(el: HTMLElement | null): boolean {
  if (!el || typeof el.getAttribute !== "function") return false;
  if (el.tagName === "INPUT" || el.tagName === "TEXTAREA" || el.isContentEditable) return true;
  const role = el.getAttribute("role");
  return role === "combobox" || role === "textbox" || role === "searchbox";
}

/** Focuses a menu panel without losing the words selected on the page. WebKit (and jsdom) drop the page's selection
 *  when an element takes the focus, Chromium keeps it; a menu about those words (the selection menu, Copy) needs them
 *  still selected, so a selection the focus dropped is put back. A selection inside a field is the field's own. */
function focusKeepingSelection(panel: HTMLElement | null) {
  if (!panel) return;
  const sel = document.getSelection();
  const kept: Range[] = [];
  for (let i = 0; sel && !sel.isCollapsed && i < sel.rangeCount; i++) kept.push(sel.getRangeAt(i).cloneRange());
  const inField = (r: Range) => {
    const node = r.commonAncestorContainer;
    const el = node instanceof Element ? node : node.parentElement;
    return Boolean(el && ((el as HTMLElement).isContentEditable || el.closest("input, textarea")));
  };
  panel.focus({ preventScroll: true });
  if (!sel || !kept.length || kept.some(inField) || (!sel.isCollapsed && sel.rangeCount)) return;
  sel.removeAllRanges();
  for (const r of kept) sel.addRange(r);
}

function isZeroRect(r: DOMRect): boolean {
  return r.left === 0 && r.right === 0 && r.top === 0 && r.bottom === 0 && r.width === 0 && r.height === 0;
}

/** True when `el` can no longer supply a real viewport rect (detached, hidden, non-finite, or collapsed to origin). */
function hasInvalidAnchor(el: HTMLElement, r: DOMRect, hadValidRect: boolean): boolean {
  if (!el.isConnected) return true;
  if (!Number.isFinite(r.left) || !Number.isFinite(r.right) || !Number.isFinite(r.top) || !Number.isFinite(r.bottom)) return true;
  for (let cur: HTMLElement | null = el; cur; cur = cur.parentElement) {
    if (cur.hidden || cur.style.display === "none") return true;
  }
  if (typeof getComputedStyle === "function" && getComputedStyle(el).display === "none") return true;
  if (!isZeroRect(r)) return false;
  if (hadValidRect) return true;
  // In a real layout engine (unlike jsdom's unmocked 0×0 elements), zero rect + no client rects means not rendered.
  if (typeof document !== "undefined" && document.body?.getClientRects().length > 0 && el.getClientRects().length === 0) return true;
  return false;
}

/** One level of a menu: the rows, the highlight gliding under them, a rename input or a failure where they call for it. */
function MenuPanel({
  id, depth, inSidePanel, items, active, confirming, renaming, busy, failure, rows: report, onPanel, onTopSlotFocus, keyed, place, onAnchorLost, header, search, topSlot, embedded, headerAsWritten, loading, loadError,
  onHover, onEnter, onLeave, onChoose, onRename, onCancelRename, takeFocus,
}: {
  id: string;
  depth: number;
  inSidePanel?: boolean;
  items: MenuItem[];
  active: number;
  confirming: string | null;
  renaming: string | null;
  busy: string | null;
  failure?: string;
  rows: (list: (HTMLElement | null)[]) => void;
  onPanel?: (el: HTMLDivElement | null) => void;
  onTopSlotFocus?: () => void;
  /** The highlight last moved by a key (Menu's): then a row past a cut edge scrolls into view. */
  keyed: { readonly current: boolean };
  place: Place;
  onAnchorLost?: () => void;
  header?: string;
  search?: React.ReactNode;
  topSlot?: React.ReactNode;
  embedded?: string;
  headerAsWritten?: boolean;
  loading?: boolean;
  loadError?: string;
  onHover: (i: number) => void;
  onEnter: () => void;
  onLeave: () => void;
  onChoose: (i: number) => void;
  onRename: (it: MenuItem, name: string) => void;
  onCancelRename: () => void;
  /** A plain trigger cannot carry aria-activedescendant: the deepest open panel takes the focus and names its row. */
  takeFocus?: boolean;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const topSlotRef = useRef<HTMLDivElement>(null);
  const els = useRef<(HTMLElement | null)[]>([]);
  const [box, setBox] = useState<{ top: number; height: number } | null>(null);
  const [pos, setPos] = useState<React.CSSProperties>({ visibility: "hidden" });
  // Rows past what shows (a window too short for the whole menu): a fade at that edge says there is more to scroll to,
  // where a cut falling between two rows looked like the menu's end
  const [more, setMore] = useState({ up: false, down: false });
  const narrow = useMedia(NARROW_QUERY);
  report(els.current);
  // The focus enters only once placement has made the panel visible: Chromium ignores focus on visibility:hidden.
  // It moves to a submenu as that opens and back to its parent as that closes; a re-render keeps the focus where a
  // pointer or a key put it. No delayed focus can land after the menu has closed.
  useLayoutEffect(() => {
    if (takeFocus && pos.visibility !== "hidden") focusKeepingSelection(ref.current);
  }, [takeFocus, pos.visibility]);
  // only lines to read (#4054): a popover that explains something, not a menu to choose from
  const reading = !search && !topSlot && items.length > 0 && items.every((it) => it.note);
  const root = place.rect === undefined;
  const liveAnchor = !place.rect && !place.point ? place.anchor : null;
  const anchorRef = useRef<HTMLElement | null>(liveAnchor);
  const hadValidAnchorRect = useRef(false);
  const anchorValidRef = useRef(true);
  if (anchorRef.current !== liveAnchor) {
    anchorRef.current = liveAnchor;
    hadValidAnchorRect.current = false;
    anchorValidRef.current = true;
  }
  const onAnchorLostRef = useRef(onAnchorLost);
  onAnchorLostRef.current = onAnchorLost;
  // It grows from the edge next to what opened it, on the side it ended up (#23823): a menu with no room below its
  // button opens above it and comes up from its bottom edge, one with no room on the right grows from its right edge
  // (set with its place, before it is first painted)
  const [from, setFrom] = useState({ origin: "top left", dy: "-2px" });
  // Closed, it goes back toward what opened it (#23823): its callers drop it at once, so a copy plays the exit
  useLayoutEffect(() => {
    const panel = ref.current;
    return () => {
      const anchor = anchorRef.current;
      if (panel && !embedded && anchorValidRef.current && (!anchor || anchor.isConnected)) leaveAsCopy(panel);
    };
  }, [embedded]);

  const measureMore = () => {
    const el = ref.current;
    if (!el) return;
    const up = el.scrollTop > 0;
    const down = el.scrollTop + el.clientHeight < el.scrollHeight - 1;
    setMore((m) => (m.up === up && m.down === down ? m : { up, down }));
  };

  useLayoutEffect(() => {
    if (embedded) return;
    const reposition = () => {
      if (!ref.current) return;
      // On a phone it keeps to what the keyboard leaves visible (the frame --kb-top / --kb-h follow).
      const view = narrow ? keyboardFrame(innerHeight, window.visualViewport) : undefined;
      // Measure the natural height: the inline maxHeight left by the previous placement (a keyboard that has since
      // closed) would otherwise be read back as the menu's height, and the menu placed for a height it no longer has;
      // the class's cap (the window's height) too, or a menu taller than the window would seem to fit in it.
      // The scroll offset is put back too: the uncapped layout may clamp it.
      const el = ref.current;
      const { scrollTop } = el;
      const capped = el.style.maxHeight;
      el.style.maxHeight = "none";
      // ...at the width it will have: rows whose text wraps (`detail`, `wrap`) are taller in a narrower panel, and the
      // first placement has no width yet, so a menu above its anchor came out too short and covered it (#5584)
      el.style.width = `${Math.min(place.width, innerWidth - 16)}px`;
      const h = el.offsetHeight;
      el.style.maxHeight = capped;
      el.scrollTop = scrollTop;
      let at: MenuPlace;
      let opener: { left: number; right: number; top: number };
      if (place.rect) {
        opener = place.rect;
        at = placeSubmenu(place.rect, h, { width: place.width, screenW: innerWidth, screenH: innerHeight, view });
      } else if (place.point) {
        const { x, y } = place.point;
        opener = { left: x, right: x, top: y };
        const right = x + Math.min(place.width, innerWidth - 16) + 8 > innerWidth; // no room on the right: it opens leftwards
        at = placeMenu({ left: x, right: x, top: y, bottom: y }, h, { width: place.width, align: right ? "right" : "left", side: "bottom", screenW: innerWidth, screenH: innerHeight, view, gap: 0, beside: !narrow, maxHeight: place.maxHeight });
      } else if (place.anchor) {
        const r = place.anchor.getBoundingClientRect();
        if (hasInvalidAnchor(place.anchor, r, hadValidAnchorRect.current)) {
          anchorValidRef.current = false;
          if (!place.anchor.isConnected) onAnchorLostRef.current?.();
          return;
        }
        if (!isZeroRect(r)) hadValidAnchorRect.current = true;
        anchorValidRef.current = true;
        opener = r;
        at = placeMenu(r, h, { width: place.width, align: place.align, side: place.side, screenW: innerWidth, screenH: innerHeight, view, beside: !narrow, maxHeight: place.maxHeight });
      } else return;
      const grow = growFrom(at, Math.min(h, at.maxHeight ?? h), opener, Boolean(place.rect));
      setFrom((was) => (was.origin === grow.origin && was.dy === grow.dy ? was : grow));
      const { maxHeight, ...rest } = at;
      // as tall as the window (or what the keyboard leaves) allows, 8px inside it, as placeMenu keeps it (the class's cap)
      setPos(maxHeight === undefined ? rest : { ...rest, maxHeight: `${maxHeight}px` });
    };
    reposition();
    const onTopSlotResize = () => {
      reposition();
      measureMore();
    };
    let topSlotObserver: ResizeObserver | undefined;
    if (topSlot && topSlotRef.current && typeof ResizeObserver === "function") {
      topSlotObserver = new ResizeObserver(onTopSlotResize);
      topSlotObserver.observe(topSlotRef.current);
    }
    // An open menu keeps to where it belongs when the window or the visual viewport (a phone keyboard) resizes.
    const vv = window.visualViewport;
    window.addEventListener("resize", reposition);
    vv?.addEventListener("resize", reposition);
    return () => {
      topSlotObserver?.disconnect();
      window.removeEventListener("resize", reposition);
      vv?.removeEventListener("resize", reposition);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- placed again when what decides its place or height changes
  }, [embedded, place.rect, root ? place.anchor : null, root ? place.point?.x : 0, root ? place.point?.y : 0, place.width, place.maxHeight, items.length, narrow, loading, loadError, Boolean(topSlot)]);

  useLayoutEffect(() => {
    const el = els.current[active];
    const panel = ref.current;
    if (panel) {
      if (el?.id) panel.setAttribute("aria-activedescendant", el.id);
      else panel.removeAttribute("aria-activedescendant");
    }
    setBox(el ? { top: el.offsetTop, height: el.offsetHeight } : null);
    // the keys moved the highlight to a row the cut hides (or the fade covers): the menu scrolls it into view. Not
    // for the pointer, whose row is in view already, so the menu never scrolls under it
    if (el && ref.current && keyed.current) reveal(ref.current, el);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `keyed` is a ref
  }, [active, renaming]);

  // eslint-disable-next-line react-hooks/exhaustive-deps -- measured again once placed, and when its rows change height
  useLayoutEffect(measureMore, [pos, items.length, renaming, failure, loading, loadError]);

  return (
    <div
      ref={(el) => {
        ref.current = el;
        onPanel?.(el);
      }}
      role={embedded ? "radiogroup" : reading ? "dialog" : "menu"}
      tabIndex={-1}
      aria-label={embedded ?? (reading ? (header ?? items[0].label) : undefined)}
      data-menu={id}
      data-side-panel={inSidePanel ? "" : undefined}
      className={embedded ? "relative" : "fixed z-50 max-h-[calc(100dvh-(--spacing(4)))] overflow-y-auto rounded-card bg-surface p-1 shadow-overlay outline-none"}
      style={embedded ? undefined : { ...pos, animation: "pop-in 110ms var(--ease-out-strong) both", transformOrigin: from.origin, ["--pop-dy" as string]: from.dy }}
      onMouseEnter={onEnter}
      onMouseLeave={onLeave}
      onScroll={measureMore}
    >
      {more.up && <div aria-hidden data-menu-more="up" className="pointer-events-none sticky top-0 z-20 -mb-6 h-6 bg-linear-to-b from-surface to-transparent" />}
      {search && <div data-menu-search className="sticky top-0 z-20 bg-surface p-1">{search}</div>}
      {topSlot && <div ref={topSlotRef} data-menu-top-slot className="p-1" onFocusCapture={onTopSlotFocus}>{topSlot}</div>}
      {header && <div className={cx("px-2 pt-1.5 pb-1 text-submeta font-medium tracking-[0.06em] text-ink-3", !headerAsWritten && "uppercase")}>{header}</div>}
      <div className="relative">
        {/* the highlight and the rows: the menu's 14 px corner less its 4 px padding (10 px), so a lit end row's
            corners run parallel to the menu's */}
        <span
          aria-hidden
          className="pointer-events-none absolute inset-x-0 rounded-[10px] bg-hover"
          style={{ top: box?.top ?? 0, height: box?.height ?? 0, opacity: box ? 1 : 0, transition: `top 110ms ${EASE}, height 110ms ${EASE}, opacity 80ms ease` }}
        />
        {loading && (
          <div className="relative z-10 flex h-8 items-center gap-2 px-2 text-meta text-ink-3 pointer-coarse:min-h-11">
            <Spinner size={12} />
            {t("ui-atoms.menu_loading")}
          </div>
        )}
        {loadError && <div role="alert" className="relative z-10 px-2 py-1.5 text-label break-words whitespace-pre-wrap text-red">{loadError}</div>}
        {!loading && !loadError && depth > 0 && items.length === 0 && <div className="relative z-10 flex h-8 items-center px-2 text-meta text-ink-3 pointer-coarse:min-h-11">{t("ui-atoms.menu_empty")}</div>}
        {items.map((it, i) => {
          const heading = it.section ?? (it.heading ? it : undefined);
          return [
            it.divider && i > 0 && <div key={`${it.key}-sep`} role="separator" className="mx-1 my-1 h-px bg-line" />,
            heading && (
              <div
                key={`${it.key}-heading`}
                ref={it.heading ? (el) => { els.current[i] = el; } : undefined}
                role="presentation"
                className={cx("relative z-10 px-2 pt-1.5 pb-1 text-submeta font-medium text-ink-3", heading.lead ? "flex items-center gap-1.5" : "tracking-[0.06em] uppercase")}
              >
                {heading.lead}{heading.label}
              </div>
            ),
            it.heading ? null : it.note ? (
              <NoteRow
                key={it.key}
                item={it}
                refCb={(el) => {
                  els.current[i] = el;
                }}
              />
            ) : renaming === it.key && it.rename ? (
              <RenameRow
                key={it.key}
                item={it}
                busy={busy === it.key}
                onCommit={(name) => onRename(it, name)}
                onCancel={onCancelRename}
                refCb={(el) => {
                  els.current[i] = el;
                }}
              />
            ) : (
              <MenuRow
                embedded={Boolean(embedded)}
                key={it.key}
                item={it}
                asking={confirming === it.key}
                working={busy === it.key}
                refCb={(el) => {
                  els.current[i] = el;
                }}
                onHover={() => !it.disabled && onHover(i)}
                onChoose={() => onChoose(i)}
              />
            ),
          ];
        })}
      </div>
      {failure && (
        <div role="alert" className="mx-1 mt-1 max-h-28 overflow-y-auto border-t border-line px-1 pt-1.5 pb-1 text-submeta break-words whitespace-pre-wrap text-red">
          {failure}
        </div>
      )}
      {more.down && <div aria-hidden data-menu-more="down" className="pointer-events-none sticky bottom-0 z-20 -mt-6 h-6 bg-linear-to-t from-surface to-transparent" />}
    </div>
  );
}

function MenuRow({ item: it, embedded, asking, working, refCb, onHover, onChoose }: { embedded: boolean; item: MenuItem; asking: boolean; working: boolean; refCb: (el: HTMLElement | null) => void; onHover: () => void; onChoose: () => void }) {
  const rowId = useId();
  const accel = accelLabel(it);
  const detailId = `${rowId}-detail`;
  const label = rowLabel(it, asking ? it.key : null);
  const detail = asking && it.confirmDetail ? it.confirmDetail : it.detail;
  // A confirm-gated row is red only once it is actually asking; `danger` stays red at rest (#27077).
  const dangerNow = it.danger || (asking && Boolean(it.confirmDanger));
  const accentNow = Boolean(it.accent) && !dangerNow;
  const tag = it.tag && <span className="ml-1.5 inline-block rounded-[5px] bg-ai-tint px-1.5 align-[1px] text-submeta leading-[1.5] font-medium whitespace-nowrap text-ai">{it.tag}</span>;
  return (
    <button
      id={rowId}
      ref={refCb}
      role={embedded ? (it.radio ? "radio" : undefined) : it.radio ? "menuitemradio" : it.checkbox ? "menuitemcheckbox" : "menuitem"}
      type="button"
      title={it.state ? `${it.label} · ${STATE_LABEL[it.state]}` : it.tip}
      disabled={it.disabled}
      aria-haspopup={it.children ? "menu" : undefined}
      aria-keyshortcuts={it.accel}
      aria-checked={it.radio || it.checkbox ? Boolean(it.checked) : undefined}
      aria-current={it.current ? "page" : undefined}
      aria-expanded={it.expanded}
      aria-describedby={detail ? detailId : undefined}
      onMouseEnter={onHover}
      onClick={onChoose}
      className={cx(
        // one size for every row, embedded or not (13 px): a second size class here would collide with it
        "relative z-10 flex w-full items-center gap-2 rounded-[10px] px-2 pointer-coarse:min-h-11 text-left text-meta",
        // a greyed row's explanation is often why it is greyed: only what surrounds it fades
        detail ? "menu-why" : "disabled:opacity-40",
        embedded ? "min-h-11 py-1.5" : it.wrap || detail ? "min-h-8 py-1.5" : "h-8",
        embedded && it.submenu && "sticky bottom-0 bg-surface",
        dangerNow ? "text-red" : accentNow ? "text-mode-acts" : it.dim ? "text-ink-2" : "text-ink",
        asking && "bg-red-tint font-medium",
        it.current && !asking && "bg-hover-2 font-medium",
      )}
    >
      {it.state && <StatusMark state={it.state} />}
      {it.lead}
      {it.icon && <Icon name={it.icon} size={14} className={dangerNow || accentNow ? "" : "text-ink-3"} />}
      {detail ? (
        // label over its explanation, both wrapping: the explanation never pushes the label (or the check) off the row
        <span className="min-w-0 flex-1">
          <span lang={it.lang} className={cx("block break-words", it.systemFont && "font-system")}>{label}{tag}</span>
          <span id={detailId} className="mt-0.5 block text-submeta leading-snug break-words whitespace-pre-line text-ink-3">{detail}</span>
        </span>
      ) : (
        <span lang={it.lang} className={cx("min-w-0 flex-1", it.wrap ? "break-all" : "truncate", it.mono && "font-mono", it.systemFont && "font-system")}>{label}{tag}</span>
      )}
      {it.state && <StatePill state={it.state} />}
      {!working && !!it.badge && <span data-menu-badge aria-hidden={it.badgeLabel ? true : undefined} className={cx("flex h-4.5 min-w-4.5 shrink-0 items-center justify-center rounded-full bg-field px-1 text-submeta font-semibold whitespace-nowrap tabular-nums", it.badgeTone === "neutral" ? "text-ink-2" : "text-status-needs-ink")}>{it.badge > 99 ? "99+" : it.badge}</span>}
      {!working && !!it.badge && it.badgeLabel && <span className="sr-only">{it.badgeLabel}</span>}
      {working ? <Spinner size={12} /> : it.hint && <span className="shrink-0 text-submeta text-ink-3">{it.hint}</span>}
      {it.checked !== undefined && <Icon name="check" size={13} stroke={2.5} className={cx("shrink-0", it.checked ? "text-ink" : "invisible")} />}
      {accel && !working && <span aria-hidden className={cx("w-3.5 shrink-0 text-center text-submeta", dangerNow ? "" : "text-ink-3")}>{accel}</span>}
      {(it.submenu || it.children) && <Icon name="chevron" size={12} className="-rotate-90 text-ink-3" />}
    </button>
  );
}

/** A line to read (#4054): the label wraps at word breaks, the hint (a number, a unit) stays whole at its end. */
function NoteRow({ item: it, refCb }: { item: MenuItem; refCb: (el: HTMLElement | null) => void }) {
  return (
    <div ref={refCb} data-menu-note className="relative z-10 flex items-baseline gap-2 px-2 py-1.5 text-meta leading-relaxed text-ink">
      <span className="min-w-0 flex-1 break-words">{it.label}</span>
      {it.hint && <span className="shrink-0 text-submeta whitespace-nowrap text-ink-3 tabular-nums">{it.hint}</span>}
    </div>
  );
}

/** A row that is an input: Enter commits a changed, non-empty name, Esc (or Enter on the same name) puts the row back. */
function RenameRow({ item, busy, onCommit, onCancel, refCb }: { item: MenuItem; busy: boolean; onCommit: (name: string) => void; onCancel: () => void; refCb: (el: HTMLElement | null) => void }) {
  const rename = item.rename!;
  const [text, setText] = useState(rename.value);
  const hintId = useId();
  // what is wrong with it as typed (rename.validate), said under the input; Enter waits for a good one
  const problem = text.trim() ? (rename.validate?.(text) ?? "") : "";
  const below = problem || (rename.validate ? rename.hint : "");
  const input = (
    <input
      autoFocus
      value={text}
      disabled={busy}
      aria-label={item.label.replace(/…$/, "")}
      aria-invalid={problem ? true : undefined}
      aria-describedby={below ? hintId : undefined}
      placeholder={rename.placeholder}
      spellCheck={rename.validate ? false : undefined}
      autoComplete={rename.validate ? "off" : undefined}
      onChange={(e) => setText(e.target.value)}
      onFocus={(e) => e.currentTarget.select()}
      onKeyDown={(e) => {
        if (composing(e.nativeEvent)) return;
        if (e.key === "Enter") {
          e.preventDefault();
          e.stopPropagation();
          if (problem) return;
          const name = renameCommit(rename.value, text);
          if (name === null) onCancel();
          else onCommit(name);
        } else if (e.key === "Escape") {
          e.preventDefault();
          e.stopPropagation();
          onCancel();
        } else e.stopPropagation();
      }}
      className={cx(
        "h-7 min-w-0 flex-1 rounded-[6px] bg-inset px-2 text-meta text-ink outline-none placeholder:text-ink-3 pointer-coarse:h-9",
        rename.validate && "font-mono placeholder:font-sans",
        // one ring or the other: both set the same shadow, and the hairline would win
        problem ? "shadow-[0_0_0_1px_var(--red)]" : "shadow-hairline",
      )}
    />
  );
  if (!rename.validate)
    return (
      <div ref={refCb} className="relative z-10 flex h-8 items-center gap-2 px-1 pointer-coarse:min-h-11">
        {input}
        {busy && <Spinner size={12} />}
      </div>
    );
  return (
    <div ref={refCb} className="relative z-10 flex flex-col gap-1 px-1 py-0.5">
      <div className="flex h-8 items-center gap-2 pointer-coarse:min-h-11">
        {input}
        {busy && <Spinner size={12} />}
      </div>
      {below && (
        <p id={hintId} role={problem ? "alert" : undefined} className={cx("px-0.5 pb-0.5 text-submeta leading-snug break-words", problem ? "text-red" : "text-ink-3")}>
          {below}
        </p>
      )}
    </div>
  );
}

export function useMenu() {
  const [anchor, setAnchor] = useState<HTMLElement | null>(null);
  return {
    anchor,
    open: (e: React.MouseEvent<HTMLElement>) => {
      const target = e.currentTarget;
      setAnchor((a) => (a ? null : target));
    },
    close: () => setAnchor(null),
    /** Opens it at an element of the caller's choosing (another menu's anchor, once that menu has closed). */
    openAt: (el: HTMLElement | null) => setAnchor(el),
  };
}

// ── overlay exits ───────────────────────────────────────

/** How long an overlay takes to leave: a little quicker than the enter it undoes (the card's slide-up 220 ms, the
 *  sheet's 300 ms, a toast's 220 ms). `glide`: a toast moving to its new place in the stack, as long as its slide-up. */
export const EXIT_MS = { card: 160, sheet: 220, toast: 160, glide: 220 } as const;
/** Cards and toasts fade as they drop. */
function fadeDown(distance: number): Keyframe[] {
  return [{ opacity: 1, transform: "none" }, { opacity: 0, transform: `translateY(${distance}px)` }];
}

export const CARD_OUT = fadeDown(12);
const SHEET_OUT: Keyframe[] = [{ transform: "none" }, { transform: "translateY(100%)" }];
const TOAST_OUT = fadeDown(6);

/** Whether an exit plays: the browser has the Web Animations API (jsdom has none) and reduced motion is not asked
 *  for. Otherwise an overlay goes at once, as it always did. */
export function exitsPlay(): boolean {
  return typeof Element !== "undefined" && typeof Element.prototype.animate === "function" && !prefersReducedMotion();
}

/** Calls `done` once the animations finish, or `ms` and a margin later if they never do (a hidden tab, an element
 *  that was not there); returns the cancel, which stops them without calling `done`. */
function afterAll(anims: (Animation | undefined)[], ms: number, done: () => void): () => void {
  let over = false;
  const end = () => {
    if (over) return;
    over = true;
    clearTimeout(timer);
    done();
  };
  const timer = setTimeout(end, ms + 120);
  const live = anims.filter((a): a is Animation => !!a);
  Promise.all(live.map((a) => a.finished)).then(end, () => {}); // a cancelled one rejects: the cancel ran already
  return () => {
    over = true;
    clearTimeout(timer);
    live.forEach((a) => a.cancel());
  };
}

/** Keeps an overlay on screen while it leaves: after `open` turns false it stays mounted (`leaving`) while `play`'s
 *  animations run, then goes. Opened again on the way out, it stops them and is simply open. */
export function useExit(open: boolean, ms: number, play: () => (Animation | undefined)[]) {
  const [leaving, setLeaving] = useState(false);
  const [was, setWas] = useState(open);
  if (was !== open) {
    // adjusted while rendering, like Collapse: the frame that closes it already has it leaving, not gone
    setWas(open);
    setLeaving(!open && exitsPlay());
  }
  useLayoutEffect(() => {
    if (!leaving) return;
    return afterAll(play(), ms, () => setLeaving(false));
  }, [leaving]);
  return { mounted: open || leaving, leaving };
}

/** A menu panel's exit (#23823): its entrance played back, toward the edge it grew from (pop-in's `--pop-dy`), as the
 *  all-chats panel leaves (views/shell/navigation/AllChatsPopover.tsx). */
export const MENU_OUT_MS = 140;

/** Plays a closed menu panel's exit on a copy of it. Menus are dropped by their callers the moment they close (about
 *  130 places), so the panel itself cannot stay while it leaves. The copy is taken while the panel is still on the page
 *  (its layout effect's cleanup) and put in its place only once React has removed the panel, a microtask later, before
 *  the next paint: a panel still on the page (React's development double run of effects) leaves no copy, and neither
 *  does one whose layer went with it. The copy is inert, hidden from assistive tech and takes no pointer; it keeps no
 *  ids, roles or menu markers (`data-menu…`), so nothing that looks for a menu finds it; it keeps the panel's scroll and
 *  is removed when its animation ends. Where exits do not play (`exitsPlay`) the panel goes at once, as before. */
function leaveAsCopy(panel: HTMLElement) {
  if (!exitsPlay() || !panel.isConnected || panel.style.visibility === "hidden") return;
  const parent = panel.parentNode;
  const next = panel.nextSibling;
  const scroll = panel.scrollTop;
  const dy = panel.style.getPropertyValue("--pop-dy") || "-2px";
  const copy = panel.cloneNode(true) as HTMLElement;
  for (const el of [copy, ...copy.querySelectorAll<HTMLElement>("*")]) {
    for (const { name } of [...el.attributes]) if (name === "id" || name === "role" || name.startsWith("data-menu")) el.removeAttribute(name);
  }
  copy.setAttribute("data-menu-leaving", "");
  copy.setAttribute("aria-hidden", "true");
  copy.inert = true;
  copy.style.pointerEvents = "none";
  copy.style.animation = "none";
  queueMicrotask(() => {
    if (panel.isConnected || !parent?.isConnected || !exitsPlay()) return;
    parent.insertBefore(copy, next?.parentNode === parent ? next : null);
    copy.scrollTop = scroll;
    const out = copy.animate([{ opacity: 1, transform: "none" }, { opacity: 0, transform: `translateY(${dy}) scale(0.96)` }],
      { duration: MENU_OUT_MS, easing: "cubic-bezier(0.4, 0, 1, 1)", fill: "forwards" });
    afterAll([out], MENU_OUT_MS, () => copy.remove());
  });
}

// ── modal dialog ────────────────────────────────────────

const REVEAL_MARGIN = 8;

/** Scrolls `scroller` so the field focused in it is in sight: its top when it is taller than the room. */
function revealFocused(scroller: HTMLElement | null) {
  const field = document.activeElement;
  if (!scroller || !(field instanceof HTMLElement) || !field.matches("input, textarea, [contenteditable]") || !scroller.contains(field)) return;
  const box = scroller.getBoundingClientRect();
  const r = field.getBoundingClientRect();
  if (r.top < box.top + REVEAL_MARGIN || r.height > box.height - 2 * REVEAL_MARGIN) scroller.scrollTop += r.top - box.top - REVEAL_MARGIN;
  else if (r.bottom > box.bottom - REVEAL_MARGIN) scroller.scrollTop += r.bottom - box.bottom + REVEAL_MARGIN;
}

/** A sheet's body, once the keyboard has made the sheet shorter (--kb-h), scrolls its focused field back into sight.
 *  By hand, inside the sheet: a document-level scrollIntoView could pan iOS's visual viewport away from --kb-top.
 *  A frame later, so the keyboard's variables are written and the sheet laid out at its new height. */
function useSheetReveal(body: React.RefObject<HTMLDivElement | null>, on: boolean) {
  useEffect(() => {
    if (!on) return;
    const vv = window.visualViewport;
    let frame = 0;
    const later = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => revealFocused(body.current));
    };
    // the visual viewport on iOS; the window on Android, where the keyboard resizes the page itself
    vv?.addEventListener("resize", later);
    window.addEventListener("resize", later);
    return () => {
      cancelAnimationFrame(frame);
      vv?.removeEventListener("resize", later);
      window.removeEventListener("resize", later);
    };
  }, [body, on]);
}

/** A modal. Wide: a card in the middle of the page. Phone width (max-sm): a sheet up from the bottom of what the
 *  keyboard leaves visible (--kb-top / --kb-h), at most 90% of it, its body scrolling between the title and the footer,
 *  and Back closes it. Either way the focus moves in, Tab stays in, and goes back where it was when it closes
 *  (unless the close moved it elsewhere). */
export function Dialog({
  open,
  onClose,
  title,
  children,
  width = 440,
  footer,
  labelledBy,
  describedBy,
  closeOnBack = false,
}: {
  open: boolean;
  onClose: () => void;
  title?: React.ReactNode;
  children: React.ReactNode;
  width?: number;
  footer?: React.ReactNode;
  /** With no `title`: the id of the heading the body draws itself (a confirmation laid out as one block). */
  labelledBy?: string;
  /** The id of the text that says what the dialog asks. */
  describedBy?: string;
  /** A drill-down is a history entry even on wider screens. */
  closeOnBack?: boolean;
}) {
  const panel = useRef<HTMLDivElement>(null);
  const titleId = useId();
  const sheet = useMedia(SHEET_QUERY);
  useCloseOnBack(open, onClose, sheet || closeOnBack);
  useEscapeClose(open, onClose);
  // The dialog itself takes the focus, so a phone's keyboard does not come up for its first field (one with autoFocus
  // took it already). On close it goes back to the opener, unless the close moved it outside on purpose.
  useModalFocus(panel, open);
  const body = useRef<HTMLDivElement>(null);
  useSheetReveal(body, open && sheet);
  const backdrop = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    if (!open) return;
    if (body.current) body.current.scrollTop = 0;
    if (backdrop.current) backdrop.current.scrollTop = 0;
  }, [open]);
  // what it showed when last open: a caller may clear what the body reads once it is closed, while it still leaves
  const kept = useRef({ title, children, footer });
  if (open) kept.current = { title, children, footer };
  const exit = useExit(open, EXIT_MS.card, () => [
    backdrop.current?.animate([{ opacity: 1 }, { opacity: 0 }], { duration: EXIT_MS.card, easing: "ease-out", fill: "forwards" }),
    panel.current?.animate(sheet ? SHEET_OUT : CARD_OUT, { duration: sheet ? EXIT_MS.sheet : EXIT_MS.card, easing: EASE, fill: "forwards" }),
  ]);
  if (!exit.mounted) return null;
  const shown = open ? { title, children, footer } : kept.current;
  return createPortal(
    <div
      ref={backdrop}
      data-closing={exit.leaving || undefined}
      inert={exit.leaving || undefined}
      className="fixed inset-0 z-40 flex items-start justify-center overflow-y-auto bg-black/25 px-4 pt-[max(12vh,calc(var(--mac-titlebar-inset)+(--spacing(2))))] pb-8 backdrop-blur-[2px] dark:bg-black/45 max-sm:top-(--kb-top) max-sm:bottom-auto max-sm:h-(--kb-h) max-sm:items-end max-sm:overflow-hidden max-sm:p-0"
      style={{ animation: "fade-in 90ms ease-out both" }}
      onMouseDown={(e) => {
        if (e.target !== e.currentTarget) return;
        // The default mousedown focus change would blur the opener just after closing restores focus.
        e.preventDefault();
        onClose();
      }}
    >
      {/* A column either way, so a tall body scrolls between the title and the footer: the card stops short of the
          backdrop's bottom padding (12vh above it, pb-8 below), the sheet at 90% of what the keyboard leaves. */}
      <div
        ref={panel}
        role="dialog"
        aria-modal={open || undefined}
        aria-labelledby={shown.title ? titleId : labelledBy}
        aria-describedby={describedBy}
        tabIndex={-1}
        className="flex max-h-[calc(88vh-(--spacing(8)))] w-full max-w-(--dialog-w) animate-[slide-up_130ms_var(--ease-out-strong)_both] flex-col overflow-hidden rounded-[14px] bg-surface shadow-overlay outline-none max-sm:max-h-[calc(var(--kb-h)*0.9)] max-sm:max-w-none max-sm:animate-none max-sm:rounded-b-none max-sm:transition-transform max-sm:duration-150 max-sm:ease-(--ease-out-strong) max-sm:starting:translate-y-full"
        style={{ "--dialog-w": `${width}px` } as React.CSSProperties}
      >
        {shown.title && (
          <div className="flex shrink-0 items-center justify-between gap-3 px-4 pt-3.5 pb-1">
            <h2 id={titleId} className="text-body font-semibold text-ink">{shown.title}</h2>
            <IconButton icon="x" label={t("ui-atoms.close")} onClick={onClose} size={26} iconSize={14} />
          </div>
        )}
        {/* text-meta: what the body does not size itself reads a step under the 14 px title, not at the page's 16 px */}
        <div ref={body} data-dialog-body className={cx("min-h-0 flex-1 overflow-y-auto overscroll-contain text-meta [overflow-anchor:none] pt-2 pb-4 px-4", !shown.footer && "max-sm:pb-[calc(16px+env(safe-area-inset-bottom))]")}>{shown.children}</div>
        {/* data-dialog-footer: what a toast on a phone keeps clear of (Toasts) */}
        {shown.footer && <div data-dialog-footer className="flex shrink-0 items-center justify-end gap-2 border-t border-line bg-inset px-4 py-2.5 max-sm:pb-[calc(10px+env(safe-area-inset-bottom))]">{shown.footer}</div>}
      </div>
    </div>,
    document.body,
  );
}

// ── toasts ──────────────────────────────────────────────

/** A button on a toast ("Undo"): it runs, and the toast goes. */
/** `sticky`: stays until it is closed or its button is used (a new version waiting, lib/new-version.ts). */
/** `second`: one more button before it (e.g. View beside Undo, #25811), the same look. */
export type ToastAction = { label: string; run: () => void; sticky?: boolean; durationMs?: number; second?: { label: string; run: () => void }; /** Called once when this toast is closed, evicted or removed. */ onClose?: () => void };
/** `leaving`: timed out or closed, playing its exit before it is gone (the stack removes it when that ends). */
type Toast = { id: number; text: string; tone: "info" | "error" | "ok"; action?: ToastAction; onClose?: () => void; leaving?: boolean };
const toasts: Toast[] = [];
const toastListeners = new Set<() => void>();
let toastId = 0;
/** Each toast's timer: what is left of its time, since when that has been running, and the pending timeout. */
const toastTimers = new Map<number, { left: number; since: number; handle?: ReturnType<typeof setTimeout> }>();
let toastsPaused = false;

const toastsChanged = () => toastListeners.forEach((l) => l());

function dropToast(id: number, immediate = false) {
  const i = toasts.findIndex((t) => t.id === id);
  if (i < 0) return;
  const item = toasts[i];
  clearTimeout(toastTimers.get(id)?.handle);
  toastTimers.delete(id);
  if (immediate || !exitsPlay() || !toastListeners.size) {
    toasts.splice(i, 1);
    item.onClose?.();
  } else {
    if (item.leaving) return;
    item.leaving = true;
    setTimeout(dropToast, EXIT_MS.toast + 120, id, true); // the exit's end may never come (a hidden tab)
  }
  toastsChanged();
}

/** Takes off the toasts showing `text`: a later toast that says it and more replaces them instead of stacking on them. */
export function dropToastsSaying(text: string) {
  for (const t of [...toasts]) if (t.text === text) dropToast(t.id);
}

/** Holds every toast's time while a mouse pointer or the focus is on one (WCAG 2.2.1), and lets it run on after. */
function pauseToasts(on: boolean) {
  if (toastsPaused === on) return;
  toastsPaused = on;
  const now = Date.now();
  for (const [id, timer] of toastTimers) {
    if (on) {
      clearTimeout(timer.handle);
      timer.handle = undefined;
      timer.left -= now - timer.since;
    } else {
      timer.since = now;
      timer.handle = setTimeout(dropToast, Math.max(0, timer.left), id);
    }
  }
}

const gate = new FeedbackGate();

/** The least a toast with a button (Undo) stays (HIG-005): five seconds, long enough to see it and press it without a
 *  stack lingering after a run of removals. Keyboard and screen-reader users get more time from the hold: pointer or
 *  focus on it stops the clock (pauseToasts). A caller's `durationMs` can lengthen it, never shorten it. */
export const UNDO_TOAST_MS = 5000;

/** Shows a line at the bottom. While the hub is out of reach an error that is about it (lib/feedback.ts
 *  isOfflineError) is one calm "didn't go through" at most every few seconds; any other error keeps its words. The
 *  same line again within a few seconds is folded; one with a button always shows. At most three at a time: a fourth
 *  sends the oldest away. A shown toast returns a handle for immediate removal. */
export function toast(text: string, tone: Toast["tone"] = "info", action?: ToastAction, onClose = action?.onClose): void | (() => void) {
  const shown = action ? { text, tone } : gate.pass(text, tone, offlineNow(), Date.now());
  if (!shown) return;
  const id = ++toastId;
  // Make room without evicting a sticky recovery notice: ordinary errors yield first, even when the notice is oldest.
  const active = toasts.filter((t) => !t.leaving);
  let excess = active.length - 2;
  for (const item of active) {
    if (excess <= 0) break;
    if (item.action?.sticky) continue;
    dropToast(item.id);
    excess--;
  }
  toasts.push({ ...shown, id, action, onClose });
  // One with a button stays long enough to reach it.
  const ms = action ? Math.max(UNDO_TOAST_MS, action.durationMs ?? 0) : shown.tone === "error" ? 5200 : 2800;
  if (!action?.sticky) toastTimers.set(id, { left: ms, since: Date.now(), handle: toastsPaused ? undefined : setTimeout(dropToast, ms, id) });
  toastsChanged();
  return () => dropToast(id, true);
}

const keyboardUp = () => !!keyboardFrame(window.innerHeight, window.visualViewport);

/** The toasts. `lift` places them on a narrow screen (ui/toast-lift.tsx): phone-only, so the app hands it in from a
 *  chunk of its own, loaded once the screen is narrow; until it is in, they sit at the bottom of the page, then move. */
export function Toasts({ lift: Lift }: { lift?: ComponentType<ToastLiftProps> }) {
  const [, force] = useState(0);
  const box = useRef<HTMLDivElement>(null);
  const rows = useRef(new Map<number, HTMLDivElement>());
  const lifting = useMedia(NARROW_QUERY) && toasts.length > 0;
  // where each row was on screen just before the list changed, and the glides and exits that are running
  const before = useRef(new Map<number, number>());
  const glides = useRef(new Map<number, Animation>());
  const exiting = useRef(new Set<number>());
  const [hovered, setHovered] = useState<number | null>(null);
  const [focused, setFocused] = useState<number | null>(null);
  useEffect(() => {
    const l = () => {
      // measured before React moves anything: the F of FLIP
      before.current.clear();
      if (exitsPlay()) for (const [id, el] of rows.current) before.current.set(id, el.getBoundingClientRect().top);
      force((x) => x + 1);
    };
    toastListeners.add(l);
    return () => {
      toastListeners.delete(l);
    };
  }, []);
  useLayoutEffect(() => {
    // a row the list change moved slides from where it was to its new place, by transform only
    for (const item of toasts) {
      const el = rows.current.get(item.id);
      const first = before.current.get(item.id);
      if (!el || first === undefined || item.leaving) continue;
      glides.current.get(item.id)?.cancel();
      const dy = first - el.getBoundingClientRect().top;
      if (Math.abs(dy) < 0.5) continue;
      const glide = el.animate([{ transform: `translateY(${dy}px)` }, { transform: "none" }], { duration: EXIT_MS.glide, easing: EASE });
      glides.current.set(item.id, glide);
    }
    before.current.clear();
    // one that is leaving plays its exit once, then goes
    for (const item of toasts) {
      const el = rows.current.get(item.id);
      if (!item.leaving || !el || exiting.current.has(item.id)) continue;
      exiting.current.add(item.id);
      glides.current.get(item.id)?.cancel();
      el.animate(TOAST_OUT, { duration: EXIT_MS.toast, easing: EASE, fill: "forwards" }).finished.then(() => dropToast(item.id, true), () => {});
    }
    for (const id of [...glides.current.keys(), ...exiting.current]) {
      if (toasts.some((t) => t.id === id)) continue;
      glides.current.delete(id);
      exiting.current.delete(id);
    }
  });
  // held while the pointer or the focus is on a toast that is still there (one that went takes its hold with it)
  const paused = toasts.some((t) => !t.leaving && (t.id === hovered || t.id === focused));
  useEffect(() => pauseToasts(paused), [paused]);
  useEffect(() => () => pauseToasts(false), []);
  return createPortal(
    // narrow: `lift` places it in the visible frame (above the keyboard), over what sits at the frame's bottom
    <div ref={box} aria-live="polite" className="pointer-events-none fixed inset-x-0 bottom-5 z-[70] flex flex-col items-center gap-2 px-4">
      {toasts.map((item) => (
        <div
          key={item.id}
          ref={(el) => {
            if (el) rows.current.set(item.id, el);
            else rows.current.delete(item.id);
          }}
          data-closing={item.leaving || undefined}
          inert={item.leaving || undefined}
          // a mouse only: a tap's compatibility mouseenter gets no mouseleave, and would hold the toast for good
          onPointerEnter={(e) => e.pointerType === "mouse" && setHovered(item.id)}
          onPointerLeave={(e) => e.pointerType === "mouse" && setHovered((h) => (h === item.id ? null : h))}
          onFocus={() => setFocused(item.id)}
          onBlur={(e) => !e.currentTarget.contains(e.relatedTarget as Node | null) && setFocused((f) => (f === item.id ? null : f))}
          className="pointer-events-auto flex max-w-md items-center gap-2 rounded-[10px] border border-tooltip-border bg-tooltip-bg px-3 py-2 text-meta text-tooltip-fg shadow-overlay"
          style={{ animation: `slide-up 140ms ${EASE} both` }}
        >
          {item.tone === "error" && <Icon name="warning" size={13} stroke={2.2} className="shrink-0 text-red" />}
          {item.tone === "ok" && <Icon name="check" size={13} stroke={2.6} className="text-green" />}
          <span className="min-w-0">{item.text}</span>
          {/* On a touch screen the button's target (touch-hit) reaches at least 8 px past its word on either side and
              44 px high, and the close button moves over so their targets meet there instead of the close button's
              covering the gap: a tap just past the word still runs it. */}
          {item.action?.second && (
            <button type="button" className="touch-hit ml-1 shrink-0 whitespace-nowrap font-semibold text-accent hover:underline [@media(pointer:coarse)]:before:inset-x-[min(--spacing(-2),calc(50%-22px))]"
              onClick={() => { item.action?.second?.run(); dropToast(item.id); }}>
              {item.action.second.label}
            </button>
          )}
          {item.action && (
            <button type="button" className="touch-hit ml-1 shrink-0 whitespace-nowrap font-semibold underline [@media(pointer:coarse)]:before:inset-x-[min(--spacing(-2),calc(50%-22px))]"
              onClick={() => { item.action?.run(); dropToast(item.id); }}>
              {item.action.label}
            </button>
          )}
          <button
            type="button"
            aria-label={t("ui-atoms.close")}
            title={t("ui-atoms.close")}
            onClick={() => dropToast(item.id)}
            className={cx("touch-hit -mr-1.5 ml-0.5 flex size-5 shrink-0 items-center justify-center rounded-[5px] text-tooltip-muted transition-colors duration-150 hover:bg-tooltip-border hover:text-tooltip-fg", item.action && "[@media(pointer:coarse)]:ml-3")}
          >
            <Icon name="x" size={12} stroke={2.2} />
          </button>
        </div>
      ))}
      {/* after the rows: their refs are set before it measures them */}
      {lifting && Lift && (
        <Suspense fallback={null}>
          <Lift box={box} rows={rows} keyboardUp={keyboardUp} />
        </Suspense>
      )}
    </div>,
    document.body,
  );
}

/** Puts text on the clipboard without saying so: whether it went (a browser may refuse one no tap asked for). */
export async function writeClipboard(text: string): Promise<boolean> {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    // http (not a secure context) has no async clipboard
    const focused = document.activeElement as HTMLElement | null;
    const ta = document.createElement("textarea");
    ta.value = text;
    ta.style.position = "fixed";
    ta.style.opacity = "0";
    document.body.appendChild(ta);
    try {
      ta.select();
      return document.execCommand("copy");
    } catch {
      return false;
    } finally {
      ta.remove();
      // selecting took the focus from the button pressed: a dialog's keyboard user stays where they were
      focused?.focus({ preventScroll: true });
    }
  }
}

/** Puts text on the clipboard and says so (`done` / `failed` replace the usual words); whether it got there. */
export async function copyText(text: string, words: { done?: string; failed?: string } = {}): Promise<boolean> {
  const ok = await writeClipboard(text);
  if (ok) toast(words.done ?? t("ui-atoms.copied"), "ok");
  else toast(words.failed ?? t("ui-atoms.copy_failed"), "error");
  return ok;
}
