/// <reference types="node" />
import { readFileSync, readdirSync, statSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { contrast, MIN_ROLE_CONTRAST, MIN_TEXT_CONTRAST } from "./extension-theme";
import { pageToken } from "./page-token";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS } from "./look";
import { TONES } from "./tone";
import { pageTokens } from "../../page-tokens";

// The selection pair for an always-dark / inverted surface (styles.css): the scheme's --accent-ink fill with the
// page's text, the same proven pair as the blockquote selection. The global --accent-tint fill is a light neutral in
// the light scheme and disappears under a toast's near-white text (the reported bug); these tokens are the fix.
const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
const tokens = pageTokens(css);

describe("collaboration role activity contrast", () => {
  for (const scheme of ["light", "dark"] as const) {
    for (const tone of TONES) {
      it(`${scheme} / ${tone}: the role chip and its selected text meet WCAG AA`, () => {
        const palette = { ...tokens[scheme], ...tokens.tones[scheme][tone] };
        expect(contrast(palette["ink-2"], palette.field)).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
        expect(contrast(palette.ink, palette["accent-tint"])).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      });
    }
  }

  it("keeps the selected text pair on the card and its descendants", () => {
    expect(css).toContain(".role-activity::selection, .role-activity :where(*)::selection { background-color: var(--accent-tint); color: var(--ink); }");
  });
});

function pair(scheme: "light" | "dark", tone: (typeof TONES)[number]) {
  const overrides = tokens.tones[scheme][tone] ?? {};
  const t = { ...tokens[scheme], ...overrides };
  return { fg: t.page, bg: t["accent-ink"], surface: t["tooltip-bg"] };
}

