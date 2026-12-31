// Share-Image Studio (#9469, #26108, #26357): dual-column publication workbench for exporting chat turns or rich DOM
// excerpts as 2×/3× PNGs with smart redaction, irreversible solid/mosaic masking, custom blocked terms, 4 watermarks,
// live drag-to-highlight/mask brush with undo/redo, 4 dual-theme surfaces, and pure official Persona brand footers.
// Loaded lazily on first user intent through views/shell/chat/share-image.ts (zero bytes on FIRST_SCREEN_BUDGET).
import "../../chat/share-image-studio.css";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../../i18n";
import { useCanPickMessages } from "./message-action-model";
import { errorText, imageURL } from "../../../lib/api";
import { hasPendingSigns } from "../../../lib/url-sign";
import { SignedImg } from "../../../ui/SignedImg";
import { useCloseOnBack } from "../../../lib/back-close";
import type { ForwardChat, ForwardPick } from "../../../lib/forward";
import { forwardDraftOf } from "../../../lib/forward-draft";
import { managerOf, useRoster } from "../../../lib/managers";
import { useComposition } from "../../../lib/ime";
import { agentLabel } from "../../../lib/mentions";
import { exportMessages, exportSubtitle, pageHeight, pagePlan, singleImageScale, type ExportMessage, type Slice } from "../../../lib/pick-export";
import type { ShareImageSelectionSource, ShareImageSource } from "../../../lib/share-image";
import {
  anonymizeSpeaker,
  loadSavedRedactTerms,
  parseRedactTermsInput,
  saveRedactTerms,
} from "../../../lib/share-redact";
import { getSession } from "../../../lib/store";
import { SCHEME_ATTR } from "../../../lib/terminal-scheme-attr";
import { SessionMark } from "../../../ui/AgentMark";
import { CardConversation, CardExportMode, CardItem } from "../../../ui/AssistantCard";
import { Button, copyText, cx, IconButton, Spinner, toast } from "../../../ui/atoms";
import { Icon } from "../../../ui/icons";
import { Markdown } from "../../../ui/Markdown";
import { useEscapeClose, useModalFocus } from "../../../ui/overlay";
import { ReplyPicturesExport } from "../../../ui/ReplyImages";
import { useDark } from "../../../ui/use-dark";
import { PersonaAvatar, usePersona } from "../../assistant/Persona";
import { ViewMarkdownRenderer } from "../../extensions/ViewBody";
import { ViewMarkdown } from "../../extensions/ViewMarkdown";
import {
  annotateShareBlocks,
  applyCanvasDeletions,
  buildSharePlainText,
  canApplyCanvasDeletion,
  extractMaskOnceFragments,
  extractTextRemovalOpsFromRange,
  processShareCardDom,
  type ShareDomStats,
  type ShareRemovedTextOp,
} from "../../chat/share-image-dom";
import { checkImageClipboardAvailability, copyExportedImage } from "../../chat/share-image-clipboard";
import { FixedTextScale } from "../../../ui/text-scale-factor";
import {
  clampShareWidth,
  clearSavedRedactTerms,
  clearSharePrefs,
  DEFAULT_SHARE_PREFS,
  DEFAULT_SHARE_WIDTH,
  loadSharePrefs,
  MIN_SHARE_WIDTH,
  saveSharePrefs,
  SHARE_WIDTH_PRESETS,
  SHARE_WIDTH_SLIDER_MAX,
  SHARE_WIDTH_SLIDER_MIN,
  type ShareBrushMode,
  type ShareFooterLayout,
  type ShareHighlight,
  type ShareHighlightColor,
  type ShareHighlightStyle,
  type SharePagingMode,
  type ShareStudioPrefs,
  type ShareSurface,
  type ShareThemeMode,
  type ShareWatermarkStrength,
  type ShareWatermarkStyle,
  type ShareWidthMode,
  type ShareWidthPreset,
} from "../../chat/share-image-prefs";
import {
  HIGHLIGHT_COLORS,
  HIGHLIGHT_STYLES,
  resolveFooterLayout,
  ShareBrandFooter,
  ShareHighlightPopover,
  ShareWatermarkLayer,
} from "../../chat/ShareImageParts";

export type {
  ShareBrushMode,
  ShareFooterLayout,
  ShareHighlight,
  ShareHighlightColor,
  ShareHighlightStyle,
  SharePagingMode,
  ShareRemovedTextOp,
  ShareStudioPrefs,
  ShareSurface,
  ShareThemeMode,
  ShareWatermarkStrength,
  ShareWatermarkStyle,
  ShareWidthMode,
  ShareWidthPreset,
};

/** Canvas width presets (CSS px): mobile (390), standard (640), and wide (840). */
export const WIDTH_PRESETS: Record<ShareWidthPreset, number> = SHARE_WIDTH_PRESETS;
/** Default compact card width, in CSS px. */
export const WIDTH = DEFAULT_SHARE_WIDTH;
export { clampShareWidth, MIN_SHARE_WIDTH, SHARE_WIDTH_SLIDER_MAX, SHARE_WIDTH_SLIDER_MIN };

const GAP = 15;
const FOOT_GAP = 18;
const EXIT_UNMOUNT_MS = 220;
const MAX_UNDO_STEPS = 40;
const USER_BUBBLE = "max-w-full rounded-[12px] bg-user-bubble px-3.5 py-2.5 whitespace-pre-wrap text-ink [overflow-wrap:anywhere]";
const EMPTY_PICKS: readonly ForwardPick[] = [];
const EMPTY_STATS: ShareDomStats = {
  counts: { secrets: 0, pii: 0, networkPaths: 0, custom: 0 },
  total: 0,
  active: 0,
  exempt: 0,
  appliedMatches: [],
};

interface AnnotationSnapshot {
  highlights: ShareHighlight[];
  manualTerms: string[];
  customTerms: string[];
  exemptIds: string[];
  removedBlockIds: string[];
  removedTextOps: ShareRemovedTextOp[];
}

interface DeleteHoverRect {
  blockId: string;
  left: number;
  top: number;
  width: number;
  height: number;
}

function lerpStops(x: number, stops: readonly (readonly [number, number])[]): number {
  const first = stops[0]!;
  if (x <= first[0]) return first[1];
  for (let i = 1; i < stops.length; i++) {
    const prev = stops[i - 1]!;
    const curr = stops[i]!;
    if (x <= curr[0]) {
      const t = (x - prev[0]) / (curr[0] - prev[0]);
      return prev[1] + (curr[1] - prev[1]) * t;
    }
  }
  return stops[stops.length - 1]![1];
}

const OUTER_PAD_STOPS: readonly (readonly [number, number])[] = [[320, 18], [390, 22], [640, 28], [840, 32], [1200, 36]];
const CARD_PAD_X_STOPS: readonly (readonly [number, number])[] = [[320, 16], [390, 20], [640, 26], [840, 30], [1200, 36]];
const CARD_PAD_TOP_STOPS: readonly (readonly [number, number])[] = [[320, 18], [390, 20], [640, 24], [840, 26], [1200, 28]];
const CARD_PAD_BOTTOM_STOPS: readonly (readonly [number, number])[] = [[320, 14], [390, 16], [640, 18], [840, 20], [1200, 22]];
const WM_CENTER_REM_STOPS: readonly (readonly [number, number])[] = [[320, 1.8], [390, 2.0], [640, 2.75], [840, 3.2], [1200, 3.6]];

export interface SheetMetrics {
  canvasWidth: number;
  outerPad: number;
  cardPadX: number;
  cardPadTop: number;
  cardPadBottom: number;
  wmCenterRem: number;
  contentWidth: number;
  verticalChrome: number;
}

/** Computes smooth outer frame and card padding for any continuous canvas width (`>= 320px`, no upper cap). */
export function sheetMetrics(width: number, surface: ShareSurface): SheetMetrics {
  const canvasWidth = clampShareWidth(width);
  const plain = surface === "plain";
  const outerPad = plain ? 0 : Math.round(lerpStops(canvasWidth, OUTER_PAD_STOPS));
  const cardPadX = Math.round(lerpStops(canvasWidth, CARD_PAD_X_STOPS));
  const cardPadTop = Math.round(lerpStops(canvasWidth, CARD_PAD_TOP_STOPS));
  const cardPadBottom = Math.round(lerpStops(canvasWidth, CARD_PAD_BOTTOM_STOPS));
  const wmCenterRem = Number(lerpStops(canvasWidth, WM_CENTER_REM_STOPS).toFixed(2));
  return {
    canvasWidth,
    outerPad,
    cardPadX,
    cardPadTop,
    cardPadBottom,
    wmCenterRem,
    contentWidth: Math.max(160, canvasWidth - outerPad * 2 - cardPadX * 2),
    verticalChrome: outerPad * 2 + cardPadTop + cardPadBottom,
  };
}

/** Proportional fit-to-stage preview scale (1 when the card fits inside the stage without clipping). */
export function computeStageScale(canvasWidth: number, stageInnerWidth: number): number {
  if (stageInnerWidth <= 0 || canvasWidth <= 0) return 1;
  return canvasWidth > stageInnerWidth ? Math.max(0.1, stageInnerWidth / canvasWidth) : 1;
}

/** Sharp on every screen: 2× or 3×. */
function scaleNow(): number {
  return Math.min(3, Math.max(2, Math.round(typeof devicePixelRatio === "number" ? devicePixelRatio : 2)));
}

function selectionTimestampIso(ts: string | number | undefined): string | undefined {
  if (typeof ts === "number" && Number.isFinite(ts)) return new Date(ts).toISOString();
  if (typeof ts === "string" && ts.trim()) return ts;
  return undefined;
}

export interface ExportImageProps {
  open?: boolean;
  source: ShareImageSource;
  onClose: () => void;
}

