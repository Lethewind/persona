// The header of a pinned outermost work summary (opened, or closing while its pin lasts) is stuck at the top of the chat
// while a 1 px mark at the summary's top is above the chat's view (#32808): one IntersectionObserver per scroller says
// so, with no layout read or React state on scroll. Stuck, the header spans its row with Collapse at its end and an
// edge under it (work-head.css), and a long code block inside the summary keeps its own sticky title bar under it
// (`--sticky-top`, #25165). Loaded with the first summary opened, its rules with it.
import "./work-head.css";
import { EDGE, headOf } from "./work-head";

const watchers = new WeakMap<Element, IntersectionObserver>();
const reports = new WeakMap<Element, (stuck: boolean) => void>();

/** Marks `group` stuck (`data-stuck`) while `mark`, at its top, is above the chat's view. */
export function watchWorkHead(mark: Element, group: HTMLElement): () => void {
  const scroller = mark.closest("[data-chat-scroll]");
  if (!scroller || typeof IntersectionObserver === "undefined") return () => {};
  let watcher = watchers.get(scroller);
  if (!watcher) {
    watcher = new IntersectionObserver((entries) => {
      for (const e of entries) reports.get(e.target)?.(!e.isIntersecting && !!e.rootBounds && e.boundingClientRect.top < e.rootBounds.top);
    }, { root: scroller });
    watchers.set(scroller, watcher);
  }
  reports.set(mark, (stuck) => {
    group.toggleAttribute("data-stuck", stuck);
    // read once as it sticks, not on scroll: a code block's title can reach the top only while the header is stuck
    const head = stuck && headOf(group);
    if (head) group.style.setProperty("--sticky-top", `${head.offsetHeight + EDGE}px`);
  });
  watcher.observe(mark);
  const w = watcher;
  return () => {
    reports.delete(mark);
    w.unobserve(mark);
    group.removeAttribute("data-stuck");
    group.style.removeProperty("--sticky-top");
  };
}
