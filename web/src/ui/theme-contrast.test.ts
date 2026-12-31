/// <reference types="node" />
import { readFileSync } from "node:fs";
import { describe, expect, it, vi } from "vitest";
vi.mock("../styles.css?raw", () => ({ default: "" }));
import { extensionThemeTokens } from "./apply-extension-theme";
import { contrast, meetContrast, MIN_ROLE_CONTRAST, MIN_TEXT_CONTRAST } from "./extension-theme";
import { pageToken } from "./page-token";
import { ACCENT_PRESETS, accentTokens, PRESET_COLORS, REPLY_HIGHLIGHTS } from "./look";
import { COLORS } from "../lib/extension-ui-v6";
import { BUILTIN_PAGE_COLORS } from "../lib/sidebar-icons";
import { MODULES } from "../modules";
import { fileKind } from "../views/session/files/file-kinds";
import { pageTokens } from "../../page-tokens";
import { TONES } from "./tone";

// The default palette's text tokens must stay readable as small text (WCAG AA 4.5:1) on every background token
// (#2804); the same backgrounds extension themes are checked against (extension-theme.ts).
const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
// The minutes' summary card's own tokens load with the Knowledge page (#6563).
const minutesCss = readFileSync(new URL("../modules/recording/minutes-overview.css", import.meta.url), "utf8");
const markdownLinksCss = readFileSync(new URL("./markdown-links.css", import.meta.url), "utf8");
const BACKGROUNDS = ["page", "canvas", "surface", "inset", "hover", "hover-2", "field"];
const TEXT = ["ink", "ink-2", "ink-3", "accent-ink", "attention", "status-needs-ink", "green", "orange", "red", "ai", "source-desktop"];

// A color laid over another (#rrggbbaa over #rrggbb). `mix(a, b, p)` keeps the older helper's meaning: `b` has weight p.
const channels = (hex: string) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
const toHex = (c: number[]) => `#${c.map((v) => Math.round(v).toString(16).padStart(2, "0")).join("")}`;
function over(color: string, bg: string): string {
  if (color.length !== 9) return color;
  const a = parseInt(color.slice(7, 9), 16) / 255, b = channels(bg);
  return toHex(channels(color).map((v, i) => v * a + b[i] * (1 - a)));
}
function mix(a: string, b: string, p: number): string {
  const y = channels(b);
  return toHex(channels(a).map((v, i) => v * (1 - p) + y[i] * p));
}
// CSS `color-mix(in srgb, first P%, second)` gives `first` weight P, unlike the `mix(a, b, p)` helper below.
function colorMix(first: string, second: string, firstWeight: number): string {
  return mix(second, first, firstWeight);
}
function parseColor(value: string, scheme: "light" | "dark", tone: Parameters<typeof pageToken>[2] = "default", accentInk?: string): string {
  const token = (role: string) => pageToken(role, scheme, tone);
  const mixMatch = /^color-mix\(in srgb, var\(--([\w-]+)\) (\d+)%, var\(--([\w-]+)\)\)$/.exec(value);
  if (mixMatch) {
    const first = mixMatch[1] === "accent-ink" && accentInk ? accentInk : token(mixMatch[1]!);
    return colorMix(first, token(mixMatch[3]!), Number(mixMatch[2]) / 100);
  }
  const direct = /^var\(--([\w-]+)\)$/.exec(value);
  if (direct?.[1] === "accent-ink" && accentInk) return accentInk;
  return direct ? token(direct[1]!) : value;
}
function rgbDistance(a: string, b: string): number {
  const x = channels(a), y = channels(b);
  return Math.sqrt(x.reduce((sum, value, i) => sum + (value - y[i]!) ** 2, 0));
}
// A sweep of the RGB cube, for theme colors nobody listed: a persona's own accent, an extension theme's.
const STEPS = [0, 34, 68, 102, 136, 170, 204, 238, 255];
const SWEEP = STEPS.flatMap((r) => STEPS.flatMap((g) => STEPS.map((b) => toHex([r, g, b]))));

