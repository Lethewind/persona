// @vitest-environment jsdom
import { afterEach, describe, expect, it } from "vitest";
import { bisectAttributes, bisectHasRules, bisectOrder, bisectSheets, browserBrand, hasRunAttributes, ownNode, pageForeign, pageSheets, sheetSource } from "./sheet-bisect";

const ORIGIN = "https://hub.example.com";

afterEach(() => {
  document.head.innerHTML = "";
  document.body.innerHTML = "";
});

const style = (css: string) => {
  const el = document.createElement("style");
  el.textContent = css;
  document.head.append(el);
  return el.sheet!;
};

describe("the style sheet bisect (a temporary diagnostic)", () => {
  it("names an own chunk by its file without the hash, and anything else other", () => {
    expect(sheetSource(`${ORIGIN}/assets/TaskDetailView-FxKNF_xU.css`, ORIGIN)).toBe("TaskDetailView");
    expect(sheetSource(`${ORIGIN}/persona/assets/tasks-core-hYPQ3oQ4.css`, ORIGIN)).toBe("tasks-core");
    expect(sheetSource("chrome-extension://abcdefghijklmnop/content.css", ORIGIN)).toBe("other");
    expect(sheetSource("https://cdn.example.net/assets/x-12345678.css", ORIGIN)).toBe("other");
    expect(sheetSource(`${ORIGIN}/styles/site.css`, ORIGIN)).toBe("other");
    expect(sheetSource(null, ORIGIN)).toBe("other");
  });

  it("times every sheet off in turn, puts each back, leaves no box behind and sends no selector", () => {
    const a = style(".a { color: red } .b:has(> .c) { color: blue }");
    const b = style("@media (min-width: 1px) { .d { color: green } }");
    document.body.innerHTML = "<main><p class=\"a\">words</p></main>";
    const elements = document.getElementsByTagName("*").length;
    let t = 0;
    const seen = new WeakSet<object>();
    const run = bisectSheets(document, () => (t += 0.5), bisectOrder(pageSheets(document), seen, ORIGIN), seen, ORIGIN);
    expect(run.sheets).toBe(2);
    expect(run.left).toBe(0);
    expect(run.measured).toEqual([
      { src: "other", kind: "style", rules: 2, has_rules: 1, style_us: 500, layout_us: 500 },
      { src: "other", kind: "style", rules: 2, has_rules: 0, style_us: 500, layout_us: 500 },
    ]);
    expect([a.disabled, b.disabled]).toEqual([false, false]);
    expect(seen.has(a) && seen.has(b)).toBe(true);
    expect(document.getElementsByTagName("*").length).toBe(elements);
    expect(JSON.stringify(run)).not.toMatch(/words|\.a|:has/);
    // a later run measures only what it has not measured yet
    expect(bisectOrder(pageSheets(document), seen, ORIGIN)).toEqual([]);
  });

  it("stops once its budget has gone and says how many it left", () => {
    style(".a { color: red }");
    style(".b { color: blue }");
    style(".c { color: green }");
    let t = 0;
    const seen = new WeakSet<object>();
    const run = bisectSheets(document, () => (t += 10), bisectOrder(pageSheets(document), seen, ORIGIN), seen, ORIGIN, 75);
    expect(run.measured.length).toBe(1);
    expect(run.left).toBe(2);
    expect(bisectOrder(pageSheets(document), seen, ORIGIN)).toHaveLength(2);
  });

  it("never turns off the page's base styles: the entry sheet, the font faces, index.html's inline style", () => {
    // jsdom's sheet does not hand back its <style> as ownerNode: sheets made by hand, over the real elements
    const styleEl = (css: string) => Object.assign(document.createElement("style"), { textContent: css });
    const own = (node: Element) => ({ href: null, ownerNode: node, disabled: false, cssRules: [] as unknown as CSSRuleList });
    const inlineEl = styleEl("html { background: black }");
    document.head.append(inlineEl);
    const inline = own(inlineEl);
    for (const name of ["entry-shared-B1GzqKhM", "faces-Dg11mbnq", "Markdown-CHZuSXUm"]) {
      const link = document.createElement("link");
      link.rel = "x-test"; // a real stylesheet link would make jsdom load it
      link.href = `${ORIGIN}/assets/${name}.css`;
      document.head.append(link);
    }
    const base = (href: string) => ({ href, ownerNode: [...document.head.querySelectorAll("link")].find((l) => l.href === href)!, disabled: false, cssRules: [] as unknown as CSSRuleList });
    const sheets = [inline, base(`${ORIGIN}/assets/entry-shared-B1GzqKhM.css`), base(`${ORIGIN}/assets/faces-Dg11mbnq.css`), base(`${ORIGIN}/assets/Markdown-CHZuSXUm.css`)];
    const laterEl = styleEl(".injected { color: red }"); // after the entry sheet: an extension's, or any other
    document.head.append(laterEl);
    const later = own(laterEl);
    const label = (x: unknown) => (x === later ? "injected" : x === inline ? "inline" : (x as { href: string }).href.split("/").pop());
    expect(bisectOrder([...sheets, later] as never, new WeakSet(), ORIGIN).map(label)).toEqual(["injected", "Markdown-CHZuSXUm.css"]);
  });

  it("takes sheets that are not ours first, then ours, the newest first", () => {
    const sheet = (href: string | null, node: string | null) => ({ href, ownerNode: node ? ({ nodeName: node } as Node) : null, disabled: false, cssRules: [] as unknown as CSSRuleList });
    const first = sheet(`${ORIGIN}/assets/entry-shared-B1GzqKhM.css`, "LINK");
    const later = sheet(`${ORIGIN}/assets/TaskDetailView-FxKNF_xU.css`, "LINK");
    const injected = sheet(null, "STYLE");
    const adopted = sheet(null, null);
    const foreign = sheet("chrome-extension://abcdefghijklmnop/content.css", "LINK");
    expect(bisectOrder([first, injected, later, foreign, adopted], new WeakSet(), ORIGIN)).toEqual([injected, foreign, adopted, later]) // the entry sheet stays on;
  });

  it("reads the brand and major version only, and nothing without client hints", () => {
    const nav = (brands: { brand: string; version: string }[]) => ({ userAgentData: { brands } });
    expect(browserBrand(nav([{ brand: "Not)A;Brand", version: "8" }, { brand: "Chromium", version: "143" }, { brand: "Google Chrome", version: "143" }]))).toEqual({ browser: "chrome", browser_major: 143 });
    expect(browserBrand(nav([{ brand: "Microsoft Edge", version: "142" }, { brand: "Chromium", version: "142" }]))).toEqual({ browser: "edge", browser_major: 142 });
    expect(browserBrand(nav([{ brand: "Chromium", version: "140" }, { brand: "Not_A Brand", version: "24" }]))).toEqual({ browser: "chromium", browser_major: 140 });
    expect(browserBrand(nav([{ brand: "Some Browser", version: "9" }, { brand: "Chromium", version: "139" }]))).toEqual({ browser: "other", browser_major: 9 });
    expect(browserBrand({})).toEqual({});
    expect(browserBrand(undefined)).toEqual({});
  });

  it("flattens a run into span attributes, each sheet under its index", () => {
    const attrs = bisectAttributes(
      { base_style_us: 900, base_layout_us: 800, sheets: 3, left: 1, spent_us: 4000, measured: [{ src: "tasks-core", kind: "link", rules: 137, has_rules: 5, style_us: 200, layout_us: 300 }] },
      { browser: "chrome", browser_major: 143 },
      { run: 1, elements: 1989 },
    );
    expect(attrs).toEqual({
      browser: "chrome", browser_major: 143, run: 1, elements: 1989, base_style_us: 900, base_layout_us: 800, sheets: 3, measured: 1, left: 1, spent_us: 4000,
      "sheet.0.src": "tasks-core", "sheet.0.kind": "link", "sheet.0.rules": 137, "sheet.0.has_rules": 5, "sheet.0.style_us": 200, "sheet.0.layout_us": 300,
    });
  });

  it("tells the app's own <style> elements from anything else, and counts what else is on the page", () => {
    const own = Object.assign(document.createElement("style"), { id: "persona-accent" });
    const relayout = document.createElement("style");
    relayout.dataset.relayout = "";
    const injected = document.createElement("style");
    document.head.append(own, relayout, injected);
    const link = document.createElement("link");
    link.rel = "x-test";
    link.href = "chrome-extension://abcdefghijklmnop/content.css";
    expect([ownNode(own, ORIGIN), ownNode(relayout, ORIGIN), ownNode(injected, ORIGIN), ownNode(link, ORIGIN)]).toEqual([true, true, false, false]);

    document.body.innerHTML = '<div id="root"><main><p>words</p></main></div>';
    const portal = document.createElement("div");
    portal.append(Object.assign(document.createElement("div"), { __reactFiber$test: {} }));
    const extension = document.createElement("div");
    extension.innerHTML = "<span></span><span></span>";
    extension.attachShadow({ mode: "open" });
    document.body.append(portal, extension);
    expect(pageForeign(document, ORIGIN)).toMatchObject({ outside_root: 5, outside_root_unmanaged: 3, shadow_roots: 1, foreign_style_nodes: 1 });
  });

  it("turns the :has() rules off all at once, then one by one while there is time, and puts every selector back", () => {
    const sheet = style(".a:has(> .b) { color: red } @media (min-width: 1px) { .c:has(.d) { color: blue } } .e { color: green }");
    const rules = [sheet.cssRules[0], (sheet.cssRules[1] as CSSMediaRule).cssRules[0]] as CSSStyleRule[];
    const before = rules.map((r) => r.selectorText);
    // every rule off at once takes three quarters off both times: they are worth taking one by one
    let t = 0, off = 0;
    const seenOff: string[] = [];
    const clock = () => {
      seenOff.push(rules.map((r) => r.selectorText).join("|"));
      off = rules.filter((r) => r.selectorText === "persona-probe-off").length;
      return (t += off === rules.length ? 0.5 : 2);
    };
    const run = bisectHasRules(document, clock, rules, 0);
    expect(run.all_off).toBeDefined();
    expect(run.all_off!.style_us).toBeLessThan(run.base_style_us);
    expect(run.measured.map((m) => m.n)).toEqual([0, 1]);
    expect(run.next).toBe(2);
    expect(rules.map((r) => r.selectorText)).toEqual(before);
    expect(seenOff.some((x) => x === "persona-probe-off|persona-probe-off")).toBe(true);
    expect(JSON.stringify(hasRunAttributes(run, {}, { run: 1 }))).not.toMatch(/\.a|:has|\.c/);

    // turning them all off changes nothing worth a third: done after the first run
    let u = 0;
    const flat = bisectHasRules(document, () => (u += 0.5), rules, 0);
    expect(flat.measured).toEqual([]);
    expect(flat.next).toBe(2);
    expect(rules.map((r) => r.selectorText)).toEqual(before);
  });

  it("goes on from where the last rule run stopped, within its budget", () => {
    const sheet = style(".a:has(.x) { color: red } .b:has(.x) { color: red } .c:has(.x) { color: red }");
    const rules = Array.from(sheet.cssRules) as CSSStyleRule[];
    let t = 0;
    const run = bisectHasRules(document, () => (t += 10), rules, 1, 150);
    expect(run.all_off).toBeUndefined();
    expect(run.measured.map((m) => m.n)).toEqual([1]);
    expect(run.next).toBe(2);
    expect(hasRunAttributes(run, { browser: "edge", browser_major: 159 }, { run: 2 })).toMatchObject({ browser: "edge", run: 2, rules: 3, measured: 1, next: 2, "rule.0.n": 1 });
  });
});
