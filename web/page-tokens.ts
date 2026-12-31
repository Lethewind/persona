// `import tokens from "./styles.css?page-tokens"` gives the stylesheet's page color tokens without shipping the
// stylesheet: the hex colors of its first `:root {}` and `.dark {}` blocks, plus each light and dark tone's overrides.
// `?page-backgrounds` gives the background roles alone. The look code (src/ui/extension-theme.ts pageBackground) runs
// before the first paint, so its chunk is preloaded, and it reads no other role; inlining the whole stylesheet as a
// string there cost about 7 KiB gzipped, and the same CSS already ships as a .css file.
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import type { Plugin } from "vite";
import { BACKGROUNDS } from "./src/ui/page-backgrounds";

export interface PageTokens {
  light: Record<string, string>;
  dark: Record<string, string>;
  tones: Record<"light" | "dark", Record<string, Record<string, string>>>;
}

// Only hex values count: a token set from another one (var(--x)) or a non-color is left out, and the first
// declaration of a name in the block wins.
function hexTokens(block: string): Record<string, string> {
  const tokens: Record<string, string> = {};
  for (const [, name, value] of block.matchAll(/--([\w-]+):\s*(#[0-9a-f]+)/gi)) tokens[name] ??= value;
  return tokens;
}

// A tone block: `:root[data-light-theme="x"]:not(.dark) {}` or `:root.dark[data-dark-theme="x"] {}` (src/ui/tone.ts).
// Its --canvas and --page are var(--tone-canvas) / var(--tone-page), so frosted glass can mix them; they count as those.
function toneBlocks(css: string, pattern: RegExp): Record<string, Record<string, string>> {
  return Object.fromEntries([...css.matchAll(pattern)].map(([, tone, block]) => {
    const colors = hexTokens(block);
    for (const [, name, base] of block.matchAll(/--(canvas|page):\s*var\(--([\w-]+)\);/g)) colors[name] = colors[base];
    return [tone, colors];
  }));
}

export function pageTokens(css: string): PageTokens {
  return {
    light: hexTokens(/:root\s*\{([^}]+)\}/.exec(css)?.[1] ?? ""),
    dark: hexTokens(/\.dark\s*\{([^}]+)\}/.exec(css)?.[1] ?? ""),
    tones: {
      light: toneBlocks(css, /:root\[data-light-theme="([\w-]+)"\]:not\(\.dark\)\s*\{([^}]+)\}/g),
      dark: toneBlocks(css, /:root\.dark\[data-dark-theme="([\w-]+)"\]\s*\{([^}]+)\}/g),
    },
  };
}

/** The same tokens cut to the background roles, for `?page-backgrounds`. */
export function pageBackgrounds({ light, dark, tones }: PageTokens): PageTokens {
  // One order in every block compresses best.
  const pick = (colors: Record<string, string>) => Object.fromEntries(BACKGROUNDS.filter((role) => role in colors).map((role) => [role, colors[role]]));
  const each = (scheme: Record<string, Record<string, string>>) => Object.fromEntries(Object.entries(scheme).map(([tone, colors]) => [tone, pick(colors)]));
  return { light: pick(light), dark: pick(dark), tones: { light: each(tones.light), dark: each(tones.dark) } };
}

const ID = /^\0(page-tokens|page-backgrounds):(.+)\.js$/;

export const pageTokensPlugin: Plugin = {
  name: "page-tokens",
  enforce: "pre",
  resolveId(source, importer) {
    const [path, query] = source.split("?");
    if ((query !== "page-tokens" && query !== "page-backgrounds") || !path.endsWith(".css")) return;
    const absolute = path.startsWith(".") && importer ? join(dirname(importer.split("?")[0]), path) : path;
    return `\0${query}:${absolute}.js`;
  },
  load(id) {
    const [, query, path] = ID.exec(id) ?? [];
    if (!path) return;
    this.addWatchFile(path);
    const tokens = pageTokens(readFileSync(path, "utf8"));
    return `export default ${JSON.stringify(query === "page-backgrounds" ? pageBackgrounds(tokens) : tokens)};`;
  },
};
