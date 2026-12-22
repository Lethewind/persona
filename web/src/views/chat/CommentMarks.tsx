// Comments in the transcript (#2437, #11585): selecting words opens a floating one-line comment bar anchored right at
// the selection (pressing C focuses it immediately); Enter or ✓ saves (empty note allowed), Esc cancels. Saved comments
// stay lit in the transcript with a numbered pin beside them; clicking a pin reopens the same floating bar anchored at
// that pin to edit or delete in place without jumping focus down to the bottom composer.
import { useCallback, useEffect, useMemo, useRef, useState, useSyncExternalStore, type RefObject } from "react";
import { credentialOwner, getToken, subscribeCredentialOwner } from "../../lib/api";
import { clearInstanceHighlights, clearSelectionOver, setInstanceHighlights, supportsCustomHighlight } from "../../lib/comment-highlights";
import { anchorOf, jumpToComment, onJumpToComment, rangeFor, readElementBounds, sameBounds } from "../../lib/comment-marks";
import { textQuote, type TextAnchor } from "../../lib/comments";
import { addQuote, cancelNote, getQuotes, removeQuote, setCommentImages, setNote, useQuotes, type CommentImage, type CommentImagePicker } from "../../lib/drafts";
import { focusComposer } from "../../lib/card-keys";
import { selectionAutofocusLab } from "../../lib/labs";
import { dataSaverEnabled } from "../../lib/lazy-page";
import { useLinkManager, useShownManager } from "../../lib/manager-choice";
import { modelPurpose } from "../../lib/model-config";
import { focusKind } from "../../lib/shortcuts";
import { hasFinePointer } from "../../lib/viewport";
import { cx } from "../../ui/atoms";
import { isContextKey } from "../../ui/menu-model";
import { scrollBehavior } from "../../ui/stream/motion";
import type { CommentBarAnchor, CommentBarBounds } from "./CommentBar";
import { CommentBarOverlay, preloadCommentBar } from "./CommentBarOverlay";
import { NumberDot } from "./CommentNumber";
import { useChatActions } from "./chat-actions";
import { currentLanguage, t } from "../../i18n";
import { composing } from "../../lib/send-history";
import { whenComposer } from "../../lib/link-more";
import type { DraftQuote } from "../../lib/drafts";

interface Box {
  id: string | null;
  n: number;
  rects: { x: number; y: number; w: number; h: number }[];
}

interface SelectionDraft {
  text: string;
  anchor: TextAnchor | null;
  range: Range;
  rect: CommentBarAnchor | null;
  focused: boolean;
  quote: { id?: string; cancelled?: boolean };
}

interface PinEdit {
  id: string;
  rect: CommentBarAnchor | null;
  originalBody: string;
  originalImages?: readonly CommentImage[];
}

// Settings › Labs "Menu for selected words" (#31799): off by default, in this browser only. The Labs page
// (lib/labs-selection-menu.ts) writes the key, a test holds the two equal. Read at each right click, so turning it on or
// off applies to the next one; off, the browser keeps its own menu over the words.
export const SELECTION_MENU_LAB_KEY = "persona.labs.selection_menu";

function selectionMenuLab(): boolean {
  try {
    return localStorage.getItem(SELECTION_MENU_LAB_KEY) === "1";
  } catch {
    return false;
  }
}

/** A right click, or a Mac's Control-click: the press that asks for a context menu. */
function contextPress(e: PointerEvent): boolean {
  return e.button === 2 || (e.button === 0 && e.ctrlKey && navigator.platform.includes("Mac"));
}

function pointIn(range: Range, x: number, y: number): boolean {
  return [...range.getClientRects()].some((r) => x >= r.left - 2 && x <= r.right + 2 && y >= r.top - 2 && y <= r.bottom + 2);
}

const DOT = 16;
const FLASH_MS = 1400;
const MAX_TRANSLATION_RUNES = 32_000; // POST /translate/message counts Unicode code points.
const isCommentPin = (el: Element) => Boolean(el.closest("[data-comment-pin]"));

function sameAnchor(a: CommentBarAnchor | null, b: CommentBarAnchor | null): boolean {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.x === b.x && a.top === b.top && a.bottom === b.bottom;
}

function sameRange(a: Range, b: Range): boolean {
  return (
    a.startContainer === b.startContainer &&
    a.startOffset === b.startOffset &&
    a.endContainer === b.endContainer &&
    a.endOffset === b.endOffset
  );
}

function rectInBounds(range: Range, bounds: DOMRect): CommentBarAnchor | null {
  const rects = range.getClientRects();
  const first = rects.length ? rects[0] : range.getBoundingClientRect();
  const last = rects.length ? rects[rects.length - 1] : range.getBoundingClientRect();
  if (last.width === 0 && last.height === 0) return null;
  if (last.bottom < bounds.top || first.top > bounds.bottom - 4) return null;
  return { x: (last.left + last.right) / 2, top: first.top, bottom: last.bottom };
}

