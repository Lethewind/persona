// TEMPORARY DIAGNOSTIC (#36547, #36675): delete this file, its calls in rum.ts and its entry in docs/web/web.md once
// the cause is known. On one user's page every forced layout and style pass cost time in proportion to the page's
// elements, already at rest (about 2 µs an element), and about four times more per element after a visit to Tasks
// (layout probe, layout-probe.ts); neither the mock hub nor the same build on a page with more elements does either.
// So it is measured on that page itself: which style sheet, ours or one the browser or an extension put there, or
// which of the entry sheet's :has() rules, makes a style pass and a layout cost what they do; and what else is there.
//
// One run, in one synchronous block (no frame comes between, so nothing on screen changes): a hidden box's style pass
// and layout are timed with every sheet on, then with each candidate sheet (or rule) off in turn, each put back after.
// It stops before one that would likely end past BISECT_BUDGET_MS, and says how many it left. Only low-entropy facts
// leave: an own sheet's chunk name (its file name without the hash), "own-style" or "other" for the rest (another
// origin, an extension, an inline <style>, an adopted sheet), the kind of sheet, a rule's number, counts and
// microseconds. No address, selector or text.

/** What one run may take, checked before each sheet: a sheet turned off and back on restyles and lays out the whole
 *  page twice, so a run can end one sheet past it (on the mock at a quarter of the CPU, one took up to 350 ms). */
export const BISECT_BUDGET_MS = 150;
/** The most runs a page session makes (at four, they could be used up before the visit to Tasks it is waiting for). */
export const BISECT_RUNS = 8;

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

/** A hidden box whose layout and style pass are timed: what is pending (a sheet or a rule just turned off or back on)
 *  is laid out first and not counted. */
function probeBox(doc: Document, now: () => number) {
  const box = doc.createElement("div");
  box.style.cssText = "position:absolute;top:0;left:-10000px;width:10px;visibility:hidden;pointer-events:none";
  box.textContent = "probe";
  doc.body.append(box);
  let flip = false;
  return {
    time() {
      void box.offsetWidth;
      flip = !flip;
      let at = now();
      box.style.width = flip ? "11px" : "10px";
      void box.offsetHeight;
      const layout = now() - at;
      at = now();
      box.style.color = flip ? "red" : "blue";
      void doc.defaultView?.getComputedStyle(box).color;
      return { layout_us: us(layout), style_us: us(now() - at) };
    },
    /** Lays out what the last change left, here rather than in the next frame. */
    settle() {
      void box.offsetWidth;
    },
    remove() {
      box.remove();
    },
  };
}

/** One run over `candidates` (in the order given), with `doc`'s sheets as they are. `seen` gets each sheet measured. */
export function bisectSheets(doc: Document, now: () => number, candidates: Sheet[], seen: WeakSet<object>, origin: string, budgetMs = BISECT_BUDGET_MS): BisectRun {
  const started = now();
  const box = probeBox(doc, now);
  const measured: SheetCost[] = [];
  let left = candidates.length;
  try {
    const base = box.time();
    let last = 0;
    for (const sheet of candidates) {
      const at = now();
      if (at - started + last >= budgetMs) break; // the next sheet would likely take what the last one did
      const kind = sheet.ownerNode ? (sheet.ownerNode.nodeName === "STYLE" ? "style" : "link") : "adopted";
      const src = kind === "link" ? sheetSource(sheet.href, origin) : kind === "style" && ownNode(sheet.ownerNode!, origin) ? "own-style" : "other";
      const was = sheet.disabled;
      let cost: { layout_us: number; style_us: number };
      try {
        sheet.disabled = true;
        cost = box.time();
      } finally {
        sheet.disabled = was;
      }
      seen.add(sheet);
      left--;
      measured.push({ src, kind, ...count(sheet), ...cost });
      last = now() - at;
    }
    box.settle();
    return { base_style_us: base.style_us, base_layout_us: base.layout_us, sheets: pageSheets(doc).length, measured, left, spent_us: us(now() - started) };
  } finally {
    box.remove();
  }
}

