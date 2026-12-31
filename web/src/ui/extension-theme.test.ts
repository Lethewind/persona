/// <reference types="node" />
import { readFileSync } from "node:fs";
import { afterEach, describe, expect, it, vi } from "vitest";
import { allowedTheme, extensionThemeTokens } from "./apply-extension-theme";
import { backgroundColors, contrast, pageBackground, type ExtensionTheme } from "./extension-theme";
import { BACKGROUNDS } from "./page-backgrounds";
import { pageToken } from "./page-token";
import { themeKey } from "./extension-theme-choice";
import { TONES, type Tone } from "./tone";
import allTokens from "../styles.css?page-tokens";
import backgroundTokens from "../styles.css?page-backgrounds";
import { pageBackgrounds, pageTokens } from "../../page-tokens";

const forest: ExtensionTheme = { extension: "example-kit", extension_name: "入门套件", id: "forest", name: "森林", light: { accent: "#2E7D32", positive: "#1B5E20" }, dark: { accent: "#81C784", positive: "#A5D6A7" } };

describe("extension palette tokens", () => {
  it("accepts role colors against the actual stylesheet backgrounds and derives readable accent text", () => {
    expect(allowedTheme(forest)).toBe(true);
    expect(themeKey(forest)).toBe("example-kit/forest");
    const tokens = extensionThemeTokens(forest, "light");
    expect(tokens["--accent"]).toBe("#2E7D32");
    expect(tokens["--green"]).toBe("#1B5E20");
    expect(contrast(tokens["--accent-ink"], "#e7e9eb")).toBeGreaterThanOrEqual(4.5);
    expect(tokens).not.toHaveProperty("--page");
    expect(tokens).not.toHaveProperty("--surface");
  });
  it.each(["light", "dark"] as const)("restores pale %s success/caution/AI fills while selection, danger and pending work stay neutral", (scheme) => {
    const theme: ExtensionTheme = { ...forest, light: { ...forest.light, caution: "#795300", danger: "#a12a35", ai: "#5144b5" }, dark: { ...forest.dark, caution: "#ffc575", danger: "#ff9499", ai: "#b4aaff" } };
    const tokens = extensionThemeTokens(theme, scheme);
    const tint = scheme === "light" ? 10 : 16;
    expect(tokens["--accent-tint"]).toBe("var(--hover-2)");
    expect(tokens["--red-tint"]).toBe("var(--inset)");
    for (const [role, token] of [["positive", "green"], ["caution", "orange"], ["ai", "ai"]] as const) {
      expect(tokens[`--${token}-tint`]).toBe(`color-mix(in srgb, ${theme[scheme][role]} ${tint}%, var(--surface))`);
    }
    expect(tokens).not.toHaveProperty("--attention");
    expect(tokens).not.toHaveProperty("--status-needs");
    expect(tokens).not.toHaveProperty("--user-bubble");
  });
  it("rejects hub problems, invalid/unknown roles and insufficient contrast without generating overrides", () => {
    const invalid: ExtensionTheme[] = [{ ...forest, problems: ["unreadable"] }, { ...forest, light: { accent: "#FFFFFF" } }, { ...forest, dark: { accent: "#000000" } }, { ...forest, light: { accent: "red" } }, { ...forest, light: { accent: "#2E7D32", background: "#000000" } }];
    for (const t of invalid) {
      expect(allowedTheme(t)).toBe(false);
      expect(extensionThemeTokens(t, "light")).toEqual({});
    }
  });
});

describe("cross-client Needs-you tokens", () => {
  const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
  const block = (scheme: "light" | "dark") => (scheme === "light" ? /:root\s*\{([^}]+)\}/ : /\.dark\s*\{([^}]+)\}/).exec(css)?.[1] ?? "";
  const token = (scheme: "light" | "dark", name: string) => new RegExp(`--${name}:\\s*(#[0-9a-f]+)`, "i").exec(block(scheme))?.[1] ?? "";

  it.each([
    { scheme: "light" as const, dot: "#007aff", ink: "#0057a2", caution: "#855500" },
    { scheme: "dark" as const, dot: "#0a84ff", ink: "#63adff", caution: "#f2bb6b" },
  ])("keeps $scheme Needs-you blue separate from amber caution", ({ scheme, dot, ink, caution }) => {
    expect(token(scheme, "status-needs")).toBe(dot);
    expect(token(scheme, "status-needs-ink")).toBe(ink);
    expect(token(scheme, "attention")).toBe(caution);
    expect(contrast(token(scheme, "status-needs-ink"), token(scheme, "field"))).toBeGreaterThanOrEqual(4.5);
  });
});