describe("inverted-surface selection contrast", () => {
  for (const scheme of ["light", "dark"] as const) {
    for (const tone of TONES) {
      it(`${scheme} / ${tone}: selected text stays >= 4.5:1 on the inverted selection fill`, () => {
        const { fg, bg, surface } = pair(scheme, tone);
        expect(fg, "--page").toMatch(/^#[0-9a-f]{6}$/i);
        expect(bg, "--accent-ink").toMatch(/^#[0-9a-f]{6}$/i);
        expect(surface, "--tooltip-bg").toMatch(/^#[0-9a-f]{6}$/i);
        expect(contrast(fg, bg), `${fg} on ${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      });
    }
  }

  it("every accent preset keeps the pair readable in every scheme and tone (rose/pink included)", () => {
    const short: string[] = [];
    for (const preset of ACCENT_PRESETS) {
      for (const scheme of ["light", "dark"] as const) {
        for (const tone of TONES) {
          const ink = accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]["--accent-ink"];
          const page = pair(scheme, tone).fg;
          if (contrast(page, ink) < MIN_TEXT_CONTRAST) short.push(`${preset}/${scheme}/${tone}: ${page} on ${ink}`);
        }
      }
    }
    expect(short).toEqual([]);
  });

  it("wires the shared pair to exactly the explicit inverted selectors (order-independent)", () => {
    expect(css).toContain("--selection-inverted-bg: var(--accent-ink);");
    expect(css).toContain("--selection-inverted-fg: var(--page);");
    const rule = /\.selection-inverted::selection,([\s\S]*?)\{([\s\S]*?)\}/.exec(css);
    expect(rule, "the .selection-inverted ::selection rule").toBeTruthy();
    const selectors = [`.selection-inverted::selection,${rule![1]}`]
      .join("")
      .split(",")
      .map((s) => s.replace(/\s+/g, " ").trim())
      .filter(Boolean);
    expect(new Set(selectors)).toEqual(new Set([
      ".selection-inverted::selection",
      ".selection-inverted :where(*)::selection",
      ".bg-tooltip-bg::selection",
      ".bg-tooltip-bg :where(*)::selection",
    ]));
    // No broad substring wildcard over every bg-black class (it leaked into light scrim panels).
    expect(selectors.some((s) => s.includes("bg-black"))).toBe(false);
    expect(rule![2]).toMatch(/background-color:\s*var\(--selection-inverted-bg\)/);
    expect(rule![2]).toMatch(/color:\s*var\(--selection-inverted-fg\)/);
  });
});

// ── Source guard ──────────────────────────────────────────────────────────────────────────────────────────────
//
// Scope and limits (kept in this test so the token ratchet, which excludes tests, does not count the regexes):
//
// It parses the JSX tree of one file and catches a text-bearing element whose *effective* text colour is light
// (text-white, text-white/<alpha>, text-tooltip-fg, near-white arbitrary values, including one inherited from a
// container) while its nearest non-translucent background chain is dark, unless the node/ancestor is covered by
// `.selection-inverted` / `.bg-tooltip-bg` or sits in a standalone `.dark` scope. Classes split across cx()
// parameters or array entries are aggregated per tag.
//
// It deliberately does NOT parse:
//   - class names assembled from string constants, variables or concatenation (`const c = "bg-black" + …`);
//   - cross-component inheritance: a child component whose root is rendered inside a dark parent in another file
//     (the parent's text-white is not visible in the child's own JSX tree);
//   - dynamically computed class maps.
// For those, the contract is explicit: every new persistent dark overlay that carries selectable light text adds
// `.selection-inverted` on its own text-bearing root (and `.bg-tooltip-bg` already covers the tooltip token).

type Node = {
  name: string; start: number; end: number; selfClosing: boolean; text: string; classes: string[]; parent: number;
};

const VARIANT_PREFIX = /^[a-z][\w-]*:/;
const DARK_SCALE = /^(?:neutral|zinc|gray|slate|stone)-(?:800|900|950)(?:\/\d+)?$/;
const LIGHT_SCALE = /^(?:neutral|zinc|gray|slate|stone)-(?:50|100|200)(?:\/\d+)?$/;

function hexChannels(hex: string): [number, number, number] | null {
  let h = hex.replace(/^#/, "");
  if (h.length === 3) h = h.split("").map((c) => c + c).join("");
  if (!/^[0-9a-fA-F]{6}$/.test(h)) return null;
  return [parseInt(h.slice(0, 2), 16), parseInt(h.slice(2, 4), 16), parseInt(h.slice(4, 6), 16)];
}
function darkHex(hex: string): boolean {
  const c = hexChannels(hex);
  return !!c && Math.max(...c) <= 170;
}
function lightHex(hex: string): boolean {
  const c = hexChannels(hex);
  return !!c && Math.min(...c) >= 190;
}

function stringLiterals(expr: string): string[] {
  const out: string[] = [];
  const re = /"([^"\\]*(?:\\.[^"\\]*)*)"|'([^'\\]*(?:\\.[^'\\]*)*)'|`([^`\\]*(?:\\.[^`\\]*)*)`/g;
  let m: RegExpExecArray | null;
  while ((m = re.exec(expr))) {
    const s = m[1] ?? m[2] ?? m[3] ?? "";
    out.push(...s.split(/\s+/).filter(Boolean));
    if (m[3] !== undefined) {
      const q = /["']([^"']*)["']/g;
      let qm: RegExpExecArray | null;
      while ((qm = q.exec(m[3]))) out.push(...qm[1].split(/\s+/).filter(Boolean));
    }
  }
  return out;
}

function readOpeningTag(src: string, start: number): { name: string; end: number; selfClosing: boolean; text: string } | null {
  const nameMatch = /^<([A-Za-z][\w.$-]*)/.exec(src.slice(start));
  if (!nameMatch) return null;
  const name = nameMatch[1];
  let k = start + nameMatch[0].length;
  let depth = 0;
  let quote: string | null = null;
  for (; k < src.length; k++) {
    const c = src[k];
    if (quote) {
      if (c === "\\") { k++; continue; }
      if (c === quote) quote = null;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") { quote = c; continue; }
    if (c === "{") depth++;
    else if (c === "}") depth--;
    else if (c === ">" && depth === 0) {
      return { name, end: k + 1, selfClosing: src[k - 1] === "/", text: src.slice(start, k + 1) };
    }
  }
  return null;
}

function classTokens(tagText: string): string[] {
  const m = /\bclassName\s*=/.exec(tagText);
  if (!m) return [];
  let p = m.index + m[0].length;
  while (/\s/.test(tagText[p] ?? "")) p++;
  const c = tagText[p];
  if (c === '"' || c === "'") {
    let e = p + 1;
    while (e < tagText.length && tagText[e] !== c) e++;
    return tagText.slice(p + 1, e).split(/\s+/).filter(Boolean);
  }
  if (c === "{") {
    let depth = 0;
    let quote: string | null = null;
    let e = p;
    for (; e < tagText.length; e++) {
      const ch = tagText[e];
      if (quote) {
        if (ch === "\\") { e++; continue; }
        if (ch === quote) quote = null;
        continue;
      }
      if (ch === '"' || ch === "'" || ch === "`") { quote = ch; continue; }
      if (ch === "{") depth++;
      else if (ch === "}") { depth--; if (depth === 0) { e++; break; } }
    }
    return stringLiterals(tagText.slice(p + 1, e - 1));
  }
  return [];
}

function parseTree(src: string): Node[] {
  const nodes: Node[] = [];
  const stack: number[] = [];
  for (let i = 0; i < src.length; i++) {
    if (src[i] !== "<") continue;
    if (src[i + 1] === "/") {
      const close = /^<\/([A-Za-z][\w.-]*)\s*>/.exec(src.slice(i));
      if (close) {
        const name = close[1];
        for (let k = stack.length - 1; k >= 0; k--) {
          if (nodes[stack[k]].name === name) { stack.length = k; break; }
        }
        i += close[0].length - 1;
      }
      continue;
    }
    if (!/[A-Za-z]/.test(src[i + 1] ?? "")) continue;
    const tag = readOpeningTag(src, i);
    if (!tag) continue;
    const idx = nodes.length;
    nodes.push({
      name: tag.name, start: i, end: tag.end, selfClosing: tag.selfClosing, text: tag.text,
      classes: classTokens(tag.text), parent: stack.length ? stack[stack.length - 1] : -1,
    });
    if (!tag.selfClosing) stack.push(idx);
    i = tag.end - 1;
  }
  return nodes;
}

function readBalancedBraces(src: string, open: number): { end: number; inner: string } {
  let depth = 0;
  let quote: string | null = null;
  let i = open;
  for (; i < src.length; i++) {
    const c = src[i];
    if (quote) {
      if (c === "\\") { i++; continue; }
      if (c === quote) quote = null;
      continue;
    }
    if (c === '"' || c === "'" || c === "`") { quote = c; continue; }
    if (c === "{") depth++;
    else if (c === "}") { depth--; if (depth === 0) return { end: i + 1, inner: src.slice(open + 1, i) }; }
  }
  return { end: src.length, inner: src.slice(open + 1) };
}

/** Direct text at this element's own depth only (text inside child elements does not count). */
function hasDirectText(src: string, node: Node): boolean {
  let depth = 0;
  let i = node.end;
  while (i < src.length) {
    const c = src[i];
    if (c === "{") {
      const { end, inner } = readBalancedBraces(src, i);
      if (depth === 0) {
        const expr = inner.replace(/\/\*[\s\S]*?\*\//g, "").trim();
        if (expr && !/<[A-Za-z][\w.-]*[\s>]/.test(expr)) return true;
      }
      i = end;
      continue;
    }
    if (c === "<") {
      if (src[i + 1] === "/") {
        const close = /^<\/([A-Za-z][\w.-]*)\s*>/.exec(src.slice(i));
        if (depth === 0 && close?.[1] === node.name) return false;
        depth = Math.max(0, depth - 1);
        i += close?.[0].length ?? 2;
        continue;
      }
      const tag = readOpeningTag(src, i);
      if (!tag) { i++; continue; }
      if (!tag.selfClosing) depth++;
      i = tag.end;
      continue;
    }
    if (depth === 0 && /\S/.test(c)) return true;
    i++;
  }
  return false;
}

/** 'light' / 'dark' / null for an unprefixed text-colour utility on one element. */
function textColorKind(token: string): "light" | "dark" | null {
  if (VARIANT_PREFIX.test(token)) return null;
  if (token === "text-white" || /^text-white\/\d+$/.test(token) || token === "text-tooltip-fg") return "light";
  let m = /^text-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  if (m) return lightHex(m[1]) ? "light" : darkHex(m[1]) ? "dark" : null;
  m = /^text-\[rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(token);
  if (m) {
    const [r, g, b] = [+m[1], +m[2], +m[3]];
    return Math.min(r, g, b) >= 190 ? "light" : Math.max(r, g, b) <= 120 ? "dark" : null;
  }
  if (/^text-(ink|ink-2|ink-3|red|green|orange|accent|accent-ink|ai)\b/.test(token)) return "dark";
  if (/^text-(?:neutral|zinc|gray|slate|stone)-(?:500|600|700|800|900)\b/.test(token)) return "dark";
  return null;
}

function darkBackground(token: string): boolean {
  if (VARIANT_PREFIX.test(token)) return false;
  if (/^bg-black(?:\/\d+)?$/.test(token)) return true;
  if (token.startsWith("bg-") && DARK_SCALE.test(token.slice(3))) return true;
  let m = /^bg-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  if (m && darkHex(m[1])) return true;
  m = /^bg-\[rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(token);
  if (m && Math.max(+m[1], +m[2], +m[3]) <= 150) return true;
  if (/^from-black(?:\/\d+)?$/.test(token)) return true;
  if (/^from-(?:neutral|zinc|gray|slate|stone)-(?:800|900|950)/.test(token)) return true;
  m = /^from-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  if (m && darkHex(m[1])) return true;
  return false;
}

/** An opaque light surface that would cover a dark ancestor behind it. */
function opaqueLightBackground(token: string): boolean {
  if (VARIANT_PREFIX.test(token)) return false;
  if (["bg-surface", "bg-white", "bg-page", "bg-canvas", "bg-field", "bg-inset", "bg-card", "bg-hover", "bg-hover-2", "bg-panel"].includes(token)) return true;
  if (token.startsWith("bg-") && LIGHT_SCALE.test(token.slice(3))) return true;
  const m = /^bg-\[#([0-9a-fA-F]{3,8})\]$/.exec(token);
  return !!m && lightHex(m[1]);
}

function inlineDarkStyle(tagText: string): boolean {
  const m = /\bstyle\s*=\s*\{/.exec(tagText);
  if (!m) return false;
  const chunk = tagText.slice(m.index);
  const rgba = /background(?:Color|Image)?[^}]{0,80}?rgba?\(\s*(\d+)\s*,\s*(\d+)\s*,\s*(\d+)/.exec(chunk);
  if (rgba && Math.max(+rgba[1], +rgba[2], +rgba[3]) <= 150) return true;
  const hex = /background(?:Color|Image)?[^}]{0,40}?#([0-9a-fA-F]{3,6})/.exec(chunk);
  if (hex && darkHex(hex[1])) return true;
  return false;
}

export type DarkSurfaceFinding = { line: number; name: string };

export function findUnprotectedDarkSurfaces(src: string): DarkSurfaceFinding[] {
  const nodes = parseTree(src);
  const findings: DarkSurfaceFinding[] = [];
  for (const node of nodes) {
    if (node.selfClosing || node.classes.includes("sr-only")) continue;
    if (!hasDirectText(src, node)) continue;
    const chain: Node[] = [];
    for (let p: number = node.parent; p >= 0; p = nodes[p].parent) chain.push(nodes[p]);
    chain.unshift(node);

    if (chain.some((n) => n.classes.includes("selection-inverted") || n.classes.includes("bg-tooltip-bg"))) continue;
    // A standalone `dark` class forces the dark token scheme for the subtree; the global pair is then readable.
    if (chain.some((n) => n.classes.includes("dark"))) continue;

    let color: "light" | "dark" | null = null;
    for (const n of chain) {
      const kind = n.classes.map(textColorKind).find((k) => k !== null);
      if (kind) { color = kind; break; }
    }
    if (color !== "light") continue;

    let groundDark = false;
    for (const n of chain) {
      const opaqueLight = n.classes.some(opaqueLightBackground);
      if (opaqueLight) break; // a light panel covers the dark ground behind it
      if (n.classes.some(darkBackground) || inlineDarkStyle(n.text)) { groundDark = true; break; }
    }
    if (!groundDark) continue;

    findings.push({ line: src.slice(0, node.start).split("\n").length, name: node.name });
  }
  return findings;
}

describe("inverted-surface source guard", () => {
  it("flags dark bg and light text split across cx() parameters / array entries", () => {
    const src = `const X = () => <span className={cx("px-2", ["bg-neutral-900", "text-white"])}>{label}</span>;`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("flags an unconditional dark base even when a dark: override is present", () => {
    const src = `<div className="bg-neutral-900 text-white dark:bg-surface dark:text-ink">Hi</div>`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("flags translucent white text (text-white/70) like the ImageViewer error", () => {
    const src = `<div className="bg-black/90"><span className="text-[13px] text-white/70">Cannot display</span></div>`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("flags light text inherited from a dark container by a child", () => {
    const src = `<div className="bg-black/90 text-white"><span>{label}</span></div>`;
    const findings = findUnprotectedDarkSurfaces(src);
    expect(findings.map((f) => f.name)).toContain("span");
  });

  it("flags text-tooltip-fg and near-white arbitrary values on a dark ground", () => {
    expect(findUnprotectedDarkSurfaces(`<div className="bg-tooltip-bg"><span className="text-tooltip-fg">x</span></div>`)).toEqual([]); // covered by token
    expect(findUnprotectedDarkSurfaces(`<div className="bg-black"><span className="text-tooltip-fg">x</span></div>`)).toHaveLength(1);
    expect(findUnprotectedDarkSurfaces(`<div className="bg-black"><span className="text-[#f6f7f8]">x</span></div>`)).toHaveLength(1);
  });

  it("exempts a standalone .dark ancestor scope (the class may sit above the dark ground)", () => {
    const src = `<div className="dark"><div className="bg-black"><span className="text-white">Hi</span></div></div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("does not flag a dark-only variant surface", () => {
    const src = `<div className="dark:bg-neutral-900 dark:text-white">Hi</div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("does not flag an explicitly covered surface", () => {
    const src = `<span className="selection-inverted bg-black/55 text-white">+3</span>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("does not flag text on an opaque light panel inside a dark scrim", () => {
    const src = `<div className="bg-black/25"><div className="bg-surface text-ink"><p>Dialog text</p></div></div>`;
    expect(findUnprotectedDarkSurfaces(src)).toEqual([]);
  });

  it("flags an inline dark background with light text", () => {
    const src = `<span className="text-white" style={{ background: "rgba(0, 0, 0, 0.45)" }}>+3</span>`;
    expect(findUnprotectedDarkSurfaces(src)).toHaveLength(1);
  });

  it("scans web/src with no unprotected dark text surface", () => {
    const root = fileURLToPath(new URL("../", import.meta.url));
    const walk = (dir: string): string[] =>
      readdirSync(dir).flatMap((entry) => {
        const path = join(dir, entry);
        const stat = statSync(path);
        if (stat.isDirectory()) return walk(path);
        return /\.tsx?$/.test(entry) && !/\.(test|spec)\./.test(entry) ? [path] : [];
      });
    const offenders = walk(root).flatMap((file) =>
      findUnprotectedDarkSurfaces(readFileSync(file, "utf8")).map((f) => `${file.replace(/.*\/src\//, "src/")}:${f.line} ${f.name}`),
    );
    expect(offenders).toEqual([]);
  });
});

it.each(["light", "dark"] as const)("keeps titles, metadata and the progress arc readable on selected %s rows", (scheme) => {
  for (const tone of TONES) {
    const background = pageToken("hover-2", scheme, tone);
    for (const role of ["ink", "ink-2", "ink-3", "status-needs-ink"]) {
      expect(contrast(pageToken(role, scheme, tone), background), `${tone}: ${role}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
    expect(contrast(pageToken("orange", scheme, tone), background), tone).toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
  }
});
