import { useCallback, useLayoutEffect, useRef, useState } from "react";
import { edge, enabled, step } from "./menu-model";
import { cx } from "./atoms";

/** One geometry for every segmented control (docs/design/DESIGN_SYSTEM.md 3.7.1.1), concentric by construction: the
 *  track's 8 px corner (`rounded-control`) minus its 2 px padding (`p-0.5`) is the thumb's and the segments' 6 px
 *  (`rounded-chip`). A thumb as round as its track (8 px in 8 px) pinches at the corners. Segment words are 12 px
 *  (`text-label`). A pill-shaped row (`rounded-full` track and thumb) is concentric as it is and keeps its own. */
export const SEGMENT_TRACK = "rounded-control p-0.5";
export const SEGMENT_THUMB = "rounded-chip";
export const SEGMENT = "relative z-[1] whitespace-nowrap rounded-chip text-label transition-colors duration-150";

/** Where the chosen segment sits inside the track, in the track's own pixels. */
export type ThumbBox = { x: number; y: number; w: number; h: number };

/** The box of the segment marked `data-selected="true"` among the track's direct children, or null when none is. */
export function selectedBox(track: HTMLElement): ThumbBox | null {
  const el = track.querySelector<HTMLElement>(':scope > [data-selected="true"]');
  if (!el || !el.offsetWidth) return null;
  return { x: el.offsetLeft, y: el.offsetTop, w: el.offsetWidth, h: el.offsetHeight };
}

/** A radio group's keys (Segmented's, #24539): Arrow keys, Home and End choose the segment they reach and move the focus
 *  to it, one keyboard stop for the whole row (the chosen segment has tabIndex 0, the others -1). `choose` gets the
 *  reached segment's index; the focus goes to that `[role="radio"]` among the pressed one's siblings. */
export function onSegmentKey(e: React.KeyboardEvent<HTMLElement>, i: number, _n: number, choose: (j: number) => void) {
  const k = e.key;
  const dir = k === "ArrowRight" || k === "ArrowDown" ? 1 : k === "ArrowLeft" || k === "ArrowUp" ? -1 : 0;
  if (!dir && k !== "Home" && k !== "End") return;
  const rows = Array.from(e.currentTarget.parentElement?.querySelectorAll<HTMLElement>(':scope > [role="radio"]') ?? []);
  const j = dir ? step(rows, i, dir) : edge(rows, k === "End");
  e.preventDefault();
  if (j < 0 || !enabled(rows[j])) return;
  choose(j);
  rows[j]!.focus();
}

/** The track every segmented control draws (#3559, after Moshi): a ~7% ink bed with one thumb that slides under the
 *  chosen segment (a transform, 200 ms on the design system's ease; none under reduced motion). The segments are the
 *  children, each a button marked `data-selected` and `relative z-[1]`; roles and keyboard stay the callers'. The thumb
 *  starts where it belongs, it does not slide in on the first paint. `ref` reaches the track itself, for a track that is
 *  also the row that scrolls sideways (useSidewaysRow); a callback ref is called with null when the track goes. */
export function SegmentedTrack({ role, label, className, thumbClassName, children, ref: outer, ...rest }: { role: "radiogroup" | "tablist"; label: string; className?: string; thumbClassName: string; children: React.ReactNode; ref?: React.Ref<HTMLDivElement> } & Omit<React.HTMLAttributes<HTMLDivElement>, "role" | "className">) {
  const ref = useRef<HTMLDivElement>(null);
  const joined = useCallback((el: HTMLDivElement | null) => {
    ref.current = el;
    if (typeof outer === "function") outer(el);
    else if (outer) outer.current = el;
  }, [outer]);
  const [box, setBox] = useState<ThumbBox | null>(null);
  const [ready, setReady] = useState(false);

  // Measured when another segment is chosen, when the track or a segment is resized (labels, a wrapped row, fonts
  // arriving, a hidden panel being shown) and when segments come, go or move. Not after every render: reading the box
  // makes the browser lay out the whole page, and a parent that re-renders on every update (the sidebar) paid that
  // each time (#36378). Finding the chosen segment reads no layout.
  const chosen = useRef<Element | null>(null);
  useLayoutEffect(() => {
    const track = ref.current;
    const el = track?.querySelector(':scope > [data-selected="true"]') ?? null;
    if (!track || el === chosen.current) return;
    chosen.current = el;
    const next = selectedBox(track);
    setBox((prev) => (prev && next && prev.x === next.x && prev.y === next.y && prev.w === next.w && prev.h === next.h ? prev : next));
  });
  // One ResizeObserver per mounted track. Segments that come and go are followed through a MutationObserver on the
  // track's child list, so a parent re-render (new `children` elements, same segments) no longer disconnects and
  // re-observes everything: each observe() delivers an initial callback that forces layout.
  useLayoutEffect(() => {
    const track = ref.current;
    if (!track || typeof ResizeObserver === "undefined") return;
    const measure = () => {
      const next = selectedBox(track);
      setBox((prev) => (prev && next && prev.x === next.x && prev.y === next.y && prev.w === next.w && prev.h === next.h ? prev : next));
    };
    const ro = new ResizeObserver(measure);
    ro.observe(track);
    for (const c of Array.from(track.children)) ro.observe(c);
    const mo = typeof MutationObserver === "undefined" ? null : new MutationObserver((records) => {
      for (const r of records) {
        for (const n of Array.from(r.removedNodes)) if (n instanceof Element) ro.unobserve(n);
        for (const n of Array.from(r.addedNodes)) if (n instanceof Element && n.parentNode === track) ro.observe(n);
      }
      // a segment that went or moved can shift the chosen one without resizing anything
      measure();
    });
    mo?.observe(track, { childList: true });
    return () => {
      mo?.disconnect();
      ro.disconnect();
    };
  }, []);
  useLayoutEffect(() => {
    if (!box || ready) return;
    const id = requestAnimationFrame(() => setReady(true));
    return () => cancelAnimationFrame(id);
  }, [box, ready]);

  return (
    <div ref={joined} role={role} aria-label={label} className={cx("relative bg-seg-track", className)} {...rest}>
      {box && <span aria-hidden data-testid="seg-thumb" data-ready={ready} className={cx("seg-thumb", thumbClassName)} style={{ width: box.w, height: box.h, transform: `translate(${box.x}px, ${box.y}px)` }} />}
      {children}
    </div>
  );
}