// ── whose nodes they are ────────────────────────────────

/** The <style> elements the app writes itself (ui/font-preference.ts, ui/look.ts, ui/relayout.ts, the extension theme's
 *  two in ui/extension-content-theme.ts and ui/apply-extension-theme.ts, text-lookup/highlight.ts). */
const OWN_STYLE = "#persona-font,#persona-accent,[data-relayout],[data-extension-theme-tokens],[data-extension-theme-scoped],[data-text-lookup]";
/** A node React made or listens on (its fiber, its root container, a portal's container). */
const reactNode = (el: Element | null | undefined) => Boolean(el) && Object.keys(el!).some((k) => k.startsWith("__react") || k.startsWith("_reactListening"));

/** Whether a <style> or <link> is the app's: an own chunk, one the app writes, one React renders, index.html's own. */
export function ownNode(node: Node, origin: string): boolean {
  const el = node as Element;
  if (el.nodeName === "LINK") return sheetSource((el as HTMLLinkElement).href, origin) !== "other";
  if (el.nodeName !== "STYLE") return false;
  return el.matches(OWN_STYLE) || reactNode(el) || baseInline(el, origin);
}

export interface ForeignCounts {
  /** Elements outside the app's root (#root), the document's head and its own three elements left out. */
  outside_root: number;
  /** Of them, the ones in no subtree React made: what something else put on the page. */
  outside_root_unmanaged: number;
  /** Open shadow roots (the app makes none). */
  shadow_roots: number;
  /** Style sheets that are not the app's (adopted ones included). */
  foreign_sheets: number;
  /** <style> and stylesheet <link> elements that are not the app's. */
  foreign_style_nodes: number;
  foreign_link_nodes: number;
}

/** What else is on the page, as counts only. */
export function pageForeign(doc: Document, origin: string): ForeignCounts {
  const root = doc.getElementById("root");
  let outside = 0, unmanaged = 0, shadows = 0;
  for (const el of Array.from(doc.getElementsByTagName("*"))) if (el.shadowRoot) shadows++;
  const tops = [...Array.from(doc.body?.children ?? []), ...Array.from(doc.documentElement.children).filter((c) => c !== doc.head && c !== doc.body)];
  for (const top of tops) {
    if (top === root || top.nodeName === "SCRIPT") continue;
    const size = 1 + top.getElementsByTagName("*").length;
    outside += size;
    if (!reactNode(top) && !reactNode(top.firstElementChild)) unmanaged += size;
  }
  const foreign = (sel: string) => Array.from(doc.querySelectorAll(sel)).filter((n) => !ownNode(n, origin)).length;
  return {
    outside_root: outside,
    outside_root_unmanaged: unmanaged,
    shadow_roots: shadows,
    foreign_sheets: pageSheets(doc).filter((s) => !s.ownerNode || !ownNode(s.ownerNode, origin)).length,
    foreign_style_nodes: foreign("style"),
    foreign_link_nodes: foreign("link[rel~=stylesheet]"),
  };
}

// ── the entry sheet's :has() rules, one by one ──────────

/** The most rule runs a page session makes: one a minute, after the sheets. */
export const HAS_RUNS = 6;
/** A rule is turned off by a selector that matches nothing and has no :has(); its own text is put back after. */
const OFF = "persona-probe-off";

/** The entry sheet's style rules with :has(), nested ones included, in the order they come (their number is where they
 *  come, read against the deployed build's entry sheet). */
export function entryHasRules(doc: Document, origin: string): CSSStyleRule[] {
  const sheet = pageSheets(doc).find((s) => s.ownerNode?.nodeName === "LINK" && sheetSource(s.href, origin) === "entry-shared");
  const out: CSSStyleRule[] = [];
  const walk = (list: CSSRuleList) => {
    for (const rule of Array.from(list)) {
      if ((rule as CSSStyleRule).selectorText?.includes(":has(")) out.push(rule as CSSStyleRule);
      const inner = (rule as CSSGroupingRule).cssRules;
      if (inner) walk(inner);
    }
  };
  try {
    if (sheet) walk(sheet.cssRules);
  } catch {
    return [];
  }
  return out;
}

