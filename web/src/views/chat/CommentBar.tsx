// Floating one-line comment bar (#11585, #18301): anchored at selected transcript words, a clicked pin, or a picked
// code line, clamped strictly inside its owning pane's bounds. On desktop, when the anchor scrolls out of view, it
// docks neatly inside the bottom of that pane (directly above the composer) with a jump-to-source action; on
// narrow/touch viewports (~390px or coarse pointer) it docks above the visual viewport / soft keyboard. Enter or ✓
// saves (empty note allowed), Esc cancels, and editing an existing pin offers an in-place delete button.
import { useCallback, useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore, type RefObject, type SyntheticEvent } from "react";
import { createPortal } from "react-dom";
import { base64File } from "../../lib/attachments";
import { MAX_COMMENT_CHARS } from "../../lib/comments";
import type { CommentImage } from "../../lib/drafts";
import { useComposition } from "../../lib/ime";
import { useMessageActions } from "../shell/chat/message-action-model";
import { enterSends, hasFinePointer, NO_HOVER, PHONE, useMedia } from "../../lib/viewport";
import { Button, copyText, cx, EASE, IconButton } from "../../ui/atoms";
import { dataSaverEnabled } from "../../lib/lazy-page";
import { loadSideQuestionTabs } from "../../lib/side-chat";
import { preloadSideQuestionPanels } from "../../lib/panel";
import { copySelection } from "../../lib/selection-snapshot";
import { AttachmentTray } from "../../ui/AttachmentTray";
import { Icon } from "../../ui/icons";
import { NumberDot } from "./CommentNumber";
import { resolveSelectionToolbarPlacements, SELECTION_SAVE_ENTRY, selectionMenuEntries, type SelectionMenuEntryID, type SelectionToolbarEntryID } from "./selection-toolbar-placements";
import { SelectionMenu, type SelectionMenuRow } from "../shell/chat/SelectionMenu";
import { t } from "../../i18n";

export interface CommentBarAnchor {
  /** Preferred left/right x coordinate in viewport pixels. */
  x: number;
  /** Top of the anchored selection/pin/line in viewport pixels. */
  top: number;
  /** Bottom of the anchored selection/pin/line in viewport pixels. */
  bottom: number;
}

export interface CommentBarBounds {
  /** Left edge of the owning pane in viewport pixels. */
  left: number;
  /** Top edge of the owning pane in viewport pixels. */
  top: number;
  /** Right edge of the owning pane in viewport pixels. */
  right: number;
  /** Bottom edge of the owning pane in viewport pixels. */
  bottom: number;
}

export interface CommentBarProps {
  /** Viewport anchor for desktop floating placement; null/omitted docks cleanly inside the owning pane (or mobile viewport). */
  anchor?: CommentBarAnchor | null;
  /** Owning pane viewport bounds (e.g. chat scroller or file viewer rect); clamps floating bars and scopes desktop docking. */
  bounds?: CommentBarBounds | null;
  /** Comment number badge (shown when editing a pin, or on narrow/pane dock to keep context clear). */
  number?: number;
  /** Short context preview (selected words or `file:line` location). Shown on dock and for code lines. */
  context?: string;
  /** Always show the context label even on desktop (e.g. code line `src/app.ts:12-14`). */
  showContextOnDesktop?: boolean;
  /** Initial note value (empty for new comment, existing note when editing a pin). */
  initialValue?: string;
  /** Auto-focus the input on mount (true for pin edit, code lines, or after C shortcut). */
  autoFocus?: boolean;
  /** Optional ref to the underlying text field so callers (e.g. C shortcut) can focus it. */
  inputRef?: RefObject<HTMLTextAreaElement | null>;
  /** Called when the user focuses the input (e.g. so selectionchange does not dismiss a new selection bar). */
  onInputFocus?: () => void;
  /** Called when focus leaves the comment bar completely. */
  onInputBlur?: () => void;
  /** Called when the user clicks the "Back to quote" action to scroll the source anchor back into view. */
  onJumpToSource?: () => void;
  /** Called on every edit so callers can flush dirty notes before switching pins or toggling popovers. */
  onDraftChange?: (body: string) => void;
  /** Called on Enter or ✓ click with the trimmed note (empty string allowed). */
  onSave: (body: string) => void;
  /** Called on Esc or explicit cancel button (reverts live-persisted edits when applicable). */
  onCancel: () => void;
  /** Called on outside pointerdown when clean/unchanged; defaults to onCancel. Live-persisted editors pass close-without-revert. */
  onDismiss?: () => void;
  /** Called when another CommentBar takes active ownership; closes cleanly without reverting live-persisted edits. */
  onYield?: () => void;
  /** When editing an existing comment, shows an in-place delete button. */
  onDelete?: () => void;
  /** Images belong to selection comments, including when they are reopened from a pin or the chip. */
  images?: readonly CommentImage[];
  onAddImages?: (files: File[], signal: AbortSignal) => Promise<void>;
  onRemoveImage?: (id: string) => void;
  /** Accessible label for the input field. */
  ariaLabel?: string;
  /** Elements matching this predicate do not trigger outside-click dismissal (e.g. code line gutters for shift-click range extension). */
  ignoreOutside?: (target: Element) => boolean;
  /** Intercept window-level Escape even if focus is outside the bar (true for explicit modals like pin edit / line box; false for unfocused text selection). */
  captureEscape?: boolean;
  /** Optional single-key shortcut badge (e.g. "C") shown while the bar is dormant/unfocused so users know how to focus it. */
  shortcutHint?: string;
  /** Exact text to copy from a text selection. Omitted for line picks and existing comments. */
  selectionText?: string;
  selectionRange?: Range;
  onSideQuestion?: () => void;
  /** Optional quick action to share the current text selection as an image (#26108). Omitted for line comments & pin edits. */
  onShareImage?: () => void;
  /** An available translation of this selection. Defer the request until invoked and abandon it if the preview closes. */
  onTranslateSelection?: (active: () => boolean) => Promise<string | undefined>;
  /** Optional portal target; defaults to `document.body`. */
  portal?: Element | null;
  /** Where a right click on the selected words asked for the menu over them (#31799); the bar steps aside while it is
   *  open and comes back as it was, or in the state a row asked for (the note focused, the translation open). */
  menuAt?: { x: number; y: number } | null;
  /** The menu over the words closed: a row was chosen, Esc, or a click elsewhere. */
  onMenuClose?: () => void;
}