describe("page tokens", () => {
  // What pageToken read from the whole stylesheet before it got only the token map (page-tokens.ts).
  const css = readFileSync(new URL("../styles.css", import.meta.url), "utf8");
  const fromStylesheet = (role: string, scheme: "light" | "dark") => {
    const block = (scheme === "light" ? /:root\s*\{([^}]+)\}/ : /\.dark\s*\{([^}]+)\}/).exec(css)?.[1] ?? "";
    return new RegExp(`--${role}:\\s*(#[0-9a-f]+)`, "i").exec(block)?.[1] ?? "";
  };
  // The BACKGROUNDS (page-backgrounds.ts) and the ROLES colors, plus every token the block declares.
  const roles = ["page", "canvas", "surface", "inset", "hover", "hover-2", "field", "accent", "green", "orange", "red", "ai"];
  const declared = (scheme: "light" | "dark") =>
    [...((scheme === "light" ? /:root\s*\{([^}]+)\}/ : /\.dark\s*\{([^}]+)\}/).exec(css)?.[1] ?? "").matchAll(/--([\w-]+):/g)].map((m) => m[1]);

  it.each(["light", "dark"] as const)("match the stylesheet's first %s block for every background, role and token", (scheme) => {
    expect(declared(scheme).length).toBeGreaterThan(20);
    for (const role of [...roles, ...declared(scheme)]) expect(pageToken(role, scheme), `${scheme} --${role}`).toBe(fromStylesheet(role, scheme));
    expect(pageToken("page", scheme)).toMatch(/^#[0-9a-f]+$/i);
    expect(pageToken("accent", scheme)).toMatch(/^#[0-9a-f]+$/i);
  });

  it("leave out tokens that are not hex colors there", () => {
    expect(pageToken("shadow-card", "light")).toBe("");
    expect(pageToken("no-such-token", "dark")).toBe("");
  });
});

describe("page backgrounds", () => {
  // A tone the stylesheet has no block for reads the scheme's own colors.
  const tones = [...TONES, "no-such-tone" as Tone];
  const schemes = ["light", "dark"] as const;

  it.each(schemes)("are the whole table's colors in every %s tone, and in an unknown one", (scheme) => {
    for (const tone of tones) {
      for (const role of BACKGROUNDS) {
        expect(pageBackground(role, scheme, tone), `${tone} --${role}`).toBe(pageToken(role, scheme, tone));
        expect(pageBackground(role, scheme, tone), `${tone} --${role}`).toMatch(/^#[0-9a-f]+$/i);
      }
      expect(backgroundColors(scheme, tone), tone).toEqual(BACKGROUNDS.map((role) => pageToken(role, scheme, tone)));
    }
    expect(backgroundColors(scheme)).toEqual(backgroundColors(scheme, "default"));
  });

  it("come from a table of the background roles and nothing else", () => {
    const roles = [...BACKGROUNDS].sort();
    for (const scheme of schemes) {
      expect(Object.keys(backgroundTokens[scheme]).sort(), scheme).toEqual(roles);
      // Every tone keeps its block, with each background it sets and no other token.
      expect(Object.keys(backgroundTokens.tones[scheme])).toEqual(Object.keys(allTokens.tones[scheme]));
      for (const [tone, colors] of Object.entries(allTokens.tones[scheme])) {
        const own = Object.keys(colors).filter((role) => (roles as string[]).includes(role)).sort();
        expect(Object.keys(backgroundTokens.tones[scheme][tone]).sort(), `${scheme} ${tone}`).toEqual(own);
      }
    }
  });

  describe("of a stylesheet that lacks some", () => {
    afterEach(() => {
      vi.doUnmock("../styles.css?page-tokens");
      vi.doUnmock("../styles.css?page-backgrounds");
      vi.resetModules();
    });

    it("fall back to the scheme's own color, then to none, as the whole table does", async () => {
      const partial = pageTokens(`
        :root { --page: #ffffff; --surface: #fafafa; --ink: #111111; }
        .dark { --page: #000000; --hover: var(--page); }
        :root[data-light-theme="warm"]:not(.dark) { --tone-page: #f9f8f4; --page: var(--tone-page); --canvas: var(--tone-canvas); --ink: #222222; }
      `);
      vi.resetModules();
      vi.doMock("../styles.css?page-tokens", () => ({ default: partial }));
      vi.doMock("../styles.css?page-backgrounds", () => ({ default: pageBackgrounds(partial) }));
      const cut = await import("./extension-theme");
      const whole = await import("./page-token");
      for (const scheme of schemes) {
        for (const tone of tones) {
          for (const role of BACKGROUNDS) expect(cut.pageBackground(role, scheme, tone), `${scheme} ${tone} --${role}`).toBe(whole.pageToken(role, scheme, tone));
        }
      }
      expect(cut.pageBackground("page", "light", "warm")).toBe("#f9f8f4");
      expect(cut.pageBackground("surface", "light", "warm")).toBe("#fafafa");
      expect(cut.pageBackground("canvas", "light", "warm")).toBe("");
      expect(cut.pageBackground("hover", "dark")).toBe("");
    });
  });
});
