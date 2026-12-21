import { useEffect, useLayoutEffect, useRef, type RefObject } from "react";

type Watch = { heights: Map<string, number>; ro: ResizeObserver; rows: Map<Element, string> };

/** While a short transcript draws in normal flow (`windowed` empty), keeps `heights` holding each `[data-flow-row]`
 *  row's height under its key: the preview VirtualTranscriptRows starts from when the window takes over. A
 *  ResizeObserver reports the heights after layout, so no render reads them: reading every row in a layout effect after
 *  every render laid out the whole page each time (#36378). A new map (another session or width) observes every row
 *  again; a row that leaves takes its height with it. */
export function useFlowRowHeights(scroller: HTMLElement | null, heights: Map<string, number>, windowed: RefObject<unknown>): void {
  const watch = useRef<Watch | null>(null);
  useLayoutEffect(() => {
    let w = watch.current;
    if (!scroller || windowed.current || typeof ResizeObserver === "undefined") {
      w?.ro.disconnect();
      watch.current = null;
      return;
    }
    if (w?.heights !== heights) {
      w?.ro.disconnect();
      const rows = new Map<Element, string>();
      const ro = new ResizeObserver((entries) => {
        for (const e of entries) {
          const key = rows.get(e.target);
          const height = e.borderBoxSize?.[0]?.blockSize ?? e.contentRect.height;
          if (key !== undefined && height > 0) heights.set(key, height);
        }
      });
      w = watch.current = { heights, ro, rows };
    }
    for (const [row, key] of w.rows) {
      if (row.isConnected) continue;
      w.ro.unobserve(row);
      w.rows.delete(row);
      heights.delete(key);
    }
    for (const wrapper of scroller.querySelectorAll<HTMLElement>("[data-flow-row]")) {
      const row = wrapper.firstElementChild;
      if (!row || w.rows.has(row)) continue;
      w.rows.set(row, wrapper.dataset.flowRow!);
      w.ro.observe(row);
    }
  });
  useEffect(() => () => watch.current?.ro.disconnect(), []);
}