const BAR_MAX_W = 340;
// The menu's first line holds the words on one line of its 200 px: a wide (CJK) character counts two.
const MENU_HEADER_WIDTH = 28;
const WIDE = /[\u1100-\u115f\u2e80-\ua4cf\uac00-\ud7a3\uf900-\ufaff\ufe30-\ufe4f\uff00-\uff60\uffe0-\uffe6\u{20000}-\u{3fffd}]/u;

function oneLine(words: string): string {
  let width = 0;
  let out = "";
  for (const ch of words.replace(/\s+/g, " ").trim()) {
    width += WIDE.test(ch) ? 2 : 1;
    if (width > MENU_HEADER_WIDTH) return `${out.trimEnd()}…`;
    out += ch;
  }
  return out;
}
const SELECTION_BAR_MAX_W = 448;
const DOCK_MAX_W = 680;
const FALLBACK_DOCK_MAX_W = 520;
const EDGE = 8;
const GAP = 8;
const selectionButtonClass = "[@media(pointer:coarse)]:size-11!";

type ActiveBar = { id: symbol; yieldControl: () => void };
let activeBar: ActiveBar | null = null;

type Translation = { kind: "loading" } | { kind: "ready"; text: string } | { kind: "failed" };

// Pointer actions in the popover leave the browser's selection on the source words. Keyboard focus still works.
/** What one line of a box has room for, when it holds one line: its font and the width its words may take. */
interface LineRoom { el: HTMLTextAreaElement; font: string; room: number }

/** Read only when the page is already laid out (right after the box's height was read). A box of more than one line,
 *  or with letter spacing a canvas does not measure, has none. */
function lineRoom(el: HTMLTextAreaElement): LineRoom | null {
  const css = getComputedStyle(el);
  const px = (v: string) => parseFloat(v) || 0;
  const line = px(css.lineHeight) || px(css.fontSize) * 1.5;
  const inner = el.clientHeight - px(css.paddingTop) - px(css.paddingBottom);
  if (!line || inner > line * 1.5 || el.scrollHeight > el.clientHeight) return null;
  if (css.letterSpacing !== "normal" && px(css.letterSpacing) !== 0) return null;
  // a few pixels short of the width, for the caret and rounding between the canvas and the box
  const room = el.clientWidth - px(css.paddingLeft) - px(css.paddingRight) - 6;
  return room > 0 ? { el, font: `${css.fontStyle} ${css.fontWeight} ${css.fontSize} ${css.fontFamily}`, room } : null;
}

let measurer: CanvasRenderingContext2D | null | undefined;
/** Whether `text` takes less than `room` on one line in `font`, measured on a canvas, which lays nothing out. */
function fitsOneLine(text: string, font: string, room: number): boolean {
  if (measurer === undefined) measurer = typeof document === "undefined" ? null : document.createElement("canvas").getContext("2d");
  if (!measurer) return false;
  measurer.font = font;
  return measurer.measureText(text).width <= room;
}

function keepSelection(event: SyntheticEvent) {
  event.preventDefault();
}

function subscribeResize(onStoreChange: () => void) {
  if (typeof window === "undefined") return () => {};
  window.addEventListener("resize", onStoreChange);
  return () => window.removeEventListener("resize", onStoreChange);
}

function getViewportWidth() {
  return typeof window === "undefined" ? 1024 : window.innerWidth;
}

function getViewportHeight() {
  return typeof window === "undefined" ? 800 : window.innerHeight;
}

function effectiveBounds(vw: number, vh: number, bounds?: CommentBarBounds | null): CommentBarBounds | null {
  if (!bounds) return null;
  const left = Math.max(0, Math.min(vw, bounds.left));
  const right = Math.max(left, Math.min(vw, bounds.right));
  const top = Math.max(0, Math.min(vh, bounds.top));
  const bottom = Math.max(top, Math.min(vh, bounds.bottom));
  if (right - left < 1 || bottom - top < 1) return null;
  return { left, top, right, bottom };
}