function tokens(scheme: "light" | "dark"): Record<string, string> {
  const block = (scheme === "light" ? /:root\s*\{([^}]+)\}/ : /\.dark\s*\{([^}]+)\}/).exec(css)?.[1] ?? "";
  return Object.fromEntries([...block.matchAll(/--([\w-]+):\s*(#[0-9a-f]{3,8})\s*;/gi)].map((m) => [m[1], m[2]]));
}

describe("Reply highlights contrast", () => {
  const ROLES = ["strong", "h2", "heading", "code", "link", "marker", "quote"];
  // A palette's values as the stylesheet writes them, by the selector that opens its block.
  const palette = (selector: string) => {
    const start = css.indexOf(`\n${selector} {\n  --reply-highlight-`);
    expect(start, selector).toBeGreaterThan(-1);
    const block = css.slice(start, css.indexOf("}", start));
    return Object.fromEntries([...block.matchAll(/--reply-highlight-([\w-]+):\s*([^;]+);/g)].map((m) => [m[1]!, m[2]!]));
  };
  const selectors = (name: string, scheme: "light" | "dark") => {
    if (name === "auto") return scheme === "light" ? ':root, [data-reply-highlight="auto"]' : '.dark, .dark [data-reply-highlight="auto"]';
    return `${scheme === "light" ? "" : ":is(.dark, .dark *)"}[data-reply-highlight="${name}"]`;
  };

  for (const scheme of ["light", "dark"] as const) {
    for (const name of REPLY_HIGHLIGHTS.filter((v) => v !== "off" && v !== "accent")) {
      it(`${scheme}: every ${name} role reads on every built-in tone`, () => {
        const colors = palette(selectors(name, scheme));
        expect(Object.keys(colors)).toEqual(ROLES);
        for (const role of ROLES) {
          expect(colors[role], role).toMatch(/^#[0-9a-f]{6}$/i);
          for (const tone of TONES) for (const background of BACKGROUNDS) {
            expect(contrast(colors[role]!, pageToken(background, scheme, tone)), `${tone} ${role} on ${background}`).toBeGreaterThanOrEqual(4.5);
          }
        }
      });
    }

    it(`${scheme}: every Theme color role reads on every built-in tone, whichever theme color is chosen`, () => {
      const colors = palette('[data-reply-highlight="accent"]');
      expect(Object.keys(colors)).toEqual(ROLES);
      const short: string[] = [];
      for (const tone of TONES) {
        const token = (role: string) => pageToken(role, scheme, tone);
        const inks = [token("accent-ink"), ...ACCENT_PRESETS.map((preset) => accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]["--accent-ink"]!)];
        for (const accentInk of inks) for (const role of ROLES) {
          const value = colors[role]!;
          const color = parseColor(value, scheme, tone, accentInk);
          expect(color, `${role}: ${value}`).toMatch(/^#[0-9a-f]{6}$/i);
          for (const background of BACKGROUNDS) {
            const ratio = contrast(color, token(background));
            if (ratio < 4.5) short.push(`${tone} ${role} (${accentInk}) on ${background}: ${ratio.toFixed(2)}`);
          }
        }
      }
      expect(short).toEqual([]);
    });

    it(`${scheme}: copyable inline code stays visually distinct from ordinary links in every palette`, () => {
      const paletteNames = REPLY_HIGHLIGHTS.filter((v) => v !== "off");
      for (const tone of TONES) {
        const token = (role: string) => pageToken(role, scheme, tone);
        for (const name of paletteNames) {
          const selector = name === "accent" ? '[data-reply-highlight="accent"]' : selectors(name, scheme);
          const colors = palette(selector);
          const accents = name === "accent"
            ? [token("accent-ink"), ...ACCENT_PRESETS.map((preset) => accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]["--accent-ink"]!)]
            : [undefined];
          for (const accentInk of accents) {
            const code = parseColor(colors.code!, scheme, tone, accentInk);
            const link = parseColor(colors.link!, scheme, tone, accentInk);
            // Built-in Theme colors are chromatic. The reported accent collision used code at 80% accent against a
            // 100% accent link; require a visible RGB gap across every built-in tone and preset.
            expect(rgbDistance(code, link), `${tone}/${name}/${accentInk ?? "fixed"}: code ${code} vs link ${link}`).toBeGreaterThanOrEqual(40);
          }
        }
      }
    });

    it(`${scheme}: the old 80% accent code mix would fail the visual-separation guard`, () => {
      const token = (role: string) => pageToken(role, scheme);
      const accentInk = token("accent-ink");
      const oldCode = colorMix(accentInk, token("ink"), 0.8);
      // The reported regression was the default blue Theme color on the default tone. Its 80% code ink remains too close
      // to the 100% link ink. Other high-contrast tones can sit slightly farther apart, which is why the matrix test above
      // checks the repaired palette across every tone rather than asserting the old formula fails everywhere.
      expect(rgbDistance(oldCode, accentInk)).toBeLessThan(40);
    });
  }

  it("does not claim RGB separation for deliberately neutral custom accents", () => {
    const colors = palette('[data-reply-highlight="accent"]');
    for (const [scheme, customLink] of [["light", "#222222"], ["dark", "#cccccc"]] as const) {
      const code = parseColor(colors.code!, scheme);
      expect(code).not.toContain("--accent-ink");
      // A user-selected near-neutral link color can be intentionally gray. The RGB-distance guard applies to chromatic
      // built-in presets; underline plus monospace distinguish a link from copyable code for these neutral custom accents.
      expect(rgbDistance(code, customLink)).toBeLessThan(40);
    }
  });

  it("keeps accent's copyable code on the same neutral ink as the default code role", () => {
    const colors = palette('[data-reply-highlight="accent"]');
    expect(colors.code).toBe("color-mix(in srgb, var(--ink) 55%, var(--ink-2))");
    expect(colors.code).not.toContain("--accent-ink");
    expect(colors.link).toBe("var(--accent-ink)");
  });

  it("keeps copy-code hover and link-code capsule rules outside highlight color overrides", () => {
    expect(css).toContain("& code:not(:where(a *, pre *, blockquote *, mark *, [data-assistant-card] *)) { color: var(--reply-highlight-code); }");
    expect(css).toContain(".prose-j :is(a, pre) code { color: inherit; }");
    expect(css).toContain(".prose-j code[data-copy-code] { cursor: pointer; }");
    expect(css).toContain(".prose-j code[data-copy-code]:hover { background: var(--hover-2); }");
    expect(markdownLinksCss).toContain(".prose-j a:has(> code, > [data-wf-key] > code)");
    expect(markdownLinksCss).toContain(".prose-j :is(a > code, a > [data-wf-key] > code)");
    expect(markdownLinksCss).toContain("color: var(--ink);");
    expect(markdownLinksCss).toContain("background-color: var(--hover);");
  });

  it("uses the independent preference and leaves bubbles and metadata alone", () => {
    expect(css).toContain(":root[data-reply-highlight]:not([data-extension-theme]");
    expect(css).toContain("& h1:not(");
    expect(css).toContain("& h2:not(");
    expect(css).toContain("& :is(h3, h4, h5, h6):not(");
    expect(css).toContain("& li:not(:where(blockquote *, mark *, [data-assistant-card] *))::marker");
    expect(css).toContain("& blockquote { color: var(--reply-highlight-quote); }");
    expect(css).not.toContain('data-accent="reply-highlight"');
    expect(css).not.toContain("--reply-highlight-bubble");
    expect(css).not.toContain("--reply-highlight-meta");
    expect(css).not.toContain("[data-reply-preview-bubble]");
  });
});

it("marks quotes with a square accent rule on the page background", () => {
  const quote = /\.prose-j blockquote\s*\{([^}]+)\}/.exec(css)![1];
  expect(quote).toContain("border-left: 3px solid var(--accent)");
  expect(quote).not.toMatch(/border-radius|background/);
});

it("scopes stronger dividers, code and table borders and tree thumbs to dark surfaces", () => {
  expect(css).toMatch(/\.dark \[data-sidebar-column\]\s*\{[^}]*border-right-color: var\(--line-strong\)/);
  expect(css).toMatch(/\.dark \[data-app-shell\][^{]*> main\s*\{[^}]*border-left-color: var\(--line-strong\)/);
  expect(css).toContain("--tree-thumb: color-mix(in srgb, var(--ink-3) 78%, var(--canvas))");
  expect(css).toMatch(/:where\(\.dark\) \.prose-j :is\(pre, \.code-block\)\s*\{[^}]*border: 1px solid var\(--line-strong\)/);
  expect(css).toMatch(/:where\(\.dark\) \.prose-j table\s*\{[^}]*border: 1px solid var\(--line-strong\)/);
  expect(css).toMatch(/:where\(\.dark\) \.prose-j th\s*\{[^}]*background: var\(--hover\);[^}]*color: var\(--ink\);/);
  expect(css).toMatch(/\.code-block > pre\s*\{[^}]*border: 0;/);
});

describe("default palette contrast", () => {
  for (const scheme of ["light", "dark"] as const) {
    const t = tokens(scheme);
    it(`${scheme}: text tokens reach 4.5:1 on every background`, () => {
      const short = TEXT.flatMap((fg) => BACKGROUNDS.map((bg) => {
        expect(t[fg], `--${fg}`).toMatch(/^#[0-9a-f]{6}$/i);
        expect(t[bg], `--${bg}`).toMatch(/^#[0-9a-f]{3,6}$/i);
        const ratio = contrast(t[fg], t[bg]);
        return ratio < 4.5 ? `--${fg} on --${bg}: ${ratio.toFixed(2)}` : "";
      })).filter(Boolean);
      expect(short).toEqual([]);
    });
    it(`${scheme}: file links stay readable on the user's accent bubble`, () => {
      const bubble = [...css.matchAll(/--user-bubble:\s*(#[0-9a-f]{6})/gi)][scheme === "light" ? 0 : 1][1];
      const choices = [
        { ink: t["accent-ink"], bubble },
        ...ACCENT_PRESETS.map((preset) => {
          const { accent, bubble: presetBubble } = PRESET_COLORS[preset];
          const tokens = accentTokens(accent, presetBubble)[scheme];
          const tint = mix(t.surface, tokens["--accent"], scheme === "light" ? 0.14 : 0.24);
          return { ink: tokens["--accent-ink"], bubble: presetBubble?.[scheme] ?? tint };
        }),
      ];
      expect(css).toContain(".bg-user-bubble a.path-link { color: color-mix(in srgb, var(--accent-ink) 75%, var(--ink)); }");
      for (const choice of choices) {
        expect(contrast(mix(choice.ink, t.ink, 0.25), choice.bubble), `${choice.ink} on ${choice.bubble}`).toBeGreaterThanOrEqual(4.5);
      }
    });
    it(`${scheme}: semantic tints are pale while error and selection fills stay neutral`, () => {
      const expected = scheme === "light"
        ? { green: "#e8f5ed", orange: "#fdf1e5", ai: "#efedfb" }
        : { green: "#3dbb7224", orange: "#f68f3c24", ai: "#9c94ff24" };
      for (const [role, value] of Object.entries(expected)) expect(t[`${role}-tint`]).toBe(value);
      expect(t["red-tint"]).toBe(t.inset);
      expect(t["accent-tint"]).toBe(t["hover-2"]);
      expect(contrast(t["danger-fill"], "#ffffff")).toBeGreaterThanOrEqual(4.5);
      expect(contrast(t["accent-ink"], t.surface)).toBeGreaterThanOrEqual(4.5);
    });
    it(`${scheme}: neutral and user bubbles keep body, quote, attachment and focus contrast at 4.5:1`, () => {
      for (const token of ["neutral-bubble", "user-bubble"]) {
        const bubble = [...css.matchAll(new RegExp(`--${token}:\\s*(#[0-9a-f]{6})`, "gi"))][scheme === "light" ? 0 : 1]?.[1] ?? "";
        expect(bubble).toMatch(/^#[0-9a-f]{6}$/i);
        if (token === "user-bubble") expect(bubble).toBe(scheme === "light" ? "#dceaff" : "#1d3557");
        for (const role of ["ink", "ink-2", "ink-3"]) {
          // The dark blue bubble locally strengthens muted labels without changing page text.
          const fg = token === "user-bubble" && scheme === "dark" && role === "ink-3" ? t["ink-2"] : t[role];
          expect(contrast(fg, bubble), `${role} on ${token}`).toBeGreaterThanOrEqual(4.5);
        }
        if (token === "user-bubble") expect(contrast(t.ink, bubble)).toBeGreaterThanOrEqual(4.5);
      }
      expect(css).toContain(".dark .bg-user-bubble { --ink-3: var(--ink-2); }");
      expect(css).toContain(".bg-user-bubble :is(button, a, summary):focus-visible { outline-color: var(--ink); --tw-ring-color: var(--ink); }");
    });
    it(`${scheme}: --danger-wash (red at 12%) keeps --ink readable on the canvas and the tray's surface (words on it are --ink; --red only colours icons)`, () => {
      expect(css).toContain("--danger-wash: color-mix(in srgb, var(--red) 12%, transparent)");
      const over = (full: string) => {
        const bg = full.length === 4 ? `#${[...full.slice(1)].map((c) => c + c).join("")}` : full;
        const [r, g, b] = [1, 3, 5].map((i) => Math.round(parseInt(t.red.slice(i, i + 2), 16) * 0.12 + parseInt(bg.slice(i, i + 2), 16) * 0.88));
        return `#${[r, g, b].map((v) => v.toString(16).padStart(2, "0")).join("")}`;
      };
      for (const bg of ["canvas", "surface"]) expect(contrast(t.ink, over(t[bg])), `ink on the wash over ${bg}`).toBeGreaterThanOrEqual(4.5);
    });
    // #6563: the minutes' summary card. Its topic cards lie on --topic-N-tint, its core conclusions on --ai-tint.
    it(`${scheme}: the minutes' topic tints keep the words, the bold places and the times at 4.5:1, their icons at 3:1`, () => {
      const nth = (sheet: string, name: string) => [...sheet.matchAll(new RegExp(`--${name}:\\s*(#[0-9a-f]{6})\\b`, "gi"))][scheme === "light" ? 0 : 1]?.[1] ?? "";
      const tints = [1, 2, 3, 4].map((n) => nth(minutesCss, `topic-${n}-tint`));
      expect(new Set(tints).size).toBe(4);
      for (const [i, tint] of tints.entries()) {
        expect(tint, `--topic-${i + 1}-tint`).toMatch(/^#[0-9a-f]{6}$/i);
        for (const role of ["ink", "ink-2", "ink-3", "accent-ink"]) {
          expect(contrast(t[role], tint), `--${role} on --topic-${i + 1}-tint`).toBeGreaterThanOrEqual(4.5);
        }
        // Never a status color's tint, nor the AI's.
        for (const role of ["green", "orange", "red", "ai", "accent"]) expect(tint).not.toBe(t[`${role}-tint`]);
        // The topic's icon: its hue on a surface tile.
        const hue = /--topic-\d: var\(--hue-([a-z]+)\)/g;
        const names = [...minutesCss.matchAll(hue)].map((m) => m[1]);
        expect(names).toEqual(["blue", "teal", "pink", "gray"]);
        expect(contrast(nth(css, `hue-${names[i]}`), t.surface), `--hue-${names[i]} on --surface`).toBeGreaterThanOrEqual(3);
      }
    });
    // In dark the conclusions draw a time's --accent-ink 15% of the way to --ink (minutes-overview.css).
    const onAi = (accentInk: string) => scheme === "dark" ? mix(accentInk, t.ink, 0.15) : accentInk;
    it(`${scheme}: the minutes' core conclusions keep --ai, the words and the times readable on --ai-tint`, () => {
      // --ai-tint is a solid color in light and the AI color at 0x24 alpha in dark: laid over the card's surface.
      const tint = over(t["ai-tint"], t.surface);
      expect(contrast(t.ai, tint), "--ai on --ai-tint").toBeGreaterThanOrEqual(4.5);
      // A time that cannot jump is --ink-3 there, which dark mode raises to --ink-2 (minutes-overview.css).
      const muted = scheme === "dark" ? t["ink-2"] : t["ink-3"];
      for (const [role, fg] of [["ink", t.ink], ["ink-2", t["ink-2"]], ["ink-3 as drawn", muted], ["accent-ink as drawn", onAi(t["accent-ink"])]]) {
        expect(contrast(fg, tint), `${role} on --ai-tint`).toBeGreaterThanOrEqual(4.5);
      }
      expect(minutesCss).toMatch(/\.dark \[data-minutes-conclusions\] \{\s*--ink-3: var\(--ink-2\);\s*--minutes-ai-accent-ink: color-mix\(in srgb, var\(--accent-ink\) 85%, var\(--ink\)\);\s*\}/);
      expect(minutesCss).toContain(".dark [data-minutes-conclusions] > ul { --accent-ink: var(--minutes-ai-accent-ink); }");
    });
    it(`${scheme}: every theme color's times keep 4.5:1 on the minutes' topic tints and in the core conclusions`, () => {
      const tints = [1, 2, 3, 4].map((n) => [...minutesCss.matchAll(new RegExp(`--topic-${n}-tint:\\s*(#[0-9a-f]{6})\\b`, "gi"))][scheme === "light" ? 0 : 1][1]);
      const ai = over(t["ai-tint"], t.surface);
      // The page's own, each built-in theme color, then any accent as a persona's (accentTokens) or an extension
      // theme's (meetContrast alone) is made readable on the page's backgrounds.
      const accents: [string, string][] = [
        ["default", t["accent-ink"]],
        ...ACCENT_PRESETS.map((p): [string, string] => [p, accentTokens(PRESET_COLORS[p].accent)[scheme]["--accent-ink"]]),
        ...SWEEP.map((c): [string, string] => [`persona ${c}`, accentTokens({ light: c, dark: c })[scheme]["--accent-ink"]]),
        ...SWEEP.map((c): [string, string] => [`extension ${c}`, meetContrast(c, scheme, MIN_TEXT_CONTRAST)]),
      ];
      const short = accents.flatMap(([name, ink]) => [
        ...tints.map((tint, i) => contrast(ink, tint) < 4.5 ? `${name} on --topic-${i + 1}-tint` : ""),
        contrast(onAi(ink), ai) < 4.5 ? `${name} on --ai-tint: ${contrast(onAi(ink), ai).toFixed(2)}` : "",
      ]).filter(Boolean);
      expect(short).toEqual([]);
      // Unadjusted, the built-in theme colors fall short on the dark AI tint: the rule above is what keeps them.
      if (scheme === "dark") expect(contrast(accentTokens(PRESET_COLORS.blue.accent).dark["--accent-ink"], ai)).toBeLessThan(4.5);
    });
    it(`${scheme}: inline code's ink (--ink and --ink-2 mixed, #9477) reads on every background, between the two`, () => {
      expect(css).toContain("color: color-mix(in srgb, var(--ink) 55%, var(--ink-2))");
      const ink = mix(t.ink, t["ink-2"], 0.45);
      for (const bg of BACKGROUNDS) expect(contrast(ink, t[bg]), `on --${bg}`).toBeGreaterThanOrEqual(4.5);
      expect(contrast(ink, t.surface)).toBeLessThan(contrast(t.ink, t.surface));
      expect(contrast(ink, t.surface)).toBeGreaterThan(contrast(t["ink-2"], t.surface));
    });
    // #10822, Colored sidebar icons: a page's icon in a named color (--hue-*, lib/sidebar-icons.ts) lies on the sidebar's
    // --canvas, and on --hover under the pointer and the gliding highlight; the open page's icon is --ink on --hover-2, as
    // in Monochrome. An icon is a graphic, so 3:1. Every named color, since an extension's nav_page may name any of them.
    const hueOf = (name: string) => [...css.matchAll(new RegExp(`--hue-${name}:\\s*(#[0-9a-f]{6})\\b`, "gi"))][scheme === "light" ? 0 : 1]?.[1] ?? "";
    it(`${scheme}: every named color reads at 3:1 as a sidebar page's icon on the canvas and the hover fill`, () => {
      const short = COLORS.flatMap((name) => ["canvas", "hover"].map((bg) => {
        expect(hueOf(name), `--hue-${name}`).toMatch(/^#[0-9a-f]{6}$/i);
        const ratio = contrast(hueOf(name), t[bg]);
        return ratio < MIN_ROLE_CONTRAST ? `--hue-${name} on --${bg}: ${ratio.toFixed(2)}` : "";
      })).filter(Boolean);
      expect(short).toEqual([]);
      for (const name of Object.values(BUILTIN_PAGE_COLORS)) expect(COLORS, name).toContain(name);
      // a feature module's sidebar entry names its own color (core/module-host.ts ModuleNavItem.color): the same rules
      const moduleColors = MODULES.flatMap((m) => (m.navItems ?? []).flatMap((n) => (n.color ? [[`${m.id}/${n.key}`, n.color] as const] : [])));
      // (the core-only lane, #13932, has no module and so none to check)
      if (MODULES.length) expect(moduleColors.length).toBeGreaterThan(0);
      for (const [entry, name] of moduleColors) {
        expect(COLORS, entry).toContain(name);
        for (const bg of ["canvas", "hover"]) expect(contrast(hueOf(name), t[bg]), `${entry} --hue-${name} on --${bg}`).toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
      }
      expect(contrast(t.ink, t["hover-2"])).toBeGreaterThanOrEqual(4.5);
    });
    it(`${scheme}: every colored file icon reads at 3:1 on each background, selected chip and user bubble, in every tone and theme color`, () => {
      const icons = ["a.pdf", "a.md", "a.pptx", "a.csv", "a.png", "a.mp4", "a.mp3"].map((name) => {
        const [, color, share] = /^var\(--file-icon, color-mix\(in srgb, var\(--hue-([a-z]+)\) (\d+)%, var\(--ink\)\)\)$/.exec(fileKind(name).color ?? "") ?? [];
        expect(color, name).toBeDefined();
        return { name, hue: hueOf(color!), share: Number(share) / 100 };
      });
      const defaultBubble = [...css.matchAll(/--user-bubble:\s*(#[0-9a-f]{6})/gi)][scheme === "light" ? 0 : 1][1]!;
      const short: string[] = [];
      for (const tone of TONES) {
        const token = (role: string) => pageToken(role, scheme, tone);
        // an accent's tint and bubble as accentTokens writes them: the accent over the tone's surface
        const paint = (value: string) => {
          const share = /^color-mix\(in srgb, (#[0-9a-f]{6}) (\d+)%, var\(--surface\)\)$/i.exec(value);
          return share ? mix(token("surface"), share[1]!, Number(share[2]) / 100) : value;
        };
        const grounds: [string, string][] = [...BACKGROUNDS, "accent-tint"].map((role) => [role, token(role)]);
        grounds.push(["user bubble", defaultBubble]);
        for (const preset of ACCENT_PRESETS) {
          const set = accentTokens(PRESET_COLORS[preset].accent, PRESET_COLORS[preset].bubble, { [scheme]: tone })[scheme];
          grounds.push([`${preset} bubble`, paint(set["--user-bubble"]!)], [`${preset} chip`, paint(set["--accent-tint"]!)]);
        }
        for (const { name, hue, share } of icons) for (const [ground, color] of grounds) {
          expect(color, `${tone} ${ground}`).toMatch(/^#[0-9a-f]{3,6}$/i);
          const ratio = contrast(mix(token("ink"), hue, share), color);
          if (ratio < MIN_ROLE_CONTRAST) short.push(`${tone} ${name} on ${ground}: ${ratio.toFixed(2)}`);
        }
      }
      expect(short).toEqual([]);
    });
    it(`${scheme}: usage timeline hues (--hue-teal, --hue-blue) keep >= 3:1 contrast on surface and inset`, () => {
      for (const name of ["teal", "blue"]) {
        for (const bg of ["surface", "inset"]) {
          expect(contrast(hueOf(name), t[bg]), `--hue-${name} on --${bg}`).toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
        }
      }
    });
    it(`${scheme}: fresh tiered and stale neutral usage percentage tokens keep >= 4.5:1 contrast on surface and inset`, () => {
      for (const role of ["green", "orange", "red", "ink-2"]) {
        for (const bg of ["surface", "inset"]) {
          expect(contrast(t[role], t[bg]), `--${role} on --${bg}`).toBeGreaterThanOrEqual(4.5);
        }
      }
    });
    it(`${scheme}: no theme color or extension theme moves the named colors or the sidebar's backgrounds`, () => {
      const theme = { extension: "example-theme", extension_name: "Example Theme", id: "sea", name: "Sea", light: { accent: "#1d4ed8" }, dark: { accent: "#8ab4ff" } };
      const sets = [...ACCENT_PRESETS.map((p) => accentTokens(PRESET_COLORS[p].accent)[scheme]), extensionThemeTokens(theme, scheme)];
      expect(Object.keys(sets.at(-1)!)).toContain("--accent");
      const moved = sets.flatMap((tokens) => Object.keys(tokens)).filter((k) => k.startsWith("--hue-") || ["--canvas", "--hover", "--hover-2", "--ink"].includes(k));
      expect(moved).toEqual([]);
    });
    it(`${scheme}: --ink-3 stays a step quieter than --ink-2`, () => {
      expect(contrast(t["ink-3"], t.surface)).toBeLessThan(contrast(t["ink-2"], t.surface));
    });
    it(`${scheme}: WorkGroup 3-step hierarchy keeps final answer > nested step summary (--work-step-ink) > narration (--ink-3) at WCAG AA`, () => {
      expect(css).toContain("--work-step-ink: color-mix(in srgb, var(--ink) 74%, var(--ink-2));");
      expect(css).toContain("[data-work-detail] [data-answer] .prose-j { color: var(--ink-3); }");
      expect(css).toContain("[data-work-detail] [data-answer] .prose-j code { color: var(--ink-2); }");
      expect(css).toContain("[data-work-detail] [data-work-group]:not(:first-child) { margin-top: 0.375rem; }");
      const workStepInk = mix(t.ink, t["ink-2"], 0.26);
      for (const bg of BACKGROUNDS) {
        expect(contrast(workStepInk, t[bg]), `--work-step-ink on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      }
      for (const bg of ["page", "surface"] as const) {
        const finalC = contrast(t.ink, t[bg]);
        const stepC = contrast(workStepInk, t[bg]);
        const codeC = contrast(t["ink-2"], t[bg]);
        const narrationC = contrast(t["ink-3"], t[bg]);
        expect(finalC, `final > step on --${bg}`).toBeGreaterThan(stepC);
        expect(stepC, `step > narration code on --${bg}`).toBeGreaterThan(codeC);
        expect(codeC, `narration code > narration on --${bg}`).toBeGreaterThan(narrationC);
      }
    });
    it(`${scheme}: shell/sidebar --canvas sits deeper than main card --page and elevated --surface (#14696)`, () => {
      // Lower luminance than --page in both schemes: darker neutral shell in light, deeper charcoal backdrop in dark.
      const lum = (hex: string) => {
        const full = hex.length === 4 ? `#${[...hex.slice(1)].map((c) => c + c).join("")}` : hex;
        return channels(full).map((c) => c / 255).map((v) => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
          .reduce((n, c, i) => n + c * [0.2126, 0.7152, 0.0722][i], 0);
      };
      expect(lum(t.canvas)).toBeLessThan(lum(t.page));
      expect(lum(t.page)).toBeLessThan(lum(t.surface));
      if (scheme === "dark") expect(lum(t.canvas)).toBeLessThan(lum(t.inset));
    });
  }
});

// How far a pending comment's fill stands from the page (luminance contrast), in every tone and theme color (#28581).
// Chosen thresholds, not derived ones: the worst cases measure 1.18 (light) and 1.98 (dark), so there is little room.
// A different fill is designed together with its text color (styles.css, --comment-pending).
const PENDING_APART = { light: 1.15, dark: 1.9 };

// Tones (#19395, src/ui/tone.ts): five neutral palettes for each scheme, each held to the default palette's floors.
it("keeps the softer default control blue distinct on tinted surfaces and the dark check readable", () => {
  const { light, dark, tones } = pageTokens(css);
  expect(light.accent).toBe("#0285ff");
  for (const tone of ["paper", "warm", "forest", "lavender"]) {
    const palette = tones.light[tone];
    expect(palette.accent).toBe("#356da3");
    for (const bg of BACKGROUNDS) expect(contrast(palette.accent, palette[bg]), tone + bg).toBeGreaterThanOrEqual(4);
  }
  expect(contrast(dark.accent, light.ink)).toBeGreaterThanOrEqual(6.5);
});

const VARIANTS = (["light", "dark"] as const).flatMap((scheme) => TONES.map((tone) => [scheme, tone] as const));
describe.each(VARIANTS)("%s %s tone contrast", (scheme, tone) => {
  const all = pageTokens(css);
  const overrides = all.tones[scheme][tone] ?? {};
  const neutralBubble = [...css.matchAll(/--neutral-bubble:\s*(#[0-9a-f]{6})/gi)][scheme === "light" ? 0 : 1][1];
  const t: Record<string, string> = { "neutral-bubble": neutralBubble, ...all[scheme], ...overrides };
  // A light tooltip stays the dark default one, so it is checked only against its own text.
  const backgrounds = [...BACKGROUNDS, "stripe-bg", "accent-tint", "red-tint", "neutral-bubble", ...(scheme === "dark" ? ["tooltip-bg"] : [])];

  it("keeps sidebar marks and disclosure arrows at 3:1 and small foregrounds at AA", () => {
    const status = css.split(`[data-terminal-scheme="${scheme}"],`).map((block) => block.split("}")[0]).find((block) => block.includes("--status-idle:"));
    const light = scheme === "light";
    const idle = light ? mix(t.canvas, t["ink-3"], 0.78) : t["ink-3"];
    expect(status).toContain(light ? "--status-idle: color-mix(in srgb, var(--ink-3) 78%, var(--canvas))" : "--status-idle: var(--ink-3)");
    const unread = light ? "#218653" : t.green;
    const arc = light ? "#bf600e" : t.orange;
    const waiting = light ? "#915400" : "#dda152";
    expect(status).toContain(`--status-unread: ${light ? unread : "var(--green)"};`);
    expect(status).toContain(`--status-arc: ${light ? arc : "var(--status-working)"};`);
    expect(status).toContain(`--status-waiting: ${waiting};`);
    for (const [role, color] of Object.entries({ idle, unread, arc, waiting, chevron: mix(t.canvas, t["ink-3"], 0.8) })) {
      expect(contrast(color, t.canvas), role).toBeGreaterThanOrEqual(3);
    }
    // The waiting clock must stay clearly legible on every background (including text labels) and visually separate from the grey idle dot.
    for (const bg of BACKGROUNDS) {
      expect(contrast(waiting, t[bg]), `waiting on ${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
    const waitingChroma = Math.max(...channels(waiting)) - Math.min(...channels(waiting));
    const idleChroma = Math.max(...channels(idle)) - Math.min(...channels(idle));
    expect(waitingChroma - idleChroma, "waiting chroma above idle").toBeGreaterThanOrEqual(80);
    expect(rgbDistance(waiting, idle), "waiting distance from idle").toBeGreaterThanOrEqual(75);
    expect(rgbDistance(waiting, arc), "waiting distinct from active arc").toBeGreaterThanOrEqual(30);
    expect(contrast(t["ink-2"], t.field), "count").toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    expect(contrast(t["accent-ink"], t.inset), "file disclosure").toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
  });

  if (scheme === "dark") {
    it("separates the sidebar and keeps the tree thumb visible on the canvas", () => {
      expect(contrast(t["line-strong"], t.page)).toBeGreaterThan(contrast(t.line, t.page));
      expect(contrast(mix(t["ink-3"], t.canvas, 0.22), t.canvas)).toBeGreaterThanOrEqual(3);
    });
  }

  it("keeps selected quote text legible and distinct from the quote background", () => {
    const selection = (/\.prose-j :is\(blockquote, blockquote \*\)::selection\s*\{([^}]+)\}/.exec(css)
      ?? /::selection\s*\{([^}]+)\}/.exec(css))![1];
    const fill = /background(?:-color)?:\s*var\(--([\w-]+)\)/.exec(selection)![1];
    const ink = /(?:^|;)\s*color:\s*var\(--([\w-]+)\)/.exec(selection)?.[1] ?? "ink-2";
    const accents: Record<string, string>[] = [t, ...ACCENT_PRESETS.map((preset) => {
      const roles = accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme];
      return { ...t, accent: roles["--accent"], "accent-ink": roles["--accent-ink"] };
    })];
    for (const colors of accents) {
      expect(contrast(colors[fill], t.page), "selection against the quote").toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
      expect(contrast(colors[ink], colors[fill]), "selected text against the selection").toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
  });

  it("keeps words readable when selected, pending a comment, commented or flashing, alone and under the live selection, and sets pending words apart from the page", () => {
    // Highlights paint over the words and the selection over them; a layer without a text color shows the one below it
    // (CSS Pseudo-Elements 4, highlight painting), so the selection on a pending comment shows the comment's text color.
    const rule = (selector: string) => {
      const escaped = selector.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
      const body = new RegExp(`(?:^|\\n)${escaped}\\s*\\{([^}]+)\\}`).exec(css)?.[1];
      expect(body, selector).toBeTruthy();
      return { fill: /background(?:-color)?:\s*([^;]+)/.exec(body!)![1].trim(), ink: /(?:^|;)\s*color:\s*var\(--([\w-]+)\)/.exec(body!)?.[1] };
    };
    // Selecting words where they can be commented on is the pending comment; a quote keeps its own selection colors,
    // and the pending comment follows them there.
    const transcript = (pseudo: string) => (pseudo === "::selection" ? `:is([data-chat-scroll], [data-pinned-message-body]) ${pseudo}` : pseudo);
    const quoted = (pseudo: string) => `.prose-j :is(blockquote, blockquote *)${pseudo}`;
    const contexts = [
      // Outside the chat the page-wide selection applies over every text color (links and status colors included).
      { name: "page", fill: "page", words: TEXT, own: (pseudo: string) => pseudo },
      { name: "reply", fill: "page", words: ["ink"], own: transcript },
      ...(["hover", "hover-2"] as const).map((fill) => ({ name: `linked code on --${fill}`, words: ["ink"], fill, own: transcript })),
      { name: "quote", fill: "page", words: ["ink-2"], own: (pseudo: string) => (css.includes(`${quoted(pseudo)} {`) ? quoted(pseudo) : pseudo) },
    ];
    const states = [
      { name: "pending", pseudo: "::highlight(persona-comment-draft)", underSelection: true },
      { name: "commented", pseudo: "::highlight(persona-comment)", underSelection: true },
      // A jump clears a selection lying on the words it flashes (lib/comment-highlights.ts clearSelectionOver).
      { name: "flashing", pseudo: "::highlight(persona-comment-flash)", underSelection: false },
    ];
    const accents: Record<string, string>[] = [t, ...ACCENT_PRESETS.map((preset) => {
      const roles = accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme];
      const tint = /^color-mix\(in srgb, (#[0-9a-f]{6}) (\d+)%, var\(--surface\)\)$/i.exec(roles["--accent-tint"]);
      expect(tint, roles["--accent-tint"]).toBeTruthy();
      return { ...t, accent: roles["--accent"], "accent-ink": roles["--accent-ink"], "accent-tint": mix(t.surface, tint![1], Number(tint![2]) / 100) };
    })];
    // A token this stylesheet defines for the scheme in a later one-line block (`:root { --x: … }`, `.dark { --x: … }`).
    const defined = (name: string) => {
      const block = scheme === "dark" ? /(?:^|\n)\.dark \{ --NAME: ([^;]+); \}/ : /(?:^|\n):root \{ --NAME: ([^;]+); \}/;
      return new RegExp(block.source.replace("NAME", name)).exec(css)?.[1];
    };
    const resolve = (colors: Record<string, string>, value: string, below: string): string => {
      const share = /^color-mix\(in srgb, var\(--([\w-]+)\) (\d+)%, (transparent|var\(--[\w-]+\))\)$/.exec(value);
      if (share) return mix(share[3] === "transparent" ? below : resolve(colors, share[3], below), resolve(colors, `var(--${share[1]})`, below), Number(share[2]) / 100);
      const token = /^var\(--([\w-]+)\)$/.exec(value);
      expect(token, value).toBeTruthy();
      const own = defined(token![1]);
      return own ? resolve(colors, own, below) : colors[token![1]];
    };
    const paint = (colors: Record<string, string>, below: { fill: string; ink: string }, layer: { fill: string; ink?: string }) => {
      const fill = resolve(colors, layer.fill, below.fill);
      expect(fill, layer.fill).toMatch(/^#[0-9a-f]{6}$/i);
      return { fill, ink: layer.ink ? colors[layer.ink] : below.ink };
    };
    for (const colors of accents) {
      for (const context of contexts) for (const role of context.words) {
        const words = { fill: t[context.fill], ink: colors[role] };
        const selection = rule(context.own("::selection"));
        const painted = [{ state: "selected", ...paint(colors, words, selection) }];
        for (const state of states) {
          const lit = paint(colors, words, rule(context.own(state.pseudo)));
          painted.push({ state: state.name, ...lit });
          if (state.underSelection) painted.push({ state: `${state.name}, selected`, ...paint(colors, lit, selection) });
        }
        for (const { state, fill, ink } of painted) {
          expect(contrast(ink, fill), `${context.name}: --${role} ${state} (accent ${colors.accent})`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
        }
      }
      // The words a comment is for stand apart from the page around them at a glance, on a phone too (#28581): the
      // light fill once nearly matched a gray page (1.03:1), the dark one read as faint (1.24:1).
      const pending = paint(colors, { fill: t.page, ink: t.ink }, rule("::highlight(persona-comment-draft)")).fill;
      expect(contrast(pending, t.page), `pending fill against the page (accent ${colors.accent})`).toBeGreaterThanOrEqual(PENDING_APART[scheme]);
      // The page-wide selection takes the same fill in light themes (#28659); dark ones keep --accent-tint.
      if (scheme === "light") {
        const selected = paint(colors, { fill: t.page, ink: t.ink }, rule("::selection")).fill;
        expect(contrast(selected, t.page), `page-wide selection against the page (accent ${colors.accent})`).toBeGreaterThanOrEqual(PENDING_APART.light);
      }
    }
  });

  it("keeps linked code readable on the tone's fills at rest and on hover or focus", () => {
    // Code ink and the two fills all use neutral tokens, independent of the selected accent.
    expect(markdownLinksCss).toContain("color: var(--ink);");
    expect(t.hover).not.toBe(t["hover-2"]);
    for (const fill of ["hover", "hover-2"]) {
      expect(markdownLinksCss).toContain(`background-color: var(--${fill});`);
      expect(contrast(t.ink, t[fill]), `code on --${fill}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
  });

  it("defines the neutral palette and keeps every text role at 4.5:1 on each neutral fill", () => {
    if (tone !== "default") {
      expect(Object.keys(overrides).length, "the tone's block").toBeGreaterThan(0);
      for (const role of [...backgrounds, "line", "line-strong", "ink", "ink-2", "ink-3", ...(scheme === "dark" ? ["tooltip-border"] : [])]) {
        expect(overrides[role], `--${role}`).toMatch(/^#[0-9a-f]{6}$/);
      }
    }
    for (const bg of backgrounds) {
      for (const fg of TEXT) expect(contrast(t[fg], t[bg]), `--${fg} on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
    for (const fg of ["tooltip-fg", "tooltip-muted"]) {
      expect(contrast(t[fg], t["tooltip-bg"]), fg).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
    expect(t["red-tint"]).toBe(t.inset);
    expect(t["accent-tint"]).toBe(t["hover-2"]);
    expect(contrast(t["ink-2"], t.surface)).toBeGreaterThan(contrast(t["ink-3"], t.surface));
    const workStepInk = mix(t.ink, t["ink-2"], 0.26);
    for (const bg of backgrounds) {
      expect(contrast(workStepInk, t[bg]), `--work-step-ink on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
    expect(contrast(t.ink, t.page)).toBeGreaterThan(contrast(workStepInk, t.page));
    expect(contrast(workStepInk, t.page)).toBeGreaterThan(contrast(t["ink-3"], t.page));
  });

  it("keeps the shell deeper than the main card and the card below raised surfaces", () => {
    const lum = (hex: string) => channels(hex).map((c) => c / 255).map((v) => v <= 0.04045 ? v / 12.92 : ((v + 0.055) / 1.055) ** 2.4)
      .reduce((n, c, i) => n + c * [0.2126, 0.7152, 0.0722][i], 0);
    expect(lum(t.canvas)).toBeLessThan(lum(t.page));
    expect(lum(t.page)).toBeLessThan(lum(t.surface));
    if (scheme === "dark") expect(lum(t.canvas)).toBeLessThan(lum(t.inset));
  });

  it("keeps semantic text readable on its own composited tint", () => {
    for (const role of ["green", "orange", "ai"]) {
      expect(contrast(t[role], over(t[`${role}-tint`], t.surface)), `--${role} on --${role}-tint`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
  });

  it("keeps ANSI, syntax highlight, thinking and diff foregrounds at AA on every neutral fill", () => {
    const schemeBlock = (needle: string) =>
      css.split(`[data-terminal-scheme="${scheme}"],`).map((block) => block.split("}")[0]).find((block) => block.includes(needle)) ?? "";
    const termBlock = schemeBlock("--term-magenta:");
    const traceBlock = schemeBlock("--thinking-ink:");
    const hexOf = (block: string, name: string) => new RegExp(`--${name}:\\s*(#[0-9a-f]{6})\\b`, "i").exec(block)?.[1] ?? "";
    const termMagenta = hexOf(termBlock, "term-magenta");
    const termCyan = hexOf(termBlock, "term-cyan");
    const diffAdd = hexOf(traceBlock, "diff-add-fg");
    const diffDel = hexOf(traceBlock, "diff-del-fg");
    expect(traceBlock).toContain("--thinking-ink: var(--ink-3);");
    expect(traceBlock).toContain("--tool-ink: var(--ink-2);");
    expect(traceBlock).toContain("--tool-hover: var(--hover);");
    for (const bg of backgrounds) {
      expect(contrast(termMagenta, t[bg]), `--term-magenta on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      expect(contrast(termCyan, t[bg]), `--term-cyan on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      expect(contrast(diffAdd, t[bg]), `--diff-add-fg on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      expect(contrast(diffDel, t[bg]), `--diff-del-fg on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      // Chromatic ANSI dim mixes 72% foreground with 28% --ink-3 so dimmed output stays >= 4.5:1.
      for (const fg of [t.red, t.green, t.orange, t["accent-ink"], termMagenta, termCyan]) {
        expect(contrast(mix(fg, t["ink-3"], 0.28), t[bg]), `dim ${fg} on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      }
    }
    if (scheme === "dark") {
      expect(contrast(t.ink, t.hover), "dark table header ink on --hover").toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      expect(contrast(t.hover, t.page), "dark table header separates from --page").toBeGreaterThan(contrast(t.inset, t.page));
    }
  });

  it("adjusts theme-color and extension-theme accents to the page palette", () => {
    const extension = { extension: "example-theme", extension_name: "Example Theme", id: "sea", name: "Sea", light: { accent: "#1d4ed8", ai: "#5347cc" }, dark: { accent: "#5279a5", ai: "#7f8fdd" } };
    const extensionTokens = extensionThemeTokens(extension, scheme, tone);
    expect(extensionTokens).toHaveProperty("--accent");
    const colors = [...ACCENT_PRESETS.map((preset) => accentTokens(PRESET_COLORS[preset].accent, undefined, { [scheme]: tone })[scheme]), extensionTokens];
    for (const bg of backgrounds) {
      for (const tokens of colors) {
        expect(contrast(tokens["--accent"], t[bg]), `--accent on --${bg}`).toBeGreaterThanOrEqual(MIN_ROLE_CONTRAST);
        expect(contrast(tokens["--accent-ink"], t[bg]), `--accent-ink on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
      }
      expect(contrast(extensionTokens["--ai"], t[bg]), `extension --ai on --${bg}`).toBeGreaterThanOrEqual(MIN_TEXT_CONTRAST);
    }
  });
});

describe("frosted glass", () => {
  it("is the active tone made translucent, with no fixed tint of its own", () => {
    expect(css).not.toMatch(/--(canvas|page):\s*rgba\(/);
    for (const scheme of ["light", "dark"] as const) {
      const selector = scheme === "light" ? ':root[data-surface-style="liquid-glass"]:not(.dark) {' : ':root.dark[data-surface-style="liquid-glass"] {';
      const body = css.slice(css.indexOf(selector), css.indexOf("}", css.indexOf(selector)));
      expect(body, scheme).toContain(`var(--tone-canvas, ${pageTokens(css)[scheme].canvas})`);
      expect(body, scheme).toContain("var(--glass-floor, 0)");
    }
  });
});
