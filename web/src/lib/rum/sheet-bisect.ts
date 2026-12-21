// TEMPORARY DIAGNOSTIC (#36547): delete this file, its call in rum.ts and its section in docs/web/web.md once the
// cause is known. On one user's page every forced layout and style pass cost time in proportion to the page's
// elements, already at rest (about 2 µs an element), and about four times more per element after a visit to Tasks
// (layout probe, layout-probe.ts); neither the mock hub nor the same build on a page with more elements does either.
// So it is measured on that page itself: which style sheet, ours or one the browser or an extension put there, makes a
// style pass and a layout cost what they do.
//
// One run, in one synchronous block (no frame comes between, so nothing on screen changes): a hidden box's style pass
// and layout are timed with every sheet on, then with each candidate sheet off in turn, the sheet put back after each.
// It stops before a sheet that would likely end past BISECT_BUDGET_MS, and says how many it left. Only low-entropy
// facts leave: an own sheet's chunk name (its file name without the hash), "other" for anything else (another origin,
// an extension, an inline <style>, an adopted sheet), the kind of sheet, and counts and microseconds. No address,
// selector or text.

/** What one run may take, checked before each sheet: a sheet turned off and back on restyles and lays out the whole
 *  page twice, so a run can end one sheet past it (on the mock at a quarter of the CPU, one sheet took up to 350 ms). */
export const BISECT_BUDGET_MS = 150;
/** The most runs a page session makes. */
export const BISECT_RUNS = 4;

export interface SheetCost {
  src: string;
  kind: "link" | "style" | "adopted";
  rules: number;
  has_rules: number;
  style_us: number;
  layout_us: number;
}

export interface BisectRun {
  base_style_us: number;
  base_layout_us: number;
  /** Every sheet on the page. */
  sheets: number;
  measured: SheetCost[];
  /** Candidates left for a later run: the budget ran out first. */
  left: number;
  spent_us: number;
}

interface Sheet {
  disabled: boolean;
  href: string | null;
  ownerNode: Node | null;
  cssRules: CSSRuleList;
}

const us = (ms: number) => Math.max(0, Math.round(ms * 1000));

/** An own sheet's chunk name: a same-origin file under /assets/, its name without the hash Vite adds; else "other". */
export function sheetSource(href: string | null, origin: string): string {
  if (!href) return "other";
  try {
    const url = new URL(href);
    const file = url.pathname.split("/").pop() ?? "";
    if (url.origin !== origin || !url.pathname.includes("/assets/") || !file.endsWith(".css")) return "other";
    const name = file.replace(/-[\w-]{8}\.css$/, "").replace(/\.css$/, "");
    return /^[\w.-]{1,64}$/.test(name) ? name : "other";
  } catch {
    return "other";
  }
}

function count(sheet: Sheet): { rules: number; has_rules: number } {
  let rules = 0, has = 0;
  const walk = (list: CSSRuleList) => {
    for (const rule of Array.from(list)) {
      rules++;
      if ((rule as CSSStyleRule).selectorText?.includes(":has(")) has++;
      const inner = (rule as CSSGroupingRule).cssRules;
      if (inner) walk(inner);
    }
  };
  try {
    walk(sheet.cssRules);
  } catch {
    return { rules: -1, has_rules: -1 }; // another origin's sheet: not readable here
  }
  return { rules, has_rules: has };
}

/** Every sheet of the page, the adopted ones after the document's own. */
export function pageSheets(doc: Document): Sheet[] {
  return [...Array.from(doc.styleSheets), ...(doc.adoptedStyleSheets ?? [])] as unknown as Sheet[];
}