/** Computes clamped viewport coordinates for the floating bar inside the owning pane bounds, flipping above when near the bottom. */
export function placeCommentBar(
  anchor: CommentBarAnchor,
  width: number,
  height: number,
  vw: number,
  vh: number,
  bounds?: CommentBarBounds | null,
): { left: number; top: number } {
  const box = effectiveBounds(vw, vh, bounds) ?? { left: 0, top: 0, right: vw, bottom: vh };
  const boxWidth = box.right - box.left;
  const w = Math.min(width, Math.max(160, boxWidth - EDGE * 2));
  const minLeft = box.left + EDGE;
  const maxLeft = Math.max(minLeft, box.right - w - EDGE);
  const left = Math.min(Math.max(anchor.x - w / 2, minLeft), maxLeft);
  const minTop = box.top + EDGE;
  const maxTop = Math.max(minTop, box.bottom - height - EDGE);
  const below = anchor.bottom + GAP;
  const above = anchor.top - height - GAP;
  const top =
    below >= minTop && below <= maxTop
      ? below
      : above >= minTop && above <= maxTop
        ? above
        : Math.min(Math.max(below, minTop), maxTop);
  return { left: Math.round(left), top: Math.round(top) };
}

/** Computes pane-scoped fixed coordinates for desktop docking when the anchor has scrolled out of view. */
export function placePaneDockedBar(
  vw: number,
  vh: number,
  bounds?: CommentBarBounds | null,
): { left: number; width: number; bottom: number; maxHeight: number } {
  const box = effectiveBounds(vw, vh, bounds);
  if (!box) {
    const width = Math.round(Math.min(FALLBACK_DOCK_MAX_W, Math.max(160, vw - EDGE * 2)));
    const left = Math.round(Math.max(EDGE, (vw - width) / 2));
    const maxHeight = Math.round(Math.max(96, Math.min(260, vh - EDGE * 2)));
    return { left, width, bottom: EDGE, maxHeight };
  }
  const boxWidth = box.right - box.left;
  const boxHeight = box.bottom - box.top;
  const pad = boxWidth >= 480 ? 16 : 12;
  const paddedWidth = Math.max(0, boxWidth - pad * 2);
  const edgeWidth = Math.max(0, boxWidth - EDGE * 2);
  const width = Math.round(Math.min(DOCK_MAX_W, paddedWidth >= 160 ? paddedWidth : edgeWidth > 0 ? edgeWidth : boxWidth));
  const left = Math.round(box.left + Math.max(0, (boxWidth - width) / 2));
  const bottom = Math.round(Math.max(EDGE, vh - box.bottom + EDGE));
  const maxHeight = Math.round(Math.max(96, Math.min(260, boxHeight - EDGE * 2)));
  return { left, width, bottom, maxHeight };
}

