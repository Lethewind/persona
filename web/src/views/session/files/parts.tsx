// Small pieces the files / Git panels and the file viewer share: a sub-view header with a back button, status
// badges, a two-way switch, empty states, file glyphs, and a windowed list for long code / diffs.
import { useCallback, useLayoutEffect, useState } from "react";
import { gitTone } from "../../../lib/file-panels";
import { useSidePanelHeader } from "../../../lib/panel";
import { cx, IconButton } from "../../../ui/atoms";
import { PanelHeaderTitle, type PanelHeaderTitleButton } from "../../../ui/PanelHeader";
import { t } from "../../../i18n";
import { onSegmentKey, SEGMENT, SEGMENT_THUMB, SEGMENT_TRACK, SegmentedTrack } from "../../../ui/Segmented";

// Empty and FileGlyph live in their own files, so the app shell (Empty) and the palette (FileGlyph) do not carry the
// rest of these parts on the first screen and the idle tier (#17321).
export { Empty } from "../../../ui/Empty";
export { FileGlyph } from "./file-glyph";

/** A panel header whose leading square is a back button (sub-views); PanelHeader's look otherwise. */
export function BackHeader({
  title,
  subtitle,
  leading,
  titleButton,
  actions,
  onBack,
  onClose,
}: {
  title: React.ReactNode;
  subtitle?: React.ReactNode;
  leading?: React.ReactNode;
  titleButton?: PanelHeaderTitleButton;
  actions?: React.ReactNode;
  onBack: () => void;
  onClose: () => void;
}) {
  const { expandButton } = useSidePanelHeader();
  return (
    <header className="flex h-14 shrink-0 items-center gap-2 border-b border-line px-3">
      {leading}
      <IconButton icon="chevronLeft" label={t("session-files-parts.back")} onClick={onBack} iconSize={16} />
      <PanelHeaderTitle title={title} subtitle={subtitle} titleButton={titleButton} />
      {actions}
      {expandButton}
      <IconButton icon="x" label={t("session-files-parts.close_panel")} onClick={onClose} />
    </header>
  );
}

const TONE: Record<ReturnType<typeof gitTone>, { badge: string; dot: string; label: string }> = {
  add: { badge: "bg-green-tint text-green", dot: "bg-green", label: t("session-files-parts.tone_added") },
  del: { badge: "bg-red-tint text-red", dot: "bg-red", label: t("session-files-parts.tone_deleted") },
  moved: { badge: "bg-field text-ink-2", dot: "bg-ink-3", label: t("session-files-parts.tone_moved") },
  changed: { badge: "bg-orange-tint text-orange", dot: "bg-orange", label: t("session-files-parts.tone_changed") },
};

const LETTER: Record<string, string> = {
  M: t("session-files-parts.modified"),
  A: t("session-files-parts.added"),
  D: t("session-files-parts.deleted"),
  R: t("session-files-parts.renamed"),
  C: t("session-files-parts.copied"),
  U: t("session-files-parts.untracked"),
  "!": t("session-files-parts.conflict"),
  T: t("session-files-parts.type_changed"),
};

/** A change's letter, colored like editors do. */
export function GitBadge({ letter }: { letter: string }) {
  return (
    <span
      title={LETTER[letter] ?? letter}
      className={cx("inline-flex size-[18px] shrink-0 items-center justify-center rounded-[5px] font-mono text-[10.5px] font-bold", TONE[gitTone(letter)].badge)}
    >
      {letter}
    </span>
  );
}

/** A folder that holds a change: a dot in the change's color. */
export function GitDot({ letter }: { letter: string }) {
  return <span role="img" aria-label={t("session-files-parts.contains", { change: LETTER[letter] ?? t("session-files-parts.changes") })} className={cx("size-1.5 shrink-0 rounded-full", TONE[gitTone(letter)].dot)} />;
}

/** Two (or a few) ways to show the same thing; single-line labels. A value picked in a radio group (#24539: not a tab
 *  bar): one keyboard stop, Arrow keys, Home and End choose. */
export function Segmented<T extends string>({ value, options, onChange, label }: { value: T; options: [T, string][]; onChange: (v: T) => void; label: string }) {
  return (
    <SegmentedTrack role="radiogroup" label={label} className={cx("flex h-7 shrink-0 items-center", SEGMENT_TRACK)} thumbClassName={SEGMENT_THUMB}>
      {options.map(([v, text], i) => (
        <button
          key={v}
          type="button"
          role="radio"
          aria-checked={v === value}
          tabIndex={v === value || (i === 0 && !options.some(([o]) => o === value)) ? 0 : -1}
          data-selected={v === value}
          onClick={() => onChange(v)}
          onKeyDown={(e) => onSegmentKey(e, i, options.length, (j) => onChange(options[j]![0]))}
          className={cx(
            SEGMENT, "h-6 px-2 font-medium",
            v === value ? "text-ink" : "text-ink-3 hover:text-ink",
          )}
        >
          {text}
        </button>
      ))}
    </SegmentedTrack>
  );
}

/**
 * Rows [start, end) of a fixed-height list worth rendering in a scroller: what is on screen plus some margin, moved in
 * steps so scrolling re-renders every few rows, not on every pixel. `top` is where the rows start inside the scroller.
 */
export function useWindow(scroller: React.RefObject<HTMLElement | null>, count: number, rowH: number, top = 0): [number, number] {
  const [win, setWin] = useState<[number, number]>([0, Math.min(count, 96)]);
  useLayoutEffect(() => {
    const el = scroller.current;
    if (!el || count === 0) return;
    let raf = 0;
    const STEP = 16,
      OVER = 40;
    const update = () => {
      raf = 0;
      const first = Math.floor((el.scrollTop - top) / rowH);
      const s = Math.max(0, Math.floor((first - OVER) / STEP) * STEP);
      const e = Math.min(count, Math.ceil((first + el.clientHeight / rowH + OVER) / STEP) * STEP);
      setWin((w) => (w[0] === s && w[1] === e ? w : [s, e]));
    };
    const later = () => {
      if (!raf) raf = requestAnimationFrame(update);
    };
    update();
    el.addEventListener("scroll", later, { passive: true });
    const ro = new ResizeObserver(later);
    ro.observe(el);
    return () => {
      el.removeEventListener("scroll", later);
      ro.disconnect();
      cancelAnimationFrame(raf);
    };
  }, [scroller, count, rowH, top]);
  // the count can shrink before the effect above catches up (formatted JSON → its one-line source)
  return [Math.min(win[0], count), Math.min(win[1], count)];
}

/** A boolean kept in this browser (like the app's @AppStorage). Falls back safely when storage is unavailable. */
export function useStoredFlag(key: string, initial: boolean): [boolean, (v: boolean | ((prev: boolean) => boolean)) => void] {
  const [v, setV] = useState(() => {
    try {
      const s = localStorage.getItem(key);
      return s === null ? initial : s === "1";
    } catch {
      return initial;
    }
  });
  const set = useCallback(
    (next: boolean | ((prev: boolean) => boolean)) => {
      setV((prev) => {
        const value = typeof next === "function" ? next(prev) : next;
        try {
          localStorage.setItem(key, value ? "1" : "0");
        } catch {
          // private browsing / storage disabled / quota exceeded
        }
        return value;
      });
    },
    [key],
  );
  return [v, set];
}