/** `jump`: brings words into view `topOffset` px from the top and keeps them there while the exchanges around them are
 *  drawn (ChatView landRow); without it, the scroller's own smooth scroll. */
export function CommentMarks({ scroller, jump, visitMessage, onAddImages }: {
  scroller: RefObject<HTMLDivElement | null>;
  jump?: (words: Range, topOffset: number) => void;
  visitMessage?: (anchor: TextAnchor | undefined, flash: (range?: Range) => void, active: () => boolean, quote: string) => void;
  onAddImages?: CommentImagePicker;
}) {
  const chat = useChatActions();
  const key = chat?.draftKey ?? "";
  const can = Boolean(chat?.canCompose);
  const { list } = useQuotes(key);

  // ── floating bar for new selection ──
  const [draft, setDraft] = useState<SelectionDraft | null>(null);
  const draftRef = useRef<SelectionDraft | null>(null);
  draftRef.current = draft;
  const draftNoteRef = useRef("");
  const barInputRef = useRef<HTMLTextAreaElement>(null);
  const dragging = useRef(false);
  // The menu over the selected words (#31799): where it opens, while it is open; and the words selected when the right
  // button went down, before a Mac selects the word under the pointer for its own menu.
  const [menuAt, setMenuAt] = useState<{ x: number; y: number } | null>(null);
  const menuOpen = useRef(false);
  menuOpen.current = Boolean(menuAt);
  const pressed = useRef<{ words: Range | null; at: number } | null>(null);

  const linkManager = useLinkManager();
  const shownManager = useShownManager();
  const manager = linkManager ?? chat?.sourceManager ?? shownManager;
  const owner = useSyncExternalStore(subscribeCredentialOwner, credentialOwner, () => "");
  const capabilityKey = JSON.stringify([key, owner, manager]);
  const [translationAvailableFor, setTranslationAvailableFor] = useState<string>();
  const selectionText = draft?.text;
  const selection = draft?.quote;
  const canCheckTranslation = Boolean(can && selectionText && (
    selectionText.length <= MAX_TRANSLATION_RUNES ||
    (selectionText.length <= MAX_TRANSLATION_RUNES * 2 && [...selectionText].length <= MAX_TRANSLATION_RUNES)
  ));
  useEffect(() => {
    if (!canCheckTranslation || !getToken()) return;
    let active = true;
    void modelPurpose("translate", manager).then(({ purpose }) => {
      if (active) setTranslationAvailableFor(purpose?.effective?.provider && !purpose.provider_incompatible ? capabilityKey : undefined);
    }, () => {
      if (active) setTranslationAvailableFor(undefined);
    });
    return () => { active = false; };
  }, [canCheckTranslation, capabilityKey, manager]);

  const translateSelection = useCallback(async (active: () => boolean) => {
    const { translateSelectionText } = await import("../../lib/selection-translation");
    const current = () => active() && draftRef.current?.quote === selection && credentialOwner() === owner;
    if (!selectionText || !current()) return;
    const text = await translateSelectionText(selectionText, currentLanguage(), manager);
    return current() ? text : undefined;
  }, [selectionText, selection, manager, owner]);

  // ── floating bar for editing an existing pin ──
  const [editingPin, setEditingPin] = useState<PinEdit | null>(null);
  const editingPinRef = useRef<PinEdit | null>(null);
  editingPinRef.current = editingPin;

  // ── live scroller pane bounds (only observed while a bar is open) ──
  const [scrollerBounds, setScrollerBounds] = useState<CommentBarBounds | null>(null);
  const syncBounds = useCallback(() => {
    const next = readElementBounds(scroller.current);
    setScrollerBounds((prev) => (sameBounds(prev, next) ? prev : next));
  }, [scroller]);

  const closeDraft = useCallback(() => {
    setMenuAt(null);
    draftNoteRef.current = "";
    draftRef.current = null;
    setDraft(null);
  }, []);

  const selectedQuote = useCallback((): DraftQuote | undefined => {
    const cur = draftRef.current;
    if (!cur || !chat) return;
    const source = chat.source;
    return { text: cur.text, from: chat.title || chat.speaker,
      source: source ? { label: chat.title || chat.speaker,
        url: `/s/${encodeURIComponent(source.mid)}/${encodeURIComponent(source.sid)}${cur.anchor ? `?at=${encodeURIComponent(cur.anchor.item)}` : ""}` } : undefined };
  }, [chat]);
  const applySelection = useCallback((side: boolean) => {
    const quote = selectedQuote();
    if (!quote || (side && !chat?.sideQuestion)) return;
    if (side) chat?.sideQuestion?.(quote);
    else { addQuote(key, quote, false); whenComposer(key, (composer) => composer.focus()); }
    document.getSelection()?.removeAllRanges();
    closeDraft();
  }, [selectedQuote, chat, key, closeDraft]);

  const shareDraftSelection = useCallback(() => {
    const cur = draftRef.current;
    const shareSelection = chat?.shareSelection;
    const el = scroller.current;
    if (!cur || !shareSelection) return;
    // Clone the live DOM range synchronously before clearing selection or awaiting lazy imports.
    const liveRange =
      (cur.range.startContainer.isConnected && cur.range.endContainer.isConnected ? cur.range.cloneRange() : null) ??
      (el && cur.anchor ? rangeFor(el, cur.anchor) : null);
    if (!liveRange) return;
    const startEl = liveRange.startContainer instanceof Element ? liveRange.startContainer : liveRange.startContainer.parentElement;
    const msgEl = startEl?.closest<HTMLElement>("[data-answer], [data-user-bubble], [data-items]") ?? el;
    const isUser = Boolean(msgEl?.matches("[data-user-bubble]"));
    const boundary = isUser ? (msgEl?.querySelector<HTMLElement>("[data-bubble-text]") ?? msgEl) : msgEl;
    const itemId = cur.anchor?.item || (msgEl?.dataset.items ?? "").split(/\s+/)[0] || undefined;
    const speaker = isUser ? undefined : chat.speaker;
    document.getSelection()?.removeAllRanges();
    closeDraft();
    void import("../../lib/selection-snapshot").then(({ captureSelectionSnapshot }) => {
      if (!liveRange.startContainer.isConnected || !liveRange.endContainer.isConnected) return;
      const snapshot = captureSelectionSnapshot(liveRange, { boundary });
      if (!snapshot) return;
      shareSelection({ role: isUser ? "user" : "assistant", itemId, speaker, snapshot });
    });
  }, [chat, scroller, closeDraft]);

  useEffect(() => {
    if (!draft) return;
    const press = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.repeat || composing(event) || event.altKey || event.shiftKey || focusKind(event.target) !== "page") return;
      const selection = document.getSelection();
      if (!selection || selection.isCollapsed || !selection.rangeCount || !scroller.current?.contains(selection.getRangeAt(0).commonAncestorContainer)) return;
      const modifier = navigator.platform.includes("Mac") ? event.metaKey && !event.ctrlKey : event.ctrlKey && !event.metaKey;
      if (!modifier || !["l", "e"].includes(event.key.toLowerCase())) return;
      if (!window.personaDesktop) {
        event.stopPropagation(); // Keep browser defaults without triggering the app's grouping shortcut.
        return;
      }
      if (event.key.toLowerCase() === "e" && !chat?.sideQuestion) return;
      event.preventDefault();
      event.stopPropagation();
      applySelection(event.key.toLowerCase() === "e");
    };
    // Selection commands take precedence over the app's Ctrl+E sidebar grouping command.
    window.addEventListener("keydown", press, true);
    return () => window.removeEventListener("keydown", press, true);
  }, [draft, chat?.sideQuestion, applySelection, scroller]);

  const reposition = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const bounds = el.getBoundingClientRect();
    const nextBounds = bounds.width > 0 && bounds.height > 0 ? { left: bounds.left, top: bounds.top, right: bounds.right, bottom: bounds.bottom } : null;
    setScrollerBounds((prev) => (sameBounds(prev, nextBounds) ? prev : nextBounds));
    const curDraft = draftRef.current;
    if (curDraft) {
      const active = curDraft.focused || draftNoteRef.current !== "" || Boolean(curDraft.quote.id);
      const r = curDraft.anchor ? rangeFor(el, curDraft.anchor) : curDraft.range;
      const nextRect = r ? rectInBounds(r, bounds) : null;
      if (!nextRect && !active) {
        closeDraft();
      } else {
        setDraft((prev) => (prev && !sameAnchor(prev.rect, nextRect) ? { ...prev, rect: nextRect } : prev));
      }
    }
    const curPin = editingPinRef.current;
    if (curPin) {
      const btn = [...el.querySelectorAll<HTMLElement>("[data-comment-pin-id]")].find((node) => node.dataset.commentPinId === curPin.id);
      let nextRect: CommentBarAnchor | null = null;
      if (btn) {
        const r = btn.getBoundingClientRect();
        if (r.bottom >= bounds.top && r.top <= bounds.bottom) nextRect = { x: r.right, top: r.top, bottom: r.bottom };
      }
      setEditingPin((prev) => (prev && prev.id === curPin.id && !sameAnchor(prev.rect, nextRect) ? { ...prev, rect: nextRect } : prev));
    }
  }, [scroller, closeDraft]);

  const read = useCallback((focused = false) => {
    const el = scroller.current;
    const sel = document.getSelection();
    // Keep the bar open while the user is typing in it, has an unsaved note/image, or is editing an existing pin; only re-measure on scroll/resize.
    if (draftRef.current?.focused || (draftRef.current && (draftNoteRef.current !== "" || Boolean(draftRef.current.quote.id))) || editingPinRef.current || menuOpen.current) {
      reposition();
      return;
    }
    const hide = () => setDraft((d) => (d ? null : d));
    if (!can || !el || !sel || sel.isCollapsed || sel.rangeCount === 0 || dragging.current) return hide();
    const range = sel.getRangeAt(0);
    const text = sel.toString();
    if (!text.trim() || !el.contains(range.commonAncestorContainer)) return hide();
    const bounds = el.getBoundingClientRect();
    const rect = rectInBounds(range, bounds);
    // the end of the words is out of sight: dismiss dormant selection cleanly rather than docking an empty bar
    if (!rect) return hide();
    const nextBounds = bounds.width > 0 && bounds.height > 0 ? { left: bounds.left, top: bounds.top, right: bounds.right, bottom: bounds.bottom } : null;
    setScrollerBounds((prev) => (sameBounds(prev, nextBounds) ? prev : nextBounds));
    void preloadCommentBar().catch(() => {});
    const next: SelectionDraft = {
      text,
      anchor: anchorOf(range),
      range: range.cloneRange(),
      rect,
      focused,
      quote: {},
    };
    setDraft((prev) =>
      !focused && prev && prev.text === next.text && sameAnchor(prev.rect, next.rect) && sameRange(prev.range, next.range) ? prev : next,
    );
  }, [can, scroller, reposition]);

  const barOpen = Boolean(draft || editingPin);
  useEffect(() => {
    if (!barOpen) return;
    syncBounds();
    const el = scroller.current;
    let frame = 0;
    const soon = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => {
        syncBounds();
        reposition();
      });
    };
    const ro = el && typeof ResizeObserver !== "undefined" ? new ResizeObserver(soon) : null;
    if (ro && el) ro.observe(el);
    window.addEventListener("resize", soon);
    return () => {
      cancelAnimationFrame(frame);
      ro?.disconnect();
      window.removeEventListener("resize", soon);
    };
  }, [barOpen, scroller, syncBounds, reposition]);

  useEffect(() => {
    let frame = 0;
    let mouseDrag: number | undefined;
    const soon = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() => read());
    };
    const down = (e: PointerEvent) => {
      if (e.target instanceof Node && scroller.current?.contains(e.target) && contextPress(e)) {
        // not the start of a drag, and not a click away from the bar: it may ask for the menu over these words
        const selection = document.getSelection();
        const live = selection && !selection.isCollapsed && selection.rangeCount ? selection.getRangeAt(0) : null;
        pressed.current = { words: live && scroller.current.contains(live.commonAncestorContainer) ? live.cloneRange() : null, at: Date.now() };
        return;
      }
      if (e.target instanceof Node && scroller.current?.contains(e.target)) {
        dragging.current = true;
        mouseDrag = e.button === 0 && e.pointerType === "mouse" ? e.pointerId : undefined;
        if (can && e.button === 0 && !dataSaverEnabled()) void preloadCommentBar().catch(() => {});
        if (!draftRef.current?.focused && draftNoteRef.current === "") setDraft(null);
      }
    };
    const up = (e: PointerEvent) => {
      if (!dragging.current) return;
      dragging.current = false;
      const released = e.type === "pointerup" && e.button === 0 && mouseDrag !== undefined && e.pointerId === mouseDrag;
      mouseDrag = undefined;
      if (released && hasFinePointer() && selectionAutofocusLab()) {
        // Capture these words now. A later selectionchange may already be a keyboard adjustment.
        cancelAnimationFrame(frame);
        read(true);
      } else soon();
    };
    // A scroll or a resize makes no selection: with no bar, pin or menu open it has nothing to move, and reading the
    // selection lays the page out (Selection.isCollapsed), once more after every switch of chat scrolled to its end (#37406).
    const soonIfOpen = () => {
      if (draftRef.current || editingPinRef.current || menuOpen.current) soon();
    };
    const el = scroller.current;
    document.addEventListener("selectionchange", soon);
    document.addEventListener("pointerdown", down, true);
    document.addEventListener("pointerup", up, true);
    document.addEventListener("pointercancel", up, true);
    el?.addEventListener("scroll", soonIfOpen, { passive: true });
    window.addEventListener("resize", soonIfOpen);
    return () => {
      cancelAnimationFrame(frame);
      document.removeEventListener("selectionchange", soon);
      document.removeEventListener("pointerdown", down, true);
      document.removeEventListener("pointerup", up, true);
      document.removeEventListener("pointercancel", up, true);
      el?.removeEventListener("scroll", soonIfOpen);
      window.removeEventListener("resize", soonIfOpen);
    };
  }, [can, read, scroller]);

  // C, with words picked and the keyboard not in a field: focus (or refocus after blur) the floating bar at the selection
  useEffect(() => {
    if (!draft) return;
    const press = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() !== "c" || e.metaKey || e.ctrlKey || e.altKey || e.shiftKey || e.repeat || composing(e)) return;
      if (focusKind(e.target) !== "page") return;
      e.preventDefault();
      setDraft((d) => (d && !d.focused ? { ...d, focused: true } : d));
      barInputRef.current?.focus({ preventScroll: true });
    };
    window.addEventListener("keydown", press);
    return () => window.removeEventListener("keydown", press);
  }, [draft]);

  // The menu over the selected words (#31799, a Labs trial): a right click on the words the bar is open for, or Shift+F10
  // / the menu key while they are selected, opens it instead of the browser's; Shift + right click keeps the browser's
  // (the desktop app has none). Only where the bar is: a selection it does not stand on keeps the browser's menu. Caught
  // on the way down to the message, so the whole-message menu (MessageActions) never opens over the bar.
  useEffect(() => {
    const el = scroller.current;
    if (!el) return;
    // the words the bar is open for when they are no longer the selection: a note is being written for them
    const draftWords = () => {
      const cur = draftRef.current;
      if (!cur || !(cur.focused || draftNoteRef.current !== "" || cur.quote.id)) return null;
      return (cur.anchor ? rangeFor(el, cur.anchor) : null) ?? cur.range;
    };
    const liveWords = () => {
      const selection = document.getSelection();
      const live = selection && !selection.isCollapsed && selection.rangeCount ? selection.getRangeAt(0) : null;
      return live && el.contains(live.commonAncestorContainer) ? live : null;
    };
    const open = (at: { x: number; y: number }) => {
      if (!draftRef.current) return false;
      setMenuAt(at);
      return true;
    };
    const onContextMenu = (e: MouseEvent) => {
      const press = pressed.current;
      pressed.current = null;
      if (!selectionMenuLab() || (e.shiftKey && !window.personaDesktop)) return;
      // From the keyboard the event has no place (0,0 in Chrome and Firefox, ui/menu-model.ts menuAtFromContext): under
      // the end of the words. From the pointer, the words selected as the button went down, never the word a Mac
      // selected under it since.
      const keyboard = e.clientX === 0 && e.clientY === 0;
      const recent = press && Date.now() - press.at < 2000 ? press : null;
      if (!keyboard && !recent) return; // a touch screen's long press: its own menus, not this one
      const words = (keyboard ? liveWords() : recent!.words) ?? draftWords();
      if (!words) return;
      const rects = words.getClientRects();
      const end = rects.length ? rects[rects.length - 1] : words.getBoundingClientRect();
      const at = keyboard ? { x: end.right, y: end.bottom } : { x: e.clientX, y: e.clientY };
      if (!keyboard && !pointIn(words, at.x, at.y)) return;
      if (!open(at)) return;
      e.preventDefault();
      e.stopPropagation();
      const cur = draftRef.current;
      const selection = document.getSelection();
      if (recent?.words && cur && !cur.focused && selection && !(selection.rangeCount && sameRange(selection.getRangeAt(0), recent.words))) {
        selection.removeAllRanges();
        selection.addRange(recent.words);
      }
    };
    // a browser that sends no contextmenu for these keys
    const onKey = (e: KeyboardEvent) => {
      if (!isContextKey(e) || !selectionMenuLab() || focusKind(e.target) !== "page") return;
      const words = liveWords() ?? draftWords();
      if (!words) return;
      const rects = words.getClientRects();
      const end = rects.length ? rects[rects.length - 1] : words.getBoundingClientRect();
      if (open({ x: end.right, y: end.bottom })) e.preventDefault();
    };
    el.addEventListener("contextmenu", onContextMenu, true);
    window.addEventListener("keydown", onKey);
    return () => {
      el.removeEventListener("contextmenu", onContextMenu, true);
      window.removeEventListener("keydown", onKey);
    };
  }, [scroller]);

  const selectionQuoteId = useCallback(
    (cur: SelectionDraft, note: string) => {
      if (!key || cur.quote.cancelled) return;
      if (cur.quote.id) return cur.quote.id;
      // The selection is the user's quote even if translation or streaming replaced the DOM before Save.
      const q = textQuote(cur.text, cur.anchor ?? undefined);
      if (note) q.comment!.body = note;
      // write = false: note was already written in the floating bar; focus never jumps to the bottom composer
      return cur.quote.id = addQuote(key, q, false);
    },
    [key],
  );

  const saveDraft = (note: string) => {
    const cur = draftRef.current;
    if (!cur) return;
    const id = selectionQuoteId(cur, note);
    if (id) setNote(key, id, note, true);
    document.getSelection()?.removeAllRanges();
    closeDraft();
  };

  // Saved with Enter or ✓, the words go on in the message box (the owner, 2026-12-02): with a pointer the composer takes
  // the focus once the bar has gone, its caret at the end. A touch screen keeps its keyboard down, and a comment left by
  // clicking elsewhere (keepDraft) leaves the focus where that click put it.
  const typeOn = () => {
    if (!hasFinePointer()) return;
    requestAnimationFrame(() => {
      if (!focusComposer()) return;
      const el = document.activeElement;
      if (el instanceof HTMLTextAreaElement) el.setSelectionRange(el.value.length, el.value.length);
      else if (el instanceof HTMLElement && el.isContentEditable) {
        const selection = document.getSelection();
        selection?.selectAllChildren(el);
        selection?.collapseToEnd();
      }
    });
  };

  const keepDraft = () => {
    const note = draftNoteRef.current.trim();
    if (note || draftRef.current?.quote.id) saveDraft(note);
    else closeDraft();
  };

  const cancelDraft = () => {
    const cur = draftRef.current;
    if (cur) {
      cur.quote.cancelled = true;
      if (cur.quote.id) removeQuote(key, cur.quote.id);
    }
    document.getSelection()?.removeAllRanges();
    closeDraft();
  };

  const selectionQuote = draft?.quote.id ? list.find((q) => q.id === draft.quote.id) : undefined;
  useEffect(() => {
    if (draft?.quote.id && !selectionQuote) closeDraft();
  }, [draft, selectionQuote, closeDraft]);

  // ── the lit words ──
  const draftRange = draft?.range;
  const draftAnchor = draft?.anchor;
  // An attachment can create a numbered quote while its draft is still open.
  const draftMarkId = selectionQuote?.comment?.anchor ? (selectionQuote.id ?? null) : null;
  // The same marks keep the same array: a note being written changes the quote list on every key (drafts.ts setNote),
  // not where any mark is, and a new array would measure every mark again, laying the page out on each key (#36790).
  const lastMarks = useRef<{ id: string | null; n: number; target: TextAnchor | Range }[]>([]);
  const marks = useMemo(() => {
    let n = 0;
    const out: { id: string | null; n: number; target: TextAnchor | Range }[] = [];
    for (const q of list) {
      if (!q.comment) continue;
      n++;
      if (q.comment.anchor && q.id) out.push({ id: q.id, n, target: q.comment.anchor });
    }
    if (draftRange && !draftMarkId) out.push({ id: null, n: 0, target: draftAnchor ?? draftRange });
    const prev = lastMarks.current;
    if (prev.length === out.length && prev.every((m, i) => m.id === out[i].id && m.n === out[i].n && m.target === out[i].target)) return prev;
    lastMarks.current = out;
    return out;
  }, [list, draftRange, draftAnchor, draftMarkId]);
  const selectionNumber = useMemo(() => {
    const comments = list.filter((q) => q.comment);
    return selectionQuote ? comments.indexOf(selectionQuote) + 1 : comments.length + 1;
  }, [list, selectionQuote]);
  const [boxes, setBoxes] = useState<Box[]>([]);
  const [flash, setFlash] = useState<string | null>(null);
  const flashNow = useRef(flash);
  flashNow.current = flash;
  const flashTimer = useRef<number | undefined>(undefined);
  const nativeHighlight = useMemo(() => supportsCustomHighlight(), []);
  const [highlightOwner] = useState(() => Symbol());
  const rangesNow = useRef(new Map<string | null, Range>());
  const recoveredRange = useRef<Range | undefined>(undefined);

  const syncCustomHighlights = useCallback(
    (activeFlash: string | null) => {
      if (!nativeHighlight) return;
      const base: Range[] = [];
      const draft: Range[] = [];
      const pulsed: Range[] = [];
      for (const [id, range] of rangesNow.current) {
        if (id !== null && id === activeFlash) pulsed.push(range);
        // The open draft (id null, or the quote an attachment numbered) keeps its own highlight: the browser selection
        // usually still lies on it, and the flash's light text under the selection's pale fill was unreadable.
        else if (id === draftMarkId) draft.push(range);
        else base.push(range);
      }
      if (activeFlash && recoveredRange.current && getQuotes(key).list.some((q) => q.id === activeFlash)) pulsed.push(recoveredRange.current);
      setInstanceHighlights(highlightOwner, base, pulsed, draft);
    },
    [highlightOwner, nativeHighlight, key, draftMarkId],
  );

  // Close the pin editor if its comment was removed from elsewhere (e.g. composer popover).
  const editingQuote = useMemo(() => {
    if (!editingPin) return null;
    let n = 0;
    for (const q of list) {
      if (!q.comment) continue;
      n++;
      if (q.id === editingPin.id) return { quote: q, n };
    }
    return null;
  }, [editingPin, list]);

  useEffect(() => {
    if (editingPin && !editingQuote) setEditingPin(null);
  }, [editingPin, editingQuote]);

  const measure = useCallback(() => {
    const el = scroller.current;
    if (!el) return;
    const base = el.getBoundingClientRect();
    const out: Box[] = [];
    const nextRanges = new Map<string | null, Range>();
    for (const m of marks) {
      const range = m.target instanceof Range ? m.target : rangeFor(el, m.target);
      if (!range || range.collapsed || !el.contains(range.commonAncestorContainer)) continue;
      nextRanges.set(m.id, range);
      if (m.id === null && nativeHighlight) continue;
      const rects = Array.from(range.getClientRects?.() ?? [])
        .filter((r) => r.width > 0 && r.height > 0)
        .map((r) => ({ x: Math.round(r.left - base.left + el.scrollLeft), y: Math.round(r.top - base.top + el.scrollTop), w: Math.round(r.width), h: Math.round(r.height) }));
      if (rects.length) out.push({ id: m.id, n: m.n, rects });
    }
    rangesNow.current = nextRanges;
    syncCustomHighlights(flashNow.current);
    setBoxes((prev) => (JSON.stringify(prev) === JSON.stringify(out) ? prev : out));
  }, [marks, nativeHighlight, scroller, syncCustomHighlights]);

  useEffect(() => {
    syncCustomHighlights(flash);
  }, [flash, syncCustomHighlights]);

  useEffect(() => {
    return () => {
      window.clearTimeout(flashTimer.current);
      flashTimer.current = undefined;
      rangesNow.current = new Map();
      if (nativeHighlight) clearInstanceHighlights(highlightOwner);
    };
  }, [highlightOwner, nativeHighlight]);

  // Passive effect so ancestor refs (ChatView's ref={scrollRef} wrapping CommentMarks) are attached before measuring.
  useEffect(() => {
    if (!marks.length) {
      rangesNow.current = new Map();
      window.clearTimeout(flashTimer.current);
      flashTimer.current = undefined;
      setFlash((f) => (f ? null : f));
      syncCustomHighlights(null);
      setBoxes((prev) => (prev.length ? [] : prev));
      return;
    }
    measure();
    const el = scroller.current;
    const content = el?.firstElementChild;
    if (!el || !content) return;
    let frame = 0;
    const soon = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(measure);
    };
    const mutations = new MutationObserver(soon);
    mutations.observe(content, { childList: true, subtree: true, characterData: true });
    const sizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(soon);
    sizes?.observe(content);
    sizes?.observe(el);
    return () => {
      cancelAnimationFrame(frame);
      mutations.disconnect();
      sizes?.disconnect();
    };
  }, [marks, measure, scroller, syncCustomHighlights]);

  // Find the message even if the transcript has only mounted its placeholder. Then resolve against the current text.
  const navigationNow = useRef({ measure, jump });
  navigationNow.current = { measure, jump };
  useEffect(
    () =>
      onJumpToComment((id) => {
        const find = () => getQuotes(key).list.find((q) => q.id === id);
        const quote = find();
        if (!quote?.comment || !visitMessage) return false;
        const anchor = quote.comment.anchor;
        visitMessage(anchor, (range) => {
          recoveredRange.current = anchor ? undefined : range;
          navigationNow.current.measure();
          clearSelectionOver(rangesNow.current.get(id) ?? recoveredRange.current);
          window.clearTimeout(flashTimer.current);
          setFlash(id);
          flashTimer.current = window.setTimeout(() => {
            recoveredRange.current = undefined;
            setFlash(null);
          }, FLASH_MS);
        }, () => find()?.text === quote.text, quote.text);
        return true;
      }),
    [key, visitMessage],
  );

  useEffect(() => {
    if (can) return;
    closeDraft();
    setEditingPin(null);
  }, [can, closeDraft]);

  const openPin = (id: string, e: React.MouseEvent<HTMLButtonElement>) => {
    if (!can || editingPinRef.current?.id === id) return;
    keepDraft();
    syncBounds();
    // Previous pin edits are already live-persisted. Escape restores this pin's note and images.
    const nextQuote = list.find((q) => q.id === id);
    const r = e.currentTarget.getBoundingClientRect();
    setEditingPin({ id, rect: { x: r.right, top: r.top, bottom: r.bottom }, originalBody: nextQuote?.comment?.body ?? "", originalImages: nextQuote?.images });
  };

  const jumpToDraft = useCallback(() => {
    const el = scroller.current;
    const cur = draftRef.current;
    if (!el || !cur) return;
    const liveRange =
      (cur.anchor ? rangeFor(el, cur.anchor) : null) ??
      (cur.range.startContainer.isConnected && cur.range.endContainer.isConnected ? cur.range : null);
    if (liveRange) {
      if (navigationNow.current.jump) {
        navigationNow.current.jump(liveRange, -el.clientHeight / 3);
      } else {
        const target =
          liveRange.startContainer.nodeType === Node.ELEMENT_NODE
            ? (liveRange.startContainer as Element)
            : liveRange.startContainer.parentElement;
        target?.scrollIntoView?.({ block: "center", behavior: scrollBehavior() });
      }
    }
    requestAnimationFrame(reposition);
  }, [scroller, reposition]);

  const jumpToPin = useCallback(
    (id: string) => {
      if (!visitMessage || !jumpToComment(id)) {
        const el = scroller.current;
        const btn = el
          ? [...el.querySelectorAll<HTMLElement>("[data-comment-pin-id]")].find((node) => node.dataset.commentPinId === id)
          : null;
        btn?.scrollIntoView?.({ block: "center", behavior: scrollBehavior() });
      }
      requestAnimationFrame(reposition);
    },
    [scroller, reposition, visitMessage],
  );

  return (
    <>
      {boxes.length > 0 && (
        <div className="pointer-events-none absolute top-0 left-0 h-0 w-full" data-comment-marks>
          {boxes.map(({ id, n, rects }) => {
            const last = rects[rects.length - 1];
            const isDraft = id === draftMarkId;
            return (
              <div key={id ?? "draft"} data-comment-mark={n || undefined} data-comment-draft={isDraft ? "" : undefined}>
                {!nativeHighlight &&
                  rects.map((r, i) => (
                    <span
                      key={i}
                      data-comment-rect
                      className={cx("absolute rounded-[3px] transition-shadow duration-300", id !== null && flash === id && "shadow-[0_0_0_2px_var(--accent)]")}
                      style={{
                        left: r.x - 1, top: r.y, width: r.w + 2, height: r.h,
                        // The overlay paints above the glyphs. Keep the fill faint and mark its edge.
                        backgroundColor: `color-mix(in srgb, var(--accent-ink) ${isDraft ? 12 : 8}%, transparent)`,
                        borderBottom: "2px solid var(--accent-ink)",
                      }}
                    />
                  ))}
                {id !== null && (
                  <button
                    type="button"
                    tabIndex={-1}
                    data-comment-pin={n}
                    data-comment-pin-id={id}
                    aria-label={t("chat-comments.comment_n", { n })}
                    onClick={(e) => openPin(id, e)}
                    className="pointer-events-auto absolute flex cursor-pointer items-center justify-center rounded-full"
                    // like a footnote mark: after the words, a little above their line
                    style={{ left: last.x + last.w - 2, top: last.y - DOT / 2, width: DOT, height: DOT }}
                  >
                    <NumberDot n={n} />
                  </button>
                )}
              </div>
            );
          })}
        </div>
      )}
      {draft && !editingPin && (
        <CommentBarOverlay
          anchor={draft.rect}
          bounds={scrollerBounds}
          number={selectionNumber}
          context={draft.text}
          selectionText={draft.text}
          selectionRange={draft.range}
          onSideQuestion={chat?.sideQuestion ? () => applySelection(true) : undefined}
          onShareImage={chat?.shareSelection ? shareDraftSelection : undefined}
          onTranslateSelection={canCheckTranslation && translationAvailableFor === capabilityKey ? translateSelection : undefined}
          inputRef={barInputRef}
          autoFocus={draft.focused}
          shortcutHint="C"
          ignoreOutside={isCommentPin}
          onInputFocus={() => setDraft((d) => (d && !d.focused ? { ...d, focused: true } : d))}
          onInputBlur={() => setDraft((d) => (d && d.focused ? { ...d, focused: false } : d))}
          onJumpToSource={draft.rect ? undefined : jumpToDraft}
          onDraftChange={(next) => {
            draftNoteRef.current = next;
            if (draft.quote.id) setNote(key, draft.quote.id, next, true);
          }}
          images={selectionQuote?.images}
          onAddImages={onAddImages && ((files, signal) => {
            setDraft((d) => d && !d.focused ? { ...d, focused: true } : d);
            return onAddImages(() => {
              const current = draftRef.current;
              return selectionQuoteId(draft, current?.quote === draft.quote ? draftNoteRef.current : "");
            }, files, signal);
          })}
          onRemoveImage={(id) => {
            if (draft.quote.id) setCommentImages(key, draft.quote.id, (images) => images.filter((image) => image.id !== id));
          }}
          onSave={(note) => {
            saveDraft(note);
            typeOn();
          }}
          onCancel={cancelDraft}
          onDismiss={keepDraft}
          onYield={keepDraft}
          menuAt={menuAt}
          onMenuClose={() => setMenuAt(null)}
          ariaLabel={t("chat-comments.note_label", { n: selectionNumber })}
        />
      )}
      {editingPin && editingQuote && (
        <CommentBarOverlay
          key={editingPin.id}
          anchor={editingPin.rect}
          bounds={scrollerBounds}
          number={editingQuote.n}
          context={editingQuote.quote.text}
          initialValue={editingPin.originalBody}
          images={editingQuote.quote.images}
          onAddImages={onAddImages && ((files, signal) => onAddImages(editingPin.id, files, signal))}
          onRemoveImage={(id) => setCommentImages(key, editingPin.id, (images) => images.filter((image) => image.id !== id))}
          autoFocus
          captureEscape
          ignoreOutside={isCommentPin}
          onJumpToSource={editingPin.rect ? undefined : () => jumpToPin(editingPin.id)}
          onDraftChange={(next) => {
            if (key) setNote(key, editingPin.id, next, true);
          }}
          onSave={(body) => {
            if (key) setNote(key, editingPin.id, body, true);
            setEditingPin(null);
            typeOn();
          }}
          onCancel={() => {
            if (key) cancelNote(key, editingPin.id, editingPin.originalBody, editingPin.originalImages);
            setEditingPin(null);
          }}
          onDismiss={() => setEditingPin(null)}
          onYield={() => setEditingPin(null)}
          onDelete={() => {
            if (key) removeQuote(key, editingPin.id);
            setEditingPin(null);
          }}
          ariaLabel={t("chat-comments.note_label", { n: editingQuote.n })}
        />
      )}
    </>
  );
}