export interface HasRun {
  base_style_us: number;
  base_layout_us: number;
  rules: number;
  /** With every one of them off at once (the first run only). */
  all_off?: { style_us: number; layout_us: number };
  measured: { n: number; style_us: number; layout_us: number }[];
  /** Where the next run goes on; `rules` when done. */
  next: number;
  spent_us: number;
}

/** Runs fn with the selector of each rule in `rules` turned off, and puts each one's own text back after. */
function swapped<T>(rules: CSSStyleRule[], fn: () => T): T {
  const was = rules.map((r) => r.selectorText);
  try {
    for (const r of rules) r.selectorText = OFF;
    return fn();
  } finally {
    rules.forEach((r, i) => {
      r.selectorText = was[i];
    });
  }
}

/** One run: the page as it is, then (first run) every rule off at once, then rules one by one from `from` while the
 *  budget lasts. When turning them all off saves neither time a third (and half a millisecond), one by one says nothing
 *  more: done. */
export function bisectHasRules(doc: Document, now: () => number, rules: CSSStyleRule[], from: number, budgetMs = BISECT_BUDGET_MS): HasRun {
  const started = now();
  const box = probeBox(doc, now);
  const measured: HasRun["measured"] = [];
  try {
    const base = box.time();
    let next = from;
    let all_off: HasRun["all_off"];
    if (from === 0 && rules.length) {
      all_off = swapped(rules, () => box.time());
      // a third of the time and at least half a millisecond: below that a quick page's timer noise decides
      const little = (off: number, on: number) => on - off < Math.max(on / 3, 500);
      if (little(all_off.style_us, base.style_us) && little(all_off.layout_us, base.layout_us)) next = rules.length;
    }
    let last = now() - started;
    while (next < rules.length) {
      const at = now();
      if (at - started + last >= budgetMs) break;
      measured.push({ n: next, ...swapped([rules[next]], () => box.time()) });
      next++;
      last = now() - at;
    }
    box.settle();
    return { base_style_us: base.style_us, base_layout_us: base.layout_us, rules: rules.length, all_off, measured, next, spent_us: us(now() - started) };
  } finally {
    box.remove();
  }
}

/** A rule run as flat span attributes, each rule under `rule.<k>.`. */
export function hasRunAttributes(run: HasRun, brand: { browser?: string; browser_major?: number }, extra: Record<string, number>): Record<string, string | number> {
  const out: Record<string, string | number> = { ...brand, ...extra, base_style_us: run.base_style_us, base_layout_us: run.base_layout_us, rules: run.rules, measured: run.measured.length, next: run.next, spent_us: run.spent_us };
  if (run.all_off) {
    out.all_off_style_us = run.all_off.style_us;
    out.all_off_layout_us = run.all_off.layout_us;
  }
  run.measured.forEach((r, k) => {
    out[`rule.${k}.n`] = r.n;
    out[`rule.${k}.style_us`] = r.style_us;
    out[`rule.${k}.layout_us`] = r.layout_us;
  });
  return out;
}

/** The page's own base styles, never turned off: the entry sheet, the font faces, and index.html's inline <style> before
 *  the entry sheet. Without them the whole page is restyled and laid out unstyled (on the mock, 0.5 to 0.7 s at a quarter
 *  of the CPU for one of them), and the timing says nothing about the page as it is. */
const BASE_SHEETS = new Set(["entry-shared", "faces"]);
function baseSheet(s: Sheet, origin: string): boolean {
  const node = s.ownerNode as Element | null;
  if (!node) return false;
  return node.nodeName === "STYLE" ? baseInline(node, origin) : BASE_SHEETS.has(sheetSource(s.href, origin));
}
/** index.html's own <style>: in the head, before the entry sheet. */
function baseInline(node: Element, origin: string): boolean {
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
