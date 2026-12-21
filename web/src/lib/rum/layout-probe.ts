// The page's layout probe (lib/rum/rum.ts sends it as a `probe` span named `layout`, docs/web/web.md "Operations and
// traces"): once a minute, while the browser is idle and the page is shown, how long one forced layout and one style
// pass take, and what the page holds. Production profiles showed every forced layout on a page costing two to three
// times more after one visit to the inbox, which neither the mock hub nor a static copy of the page did: this reads
// the cost where it happens, next to the counts that could explain it. Numbers only: no text, name or selector leaves.

export interface LayoutProbe {
  /** One forced layout after a change to a hidden, absolutely placed box, in microseconds. */
  layout_us: number;
  /** One style pass after a colour change to the same box. */
  style_us: number;
  /** The composer's own measure (views/shell/chat/Composer.tsx): its parent holds its height, the box collapses and
   *  its scrollHeight is read, then all is put back. Only when asked and a chat's box is on the page. */
  composer_us?: number;
}

/** The style sheets' rules, nested ones included, of the sheets this origin can read; `has_rules` have :has(). */
export interface RuleCounts {
  sheets: number;
  rules: number;
  has_rules: number;
}

export interface PageCounts {
  elements: number;
  fonts: number;
  fonts_loading: number;
  animations: number;
}

const us = (ms: number) => Math.max(0, Math.round(ms * 1000));

export function probeLayout(doc: Document, now: () => number, composer: boolean): LayoutProbe {
  const box = doc.createElement("div");
  box.style.cssText = "position:absolute;top:0;left:-10000px;width:10px;visibility:hidden;pointer-events:none";
  box.textContent = "probe";
  doc.body.append(box);
  void box.offsetWidth; // whatever was pending before is not counted
  let at = now();
  box.style.width = "11px";
  void box.offsetHeight;
  const layout = now() - at;
  at = now();
  box.style.color = "red";
  void doc.defaultView?.getComputedStyle(box).color;
  const style = now() - at;
  box.remove();
  const out: LayoutProbe = { layout_us: us(layout), style_us: us(style) };
  const el = composer ? doc.querySelector<HTMLTextAreaElement>("main textarea") : null;
  const holder = el?.parentElement;
  if (el && holder) {
    const height = el.style.height, held = holder.style.minHeight, top = el.scrollTop;
    void el.offsetHeight;
    at = now();
    holder.style.minHeight = `${holder.getBoundingClientRect().height}px`;
    el.style.height = "0px";
    void el.scrollHeight;
    out.composer_us = us(now() - at);
    el.style.height = height;
    el.scrollTop = top;
    holder.style.minHeight = held;
  }
  return out;
}

/** How many sheets there are: rules are counted again only when this changes. */
export function sheetCount(doc: Document): number {
  return doc.styleSheets.length + (doc.adoptedStyleSheets?.length ?? 0);
}

export function ruleCounts(doc: Document): RuleCounts {
  let rules = 0, has = 0;
  const walk = (list: CSSRuleList) => {
    for (const rule of Array.from(list)) {
      rules++;
      if ((rule as CSSStyleRule).selectorText?.includes(":has(")) has++;
      const inner = (rule as CSSGroupingRule).cssRules;
      if (inner) walk(inner);
    }
  };
  for (const sheet of Array.from(doc.styleSheets)) {
    try {
      walk(sheet.cssRules);
    } catch {
      // another origin's sheet: its rules are not readable here
    }
  }
  for (const sheet of doc.adoptedStyleSheets ?? []) walk(sheet.cssRules);
  return { sheets: sheetCount(doc), rules, has_rules: has };
}

export function pageCounts(doc: Document): PageCounts {
  let loading = 0;
  doc.fonts?.forEach((f) => {
    if (f.status === "loading") loading++;
  });
  return {
    elements: doc.getElementsByTagName("*").length,
    fonts: doc.fonts?.size ?? 0,
    fonts_loading: loading,
    animations: doc.getAnimations?.().length ?? 0,
  };
}