export function CommentBar({
  anchor,
  bounds,
  number,
  context,
  showContextOnDesktop = false,
  initialValue = "",
  autoFocus = false,
  inputRef,
  onInputFocus,
  onInputBlur,
  onJumpToSource,
  onDraftChange,
  onSave,
  onCancel,
  onDismiss,
  onYield,
  onDelete,
  images,
  onAddImages,
  onRemoveImage,
  ariaLabel,
  ignoreOutside,
  captureEscape = false,
  shortcutHint,
  selectionText,
  selectionRange,
  onSideQuestion,
  onShareImage,
  onTranslateSelection,
  portal,
  menuAt,
  onMenuClose,
}: CommentBarProps) {
  const [body, setBody] = useState(initialValue);
  const bodyRef = useRef(body);
  bodyRef.current = body;
  const initialRef = useRef(initialValue);
  initialRef.current = initialValue;
  const onSaveRef = useRef(onSave);
  onSaveRef.current = onSave;
  const onCancelRef = useRef(onCancel);
  onCancelRef.current = onCancel;
  const onDismissRef = useRef(onDismiss);
  onDismissRef.current = onDismiss;
  const onYieldRef = useRef(onYield);
  onYieldRef.current = onYield;
  const ime = useComposition();
  const fileInput = useRef<HTMLInputElement>(null);
  const reads = useRef<AbortController | null>(null);
  const [preparing, setPreparing] = useState(0);
  const [previews, setPreviews] = useState<{ id: string; name: string; url: string }[]>([]);
  const previewUrls = useRef(new Map<CommentImage, string>());
  useLayoutEffect(() => {
    const urls = previewUrls.current;
    return () => {
      urls.forEach((url) => URL.revokeObjectURL(url));
      urls.clear();
    };
  }, []);
  useLayoutEffect(() => {
    const urls = previewUrls.current;
    if (!urls.size && !images?.length) return;
    for (const [image, url] of urls) {
      if (images?.includes(image)) continue;
      URL.revokeObjectURL(url);
      urls.delete(image);
    }
    setPreviews((images ?? []).map((image) => {
      const { id, name, mime, data } = image;
      const url = urls.get(image) ?? URL.createObjectURL(base64File(name, mime, data));
      urls.set(image, url);
      return { id, name, url };
    }));
  }, [images]);
  const addImages = async (files: File[]) => {
    if (!onAddImages || !files.length) return;
    const { signal } = reads.current ??= new AbortController();
    setPreparing((n) => n + 1);
    try {
      await onAddImages(files, signal);
    } finally {
      if (!signal.aborted) setPreparing((n) => n - 1);
    }
  };
  const cancel = useCallback(() => {
    reads.current?.abort();
    onCancelRef.current();
  }, []);
  const [focused, setFocused] = useState(autoFocus);
  const [translation, setTranslation] = useState<Translation>();
  const translationRequest = useRef<symbol | undefined>(undefined);
  const translateButton = useRef<HTMLButtonElement>(null);
  const closeTranslation = useCallback(() => {
    translationRequest.current = undefined;
    setTranslation(undefined);
  }, []);
  useLayoutEffect(() => {
    closeTranslation();
    return () => { translationRequest.current = undefined; };
  }, [selectionText, onTranslateSelection, closeTranslation]);

  const showSelectionActions = body === "" && Boolean(selectionText?.trim());
  const passageToCopy = (el: HTMLTextAreaElement) =>
    el.selectionStart === el.selectionEnd && selectionText?.trim() ? selectionText : undefined;
  const preview = showSelectionActions ? translation : undefined;
  const startTranslation = async () => {
    if (!onTranslateSelection) return;
    const request = Symbol();
    translationRequest.current = request;
    const isCurrent = () => translationRequest.current === request;
    setTranslation({ kind: "loading" });
    try {
      const text = await onTranslateSelection(isCurrent);
      if (isCurrent()) setTranslation(text ? { kind: "ready", text } : undefined);
    } catch {
      if (isCurrent()) setTranslation({ kind: "failed" });
    }
  };
  const active = focused || captureEscape;
  // Keep a mounted dirty bar registered across blur until it is saved, cancelled, or yielded to another bar.
  const ownsBar = active || body !== initialValue || preparing > 0;
  const barRef = useRef<HTMLDivElement>(null);
  const localInput = useRef<HTMLTextAreaElement>(null);
  const field = inputRef ?? localInput;
  const isPhone = useMedia(PHONE);
  const isTouch = useMedia(NO_HOVER);
  const viewportWidth = useSyncExternalStore(subscribeResize, getViewportWidth, () => 1024);
  const viewportHeight = useSyncExternalStore(subscribeResize, getViewportHeight, () => 800);
  const narrow = isPhone || isTouch || viewportWidth <= 639;
  const selectionPlacements = useMessageActions(resolveSelectionToolbarPlacements, isPhone || viewportWidth <= 639);
  const mobileDocked = narrow;
  const paneDocked = !narrow && !anchor;
  const docked = mobileDocked || paneDocked;
  const compactSelection = mobileDocked && !focused && showSelectionActions && !onJumpToSource;
  const sideQuestionLabel = showSelectionActions && onSideQuestion ? t("side-question.action") : undefined;
  const visibleShortcut = focused || docked ? undefined : shortcutHint;
  // What the bar offers for these words while it rests on them (`resting`: no note written yet). The menu over the words
  // asks the same, without the focus: right-clicking the words moves it into the menu.
  const offers = (id: SelectionToolbarEntryID, resting: boolean) => {
    switch (id) {
      case "core/message.selection-copy":
        return Boolean(resting && selectionText);
      case "core/message.selection-share":
        return Boolean(resting && selectionText && onShareImage);
      case "core/message.selection-translate":
        return Boolean(resting && selectionText && onTranslateSelection);
      case "core/message.selection-ask-on-side":
        return Boolean(resting && selectionText && onSideQuestion);
      case "core/message.selection-add-image":
        return Boolean(onAddImages);
    }
  };
  const visibleToolbarIds: SelectionToolbarEntryID[] = selectionPlacements.visible.filter((id) => offers(id, showSelectionActions));
  const offersSideQuestion = visibleToolbarIds.includes("core/message.selection-ask-on-side");
  useEffect(() => {
    if (!offersSideQuestion || dataSaverEnabled()) return;
    void Promise.all([preloadSideQuestionPanels(), loadSideQuestionTabs()]).catch(() => {});
  }, [offersSideQuestion]);
  const hasVisibleQuickActions = visibleToolbarIds.some((id) => id !== "core/message.selection-add-image");
  // Reserve room for the selection actions without changing the width when the user starts typing.
  const floatingWidth = selectionText && (!selectionPlacements.live || hasVisibleQuickActions) ? SELECTION_BAR_MAX_W : BAR_MAX_W;
  const clampBox = effectiveBounds(viewportWidth, viewportHeight, bounds);
  const floatingMaxW = clampBox ? Math.round(Math.max(160, clampBox.right - clampBox.left - EDGE * 2)) : undefined;
  const floatingMaxH = Math.max(0, (clampBox ? clampBox.bottom - clampBox.top : viewportHeight) - EDGE * 2);
  const paneDock = paneDocked ? placePaneDockedBar(viewportWidth, viewportHeight, bounds) : null;

  const [pos, setPos] = useState<{ left: number; top: number }>(() =>
    anchor ? placeCommentBar(anchor, floatingWidth, 44, viewportWidth, viewportHeight, bounds) : { left: EDGE, top: EDGE },
  );

  const lastInitial = useRef(initialValue);
  useEffect(() => {
    if (lastInitial.current === initialValue) return;
    lastInitial.current = initialValue;
    setBody(initialValue);
  }, [initialValue]);

  useLayoutEffect(() => {
    if (!ownsBar) return;
    const id = Symbol();
    const prev = activeBar;
    const mine: ActiveBar = {
      id,
      yieldControl: () => {
        if (onYieldRef.current) onYieldRef.current();
        else if (bodyRef.current !== initialRef.current) onSaveRef.current(bodyRef.current.trim());
        else onCancelRef.current();
      },
    };
    activeBar = mine;
    if (prev && prev.id !== id) prev.yieldControl();
    return () => {
      if (activeBar?.id === id) activeBar = null;
    };
  }, [ownsBar]);

  useLayoutEffect(() => {
    if (!autoFocus) return;
    const el = field.current;
    if (!el) return;
    el.focus({ preventScroll: true });
    el.setSelectionRange(el.value.length, el.value.length);
  }, [autoFocus, field]);

  // React keeps a controlled textarea's defaultValue, its text child, equal to its value, so every key replaced that text
  // node, and Chrome answered by re-checking the page's :has() rules from the root and restyling hundreds of elements a
  // key (as ComposerField.tsx found for the composer, docs/lessons/web.md "A node added anywhere can restyle the whole
  // page through `:has()`"). Nothing reads this note's default (no form reset): it reads the live value, so React
  // finds them equal and leaves the text child alone.
  useLayoutEffect(() => {
    const el = field.current;
    if (!el || Object.prototype.hasOwnProperty.call(el, "defaultValue")) return;
    Object.defineProperty(el, "defaultValue", { configurable: true, get: () => el.value, set: () => {} });
  });

  // The note the box was last sized for, and in which box. Words only added cannot make the box shorter: while they
  // still fit, or the box is at its cap, it keeps its height unmeasured, since collapsing it to measure lays the whole
  // page out on every key (docs/lessons/web.md "Composer: one layout per key"). Its height places the bar below.
  const sizedFor = useRef<{ body: string; el: HTMLTextAreaElement | null }>({ body: "", el: null });
  // While the box holds one line, what one line has room for: its font and width, read just after the box was measured
  // (the page is laid out then, so reading them costs nothing). A note that is still one line and narrower than that is
  // not measured at all: reading the box's height on a key lays out the whole page whenever the key changed anything
  // else on it, as a card's note does, writing itself to the composer's card on every key (#36790).
  const lineFit = useRef<LineRoom | null>(null);
  const [boxHeight, setBoxHeight] = useState(0);
  useLayoutEffect(() => {
    const el = field.current;
    if (!el) return;
    const was = sizedFor.current;
    sizedFor.current = { body, el };
    const line = lineFit.current;
    if (line?.el === el && was.el === el && body !== "" && !body.includes("\n") && fitsOneLine(body, line.font, line.room)) return;
    const breaks = (text: string) => text.split("\n").length;
    if (was.el === el && body.length > was.body.length && breaks(body) >= breaks(was.body) && (el.scrollHeight <= el.clientHeight || el.offsetHeight >= 96)) {
      lineFit.current = lineRoom(el);
      return;
    }
    // A new empty box at its own height that already shows everything (its placeholder too) is left as it is: no height
    // to write and no new box height, so the bar is placed once, on a page already laid out. Writing the height it
    // already had, and the placement measuring the bar again for it, laid the page out twice more as the bar opened
    // on every selection (#36422).
    if (was.el !== el && body === "" && !el.style.height && el.scrollHeight <= el.clientHeight) {
      lineFit.current = lineRoom(el);
      return;
    }
    el.style.height = "auto";
    const height = el.scrollHeight > 0 ? Math.min(el.scrollHeight, 96) : 0;
    lineFit.current = lineRoom(el); // before the height is written, while the page is still laid out
    if (height) el.style.height = `${height}px`;
    setBoxHeight(height);
  }, [body, field]);
  const bodyEmpty = body === "";

  const boundsLeft = bounds?.left;
  const boundsTop = bounds?.top;
  const boundsRight = bounds?.right;
  const boundsBottom = bounds?.bottom;

  useLayoutEffect(() => {
    if (docked || !anchor || !barRef.current || typeof window === "undefined") return;
    // Use unscaled layout dimensions so CSS pop-in scale transforms do not under-measure width/height.
    const rawW = barRef.current.offsetWidth || floatingWidth;
    const w = floatingMaxW ? Math.min(rawW, floatingMaxW) : rawW;
    const h = barRef.current.offsetHeight || 44;
    const nextBounds =
      boundsLeft !== undefined && boundsTop !== undefined && boundsRight !== undefined && boundsBottom !== undefined
        ? { left: boundsLeft, top: boundsTop, right: boundsRight, bottom: boundsBottom }
        : null;
    const next = placeCommentBar(anchor, w, h, viewportWidth, viewportHeight, nextBounds);
    setPos((p) => (p.left === next.left && p.top === next.top ? p : next));
    // The note's words change the bar's size only through the box's height and whether it is empty (the selection's
    // quick actions show only then); reading the bar's size on every key laid the whole page out each time.
  }, [anchor, docked, floatingWidth, floatingMaxW, boundsLeft, boundsTop, boundsRight, boundsBottom, showContextOnDesktop, context, viewportWidth, viewportHeight, bodyEmpty, boxHeight, preparing, previews.length, preview]);

  const menuOpen = Boolean(menuAt && selectionText?.trim());
  const menuOpenRef = useRef(menuOpen);
  menuOpenRef.current = menuOpen;
  // Dismiss on outside click only when the note is unchanged from initialValue (raw comparison so whitespace edits are kept).
  // A right click (or a Mac's Control-click) is not a click away: it asks for a menu, maybe the one over these words, and
  // while that menu is open it owns the clicks outside it.
  useEffect(() => {
    const onPointerDown = (e: PointerEvent) => {
      if (!(e.target instanceof Node)) return;
      if (menuOpenRef.current || e.button === 2 || (e.button === 0 && e.ctrlKey && navigator.platform.includes("Mac"))) return;
      if (barRef.current?.contains(e.target)) return;
      if (e.target instanceof Element && ignoreOutside?.(e.target)) return;
      if (bodyRef.current !== initialRef.current || preparing > 0) return;
      (onDismissRef.current ?? onCancelRef.current)();
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || ime.busy(e) || menuOpenRef.current) return;
      const inside = Boolean(barRef.current && document.activeElement && barRef.current.contains(document.activeElement));
      if (!inside && !captureEscape) return;
      e.preventDefault();
      e.stopPropagation();
      cancel();
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
    };
  }, [cancel, ignoreOutside, captureEscape, ime, preparing]);

  const submit = () => onSave(body.trim());
  const cleanContext = context ? context.replace(/\s+/g, " ").trim() : "";

  // The menu over the words (#31799): one row per entry selectionMenuEntries gives, nothing else. It offers what the bar
  // offers at rest; once a note is being written, what the bar still offers then (no row that would drop the note).
  const menuRow = (id: SelectionMenuEntryID): Omit<SelectionMenuRow, "divider"> => {
    const mod = navigator.platform.includes("Mac") ? "⌘" : "Ctrl+";
    switch (id) {
      case "core/message.selection-copy":
        return { id, label: t("chat-messageactions.copy"), icon: "copy", hint: `${mod}C`, onSelect: () => void copySelection(selectionText!, selectionRange) };
      case "core/message.selection-share":
        return { id, label: t("chat-comments.share_image"), icon: "share", onSelect: () => onShareImage?.() };
      case "core/message.selection-translate":
        return { id, label: t("chat-messageactions.translate"), icon: "translate", onSelect: () => void startTranslation() };
      case "core/message.selection-ask-on-side":
        return { id, label: t("side-question.action"), icon: "sideSessions", hint: window.personaDesktop ? `${mod}E` : undefined, onSelect: () => onSideQuestion?.() };
      case "core/message.selection-add-image":
        return { id, label: t("chat-comments.add_images"), icon: "image", onSelect: () => fileInput.current?.click() };
      case SELECTION_SAVE_ENTRY:
        // after the menu has given the focus back to what had it
        return { id, label: t("chat-comments.add_comment"), icon: "chat", accel: "c", onSelect: () => requestAnimationFrame(() => field.current?.focus({ preventScroll: true })) };
    }
  };
  const menuRows: SelectionMenuRow[] = menuOpen
    ? selectionMenuEntries(selectionPlacements.visible, (id) => offers(id, body === "")).map(({ id, divider }) => ({ ...menuRow(id), divider }))
    : [];
  const menu = menuOpen && menuAt && (
    <SelectionMenu
      point={menuAt}
      header={oneLine(selectionText ?? "")}
      rows={menuRows}
      onClose={() => onMenuClose?.()}
    />
  );
  const showContext = (!compactSelection && Boolean(cleanContext) && (docked || showContextOnDesktop)) || Boolean(onJumpToSource);

  const node = (
    <div
      ref={barRef}
      role={focused || captureEscape ? "dialog" : undefined}
      aria-label={ariaLabel ?? t("chat-comments.placeholder")}
      data-comment-bar
      data-dialog-footer={docked || undefined}
      data-focused={focused ? "true" : "false"}
      data-docked={docked ? "true" : undefined}
      data-dock-mode={mobileDocked ? "mobile" : paneDocked ? "pane" : undefined}
      data-menu-open={menuOpen || undefined}
      aria-hidden={menuOpen || undefined}
      onPointerDown={(e) => e.stopPropagation()}
      onClick={(e) => {
        if (e.target instanceof Element && e.target.closest("button, textarea, input, [data-comment-translation]")) return;
        field.current?.focus({ preventScroll: true });
      }}
      className={cx(
        "fixed z-40 flex flex-col gap-1 rounded-[12px] border p-1.5 text-ink transition-[border-color,box-shadow,background-color] duration-150",
        focused
          ? "border-accent bg-surface shadow-[0_0_0_1.5px_var(--accent),var(--shadow-overlay)]"
          : paneDocked
            ? "border-line bg-surface/95 shadow-overlay backdrop-blur-sm hover:border-line-strong"
            : "border-line bg-surface/95 shadow-raised hover:border-line-strong",
        mobileDocked && "inset-x-2 max-w-[calc(100vw-16px)]",
        (paneDocked || preview) && "overflow-y-auto",
        menuOpen && "invisible", // the menu over the words stands in for it (not opacity: its pop-in animation holds that)
      )}
      style={
        mobileDocked
          ? {
              // Ride above the visual viewport bottom (soft keyboard on iOS/Android) with safe-area padding.
              bottom: "calc(100dvh - var(--kb-top, 0px) - var(--kb-h, 100dvh) + env(safe-area-inset-bottom, 0px) + 8px)",
              maxHeight: preview ? "calc(var(--kb-h, 100dvh) - env(safe-area-inset-bottom, 0px) - 16px)" : undefined,
              animation: `pop-in 140ms ${EASE} both`,
            }
          : paneDock
            ? {
                left: paneDock.left,
                width: paneDock.width,
                bottom: paneDock.bottom,
                maxHeight: preview ? Math.min(paneDock.maxHeight, floatingMaxH) : paneDock.maxHeight,
                animation: `pop-in 140ms ${EASE} both`,
              }
            : {
                left: pos.left,
                top: pos.top,
                width: `min(${floatingWidth}px, calc(100vw - ${EDGE * 2}px))`,
                maxWidth: floatingMaxW,
                maxHeight: preview ? floatingMaxH : undefined,
                animation: `pop-in 140ms ${EASE} both`,
              }
      }
    >
      {showContext && (
        <div className="flex min-w-0 items-center gap-1.5 px-1 text-submeta text-ink-3" data-comment-bar-context>
          {number !== undefined && <NumberDot n={number} />}
          <span className={cx("min-w-0 flex-1 truncate", showContextOnDesktop && !docked && "font-mono")} title={cleanContext || undefined}>
            {cleanContext}
          </span>
          {onJumpToSource && (
            // returns from a comment to its source
            <button
              type="button"
              data-comment-jump
              aria-label={t("chat-comments.jump_to_source")}
              title={t("chat-comments.jump_to_source")}
              onPointerDown={(e) => e.preventDefault()}
              onMouseDown={(e) => e.preventDefault()}
              onClick={onJumpToSource}
              className="inline-flex h-5 shrink-0 cursor-pointer items-center gap-1 rounded-full px-1.5 text-submeta font-medium whitespace-nowrap text-accent-ink transition-colors hover:bg-hover-2"
            >
              <Icon name="cornerUpLeft" size={11} stroke={2.2} className="shrink-0" />
              <span>{t("chat-comments.jump_to_source")}</span>
            </button>
          )}
          {docked && (
            // cancels the docked comment editor
            <button
              type="button"
              aria-label={t("chat-comments.cancel")}
              title={t("chat-comments.cancel")}
              onPointerDown={(e) => e.preventDefault()}
              onMouseDown={(e) => e.preventDefault()}
              onClick={cancel}
              className="flex size-5 shrink-0 items-center justify-center rounded-full text-ink-3 transition-colors hover:bg-hover-2 hover:text-ink"
            >
              <Icon name="x" size={11} stroke={2.4} />
            </button>
          )}
        </div>
      )}
      <div className={cx("flex min-w-0 shrink-0 items-center", !compactSelection && "gap-1.5")}>
        {!showContext && !compactSelection && number !== undefined && <NumberDot n={number} className="ml-1" />}
        <div className={cx("flex min-w-0 flex-1 items-center gap-1", visibleShortcut && "border-r border-line pr-2")}>
          <textarea
            ref={field}
            rows={1}
            value={body}
            maxLength={MAX_COMMENT_CHARS}
            aria-label={ariaLabel ?? t("chat-comments.placeholder")}
            aria-keyshortcuts={visibleShortcut}
            placeholder={t(compactSelection ? "chat-comments.short_placeholder" : "chat-comments.placeholder")}
            {...ime.handlers}
            onFocus={() => {
              setFocused(true);
              closeTranslation();
              onInputFocus?.();
            }}
            onBlur={(e) => {
              ime.onBlur();
              setFocused(false);
              if (!barRef.current?.contains(e.relatedTarget)) onInputBlur?.();
            }}
            onChange={(e) => {
              setBody(e.target.value);
              onDraftChange?.(e.target.value);
            }}
            onCopy={(e) => {
              const text = passageToCopy(e.currentTarget);
              if (!text) return;
              e.preventDefault();
              if (e.clipboardData) e.clipboardData.setData("text/plain", text);
              else void copySelection(text, selectionRange);
            }}
            onPaste={onAddImages && ((e) => {
              const files = Array.from(e.clipboardData.files ?? []).filter((file) => file.type.startsWith("image/"));
              if (!files.length) {
                for (const item of Array.from(e.clipboardData.items ?? [])) {
                  if (item.kind !== "file") continue;
                  const file = item.getAsFile();
                  if (file?.type.startsWith("image/")) files.push(file);
                }
              }
              if (!files.length) return;
              e.preventDefault();
              void addImages(files);
            })}
            onKeyDown={(e) => {
              if (ime.busy(e.nativeEvent)) return;
              if ((e.metaKey || e.ctrlKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase() === "c") {
                const text = passageToCopy(e.currentTarget);
                if (!text) return;
                e.preventDefault();
                void copySelection(text, selectionRange);
              } else if (enterSends(e, hasFinePointer())) {
                e.preventDefault();
                submit();
              } else if (e.key === "Escape") {
                e.preventDefault();
                e.stopPropagation();
                cancel();
              }
            }}
            className={cx(
              "max-h-24 min-w-0 flex-1 resize-none overflow-y-auto bg-transparent px-1.5 text-meta leading-[1.4] text-ink outline-none placeholder:text-ink-3",
              compactSelection ? "min-h-11 py-3" : "min-h-7 py-[5px]",
            )}
          />
          {visibleShortcut && (
            <kbd
              data-comment-shortcut
              aria-hidden="true"
              title={t("chat-comments.focus_shortcut", { key: visibleShortcut })}
              className="shrink-0 rounded-[5px] border border-line-strong bg-inset px-1.5 py-0.5 font-sans text-submeta leading-none font-medium text-ink-3"
            >
              {visibleShortcut}
            </kbd>
          )}
        </div>
        {visibleToolbarIds.length > 0 && (
          <div
            data-selection-toolbar-actions
            className={cx("flex shrink-0 items-center", !compactSelection && "gap-1")}
            onPointerDown={keepSelection}
            onMouseDown={keepSelection}
          >
            {visibleToolbarIds.map((id) => {
              switch (id) {
                case "core/message.selection-copy":
                  return (
                    <span key={id} data-ui-placement={id} className="inline-flex">
                      {/* projected copy-selection action */}
                      <IconButton icon="copy" label={t("chat-comments.copy_selection")} className={selectionButtonClass} onClick={() => void copySelection(selectionText!, selectionRange)} />
                    </span>
                  );
                case "core/message.selection-share":
                  return (
                    <span key={id} data-ui-placement={id} className="inline-flex">
                      {/* projected share-selection action */}
                      <IconButton
                        icon="share"
                        label={t("chat-comments.share_image")}
                        className={selectionButtonClass}
                        onClick={onShareImage}
                      />
                    </span>
                  );
                case "core/message.selection-translate":
                  return (
                    <span key={id} data-ui-placement={id} className="inline-flex">
                      {/* projected translate-selection action */}
                      <IconButton
                        icon="translate"
                        label={t("chat-comments.translate_selection")}
                        pressed={Boolean(preview)}
                        buttonRef={translateButton}
                        className={selectionButtonClass}
                        onClick={() => preview ? closeTranslation() : void startTranslation()}
                      />
                    </span>
                  );
                case "core/message.selection-ask-on-side":
                  return (
                    <span key={id} data-ui-placement={id} className="inline-flex">
                      {/* projected side-question action */}
                      <IconButton
                        icon="sideSessions"
                        label={sideQuestionLabel!}
                        title={window.personaDesktop ? `${sideQuestionLabel} (${navigator.platform.includes("Mac") ? "⌘E" : "Ctrl+E"})` : undefined}
                        className={selectionButtonClass}
                        onClick={onSideQuestion}
                      />
                    </span>
                  );
                case "core/message.selection-add-image":
                  return (
                    <span key={id} data-ui-placement={id} className={cx("inline-flex", compactSelection && "max-xs:hidden")}>
                      {/* projected selection image attachment */}
                      <IconButton
                        icon="image"
                        label={t("chat-comments.add_images")}
                        className={cx(selectionText && selectionButtonClass)}
                        onClick={() => fileInput.current?.click()}
                      />
                    </span>
                  );
              }
            })}
          </div>
        )}
        {onAddImages && (
          <input ref={fileInput} type="file" accept="image/*" multiple hidden onChange={(e) => {
            void addImages(Array.from(e.currentTarget.files ?? []));
            e.currentTarget.value = "";
          }} />
        )}
        {onDelete && (
          // deletes the comment being edited
          <button
            type="button"
            data-comment-delete
            aria-label={t("chat-comments.remove")}
            title={t("chat-comments.remove")}
            onPointerDown={(e) => e.preventDefault()}
            onMouseDown={(e) => e.preventDefault()}
            onClick={() => {
              reads.current?.abort();
              onDelete();
            }}
            className="flex size-7 shrink-0 items-center justify-center rounded-[8px] text-ink-3 transition-colors hover:bg-hover-2 hover:text-red"
          >
            <Icon name="trash" size={13} />
          </button>
        )}
        {/* submits the comment editor */}
        <button
          type="button"
          data-comment-save
          aria-label={t("chat-comments.save")}
          title={t("chat-comments.save")}
          onPointerDown={(e) => e.preventDefault()}
          onMouseDown={(e) => e.preventDefault()}
          onClick={submit}
          className={cx(
            "flex size-7 shrink-0 items-center justify-center rounded-[8px] bg-accent-ink text-surface transition-[filter,transform] duration-150 hover:brightness-105 active:scale-[0.95]",
            selectionText && selectionButtonClass,
          )}
        >
          <Icon name="check" size={14} stroke={2.4} />
        </button>
      </div>
      {preview && (
        <section aria-label={t("chat-comments.translation")} data-comment-translation className="flex min-h-16 flex-col rounded-control border border-line bg-inset">
          <div className="flex shrink-0 items-center justify-between gap-1 border-b border-line px-2">
            <span className="text-submeta font-semibold text-ink-2">{t("chat-comments.translation")}</span>
            <div className="flex items-center gap-1" onPointerDown={keepSelection} onMouseDown={keepSelection}>
              {preview.kind === "ready" && (
                // copies the currently open translation
                <IconButton icon="copy" label={t("chat-comments.copy_translation")} className={selectionButtonClass} onClick={() => void copyText(preview.text)} />
              )}
              {/* closes the translation preview */}
              <IconButton icon="x" label={t("common.close")} className={selectionButtonClass} onClick={(event) => {
                if (event.detail === 0) translateButton.current?.focus({ preventScroll: true });
                closeTranslation();
              }} />
            </div>
          </div>
          <div className="min-h-0 max-h-40 overflow-y-auto overscroll-contain px-2 py-1.5 text-meta">
            {preview.kind === "loading" && <p role="status" className="text-ink-3" onMouseDown={keepSelection}>{t("chat-messageactions.translating")}</p>}
            {preview.kind === "ready" && <p className="whitespace-pre-wrap wrap-anywhere" onMouseDown={keepSelection}>{preview.text}</p>}
            {preview.kind === "failed" && (
              <div className="flex flex-wrap items-center justify-between gap-1" onPointerDown={keepSelection} onMouseDown={keepSelection}>
                <p role="alert" className="text-red">{t("chat-messageactions.translation_failed")}</p>
                {/* retries the failed translation */}
                <Button tone="quiet" size="sm" onClick={() => { void startTranslation(); }}>{t("chat-chatview.retry")}</Button>
              </div>
            )}
          </div>
        </section>
      )}
      {preparing > 0 && <span role="status" className="px-1 text-submeta text-ink-3">{t("chat-comments.preparing_images")}</span>}
      <AttachmentTray attachments={previews} onRemove={onRemoveImage} />
    </div>
  );

  const target = portal ?? (typeof document !== "undefined" ? document.body : null);
  const shown = (
    <>
      {node}
      {menu}
    </>
  );
  return target ? createPortal(shown, target) : shown;
}