/** One run over `candidates` (in the order given), with `doc`'s sheets as they are. `seen` gets each sheet measured. */
export function bisectSheets(doc: Document, now: () => number, candidates: Sheet[], seen: WeakSet<object>, origin: string, budgetMs = BISECT_BUDGET_MS): BisectRun {
  const started = now();
  const box = doc.createElement("div");
  box.style.cssText = "position:absolute;top:0;left:-10000px;width:10px;visibility:hidden;pointer-events:none";
  box.textContent = "probe";
  doc.body.append(box);
  let flip = false;
  const time = () => {
    void box.offsetWidth; // what is pending (a sheet just turned off or back on) is not counted
    flip = !flip;
    let at = now();
    box.style.width = flip ? "11px" : "10px";
    void box.offsetHeight;
    const layout = now() - at;
    at = now();
    box.style.color = flip ? "red" : "blue";
    void doc.defaultView?.getComputedStyle(box).color;
    return { layout_us: us(layout), style_us: us(now() - at) };
  };
  const measured: SheetCost[] = [];
  let left = candidates.length;
  try {
    const base = time();
    let last = 0;
    for (const sheet of candidates) {
      const at = now();
      if (at - started + last >= budgetMs) break; // the next sheet would likely take what the last one did
      const kind
 = sheet.ownerNode ? (sheet.ownerNode.nodeName === "STYLE" ? "style" : "link") : "adopted";
      const src = kind === "link" ? sheetSource(sheet.href, origin) : "other";
      const was = sheet.disabled;
      let cost: { layout_us: number; style_us: number };
      try {
        sheet.disabled = true;
        cost = time();
      } finally {
        sheet.disabled = was;
      }
      seen.add(sheet);
      left--;
      measured.push({ src, kind, ...count(sheet), ...cost });
      last = now() - at;
    }
    void box.offsetWidth; // the last sheet back on restyles the page here, not in the next frame
    return { base_style_us: base.style_us, base_layout_us: base.layout_us, sheets: pageSheets(doc).length, measured, left, spent_us: us(now() - started) };
  } finally {
    box.remove();
  }
}

/** The page's own base styles, never turned off: the entry sheet, the font faces, and index.html's inline <style> before
 *  the entry sheet. Without them the whole page is restyled and laid out unstyled (on the mock, 0.5 to 0.7 s at a quarter
 *  of the CPU for one of them), and the timing says nothing about the page as it is. */
const BASE_SHEETS = new Set(["entry-shared", "faces"]);
function baseSheet(s: Sheet, origin: string): boolean {
  const node = s.ownerNode as Element | null;
  if (!node) return false;
  if (node.nodeName !== "STYLE") return BASE_SHEETS.has(sheetSource(s.href, origin));
  if (node.parentNode !== node.ownerDocument?.head) return false;
  for (let next = node.nextElementSibling; next; next = next.nextElementSibling) {
    if (next.nodeName === "LINK" && sheetSource((next as HTMLLinkElement).href, origin) === "entry-shared") return true;
  }
  return false;
}

/** The order a run takes the sheets not measured yet: anything not ours first (an extension's is the first suspect for
 *  a page that restyles everything at rest), then our own, the newest first (what a page just loaded); the page's base
 *  styles not at all. */
export function bisectOrder(sheets: Sheet[], seen: WeakSet<object>, origin: string): Sheet[] {
  const fresh = sheets.filter((s) => !seen.has(s) && !baseSheet(s, origin));
  const ours = (s: Sheet) => Boolean(s.ownerNode) && s.ownerNode!.nodeName !== "STYLE" && sheetSource(s.href, origin) !== "other";
  return [...fresh.filter((s) => !ours(s)), ...fresh.filter(ours).reverse()];
}

/** The browser's brand and major version, from the low-entropy part of User-Agent Client Hints (Chromium browsers);
 *  nothing where the browser has none. A brand not in the list is "other"; the grease brands are left out. */
export function browserBrand(nav: { userAgentData?: { brands?: readonly { brand: string; version: string }[] } } | undefined): { browser?: string; browser_major?: number } {
  const brands = (nav?.userAgentData?.brands ?? []).filter((b) => !/not.?a.?brand/i.test(b.brand));
  if (!brands.length) return {};
  const KNOWN: Record<string, string> = { "Google Chrome": "chrome", "Microsoft Edge": "edge", Opera: "opera", Brave: "brave", Chromium: "chromium" };
  const pick = brands.find((b) => b.brand !== "Chromium") ?? brands[0];
  const major = Number.parseInt(pick.version, 10);
  return { browser: KNOWN[pick.brand] ?? "other", ...(Number.isFinite(major) ? { browser_major: major } : {}) };
}

/** A run as flat span attributes, each sheet under `sheet.<n>.`. */
export function bisectAttributes(run: BisectRun, brand: { browser?: string; browser_major?: number }, extra: Record<string, number>): Record<string, string | number> {
  const out: Record<string, string | number> = { ...brand, ...extra, base_style_us: run.base_style_us, base_layout_us: run.base_layout_us, sheets: run.sheets, measured: run.measured.length, left: run.left, spent_us: run.spent_us };
  run.measured.forEach((s, i) => {
    for (const [k, v] of Object.entries(s)) out[`sheet.${i}.${k}`] = v;
  });
  return out;
}