export function ExportImage({ open = true, source, onClose }: ExportImageProps) {
  const canPick = useCanPickMessages();
  // Persisted browser-local preferences (auto-restored across opens; reset clears cache).
  const [prefs, setPrefs] = useState<ShareStudioPrefs>(() => loadSharePrefs());
  const [customTerms, setCustomTerms] = useState<string[]>(() => loadSavedRedactTerms());

  // Session-only state (fresh on every Studio open).
  const [include, setIncludeState] = useState(() => source.initialInclude ?? source.kind === "messages");
  const [expandEdges, setExpandEdges] = useState(false);
  const [brushMode, setBrushMode] = useState<ShareBrushMode>("highlight");
  const [highlights, setHighlights] = useState<ShareHighlight[]>([]);
  const [manualTerms, setManualTerms] = useState<string[]>([]);
  const [exemptIds, setExemptIds] = useState<Set<string>>(() => new Set());
  const [removedBlockIds, setRemovedBlockIds] = useState<string[]>([]);
  const [removedTextOps, setRemovedTextOps] = useState<ShareRemovedTextOp[]>([]);
  const [deleteHover, setDeleteHover] = useState<DeleteHoverRect | null>(null);
  const [undoStack, setUndoStack] = useState<AnnotationSnapshot[]>([]);
  const [redoStack, setRedoStack] = useState<AnnotationSnapshot[]>([]);
  const [termInput, setTermInput] = useState("");
  const termIme = useComposition();
  const [hlPopover, setHlPopover] = useState<{ text: string; left: number; top: number } | null>(null);
  const [dragWidth, setDragWidth] = useState<number | null>(null);
  const [dragSide, setDragSide] = useState<"left" | "right" | null>(null);
  const [widthDraft, setWidthDraft] = useState(() => String(prefs.canvasWidth));
  const [stageInnerWidth, setStageInnerWidth] = useState(0);
  const [sheetHeight, setSheetHeight] = useState(0);

  const [messages, setMessages] = useState<ExportMessage[] | null>(null);
  const [failed, setFailed] = useState<string | null>(null);
  const [attempt, setAttempt] = useState(0);
  const [stats, setStats] = useState<ShareDomStats>(EMPTY_STATS);
  const [pageCount, setPageCount] = useState(1);
  const [exporting, setExporting] = useState<"copy" | "download" | null>(null);

  const [download, setDownload] = useState<string[] | "failed" | null>(null);
  const pendingDownload = useRef<AbortController | null>(null);

  const modalRef = useRef<HTMLDivElement>(null);
  const stageScrollRef = useRef<HTMLDivElement>(null);
  const sourceRef = useRef<HTMLDivElement>(null);
  const sheetRef = useRef<HTMLDivElement>(null);
  const cardRef = useRef<HTMLDivElement>(null);
  const previewBodyRef = useRef<HTMLDivElement>(null);
  const brushOverlayRef = useRef<HTMLDivElement>(null);
  const slicesRef = useRef<Slice[][]>([]);
  const liveDraggingRef = useRef(false);
  const liveRafRef = useRef(0);
  const downPosRef = useRef<{ x: number; y: number } | null>(null);
  const dragDeletedRef = useRef(false);
  const resizeCleanupRef = useRef<(() => void) | null>(null);

  const pageDark = useDark();
  const resolvedScheme: "light" | "dark" = prefs.themeMode === "auto" ? (pageDark ? "dark" : "light") : prefs.themeMode;
  const isDark = resolvedScheme === "dark";
  const schemeAttr = prefs.themeMode === "auto" ? undefined : resolvedScheme;
  const activeWidth = dragWidth ?? prefs.canvasWidth;
  const metrics = useMemo(() => sheetMetrics(activeWidth, prefs.surface), [activeWidth, prefs.surface]);
  const previewScale = useMemo(() => computeStageScale(metrics.canvasWidth, stageInnerWidth), [metrics.canvasWidth, stageInnerWidth]);
  const isScaled = previewScale < 0.999;
  const effectiveFooterLayout = resolveFooterLayout(prefs.footerLayout, prefs.surface);
  const scale = useMemo(scaleNow, []);

  const offered = source.kind === "messages" ? source.with.length > source.without.length : Boolean(source.question);
  const canExpandEdges = source.kind === "selection" && Boolean(source.snapshot.hasPartialEdges && source.snapshot.expandedHtml);
  const activeSelectionHtml = source.kind === "selection"
    ? (canExpandEdges && expandEdges && source.snapshot.expandedHtml ? source.snapshot.expandedHtml : source.snapshot.html)
    : null;
  const picks = useMemo<readonly ForwardPick[]>(() => {
    if (source.kind === "messages") return offered && include ? source.with : source.without;
    return include && source.question ? [source.question] : EMPTY_PICKS;
  }, [source, offered, include]);
  const chat = source.chat;

  const roster = useRoster();
  const persona = usePersona();
  const brand = (roster ? managerOf(roster, roster.default)?.name : "") || persona.name;
  const agent = chat.assistant ? brand : chat.session ? agentLabel(chat.session) : "";

  const redactLabels = useMemo(() => ({
    secrets: t("chat-exportimage.label_secret"),
    pii: t("chat-exportimage.label_pii"),
    networkPaths: t("chat-exportimage.label_network"),
    custom: t("chat-exportimage.label_custom"),
    email: t("chat-exportimage.label_email"),
    phone: t("chat-exportimage.label_phone"),
    card: t("chat-exportimage.label_card"),
    id: t("chat-exportimage.label_id"),
    ip: t("chat-exportimage.label_ip"),
  }), []);

  const tooltips = useMemo(() => ({
    exempt: t("chat-exportimage.tip_exempt"),
    redact: t("chat-exportimage.tip_redact"),
    solid: t("chat-exportimage.tip_solid"),
    mosaic: t("chat-exportimage.tip_mosaic"),
    highlight: t("chat-exportimage.tip_highlight"),
  }), []);

  useModalFocus(modalRef, open);
  useEscapeClose(open, () => {
    if (hlPopover) setHlPopover(null);
    else onClose();
  });
  useCloseOnBack(open, onClose, false);

  const updatePrefs = useCallback((updater: (prev: ShareStudioPrefs) => ShareStudioPrefs) => {
    setPrefs((prev) => {
      const next = updater(prev);
      saveSharePrefs(next);
      return next;
    });
  }, []);

  const applyCanvasWidth = useCallback((nextWidth: number, syncDraft = true) => {
    const clamped = clampShareWidth(nextWidth);
    updatePrefs((p) => (p.canvasWidth === clamped ? p : { ...p, canvasWidth: clamped }));
    if (syncDraft) setWidthDraft(String(clamped));
  }, [updatePrefs]);

  const handleWidthInputChange = useCallback((e: React.ChangeEvent<HTMLInputElement>) => {
    const raw = e.target.value;
    setWidthDraft(raw);
    const trimmed = raw.trim();
    if (!trimmed) return;
    const parsed = Number.parseInt(trimmed, 10);
    if (Number.isFinite(parsed) && parsed >= MIN_SHARE_WIDTH) {
      applyCanvasWidth(parsed, false);
    }
  }, [applyCanvasWidth]);

  const commitWidthDraft = useCallback(() => {
    const parsed = Number.parseInt(widthDraft.trim(), 10);
    if (Number.isFinite(parsed)) {
      applyCanvasWidth(parsed, true);
    } else {
      setWidthDraft(String(prefs.canvasWidth));
    }
  }, [widthDraft, applyCanvasWidth, prefs.canvasWidth]);

  // Measure the left preview stage width so wide cards scale proportionally to fit without horizontal clipping.
  const measureStageWidth = useCallback(() => {
    const el = stageScrollRef.current;
    if (!el) return;
    const cs = getComputedStyle(el);
    const padX = (Number.parseFloat(cs.paddingLeft) || 0) + (Number.parseFloat(cs.paddingRight) || 0);
    const avail = Math.floor(el.clientWidth - padX);
    setStageInnerWidth(avail > 0 ? avail : 0);
  }, []);

  const measureSheetHeight = useCallback(() => {
    const el = sheetRef.current;
    if (!el) return;
    const h = el.offsetHeight;
    if (h > 0) setSheetHeight(h);
  }, []);

  useEffect(() => {
    if (!open) return;
    measureStageWidth();
    const el = stageScrollRef.current;
    if (!el) return;
    if (typeof ResizeObserver !== "undefined") {
      const ro = new ResizeObserver(measureStageWidth);
      ro.observe(el);
      return () => ro.disconnect();
    }
    window.addEventListener("resize", measureStageWidth);
    return () => window.removeEventListener("resize", measureStageWidth);
  }, [open, measureStageWidth]);

  useEffect(() => {
    if (!open || !messages || failed) return;
    measureSheetHeight();
    const el = sheetRef.current;
    if (!el || typeof ResizeObserver === "undefined") return;
    const ro = new ResizeObserver(measureSheetHeight);
    ro.observe(el);
    return () => ro.disconnect();
  }, [open, messages, failed, measureSheetHeight]);

  // Clean up any in-flight stage-edge drag listeners if the dialog closes or unmounts mid-drag.
  useEffect(() => () => {
    resizeCleanupRef.current?.();
  }, []);

  const startEdgeResize = useCallback((side: "left" | "right", e: React.PointerEvent<HTMLDivElement>) => {
    if (e.button !== 0 || resizeCleanupRef.current) return;
    e.preventDefault();
    e.stopPropagation();
    const target = e.currentTarget;
    if (side === "right") target.focus({ preventScroll: true });
    const pointerId = e.pointerId;
    const startX = e.clientX;
    const startWidth = activeWidth;
    const startScale = previewScale > 0 ? previewScale : 1;
    const sign = side === "right" ? 1 : -1;
    let currentWidth = startWidth;

    try {
      target.setPointerCapture(pointerId);
    } catch {
      // Synthetic events or unsupported browsers still receive window pointer events.
    }

    document.body.style.cursor = "ew-resize";
    document.body.style.userSelect = "none";
    setDragSide(side);
    setDragWidth(startWidth);

    const onMove = (ev: PointerEvent) => {
      if (ev.pointerId !== pointerId) return;
      const next = clampShareWidth(startWidth + (sign * (ev.clientX - startX) * 2) / startScale);
      if (next === currentWidth) return;
      currentWidth = next;
      setDragWidth(next);
      setWidthDraft(String(next));
    };

    const stop = (ev?: PointerEvent) => {
      if (ev && ev.pointerId !== pointerId) return;
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", stop);
      window.removeEventListener("pointercancel", stop);
      resizeCleanupRef.current = null;
      document.body.style.removeProperty("cursor");
      document.body.style.removeProperty("user-select");
      setDragSide(null);
      setDragWidth(null);
      if (ev?.type === "pointerup") {
        if (currentWidth !== startWidth) applyCanvasWidth(currentWidth, true);
      } else {
        setWidthDraft(String(startWidth));
      }
    };

    resizeCleanupRef.current = () => stop();
    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", stop);
    window.addEventListener("pointercancel", stop);
  }, [activeWidth, previewScale, applyCanvasWidth]);

  const handleResizeKeyDown = useCallback((e: React.KeyboardEvent<HTMLDivElement>) => {
    const step = e.shiftKey ? 50 : 10;
    if (e.key === "ArrowRight") {
      e.preventDefault();
      applyCanvasWidth(activeWidth + step);
    } else if (e.key === "ArrowLeft") {
      e.preventDefault();
      applyCanvasWidth(activeWidth - step);
    } else if (e.key === "Home") {
      e.preventDefault();
      applyCanvasWidth(MIN_SHARE_WIDTH);
    }
  }, [activeWidth, applyCanvasWidth]);

  const syncTermsStorage = useCallback((terms: readonly string[], remember: boolean) => {
    if (remember && terms.length > 0) saveRedactTerms(terms);
    else clearSavedRedactTerms();
  }, []);

  const makeSnapshot = useCallback((): AnnotationSnapshot => ({
    highlights: highlights.map((h) => ({ ...h })),
    manualTerms: [...manualTerms],
    customTerms: [...customTerms],
    exemptIds: [...exemptIds],
    removedBlockIds: [...removedBlockIds],
    removedTextOps: removedTextOps.map((op) => ({ ...op })),
  }), [highlights, manualTerms, customTerms, exemptIds, removedBlockIds, removedTextOps]);

  const pushUndo = useCallback(() => {
    const snap = makeSnapshot();
    setUndoStack((prev) => {
      const next = [...prev, snap];
      return next.length > MAX_UNDO_STEPS ? next.slice(next.length - MAX_UNDO_STEPS) : next;
    });
    setRedoStack([]);
  }, [makeSnapshot]);

  const applySnapshot = useCallback((snap: AnnotationSnapshot) => {
    setHighlights(snap.highlights.map((h) => ({ ...h })));
    setManualTerms([...snap.manualTerms]);
    setCustomTerms([...snap.customTerms]);
    setExemptIds(new Set(snap.exemptIds));
    setRemovedBlockIds([...snap.removedBlockIds]);
    setRemovedTextOps(snap.removedTextOps.map((op) => ({ ...op })));
    setDeleteHover(null);
    syncTermsStorage(snap.customTerms, prefs.rememberTerms);
    setHlPopover(null);
  }, [prefs.rememberTerms, syncTermsStorage]);

  const performUndo = useCallback(() => {
    if (undoStack.length === 0) return;
    const prev = undoStack[undoStack.length - 1]!;
    const current = makeSnapshot();
    setUndoStack((s) => s.slice(0, -1));
    setRedoStack((s) => [...s, current]);
    applySnapshot(prev);
    toast(t("chat-exportimage.undone"), "info");
  }, [undoStack, makeSnapshot, applySnapshot]);

  const performRedo = useCallback(() => {
    if (redoStack.length === 0) return;
    const next = redoStack[redoStack.length - 1]!;
    const current = makeSnapshot();
    setRedoStack((s) => s.slice(0, -1));
    setUndoStack((s) => [...s, current]);
    applySnapshot(next);
    toast(t("chat-exportimage.redone"), "info");
  }, [redoStack, makeSnapshot, applySnapshot]);

  // Keyboard shortcuts for Undo / Redo (never intercepting inside inputs/textareas/contentEditable).
  useEffect(() => {
    if (!open) return;
    const onKeyDown = (e: KeyboardEvent) => {
      const activeEl = document.activeElement;
      const inField = activeEl instanceof HTMLElement && (
        activeEl.tagName === "INPUT" ||
        activeEl.tagName === "TEXTAREA" ||
        activeEl.isContentEditable
      );
      if (inField || e.altKey) return;
      const mod = e.metaKey || e.ctrlKey;
      if (!mod) return;
      const k = e.key.toLowerCase();
      if (k === "z" && !e.shiftKey) {
        e.preventDefault();
        performUndo();
      } else if ((k === "z" && e.shiftKey) || k === "y") {
        e.preventDefault();
        performRedo();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    return () => window.removeEventListener("keydown", onKeyDown);
  }, [open, performUndo, performRedo]);

  // Close highlight popover on outside mousedown.
  useEffect(() => {
    if (!hlPopover) return;
    const onDown = (e: MouseEvent) => {
      const target = e.target instanceof Element ? e.target : null;
      if (target?.closest("[data-share-hl-popover]") || target?.closest(".quote-hl")) return;
      setHlPopover(null);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [hlPopover]);

  const setInclude = (on: boolean) => {
    if (source.kind === "messages" && source.onIncludeChange?.(on) === false) return;
    setIncludeState(on);
  };

  // 1. Load full message bodies (resolving any hub-paged items).
  useEffect(() => {
    if (!open) return;
    let live = true;
    setFailed(null);
    if (picks.length === 0) {
      setMessages([]);
      return;
    }
    setMessages(null);
    exportMessages(picks.map((p) => forwardDraftOf(chat, p))).then(
      (m) => { if (live) setMessages(m); },
      (e: unknown) => { if (live) setFailed(errorText(e)); },
    );
    return () => { live = false; };
  }, [open, picks, chat, attempt]);

  const subtitleMessages = useMemo(() => {
    if (!messages) return [];
    if (source.kind !== "selection") return messages;
    const tsIso = selectionTimestampIso(source.ts);
    return tsIso ? [...messages, { id: "__selection_ts", role: "persona" as const, author: "", text: "", time: tsIso, images: [] }] : messages;
  }, [messages, source]);

  const subtitleText = useMemo(
    () => exportSubtitle(subtitleMessages, prefs.anonSender ? "" : agent),
    [subtitleMessages, prefs.anonSender, agent],
  );

  const speakerLabels = useMemo(() => ({
    user: t("chat-exportimage.speaker_user"),
    assistant: "Persona",
  }), []);

  const blocks = useMemo(() => {
    if (!messages) return [];
    return exportBlocks(
      messages,
      chat,
      prefs.heading,
      subtitleText,
      prefs.anonSender,
      speakerLabels,
      source.kind === "selection" && activeSelectionHtml !== null
        ? { source, html: activeSelectionHtml, fallbackAuthor: agent || brand }
        : undefined,
    );
  }, [messages, chat, prefs.heading, subtitleText, prefs.anonSender, speakerLabels, source, activeSelectionHtml, agent, brand]);

  // 2. Measure live blocks, update pagination slices (and optional page-break hint), and refresh natural sheet height.
  const recomputePagination = useCallback(() => {
    const target = previewBodyRef.current;
    if (!target) return;
    target.querySelectorAll("[data-share-page-break]").forEach((el) => el.remove());

    const blockEls = Array.from(target.querySelectorAll<HTMLElement>(":scope > [data-export-block]"));
    const heights = blockEls.map((b) => Math.max(1, b.offsetHeight));
    const footEl = sheetRef.current?.querySelector<HTMLElement>("[data-export-brand-footer]");
    const footHeight = prefs.footer ? (footEl?.offsetHeight ?? 44) + FOOT_GAP : 0;
    const room = Math.max(120, pageHeight(metrics.canvasWidth, scale) - metrics.verticalChrome - footHeight);
    const gaps = heights.map((_, i) => (i === 0 ? 0 : GAP));
    const planned = prefs.paging === "single"
      ? (heights.length > 0 ? [heights.map((h, i) => ({ block: i, from: 0, to: h }))] : [])
      : pagePlan(heights, gaps, room);

    slicesRef.current = planned;
    const pagesTotal = Math.max(1, planned.length);
    setPageCount(pagesTotal);

    // Show a subtle visual page-break hint in auto-paginate mode when content spans multiple pages.
    if (prefs.paging === "auto" && pagesTotal > 1) {
      const firstBreakBlock = planned[0]?.at(-1)?.block;
      if (firstBreakBlock !== undefined && blockEls[firstBreakBlock]) {
        const hint = document.createElement("div");
        hint.className = "share-page-break-hint";
        hint.dataset.sharePageBreak = "";
        hint.textContent = t("chat-exportimage.page_break_hint", { count: pagesTotal });
        blockEls[firstBreakBlock]!.after(hint);
      }
    }
    measureSheetHeight();
  }, [prefs.footer, prefs.paging, metrics.canvasWidth, metrics.verticalChrome, scale, measureSheetHeight]);

  // Clone React-rendered staging DOM into the live interactive preview body, apply decoupled scan + redaction +
  // quote highlights, and recompute pagination without ever fighting React reconciliation.
  const syncPreview = useCallback(() => {
    const staging = sourceRef.current;
    const target = previewBodyRef.current;
    if (!staging || !target || !messages) return;

    const working = document.createElement("div");
    for (const child of Array.from(staging.children)) {
      working.appendChild(child.cloneNode(true));
    }

    const nextStats = processShareCardDom(working, {
      mode: prefs.mode,
      categories: prefs.categories,
      customTerms,
      manualTerms,
      exemptIds,
      labels: redactLabels,
      tooltips,
      highlights,
      removedBlockIds,
      removedTextOps,
    });

    setDownload(null);
    target.replaceChildren(...Array.from(working.childNodes));
    setStats(nextStats);
    recomputePagination();
  }, [
    messages,
    prefs.mode,
    prefs.categories,
    customTerms,
    manualTerms,
    exemptIds,
    redactLabels,
    tooltips,
    highlights,
    removedBlockIds,
    removedTextOps,
    recomputePagination,
  ]);

  useLayoutEffect(() => {
    if (!open || !messages) return;
    syncPreview();
  }, [open, messages, blocks, syncPreview, resolvedScheme, prefs.surface, prefs.footerLayout]);

  useLayoutEffect(() => {
    if (!open || !messages) return;
    recomputePagination();
  }, [open, messages, recomputePagination]);

  // Re-sync when staged Markdown or a signed image URL arrives. Measure again after a preview image loads.
  useEffect(() => {
    const staging = sourceRef.current;
    const preview = previewBodyRef.current;
    if (!open || !staging || !messages || typeof MutationObserver === "undefined") return;
    let raf = 0;
    const observer = new MutationObserver(() => {
      if (raf) return;
      raf = requestAnimationFrame(() => {
        raf = 0;
        syncPreview();
      });
    });
    observer.observe(staging, { childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["src"] });
    preview?.addEventListener("load", recomputePagination, true);
    return () => {
      observer.disconnect();
      if (raf) cancelAnimationFrame(raf);
      preview?.removeEventListener("load", recomputePagination, true);
    };
  }, [open, messages, syncPreview, recomputePagination]);

  // ── Live drag brush overlay & release-to-commit ──
  const addCustomTerms = useCallback((raw: string, skipUndo = false) => {
    const parsed = parseRedactTermsInput(raw);
    if (parsed.length === 0) return;
    const existingLower = new Set(customTerms.map((x) => x.toLowerCase()));
    const fresh = parsed.filter((p) => !existingLower.has(p.toLowerCase()));
    if (fresh.length === 0) return;
    if (!skipUndo) pushUndo();
    const next = [...customTerms, ...fresh];
    setCustomTerms(next);
    syncTermsStorage(next, prefs.rememberTerms);
    if (prefs.mode === "off") updatePrefs((p) => ({ ...p, mode: "redact" }));
    toast(t("chat-exportimage.terms_added", { count: fresh.length }), "ok");
  }, [customTerms, pushUndo, syncTermsStorage, prefs.rememberTerms, prefs.mode, updatePrefs]);

  const applyHighlight = useCallback((text: string, color: ShareHighlightColor, style: ShareHighlightStyle, skipUndo = false) => {
    const trimmed = text.trim();
    if (!trimmed) return;
    if (!skipUndo) pushUndo();
    updatePrefs((p) => ({ ...p, hlColor: color, hlStyle: style }));
    setHighlights((prev) => {
      const idx = prev.findIndex((h) => h.text === trimmed);
      if (idx >= 0) {
        const copy = [...prev];
        copy[idx] = { text: trimmed, color, style };
        return copy;
      }
      return [...prev, { text: trimmed, color, style }];
    });
  }, [pushUndo, updatePrefs]);

  const matchLengthMap = useMemo(() => {
    const map = new Map<string, number>();
    for (const m of stats.appliedMatches) map.set(m.id, m.length);
    return map;
  }, [stats.appliedMatches]);

  const commitBlockDelete = useCallback((blockId: string) => {
    const staging = sourceRef.current;
    if (!staging || removedBlockIds.includes(blockId)) return;
    const nextRemovedBlockIds = [...removedBlockIds, blockId];
    if (!canApplyCanvasDeletion(staging, nextRemovedBlockIds, removedTextOps)) {
      toast(t("chat-exportimage.delete_guard_last"), "info");
      return;
    }
    pushUndo();
    setRemovedBlockIds(nextRemovedBlockIds);
    setDeleteHover(null);
    toast(t("chat-exportimage.block_deleted"), "info");
  }, [removedBlockIds, removedTextOps, pushUndo]);

  const commitTextDelete = useCallback((ops: ShareRemovedTextOp[]) => {
    const staging = sourceRef.current;
    if (!staging || ops.length === 0) return;
    const nextRemovedTextOps = [...removedTextOps, ...ops];
    if (!canApplyCanvasDeletion(staging, removedBlockIds, nextRemovedTextOps)) {
      toast(t("chat-exportimage.delete_guard_last"), "info");
      return;
    }
    pushUndo();
    setRemovedTextOps(nextRemovedTextOps);
    setDeleteHover(null);
    toast(t("chat-exportimage.text_deleted"), "info");
  }, [removedBlockIds, removedTextOps, pushUndo]);

  const clearLiveBrush = useCallback(() => {
    liveDraggingRef.current = false;
    cardRef.current?.classList.remove("live-dragging");
    if (brushOverlayRef.current) brushOverlayRef.current.replaceChildren();
    if (liveRafRef.current) {
      cancelAnimationFrame(liveRafRef.current);
      liveRafRef.current = 0;
    }
  }, []);

  const renderLiveBrush = useCallback(() => {
    liveRafRef.current = 0;
    const card = cardRef.current;
    const overlay = brushOverlayRef.current;
    const body = previewBodyRef.current;
    if (!liveDraggingRef.current || !open || !card || !overlay || !body) return;
    const sel = window.getSelection();
    if (!sel || sel.isCollapsed || !sel.rangeCount) {
      overlay.replaceChildren();
      return;
    }
    const range = sel.getRangeAt(0);
    if (!body.contains(range.commonAncestorContainer)) {
      overlay.replaceChildren();
      return;
    }
    const cardRect = card.getBoundingClientRect();
    const rects = Array.from(range.getClientRects()).filter((r) => r.width > 1 && r.height > 1);
    overlay.replaceChildren();
    if (rects.length === 0) return;

    const isHl = brushMode === "highlight";
    const isDelete = brushMode === "delete";
    if (isDelete) setDeleteHover(null);
    let cls = "live-brush-rect ";
    if (isHl) {
      cls += `kind-hl-${prefs.hlStyle}`;
    } else if (isDelete) {
      cls += "kind-delete";
    } else {
      const effMode = prefs.mode === "off" ? "mask-solid" : prefs.mode;
      cls += effMode === "mask-mosaic"
        ? "kind-mask-mosaic"
        : effMode === "redact"
          ? "kind-mask-redact"
          : "kind-mask-solid";
    }
    const bgVar = `var(--hl-${prefs.hlColor}-bg)`;
    const lineVar = `var(--hl-${prefs.hlColor}-line)`;
    const scaleFactor = previewScale > 0 ? previewScale : 1;
    for (const r of rects) {
      const div = document.createElement("div");
      div.className = cls;
      div.style.left = `${Math.round((r.left - cardRect.left) / scaleFactor)}px`;
      div.style.top = `${Math.round((r.top - cardRect.top) / scaleFactor)}px`;
      div.style.width = `${Math.round(r.width / scaleFactor)}px`;
      div.style.height = `${Math.round(r.height / scaleFactor)}px`;
      if (isHl) {
        div.style.setProperty("--_hl-bg", bgVar);
        div.style.setProperty("--_hl-line", lineVar);
      }
      overlay.appendChild(div);
    }
  }, [open, brushMode, prefs.hlStyle, prefs.hlColor, prefs.mode, previewScale]);

  useEffect(() => {
    if (!open) return;
    const onSelectionChange = () => {
      if (!liveDraggingRef.current || liveRafRef.current) return;
      liveRafRef.current = requestAnimationFrame(renderLiveBrush);
    };
    const onMouseUp = (ev: MouseEvent) => {
      if (!liveDraggingRef.current) return;
      const down = downPosRef.current;
      downPosRef.current = null;
      const movedFar = Boolean(down && Math.hypot(ev.clientX - down.x, ev.clientY - down.y) > 5);
      const body = previewBodyRef.current;
      const sel = window.getSelection();
      const range = sel && sel.rangeCount > 0 ? sel.getRangeAt(0) : null;
      const txt = sel ? sel.toString().trim() : "";
      const isCollapsed = !sel || sel.isCollapsed;
      const inside = Boolean(range && body && body.contains(range.commonAncestorContainer));
      clearLiveBrush();
      if (brushMode === "delete" && movedFar) {
        dragDeletedRef.current = true;
        window.setTimeout(() => { dragDeletedRef.current = false; }, 0);
      }
      if (!inside || !range || !body) return;

      if (brushMode === "delete") {
        if (isCollapsed || txt.length < 1) return;
        const ops = extractTextRemovalOpsFromRange(body, range, matchLengthMap);
        sel?.removeAllRanges();
        if (ops.length > 0) {
          dragDeletedRef.current = true;
          window.setTimeout(() => { dragDeletedRef.current = false; }, 0);
          commitTextDelete(ops);
        }
        return;
      }

      if (txt.length < 2) return;

      if (brushMode === "highlight") {
        applyHighlight(txt, prefs.hlColor, prefs.hlStyle);
        sel?.removeAllRanges();
        toast(t("chat-exportimage.highlighted"), "info");
      } else if (brushMode === "mask-once") {
        const pieces = extractMaskOnceFragments(range, txt);
        const existingLower = new Set(manualTerms.map((m) => m.toLowerCase()));
        const fresh = pieces.filter((p) => !existingLower.has(p.toLowerCase()));
        if (fresh.length > 0) {
          pushUndo();
          setManualTerms((prev) => [...prev, ...fresh]);
        }
        if (prefs.mode === "off") updatePrefs((p) => ({ ...p, mode: "mask-solid" }));
        sel?.removeAllRanges();
        toast(t("chat-exportimage.masked_once"), "info");
      } else if (brushMode === "mask-term") {
        sel?.removeAllRanges();
        addCustomTerms(txt);
      }
    };
    document.addEventListener("selectionchange", onSelectionChange);
    document.addEventListener("mouseup", onMouseUp);
    return () => {
      document.removeEventListener("selectionchange", onSelectionChange);
      document.removeEventListener("mouseup", onMouseUp);
      clearLiveBrush();
    };
  }, [
    open,
    brushMode,
    prefs.hlColor,
    prefs.hlStyle,
    prefs.mode,
    manualTerms,
    matchLengthMap,
    renderLiveBrush,
    clearLiveBrush,
    applyHighlight,
    commitTextDelete,
    pushUndo,
    updatePrefs,
    addCustomTerms,
  ]);

  const handleCardMouseMove = (e: React.MouseEvent<HTMLDivElement>) => {
    if (brushMode !== "delete" || liveDraggingRef.current) {
      if (deleteHover) setDeleteHover(null);
      return;
    }
    const body = previewBodyRef.current;
    const card = cardRef.current;
    const target = e.target instanceof Element ? e.target : null;
    if (!body || !card || !target || target.closest("[data-export-brand-footer]")) {
      if (deleteHover) setDeleteHover(null);
      return;
    }
    const block = target.closest<HTMLElement>("[data-share-block-id]");
    const blockId = block?.dataset.shareBlockId;
    if (!block || !blockId || !body.contains(block)) {
      if (deleteHover) setDeleteHover(null);
      return;
    }
    const cardRect = card.getBoundingClientRect();
    const blockRect = block.getBoundingClientRect();
    const scaleFactor = previewScale > 0 ? previewScale : 1;
    const pad = 3;
    const rawLeft = (blockRect.left - cardRect.left) / scaleFactor - pad;
    const rawTop = (blockRect.top - cardRect.top) / scaleFactor - pad;
    const cardW = cardRect.width / scaleFactor;
    const cardH = cardRect.height / scaleFactor;
    const left = Math.max(2, Math.round(rawLeft));
    const top = Math.max(2, Math.round(rawTop));
    const width = Math.max(24, Math.min(Math.round(cardW - left - 2), Math.round(blockRect.width / scaleFactor + pad * 2)));
    const height = Math.max(18, Math.min(Math.round(cardH - top - 2), Math.round(blockRect.height / scaleFactor + pad * 2)));
    setDeleteHover((prev) =>
      prev && prev.blockId === blockId && prev.left === left && prev.top === top && prev.width === width && prev.height === height
        ? prev
        : { blockId, left, top, width, height },
    );
  };

  const handleCardMouseLeave = () => {
    if (deleteHover) setDeleteHover(null);
  };

  const handleCardMouseDown = (e: React.MouseEvent<HTMLDivElement>) => {
    const target = e.target instanceof Element ? e.target : null;
    if (e.button !== 0 || target?.closest("[data-export-brand-footer]")) return;
    downPosRef.current = { x: e.clientX, y: e.clientY };
    dragDeletedRef.current = false;
    if (brushMode !== "delete" && target?.closest("[data-redact-id], .quote-hl")) return;
    liveDraggingRef.current = true;
    cardRef.current?.classList.add("live-dragging");
  };

  const handleCardClick = (e: React.MouseEvent<HTMLDivElement>) => {
    const target = e.target instanceof Element ? e.target : null;
    if (brushMode === "delete") {
      if (dragDeletedRef.current) {
        dragDeletedRef.current = false;
        return;
      }
      const sel = window.getSelection();
      if (sel && !sel.isCollapsed && sel.toString().trim().length > 0) return;
      const body = previewBodyRef.current;
      if (!body || !target || target.closest("[data-export-brand-footer]")) return;
      const block = target.closest<HTMLElement>("[data-share-block-id]");
      const blockId = block?.dataset.shareBlockId;
      if (block && blockId && body.contains(block)) {
        e.stopPropagation();
        commitBlockDelete(blockId);
      }
      return;
    }
    const tok = target?.closest<HTMLElement>("[data-redact-id]");
    if (tok?.dataset.redactId) {
      const id = tok.dataset.redactId;
      pushUndo();
      setExemptIds((prev) => {
        const next = new Set(prev);
        if (next.has(id)) {
          next.delete(id);
          toast(t("chat-exportimage.mask_restored"), "info");
        } else {
          next.add(id);
          toast(t("chat-exportimage.mask_exempted"), "info");
        }
        return next;
      });
      return;
    }
    const hl = target?.closest<HTMLElement>(".quote-hl");
    if (hl?.dataset.hl) {
      e.stopPropagation();
      const rect = hl.getBoundingClientRect();
      const popWidth = 360;
      const left = Math.max(12, Math.min(window.innerWidth - popWidth - 12, rect.left + rect.width / 2 - popWidth / 2));
      const top = Math.max(12, rect.top - 44);
      setHlPopover({ text: hl.dataset.hl, left: Math.round(left), top: Math.round(top) });
    }
  };

  // A prepared PNG belongs only to this preview. Editing a mask or closing the studio also
  // cancels a pending download so a late render cannot offer the old, possibly unmasked image.
  useLayoutEffect(() => {
    setDownload(null);
    return () => pendingDownload.current?.abort();
  }, [open, prefs, blocks, syncPreview, resolvedScheme]);

  useLayoutEffect(() => () => {
    if (Array.isArray(download)) download.forEach((url) => URL.revokeObjectURL(url));
  }, [download]);

  // ── Export PNG via html-to-image (single page or auto-paginated) ──
  const captureBlobs = useCallback(async (signal?: AbortSignal): Promise<Blob[]> => {
    const liveSheet = sheetRef.current;
    const liveBody = previewBodyRef.current;
    if (!liveSheet || !liveBody) throw new Error(t("chat-exportimage.failed"));

    const { toBlob, getFontEmbedCSS } = await captureStep(import("html-to-image"), signal);
    if (liveBody.querySelector("img")) {
      await captureStep(settle(liveBody), signal);
      recomputePagination();
    }
    const captureHost = document.createElement("div");
    captureHost.setAttribute("aria-hidden", "true");
    captureHost.style.cssText = `position:fixed;left:-10000px;top:0;width:${metrics.canvasWidth}px;pointer-events:none;`;
    if (schemeAttr) captureHost.setAttribute(SCHEME_ATTR, schemeAttr);
    if (prefs.themeMode === "dark") captureHost.classList.add("dark");
    document.body.appendChild(captureHost);

    try {
      const planned = slicesRef.current;
      const pageNodes: HTMLElement[] = [];

      if (prefs.paging === "single" || planned.length <= 1) {
        const clone = liveSheet.cloneNode(true) as HTMLElement;
        clone.dataset.exportCapturing = "1";
        clone.dataset.exportPageNode = "1";
        clone.classList.remove("is-resizing");
        clone.style.width = `${metrics.canvasWidth}px`;
        clone.style.maxWidth = "none";
        clone.querySelectorAll(".share-live-brush-overlay, .share-delete-hover-overlay, [data-share-delete-hover], .share-page-break-hint, [data-share-resize-handle], [data-share-resize-badge]").forEach((el) => el.remove());
        captureHost.appendChild(clone);
        pageNodes.push(clone);
      } else {
        const liveBlocks = Array.from(liveBody.querySelectorAll<HTMLElement>(":scope > [data-export-block]"));
        for (let pIdx = 0; pIdx < planned.length; pIdx++) {
          const pageSlices = planned[pIdx]!;
          const pageClone = liveSheet.cloneNode(true) as HTMLElement;
          pageClone.dataset.exportCapturing = "1";
          pageClone.dataset.exportPageNode = String(pIdx + 1);
          pageClone.classList.remove("is-resizing");
          pageClone.style.width = `${metrics.canvasWidth}px`;
          pageClone.style.maxWidth = "none";
          pageClone.querySelectorAll(".share-live-brush-overlay, .share-delete-hover-overlay, [data-share-delete-hover], .share-page-break-hint, [data-share-resize-handle], [data-share-resize-badge]").forEach((el) => el.remove());

          const contentHost = pageClone.querySelector<HTMLElement>("[data-share-preview-body]");
          if (contentHost) {
            contentHost.replaceChildren();
            pageSlices.forEach((s, i) => {
              const srcBlock = liveBlocks[s.block];
              if (!srcBlock) return;
              const clip = document.createElement("div");
              clip.style.marginTop = i === 0 ? "0" : `${GAP}px`;
              clip.style.height = `${s.to - s.from}px`;
              clip.style.overflow = "hidden";
              const inner = document.createElement("div");
              inner.style.marginTop = `${-s.from}px`;
              inner.appendChild(srcBlock.cloneNode(true));
              clip.appendChild(inner);
              contentHost.appendChild(clip);
            });
          }
          const pageTag = pageClone.querySelector<HTMLElement>(".share-page-tag");
          if (pageTag) pageTag.textContent = `${pIdx + 1} / ${planned.length}`;
          captureHost.appendChild(pageClone);
          pageNodes.push(pageClone);
        }
      }

      await captureStep(Promise.all(pageNodes.map(settle)), signal);
      const fontEmbedCSS = pageNodes[0] ? await captureStep(getFontEmbedCSS(pageNodes[0]), signal) : "";
      // The card's color (--c-card is the theme's --surface) under the captured page's own scheme.
      const fallbackBg = pageNodes[0] ? getComputedStyle(pageNodes[0]).getPropertyValue("--surface").trim() : "";
      const out: Blob[] = [];
      for (const node of pageNodes) {
        const pixelRatio = prefs.paging === "single" ? singleImageScale(metrics.canvasWidth, node.offsetHeight, scale) : scale;
        const options = { pixelRatio, backgroundColor: fallbackBg || undefined, fontEmbedCSS, filter: keep };
        const blob = await captureStep(toBlob(node, options), signal);
        if (!blob?.size || blob.type !== "image/png") throw new Error(t("chat-exportimage.failed"));
        out.push(blob);
      }
      return out;
    } finally {
      captureHost.remove();
    }
  }, [schemeAttr, prefs.themeMode, prefs.paging, metrics.canvasWidth, scale, recomputePagination]);

  const handleCopyImage = async () => {
    if (exporting || !messages || failed) return;
    const availability = checkImageClipboardAvailability();
    if (availability === "insecure_context") {
      toast(t("chat-exportimage.copy_requires_secure_context"), "error");
      return;
    }
    if (availability === "unsupported") {
      toast(t("chat-exportimage.copy_unsupported"), "error");
      return;
    }
    setExporting("copy");
    try {
      const result = await copyExportedImage(captureBlobs);
      if (result.ok) {
        toast(
          result.pageCount > 1
            ? t("chat-exportimage.copied_first_page", { count: result.pageCount })
            : t("chat-exportimage.copied"),
          "ok",
        );
      } else if (result.reason === "insecure_context") {
        toast(t("chat-exportimage.copy_requires_secure_context"), "error");
      } else if (result.reason === "unsupported") {
        toast(t("chat-exportimage.copy_unsupported"), "error");
      } else {
        toast(t("chat-exportimage.copy_failed"), "error");
      }
    } finally {
      setExporting(null);
    }
  };

  const handleDownload = async () => {
    if (exporting || !messages || failed) return;
    // A second click can start the same download within the new user gesture, without waiting for a render.
    if (Array.isArray(download)) {
      requestPngDownloads(download);
      return;
    }
    const controller = new AbortController();
    pendingDownload.current = controller;
    setExporting("download");
    setDownload(null);
    const urls: string[] = [];
    try {
      const blobs = await captureBlobs(controller.signal);
      if (controller.signal.aborted) return;
      for (const blob of blobs) urls.push(URL.createObjectURL(blob));
      setDownload(urls);
    } catch {
      urls.forEach((url) => URL.revokeObjectURL(url));
      if (!controller.signal.aborted) setDownload("failed");
      return;
    } finally {
      pendingDownload.current = null;
      setExporting(null);
    }
    requestPngDownloads(urls);
  };

  const handleCopyRedactedText = async () => {
    if (!messages) return;
    let deletedRoot: HTMLElement | undefined;
    if ((removedBlockIds.length > 0 || removedTextOps.length > 0) && sourceRef.current) {
      const working = document.createElement("div");
      for (const child of Array.from(sourceRef.current.children)) {
        working.appendChild(child.cloneNode(true));
      }
      annotateShareBlocks(working);
      applyCanvasDeletions(working, removedBlockIds, removedTextOps);
      deletedRoot = working;
    }
    const text = buildSharePlainText({
      heading: prefs.heading,
      title: chat.title,
      subtitle: subtitleText,
      messages,
      selection: source.kind === "selection"
        ? {
          role: source.role,
          author: source.speaker?.trim() || agent || brand,
          plainText: source.snapshot.plainText,
        }
        : undefined,
      anonSender: prefs.anonSender,
      speakerLabels,
      redactOptions: {
        mode: prefs.mode,
        categories: {
          secrets: prefs.categories.secrets,
          pii: prefs.categories.pii,
          networkPaths: prefs.categories.networkPaths,
          custom: true,
        },
        customTerms,
        manualTerms,
        labels: redactLabels,
      },
      appliedMatches: stats.appliedMatches,
      deletedRoot,
    });
    if (!text) return;
    await copyText(text, { done: t("chat-exportimage.copied_redacted_text") });
  };

  const handleReset = () => {
    clearSharePrefs();
    const nextPrefs: ShareStudioPrefs = {
      ...DEFAULT_SHARE_PREFS,
      categories: { ...DEFAULT_SHARE_PREFS.categories },
      rememberTerms: prefs.rememberTerms,
    };
    setPrefs(nextPrefs);
    setDragWidth(null);
    setDragSide(null);
    setWidthDraft(String(nextPrefs.canvasWidth));
    setExpandEdges(false);
    setHighlights([]);
    setManualTerms([]);
    setExemptIds(new Set());
    setRemovedBlockIds([]);
    setRemovedTextOps([]);
    setDeleteHover(null);
    setBrushMode("highlight");
    setUndoStack([]);
    setRedoStack([]);
    setHlPopover(null);
    if (!prefs.rememberTerms) clearSavedRedactTerms();
    toast(t("chat-exportimage.reset_done"), "info");
  };

  const handlePickInChat = () => {
    if (!source.onPickInChat) return;
    onClose();
    source.onPickInChat();
  };

  // Badge status (honest decoupled reporting)
  const badgeState = stats.total === 0
    ? { clean: true, text: t("chat-exportimage.badge_clean") }
    : prefs.mode === "off" || stats.active === 0
      ? { clean: false, text: t("chat-exportimage.badge_unhandled", { count: stats.total }) }
      : stats.active < stats.total
        ? { clean: false, text: t("chat-exportimage.badge_handled", { active: stats.active, total: stats.total }) }
        : { clean: true, text: t("chat-exportimage.badge_handled", { active: stats.active, total: stats.total }) };

  const sourceLabel = source.kind === "selection"
    ? t("chat-exportimage.source_selection")
    : (messages?.length ?? picks.length) > 1
      ? t("chat-exportimage.source_multi", { count: messages?.length ?? picks.length })
      : t("chat-exportimage.source_single");

  const zoomPercent = Math.round(previewScale * 100);
  const widthSummary = isScaled ? `${metrics.canvasWidth}px (${zoomPercent}%)` : `${metrics.canvasWidth}px`;
  const metaSummary = `${widthSummary} · ${isDark ? t("chat-exportimage.theme_dark") : t("chat-exportimage.theme_light")} · ${
    pageCount > 1 ? t("chat-exportimage.meta_pages", { count: pageCount }) : t("chat-exportimage.meta_single")
  }`;

  const activePopoverHighlight = hlPopover ? highlights.find((h) => h.text === hlPopover.text) : null;

  if (!open) return null;

  const sheetThemeAttrs = schemeAttr ? { [SCHEME_ATTR]: schemeAttr } : {};
  const sheetDarkClass = prefs.themeMode === "dark" ? "dark" : "";
  const pageTagText = pageCount > 1 ? `1 / ${pageCount}` : undefined;

  // Offscreen React-managed staging tree (never mutated directly by redaction/highlight helpers).
  const stagingTree = messages ? (
    <div
      aria-hidden="true"
      data-share-source-staging
      {...sheetThemeAttrs}
      className={cx("pointer-events-none fixed top-0", sheetDarkClass)}
      style={{ left: -10000, width: metrics.contentWidth, visibility: "hidden", "--text-scale": 1 } as React.CSSProperties}
    >
      <FixedTextScale>
        <ViewMarkdownRenderer.Provider value={ViewMarkdown}>
          <div ref={sourceRef} style={{ display: "flex", flexDirection: "column", gap: GAP }}>
            {blocks}
          </div>
        </ViewMarkdownRenderer.Provider>
      </FixedTextScale>
    </div>
  ) : null;

  return createPortal(
    <>
      {stagingTree}
      <div
        className="share-studio-backdrop"
        onMouseDown={(e) => {
          if (e.target !== e.currentTarget) return;
          e.preventDefault();
          onClose();
        }}
      >
        <div
          ref={modalRef}
          className="share-studio-modal"
          role="dialog"
          aria-modal="true"
          aria-label={t("chat-messageactions.share_image")}
          tabIndex={-1}
          data-export-dialog
        >
          {/* Header */}
          <div className="share-studio-head">
            <div className="share-studio-title-group">
              <span className="text-card-title font-semibold tracking-[-0.01em] text-ink">
                {t("chat-messageactions.share_image")}
              </span>
              <span className="share-studio-source-pill" data-share-source-pill>{sourceLabel}</span>
              <span className="share-studio-meta-pill" data-share-meta-pill>{metaSummary}</span>
            </div>
            <div className="share-studio-head-right">
              <IconButton
                icon="undo"
                label={t("chat-exportimage.undo")}
                onClick={performUndo}
                disabled={undoStack.length === 0}
                size={28}
                iconSize={15}
              />
              <IconButton
                icon="redo"
                label={t("chat-exportimage.redo")}
                onClick={performRedo}
                disabled={redoStack.length === 0}
                size={28}
                iconSize={15}
              />
              <span className="share-studio-divider" aria-hidden="true" />
              <IconButton
                icon="retry"
                label={t("chat-exportimage.reset")}
                onClick={handleReset}
                size={28}
                iconSize={15}
              />
              <IconButton
                icon="x"
                label={t("ui-atoms.close")}
                onClick={onClose}
                size={28}
                iconSize={15}
              />
            </div>
          </div>

          {/* Dual-column body */}
          <div className="share-studio-body">
            {/* Left stage: brush toolbar + live dot-grid preview */}
            <div className="share-stage-col">
              <div className="share-stage-bar">
                <div className="share-stage-tools-left">
                  <span
                    className={cx("share-stage-dot", badgeState.clean ? "ok" : "warn")}
                    title={badgeState.text}
                    aria-hidden="true"
                  />
                  <div className="share-tool-seg" role="radiogroup" aria-label={t("chat-exportimage.brush_tools")}>
                    {(["highlight", "mask-once", "mask-term", "delete"] as const).map((mode) => (
                      <button
                        key={mode}
                        type="button"
                        role="radio"
                        aria-checked={brushMode === mode}
                        data-brush={mode}
                        onClick={() => {
                          setBrushMode(mode);
                          setHlPopover(null);
                          if (mode !== "delete") setDeleteHover(null);
                        }}
                      >
                        {mode === "highlight"
                          ? t("chat-exportimage.brush_highlight")
                          : mode === "mask-once"
                            ? t("chat-exportimage.brush_mask_once")
                            : mode === "mask-term"
                              ? t("chat-exportimage.brush_mask_term")
                              : t("chat-exportimage.brush_delete")}
                      </button>
                    ))}
                  </div>
                </div>

                <div className="share-stage-tools-right">
                  {brushMode === "highlight" && (
                    <>
                      <div className="share-hl-dots" role="radiogroup" aria-label={t("chat-exportimage.hl_color_label")}>
                        {HIGHLIGHT_COLORS.map((c) => (
                          <button
                            key={c.id}
                            type="button"
                            role="radio"
                            aria-checked={prefs.hlColor === c.id}
                            aria-label={t(c.labelKey)}
                            className="share-hl-dot"
                            data-c={c.id}
                            onClick={() => updatePrefs((p) => ({ ...p, hlColor: c.id }))}
                          />
                        ))}
                      </div>
                      <span className="share-pop-sep" aria-hidden="true" />
                      <div className="share-mini-seg" role="radiogroup" aria-label={t("chat-exportimage.hl_style_label")}>
                        {HIGHLIGHT_STYLES.map((s) => (
                          <button
                            key={s.id}
                            type="button"
                            role="radio"
                            aria-checked={prefs.hlStyle === s.id}
                            data-hl-style={s.id}
                            onClick={() => updatePrefs((p) => ({ ...p, hlStyle: s.id }))}
                          >
                            {t(s.labelKey)}
                          </button>
                        ))}
                      </div>
                      {highlights.length > 0 && (
                        <button
                          type="button"
                          className="share-mini-btn"
                          data-clear-highlights
                          onClick={() => {
                            pushUndo();
                            setHighlights([]);
                            setHlPopover(null);
                            toast(t("chat-exportimage.highlights_cleared"), "info");
                          }}
                        >
                          {t("chat-exportimage.clear")}
                        </button>
                      )}
                    </>
                  )}
                  {brushMode === "mask-once" && (
                    <>
                      <span className="share-stage-mode-note">{t("chat-exportimage.brush_mask_once_hint")}</span>
                      {manualTerms.length > 0 && (
                        <button
                          type="button"
                          className="share-mini-btn"
                          data-clear-manual-masks
                          onClick={() => {
                            pushUndo();
                            setManualTerms([]);
                            toast(t("chat-exportimage.manual_masks_cleared"), "info");
                          }}
                        >
                          {t("chat-exportimage.clear_manual_masks")}
                        </button>
                      )}
                    </>
                  )}
                  {brushMode === "mask-term" && (
                    <span className="share-stage-mode-note">{t("chat-exportimage.brush_mask_term_hint")}</span>
                  )}
                  {brushMode === "delete" && (
                    <>
                      <span className="share-stage-mode-note">{t("chat-exportimage.brush_delete_hint")}</span>
                      {removedBlockIds.length + removedTextOps.length > 0 && (
                        <button
                          type="button"
                          className="share-mini-btn"
                          data-restore-deleted
                          onClick={() => {
                            pushUndo();
                            setRemovedBlockIds([]);
                            setRemovedTextOps([]);
                            setDeleteHover(null);
                            toast(t("chat-exportimage.deleted_restored"), "info");
                          }}
                        >
                          {t("chat-exportimage.restore_deleted", { count: removedBlockIds.length + removedTextOps.length })}
                        </button>
                      )}
                    </>
                  )}
                </div>
              </div>

              <div
                ref={stageScrollRef}
                className="share-stage-scroll"
                data-export-preview
                data-preview-scale={zoomPercent}
              >
                {!messages && !failed && (
                  <div className="flex flex-1 items-center justify-center py-12">
                    <Spinner />
                  </div>
                )}
                {failed && (
                  <div className="flex flex-col items-center gap-2 py-12 text-center">
                    <span className="text-meta font-medium text-ink">{t("chat-exportimage.failed")}</span>
                    <span className="text-submeta text-ink-3">{failed}</span>
                    <Button onClick={() => setAttempt((a) => a + 1)}>{t("chat-exportimage.retry")}</Button>
                  </div>
                )}
                {messages && !failed && (
                  <div
                    className={cx("share-stage-canvas-frame", dragWidth !== null && "is-resizing")}
                    data-share-canvas-frame
                    data-preview-scale={zoomPercent}
                    style={{
                      width: isScaled ? Math.round(metrics.canvasWidth * previewScale) : metrics.canvasWidth,
                      height: isScaled && sheetHeight > 0 ? Math.ceil(sheetHeight * previewScale) : undefined,
                    }}
                  >
                    <div
                      className="share-stage-scale-box"
                      data-share-scale-box
                      style={
                        isScaled
                          ? {
                            width: metrics.canvasWidth,
                            transform: `scale(${previewScale})`,
                            position: sheetHeight > 0 ? "absolute" : "relative",
                            top: 0,
                            left: 0,
                          }
                          : { width: metrics.canvasWidth }
                      }
                    >
                      <div
                        ref={sheetRef}
                        {...sheetThemeAttrs}
                        className={cx("share-export-sheet", dragWidth !== null && "is-resizing", sheetDarkClass)}
                        data-export-sheet
                        data-card-theme={resolvedScheme}
                        data-export-theme={resolvedScheme}
                        data-surface={prefs.surface}
                        data-export-framed={prefs.surface === "plain" ? "false" : "true"}
                        data-export-width={metrics.canvasWidth}
                        style={{
                          width: metrics.canvasWidth,
                          "--share-outer-pad": `${metrics.outerPad}px`,
                          "--share-card-pad-x": `${metrics.cardPadX}px`,
                          "--share-card-pad-top": `${metrics.cardPadTop}px`,
                          "--share-card-pad-bottom": `${metrics.cardPadBottom}px`,
                          "--share-wm-center-size": `${metrics.wmCenterRem}rem`,
                          "--text-scale": 1,
                        } as React.CSSProperties}
                      >
                        <FixedTextScale>
                        <div
                          ref={cardRef}
                          className="share-export-card"
                          data-export-card={prefs.surface === "plain" ? "plain" : "framed"}
                          data-brush-mode={brushMode}
                          onMouseMove={handleCardMouseMove}
                          onMouseLeave={handleCardMouseLeave}
                          onMouseDown={handleCardMouseDown}
                          onClick={handleCardClick}
                        >
                          <div ref={brushOverlayRef} className="share-live-brush-overlay" aria-hidden="true" />
                          {brushMode === "delete" && deleteHover && (
                            <div
                              className="share-delete-hover-overlay"
                              data-share-delete-hover={deleteHover.blockId}
                              aria-hidden="true"
                            >
                              <div
                                className={cx("share-delete-hover-box", deleteHover.top < 12 && "is-compact-top")}
                                style={{
                                  left: deleteHover.left,
                                  top: deleteHover.top,
                                  width: deleteHover.width,
                                  height: deleteHover.height,
                                }}
                              >
                                <span className="share-delete-hover-badge" data-share-delete-badge>
                                  <Icon name="x" size={10} />
                                  <span>{t("chat-exportimage.delete_badge")}</span>
                                </span>
                              </div>
                            </div>
                          )}
                          {prefs.watermark && (
                            <ShareWatermarkLayer
                              text={prefs.watermarkText}
                              style={prefs.watermarkStyle}
                              strength={prefs.watermarkStrength}
                              dark={isDark}
                            />
                          )}
                          <div ref={previewBodyRef} className="share-export-card-content" data-share-preview-body />
                          {prefs.footer && effectiveFooterLayout !== "outer" && (
                            <ShareBrandFooter
                              dark={isDark}
                              layout={effectiveFooterLayout}
                              note={prefs.footerNote}
                              page={pageTagText}
                            />
                          )}
                        </div>
                        {prefs.footer && effectiveFooterLayout === "outer" && (
                          <ShareBrandFooter
                            dark={isDark}
                            layout="outer"
                            note={prefs.footerNote}
                            page={pageTagText}
                          />
                        )}
                        </FixedTextScale>
                      </div>
                    </div>

                    {/* Symmetric stage-edge resize handles (outside sheetRef so they never enter exported PNGs). */}
                    <div
                      className="share-resize-handle is-left"
                      data-share-resize-handle="left"
                      data-dragging={dragSide === "left" ? "true" : undefined}
                      aria-hidden="true"
                      title={t("chat-exportimage.resize_width_handle")}
                      onPointerDown={(e) => startEdgeResize("left", e)}
                    >
                      <span className="share-resize-grip" aria-hidden="true" />
                    </div>
                    <div
                      className="share-resize-handle is-right"
                      role="separator"
                      aria-orientation="vertical"
                      aria-label={t("chat-exportimage.resize_width_handle")}
                      aria-valuemin={MIN_SHARE_WIDTH}
                      aria-valuenow={metrics.canvasWidth}
                      tabIndex={0}
                      title={t("chat-exportimage.resize_width_handle")}
                      data-share-resize-handle="right"
                      data-dragging={dragSide === "right" ? "true" : undefined}
                      onPointerDown={(e) => startEdgeResize("right", e)}
                      onKeyDown={handleResizeKeyDown}
                    >
                      <span className="share-resize-grip" aria-hidden="true" />
                    </div>
                    {dragWidth !== null && (
                      <div className="share-resize-badge" data-share-resize-badge role="status" aria-live="polite">
                        <span>{metrics.canvasWidth}px</span>
                        {isScaled && <span className="share-resize-badge-scale">{zoomPercent}%</span>}
                      </div>
                    )}
                  </div>
                )}
              </div>
            </div>

            {/* Right control panel (348px): 1. Content -> 2. Privacy & Watermark -> 3. Canvas & Style */}
            <aside className="share-panel-col" data-export-controls>
              <div className="share-panel-scroll">
                {/* Section 1: Content */}
                <section className="share-section">
                  <div className="share-section-head">
                    <span className="share-section-label">{t("chat-exportimage.section_content")}</span>
                    {source.onPickInChat && (
                      canPick && <button
                        type="button"
                        className="share-mini-btn"
                        data-testid="export-pick-in-chat"
                        onClick={handlePickInChat}
                      >
                        {t("chat-exportimage.pick_in_chat")}
                      </button>
                    )}
                  </div>
                  <div className="share-chip-wrap">
                    <button
                      type="button"
                      className="share-chip"
                      aria-pressed={prefs.heading}
                      data-opt="heading"
                      onClick={() => updatePrefs((p) => ({ ...p, heading: !p.heading }))}
                    >
                      <span className="share-chip-dot" aria-hidden="true" />
                      {t("chat-exportimage.title_and_date")}
                    </button>
                    {offered && (
                      <button
                        type="button"
                        className="share-chip"
                        aria-pressed={include}
                        data-opt="includeQuestion"
                        onClick={() => setInclude(!include)}
                      >
                        <span className="share-chip-dot" aria-hidden="true" />
                        {t("chat-forwardto.include_questions")}
                      </button>
                    )}
                    {canExpandEdges && (
                      <button
                        type="button"
                        className="share-chip"
                        aria-pressed={expandEdges}
                        data-opt="expandEdges"
                        onClick={() => setExpandEdges((v) => !v)}
                      >
                        <span className="share-chip-dot" aria-hidden="true" />
                        {t("chat-exportimage.expand_edges")}
                      </button>
                    )}
                    <button
                      type="button"
                      className="share-chip"
                      aria-pressed={prefs.footer}
                      data-opt="footer"
                      onClick={() => updatePrefs((p) => ({ ...p, footer: !p.footer }))}
                    >
                      <span className="share-chip-dot" aria-hidden="true" />
                      {t("chat-exportimage.brand_footer")}
                    </button>
                  </div>
                  {prefs.footer && (
                    <div className="share-sub-box" data-footer-options>
                      <input
                        type="text"
                        className="share-term-input"
                        maxLength={48}
                        value={prefs.footerNote}
                        placeholder={t("chat-exportimage.footer_note_placeholder")}
                        aria-label={t("chat-exportimage.footer_note_placeholder")}
                        data-footer-note-input
                        onChange={(e) => updatePrefs((p) => ({ ...p, footerNote: e.target.value }))}
                      />
                      <div className="share-sub-seg" role="radiogroup" aria-label={t("chat-exportimage.footer_layout")}>
                        {(["left", "outer", "center", "split"] as const).map((fl) => (
                          <button
                            key={fl}
                            type="button"
                            role="radio"
                            aria-checked={prefs.footerLayout === fl}
                            data-fl={fl}
                            onClick={() => updatePrefs((p) => ({ ...p, footerLayout: fl }))}
                          >
                            {fl === "left"
                              ? t("chat-exportimage.footer_left")
                              : fl === "outer"
                                ? t("chat-exportimage.footer_outer")
                                : fl === "center"
                                  ? t("chat-exportimage.footer_center")
                                  : t("chat-exportimage.footer_split")}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}
                </section>

                {/* Section 2: Privacy & Watermark */}
                <section className="share-section">
                  <div className="share-section-head">
                    <span className="share-section-label">{t("chat-exportimage.section_privacy")}</span>
                    <span className={cx("share-section-badge", badgeState.clean && "clean")} data-redact-badge>
                      {badgeState.text}
                    </span>
                  </div>

                  <div className="share-seg-grid" role="radiogroup" aria-label={t("chat-exportimage.redact_mode")}>
                    {(["off", "redact", "mask-solid", "mask-mosaic"] as const).map((m) => (
                      <button
                        key={m}
                        type="button"
                        role="radio"
                        className="share-seg-btn"
                        aria-checked={prefs.mode === m}
                        data-mode={m}
                        onClick={() => updatePrefs((p) => ({ ...p, mode: m }))}
                      >
                        {m === "off"
                          ? t("chat-exportimage.mode_off")
                          : m === "redact"
                            ? t("chat-exportimage.mode_redact")
                            : m === "mask-solid"
                              ? t("chat-exportimage.mode_solid")
                              : t("chat-exportimage.mode_mosaic")}
                      </button>
                    ))}
                  </div>

                  <div className="share-chip-wrap">
                    {(["secrets", "pii", "networkPaths"] as const).map((cat) => (
                      <button
                        key={cat}
                        type="button"
                        className="share-chip"
                        aria-pressed={prefs.categories[cat]}
                        data-cat={cat}
                        onClick={() => updatePrefs((p) => ({
                          ...p,
                          categories: { ...p.categories, [cat]: !p.categories[cat] },
                        }))}
                      >
                        <span className="share-chip-dot" aria-hidden="true" />
                        <span>
                          {cat === "secrets"
                            ? t("chat-exportimage.cat_secrets")
                            : cat === "pii"
                              ? t("chat-exportimage.cat_pii")
                              : t("chat-exportimage.cat_network")}
                        </span>
                        <span className="share-chip-count" data-cat-count={cat}>{stats.counts[cat]}</span>
                      </button>
                    ))}
                    <button
                      type="button"
                      className="share-chip"
                      aria-pressed={prefs.anonSender}
                      data-toggle="anonSender"
                      onClick={() => updatePrefs((p) => ({ ...p, anonSender: !p.anonSender }))}
                    >
                      <span className="share-chip-dot" aria-hidden="true" />
                      {t("chat-exportimage.anon_sender")}
                    </button>
                    <button
                      type="button"
                      className="share-chip"
                      aria-pressed={prefs.watermark}
                      data-toggle="watermark"
                      onClick={() => updatePrefs((p) => {
                        const turningOn = !p.watermark;
                        return {
                          ...p,
                          watermark: turningOn,
                          watermarkText: turningOn && !p.watermarkText.trim()
                            ? t("chat-exportimage.watermark_default")
                            : p.watermarkText,
                        };
                      })}
                    >
                      <span className="share-chip-dot" aria-hidden="true" />
                      {t("chat-exportimage.watermark")}
                    </button>
                  </div>

                  {prefs.watermark && (
                    <div className="share-sub-box" data-watermark-options>
                      <input
                        type="text"
                        className="share-term-input"
                        maxLength={32}
                        value={prefs.watermarkText}
                        placeholder={t("chat-exportimage.watermark_placeholder")}
                        aria-label={t("chat-exportimage.watermark_placeholder")}
                        data-watermark-input
                        onChange={(e) => updatePrefs((p) => ({ ...p, watermarkText: e.target.value }))}
                      />
                      <div className="share-sub-seg" role="radiogroup" aria-label={t("chat-exportimage.watermark_style")}>
                        {(["tiled", "center", "corner", "ribbon"] as const).map((ws) => (
                          <button
                            key={ws}
                            type="button"
                            role="radio"
                            aria-checked={prefs.watermarkStyle === ws}
                            data-wm-style={ws}
                            onClick={() => updatePrefs((p) => ({ ...p, watermarkStyle: ws }))}
                          >
                            {ws === "tiled"
                              ? t("chat-exportimage.wm_tiled")
                              : ws === "center"
                                ? t("chat-exportimage.wm_center")
                                : ws === "corner"
                                  ? t("chat-exportimage.wm_corner")
                                  : t("chat-exportimage.wm_ribbon")}
                          </button>
                        ))}
                      </div>
                      <div className="share-sub-seg" role="radiogroup" aria-label={t("chat-exportimage.watermark_strength")}>
                        {(["soft", "strong"] as const).map((st) => (
                          <button
                            key={st}
                            type="button"
                            role="radio"
                            aria-checked={prefs.watermarkStrength === st}
                            data-wm-strength={st}
                            onClick={() => updatePrefs((p) => ({ ...p, watermarkStrength: st }))}
                          >
                            {st === "soft" ? t("chat-exportimage.wm_soft") : t("chat-exportimage.wm_strong")}
                          </button>
                        ))}
                      </div>
                    </div>
                  )}

                  <div className="share-sub-box">
                    <div className="share-term-input-row">
                      <input
                        type="text"
                        className="share-term-input"
                        value={termInput}
                        placeholder={t("chat-exportimage.terms_placeholder")}
                        aria-label={t("chat-exportimage.terms_placeholder")}
                        data-term-input
                        onChange={(e) => setTermInput(e.target.value)}
                        {...termIme.handlers}
                        onBlur={termIme.onBlur}
                        onKeyDown={(e) => {
                          if (e.key === "Enter" && !termIme.busy(e.nativeEvent)) {
                            e.preventDefault();
                            addCustomTerms(termInput);
                            setTermInput("");
                          }
                        }}
                      />
                      <button
                        type="button"
                        className="share-term-add-btn"
                        data-term-add
                        onClick={() => {
                          addCustomTerms(termInput);
                          setTermInput("");
                        }}
                      >
                        {t("chat-exportimage.add")}
                      </button>
                    </div>
                    {customTerms.length > 0 && (
                      <div className="share-term-tags" data-term-tags>
                        {customTerms.map((term) => (
                          <span key={term} className="share-term-tag">
                            <span>{term}</span>
                            <button
                              type="button"
                              aria-label={t("chat-exportimage.remove_term", { term })}
                              onClick={() => {
                                pushUndo();
                                const next = customTerms.filter((item) => item !== term);
                                setCustomTerms(next);
                                syncTermsStorage(next, prefs.rememberTerms);
                              }}
                            >
                              ×
                            </button>
                          </span>
                        ))}
                      </div>
                    )}
                    <div className="share-remember-row">
                      <label className="share-remember-label">
                        <input
                          type="checkbox"
                          checked={prefs.rememberTerms}
                          data-remember-terms
                          onChange={(e) => {
                            const checked = e.target.checked;
                            updatePrefs((p) => ({ ...p, rememberTerms: checked }));
                            syncTermsStorage(customTerms, checked);
                          }}
                        />
                        <span>{t("chat-exportimage.remember_terms")}</span>
                      </label>
                      {stats.exempt > 0 && (
                        <button
                          type="button"
                          className="share-mini-btn"
                          data-restore-exempt
                          onClick={() => {
                            pushUndo();
                            setExemptIds(new Set());
                            toast(t("chat-exportimage.exemptions_restored"), "info");
                          }}
                        >
                          {t("chat-exportimage.restore_exempt")}
                        </button>
                      )}
                    </div>
                  </div>
                </section>

                {/* Section 3: Canvas & Style */}
                <section className="share-section">
                  <div className="share-section-head">
                    <span className="share-section-label">{t("chat-exportimage.section_canvas")}</span>
                  </div>

                  <div
                    className="share-surface-grid"
                    role="radiogroup"
                    aria-label={t("chat-exportimage.section_canvas")}
                    data-surface-grid
                    data-preview-theme={resolvedScheme}
                  >
                    {(["plain", "mist", "paper", "aurora"] as const).map((surf) => (
                      <button
                        key={surf}
                        type="button"
                        role="radio"
                        className="share-surface-btn"
                        aria-checked={prefs.surface === surf}
                        data-surface-option={surf}
                        onClick={() => updatePrefs((p) => ({ ...p, surface: surf }))}
                      >
                        <span className={`share-swatch ${surf}`} aria-hidden="true" />
                        <span>
                          {surf === "plain"
                            ? t("chat-exportimage.surface_plain")
                            : surf === "mist"
                              ? t("chat-exportimage.surface_mist")
                              : surf === "paper"
                                ? t("chat-exportimage.surface_paper")
                                : t("chat-exportimage.surface_aurora")}
                        </span>
                      </button>
                    ))}
                  </div>

                  <div className="share-ctrl-row">
                    <span className="share-ctrl-name">{t("chat-exportimage.theme")}</span>
                    <div className="share-seg-grid" role="radiogroup" aria-label={t("chat-exportimage.theme")}>
                      {(["auto", "light", "dark"] as const).map((tm) => (
                        <button
                          key={tm}
                          type="button"
                          role="radio"
                          className="share-seg-btn"
                          aria-checked={prefs.themeMode === tm}
                          data-theme-option={tm}
                          onClick={() => updatePrefs((p) => ({ ...p, themeMode: tm }))}
                        >
                          {tm === "auto"
                            ? t("chat-exportimage.theme_auto")
                            : tm === "light"
                              ? t("chat-exportimage.theme_light")
                              : t("chat-exportimage.theme_dark")}
                        </button>
                      ))}
                    </div>
                  </div>

                  <div className="share-ctrl-row align-start" data-width-control>
                    <span className="share-ctrl-name">{t("chat-exportimage.width")}</span>
                    <div className="share-width-stack">
                      <div className="share-seg-grid" role="radiogroup" aria-label={t("chat-exportimage.width")}>
                        {(["mobile", "standard", "wide"] as const).map((preset) => {
                          const px = SHARE_WIDTH_PRESETS[preset];
                          const tip = preset === "mobile"
                            ? t("chat-exportimage.width_mobile_tip")
                            : preset === "standard"
                              ? t("chat-exportimage.width_standard_tip")
                              : t("chat-exportimage.width_wide_tip");
                          return (
                            <button
                              key={preset}
                              type="button"
                              role="radio"
                              className="share-seg-btn"
                              aria-checked={activeWidth === px}
                              aria-label={tip}
                              title={tip}
                              data-width-option={preset}
                              data-width-preset={px}
                              onClick={() => applyCanvasWidth(px)}
                            >
                              {preset === "mobile"
                                ? t("chat-exportimage.width_mobile")
                                : preset === "standard"
                                  ? t("chat-exportimage.width_standard")
                                  : t("chat-exportimage.width_wide")}
                            </button>
                          );
                        })}
                      </div>
                      <div className="share-width-free-row">
                        <input
                          type="range"
                          className="share-width-slider"
                          min={SHARE_WIDTH_SLIDER_MIN}
                          max={SHARE_WIDTH_SLIDER_MAX}
                          step={10}
                          value={Math.min(SHARE_WIDTH_SLIDER_MAX, Math.max(SHARE_WIDTH_SLIDER_MIN, activeWidth))}
                          aria-label={t("chat-exportimage.width_slider")}
                          data-width-slider
                          onChange={(e) => applyCanvasWidth(Number(e.target.value))}
                        />
                        <div className="share-width-input-wrap">
                          <input
                            type="number"
                            inputMode="numeric"
                            min={MIN_SHARE_WIDTH}
                            step={10}
                            className="share-width-number"
                            value={widthDraft}
                            aria-label={t("chat-exportimage.width_custom_input")}
                            data-width-input
                            onChange={handleWidthInputChange}
                            onBlur={commitWidthDraft}
                            onKeyDown={(e) => {
                              if (e.key === "Enter") {
                                e.preventDefault();
                                commitWidthDraft();
                                e.currentTarget.blur();
                              } else if (e.key === "Escape") {
                                e.stopPropagation();
                                setWidthDraft(String(prefs.canvasWidth));
                                e.currentTarget.blur();
                              }
                            }}
                          />
                          <span className="share-width-unit" aria-hidden="true">px</span>
                        </div>
                      </div>
                    </div>
                  </div>

                  <div className="share-ctrl-row">
                    <span className="share-ctrl-name">{t("chat-exportimage.paging")}</span>
                    <div className="share-seg-grid" role="radiogroup" aria-label={t("chat-exportimage.paging")}>
                      {(["auto", "single"] as const).map((pg) => (
                        <button
                          key={pg}
                          type="button"
                          role="radio"
                          className="share-seg-btn"
                          aria-checked={prefs.paging === pg}
                          data-paging-option={pg}
                          onClick={() => updatePrefs((p) => ({ ...p, paging: pg }))}
                        >
                          {pg === "auto" ? t("chat-exportimage.paging_auto") : t("chat-exportimage.paging_single")}
                        </button>
                      ))}
                    </div>
                  </div>
                </section>
              </div>

              {/* Footer actions */}
              <div className="share-panel-foot">
                {download === "failed" && (
                  <p role="alert" className="text-submeta text-ink">
                    {prefs.paging === "single" ? t("chat-exportimage.single_failed") : t("chat-exportimage.download_failed")}
                  </p>
                )}
                {Array.isArray(download) && (
                  <div role="status" className={cx("flex gap-2 text-submeta text-ink-2", download.length === 1 ? "items-center" : "flex-col")}>
                    <div className="flex shrink-0 gap-2 overflow-x-auto">
                      {download.map((url, i) => (
                        <img
                          key={url}
                          className="h-14 w-12 shrink-0 rounded-control border border-line object-cover object-left-top"
                          src={url}
                          alt={pngName(i, download.length)}
                          loading="lazy"
                        />
                      ))}
                    </div>
                    <span>{t("chat-exportimage.png_ready")}</span>
                  </div>
                )}
                <div className="share-foot-primary-row">
                  <button
                    type="button"
                    className="share-btn share-btn-secondary"
                    disabled={!messages || Boolean(failed) || exporting !== null}
                    data-testid="export-copy"
                    onClick={() => void handleCopyImage()}
                  >
                    {exporting === "copy" ? <Spinner size={13} /> : <Icon name="copy" size={14} />}
                    <span>{t("chat-exportimage.copy_image")}</span>
                  </button>
                  <button
                    type="button"
                    className="share-btn share-btn-primary"
                    disabled={!messages || Boolean(failed) || exporting !== null}
                    aria-busy={exporting === "download"}
                    data-testid="export-download"
                    onClick={() => void handleDownload()}
                  >
                    {exporting === "download" ? <Spinner size={13} /> : <Icon name="download" size={14} />}
                    <span aria-live="polite">
                      {exporting === "download"
                        ? t("chat-exportimage.preparing")
                        : pageCount > 1
                          ? t("chat-exportimage.download_n", { count: pageCount })
                          : t("chat-exportimage.download")}
                    </span>
                  </button>
                </div>
                <button
                  type="button"
                  className="share-btn share-btn-ghost"
                  disabled={!messages || Boolean(failed)}
                  data-testid="export-copy-text"
                  onClick={() => void handleCopyRedactedText()}
                >
                  {t("chat-exportimage.copy_redacted_text")}
                </button>
              </div>
            </aside>
          </div>
        </div>
      </div>

      {hlPopover && (
        <ShareHighlightPopover
          left={hlPopover.left}
          top={hlPopover.top}
          color={activePopoverHighlight?.color ?? prefs.hlColor}
          style={activePopoverHighlight?.style ?? prefs.hlStyle}
          onColor={(c) => applyHighlight(hlPopover.text, c, activePopoverHighlight?.style ?? prefs.hlStyle)}
          onStyle={(s) => applyHighlight(hlPopover.text, activePopoverHighlight?.color ?? prefs.hlColor, s)}
          onMaskOnce={() => {
            const text = hlPopover.text;
            pushUndo();
            setHighlights((prev) => prev.filter((h) => h.text !== text));
            setManualTerms((prev) => (prev.some((m) => m.toLowerCase() === text.toLowerCase()) ? prev : [...prev, text]));
            if (prefs.mode === "off") updatePrefs((p) => ({ ...p, mode: "mask-solid" }));
            setHlPopover(null);
            toast(t("chat-exportimage.converted_mask_once"), "info");
          }}
          onBlockTerm={() => {
            const text = hlPopover.text;
            pushUndo();
            setHighlights((prev) => prev.filter((h) => h.text !== text));
            addCustomTerms(text, true);
            setHlPopover(null);
          }}
          onRemove={() => {
            const text = hlPopover.text;
            pushUndo();
            setHighlights((prev) => prev.filter((h) => h.text !== text));
            setHlPopover(null);
            toast(t("chat-exportimage.highlight_removed"), "info");
          }}
        />
      )}
    </>,
    document.body,
  );
}

export default ExportImage;

// ── Singleton lazy mount host (used by views/shell/chat/share-image.ts openShareImage) ──

interface MountedHost {
  host: HTMLDivElement;
  root: Root;
  open: (source: ShareImageSource) => void;
}

let mounted: MountedHost | null = null;

function ShareImageHost({
  initial,
  onReady,
  onDispose,
}: {
  initial: ShareImageSource;
  onReady: (open: (source: ShareImageSource) => void) => void;
  onDispose: () => void;
}) {
  const [state, setState] = useState<{ source: ShareImageSource; seq: number; open: boolean }>({ source: initial, seq: 1, open: true });

  useEffect(() => {
    onReady((next) => setState((prev) => ({ source: next, seq: prev.seq + 1, open: true })));
  }, [onReady]);

  useEffect(() => {
    if (state.open) return;
    const timer = window.setTimeout(onDispose, EXIT_UNMOUNT_MS);
    return () => window.clearTimeout(timer);
  }, [state.open, onDispose]);

  return (
    <ExportImage
      key={state.seq}
      open={state.open}
      source={state.source}
      onClose={() => setState((prev) => ({ ...prev, open: false }))}
    />
  );
}

/** Mounts (or reuses) the singleton share-image dialog over the page; tears itself down after exit. */
export function mountShareImage(source: ShareImageSource): void {
  if (mounted) {
    if (mounted.host.isConnected) {
      mounted.open(source);
      return;
    }
    mounted.root.unmount();
    mounted = null;
  }
  const host = document.createElement("div");
  host.dataset.shareImageHost = "";
  document.body.append(host);
  const root = createRoot(host);
  let pending: ShareImageSource | null = null;
  let opener: ((next: ShareImageSource) => void) | null = null;
  const entry: MountedHost = {
    host,
    root,
    open(next) {
      if (opener) opener(next);
      else pending = next;
    },
  };
  mounted = entry;
  const dispose = () => {
    if (mounted === entry) mounted = null;
    root.unmount();
    host.remove();
  };
  root.render(
    <ShareImageHost
      initial={source}
      onReady={(fn) => {
        opener = fn;
        if (pending) {
          const next = pending;
          pending = null;
          fn(next);
        }
      }}
      onDispose={dispose}
    />,
  );
}

/** Unmounts the singleton share-image host immediately (used by tests to avoid leaking portals across cases). */
export function disposeShareImageHost(): void {
  if (!mounted) return;
  const current = mounted;
  mounted = null;
  current.root.unmount();
  current.host.remove();
}

/** What html-to-image draws: strips floating HTML bars, table copy controls, code block Copy/Wrap buttons (keeping
 *  the language label), Mermaid toolbars, live brush overlays, and preview page-break hints. */
export function keep(node: HTMLElement): boolean {
  if (node instanceof HTMLElement && node.closest("[data-card-export-actions], [data-html-card-actions], [data-table-copy], .share-live-brush-overlay, .share-delete-hover-overlay, [data-share-delete-hover], [data-share-page-break], [data-share-resize-handle], [data-share-resize-badge]")) return false;
  return !(node instanceof HTMLButtonElement && node.closest("pre, [data-code-bar], [data-mermaid]"));
}

function pngName(index: number, count: number): string {
  return count > 1 ? `Persona-${index + 1}.png` : "Persona-share.png";
}

// A scripted download can be declined without an exception. The thumbnails use the
// actual PNGs so people can still save them with the browser's own image menu.
function requestPngDownloads(urls: readonly string[]) {
  urls.forEach((url, i) => {
    const a = document.createElement("a");
    a.href = url;
    a.download = pngName(i, urls.length);
    document.body.appendChild(a);
    try {
      a.click();
    } catch {
      // The image remains available in the dialog.
    } finally {
      a.remove();
    }
  });
}

// Font loading and image decoding can stay pending indefinitely. Bound each step separately
// so a multi-page export that is making progress still has time to finish.
async function captureStep<T>(work: Promise<T>, signal?: AbortSignal): Promise<T> {
  let stop!: () => void;
  const stopped = new Promise<never>((_, reject) => {
    stop = () => reject(new Error("PNG capture stopped"));
  });
  const timer = window.setTimeout(stop, 30_000);
  signal?.addEventListener("abort", stop);
  try {
    return await Promise.race([work, stopped]);
  } finally {
    window.clearTimeout(timer);
    signal?.removeEventListener("abort", stop);
  }
}

/** Until what loads later has: fonts, pictures, diagrams (at most 6 s), then two frames. */
async function settle(box: HTMLElement): Promise<void> {
  const until = Date.now() + 6000;
  await document.fonts?.ready;
  for (;;) {
    const pendingSigns = hasPendingSigns();
    const images = [...box.querySelectorAll("img")].filter((i) => !i.complete);
    const diagrams = [...box.querySelectorAll("[data-mermaid]")].filter((d) => !d.querySelector("[data-mermaid-diagram], svg"));
    if ((!pendingSigns && !images.length && !diagrams.length) || Date.now() > until) break;
    await new Promise((r) => setTimeout(r, 100));
  }
  await new Promise((r) => requestAnimationFrame(() => requestAnimationFrame(r)));
}

/** The heading (with `heading`), then each message (and optional normalized selection block), as blocks the pages are built from. */
function exportBlocks(
  messages: ExportMessage[],
  chat: ForwardChat,
  heading: boolean,
  subtitle: string,
  anonSender: boolean,
  speakerLabels: { user: string; assistant: string },
  selection?: { source: ShareImageSelectionSource; html: string; fallbackAuthor: string },
): React.ReactNode[] {
  const out: React.ReactNode[] = [];
  if (heading) {
    out.push(
      <div key="heading" data-export-block data-export-block-key="heading" className="flex flex-col gap-1 border-b border-line pb-3.5">
        {chat.title && <span className="text-card-title font-semibold text-ink">{chat.title}</span>}
        <span className="text-submeta text-ink-3">{subtitle}</span>
      </div>,
    );
  }
  for (const m of messages) {
    out.push(<ExportMessageView key={m.id} message={m} chat={chat} anonSender={anonSender} speakerLabels={speakerLabels} />);
  }
  if (selection) {
    out.push(
      <ExportSelectionView
        key="selection"
        source={selection.source}
        html={selection.html}
        fallbackAuthor={selection.fallbackAuthor}
        anonSender={anonSender}
        speakerLabels={speakerLabels}
      />,
    );
  }
  return out;
}

function ExportSelectionView({
  source,
  html,
  fallbackAuthor,
  anonSender,
  speakerLabels,
}: {
  source: ShareImageSelectionSource;
  html: string;
  fallbackAuthor: string;
  anonSender: boolean;
  speakerLabels: { user: string; assistant: string };
}) {
  if (source.role === "user") {
    return (
      <div
        data-export-block
        data-export-block-key="selection"
        data-export-block-role="user"
        data-export-block-author={source.speaker?.trim() || ""}
        data-export-selection="user"
        className="ml-auto flex flex-col items-end gap-1.5"
        style={{ maxWidth: "85%" }}
      >
        <div
          data-share-user-bubble
          className={cx("prose-j share-selection-body", USER_BUBBLE, "text-[length:var(--chat-body)]! leading-[1.6]!")}
          dangerouslySetInnerHTML={{ __html: html }}
        />
      </div>
    );
  }
  const chat = source.chat;
  const session = getSession(chat.mid, chat.sid) ?? chat.session;
  const rawAuthor = source.speaker?.trim() || fallbackAuthor;
  const author = anonymizeSpeaker({
    role: "assistant",
    name: rawAuthor,
    anonymous: anonSender,
    labels: speakerLabels,
  });
  return (
    <div
      data-export-block
      data-export-block-key="selection"
      data-export-block-role="assistant"
      data-export-block-author={rawAuthor}
      data-export-selection="assistant"
      className="flex flex-col gap-1.5"
    >
      {!anonSender && (
        <span className="flex items-center gap-1.5 text-label font-semibold text-ink-2" data-share-speaker>
          {chat.assistant ? <PersonaAvatar size={16} /> : session ? <SessionMark s={session} size={16} /> : <Icon name="chat" size={14} />}
          {author}
        </span>
      )}
      <div data-share-body-root="" className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]! [&_.prose-j_pre]:overflow-x-hidden! [&_.prose-j_pre]:whitespace-pre-wrap! [&_.prose-j_pre]:[overflow-wrap:anywhere]!">
        <div className="prose-j share-selection-body" dangerouslySetInnerHTML={{ __html: html }} />
      </div>
    </div>
  );
}

function ExportMessageView({
  message: m,
  chat,
  anonSender,
  speakerLabels,
}: {
  message: ExportMessage;
  chat: ForwardChat;
  anonSender: boolean;
  speakerLabels: { user: string; assistant: string };
}) {
  if (m.role === "user") {
    const singleImage = m.images.length === 1;
    return (
      <div
        data-export-block
        data-export-block-key={`msg:${m.id}`}
        data-export-block-role="user"
        data-export-block-author={m.author}
        className="ml-auto flex flex-col items-end gap-1.5"
        style={{ maxWidth: "85%" }}
      >
        {m.images.length > 0 && (
          <div className="flex flex-wrap justify-end gap-1">
            {m.images.map((im) => (
              <SignedImg
                key={im.id}
                src={imageURL(chat.mid, chat.sid, im.id)}
                alt=""
                className={singleImage ? "rounded-control object-contain" : "size-24 rounded-control object-cover"}
                style={singleImage ? { maxWidth: "min(100%, 320px)", maxHeight: 240 } : undefined}
              />
            ))}
          </div>
        )}
        {m.text && (
          <div data-share-user-bubble className={cx(USER_BUBBLE, "text-[length:var(--chat-body)] leading-[1.6]")}>
            {m.text}
          </div>
        )}
      </div>
    );
  }
  const session = getSession(chat.mid, chat.sid) ?? chat.session;
  const author = anonymizeSpeaker({
    role: "assistant",
    name: m.author,
    anonymous: anonSender,
    labels: speakerLabels,
  });
  return (
    <div
      data-export-block
      data-export-block-key={`msg:${m.id}`}
      data-export-block-role="assistant"
      data-export-block-author={m.author}
      className="flex flex-col gap-1.5"
    >
      {!anonSender && (
        <span className="flex items-center gap-1.5 text-label font-semibold text-ink-2" data-share-speaker>
          {m.role === "persona" ? <PersonaAvatar size={16} /> : m.role === "agent" && session ? <SessionMark s={session} size={16} /> : <Icon name="chat" size={14} />}
          {author}
        </span>
      )}
      <CardExportMode.Provider value>
        <CardConversation.Provider value={chat.sid}>
          <CardItem.Provider value={{ id: m.id, text: m.text }}>
            <ReplyPicturesExport.Provider value>
              <div data-share-body-root="" className="[&_.prose-j]:text-[length:var(--chat-body)]! [&_.prose-j]:leading-[1.6]! [&_.prose-j_pre]:overflow-x-hidden! [&_.prose-j_pre]:whitespace-pre-wrap! [&_.prose-j_pre]:[overflow-wrap:anywhere]!">
                <Markdown text={m.text} mid={chat.mid} cwd={session?.cwd} lineBreaks />
              </div>
            </ReplyPicturesExport.Provider>
          </CardItem.Provider>
        </CardConversation.Provider>
      </CardExportMode.Provider>
    </div>
  );
}

export type { ForwardPick };
