// The build's index of its own script files for the manager (server/internal/telemetry/webindex): where in each file the
// code of each source file runs, so a long frame's script position names the source file it ran in (docs/web/web.md
// "Telemetry"). Made only when PERSONA_WEB_OFFSETS names where to write it (scripts/release/publish.sh): the build then
// makes hidden source maps, reads them, and drops them before anything is written, so web/dist is as it is without it
// and neither a map nor the index is ever served. With PERSONA_WEB_SOURCEMAPS naming a directory, the build also writes
// each script as served and its map there (assets/<file>.js and .js.map) for scripts/release/upload_sourcemaps.py to
// send to the Sentry-compatible backend (docs/operations/release.md "Debug symbols"); the maps still leave web/dist.
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, posix, relative, resolve, sep } from "node:path";
import type { Plugin } from "vite";

const BASE64 = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";

/** One segment of a source map's mappings: its base64 VLQ fields as numbers. */
function fields(segment: string): number[] {
  const out: number[] = [];
  let value = 0;
  let scale = 1;
  for (const ch of segment) {
    const digit = BASE64.indexOf(ch);
    if (digit < 0) throw new Error(`source-offsets: "${ch}" in a source map's mappings`);
    value += (digit & 31) * scale;
    if (digit & 32) {
      scale *= 32;
      continue;
    }
    out.push(value % 2 ? -Math.floor(value / 2) : Math.floor(value / 2));
    value = 0;
    scale = 1;
  }
  return out;
}

/** A source map's mappings: for each line of the code, its segments as [column, index of the source], -1 where the
 *  code comes from no source. */
export function decodeMappings(mappings: string): [number, number][][] {
  const lines: [number, number][][] = [];
  let source = 0;
  for (const line of mappings.split(";")) {
    const segments: [number, number][] = [];
    let column = 0;
    for (const segment of line ? line.split(",") : []) {
      const f = fields(segment);
      column += f[0] ?? 0;
      if (f.length >= 4) {
        source += f[1]!;
        segments.push([column, source]);
      } else {
        segments.push([column, -1]);
      }
    }
    lines.push(segments);
  }
  return lines;
}

/** Where in code each source's code runs: pairs of the character a run starts at and its file (fileOf of the map's
 *  source; -1 for none), a run only where the file changes, and code's length with -1 last. */
export function scriptRuns(code: string, lines: [number, number][][], fileOf: (source: number) => number): number[] {
  const runs: number[] = [];
  let last: number | undefined;
  const run = (at: number, file: number) => {
    if (file === last) return;
    runs.push(at, file);
    last = file;
  };
  let lineStart = 0;
  code.split("\n").forEach((text, i) => {
    for (const [column, source] of lines[i] ?? []) run(lineStart + column, source < 0 ? -1 : fileOf(source));
    lineStart += text.length + 1;
  });
  if (last !== -1) runs.push(code.length, -1);
  return runs;
}

/** A source map's source as the index names it: a file of the app's own source as web/src/…, a package as
 *  node_modules/<name> (its scope too), null for anything else (code the bundler wrote, the repository's schemas). */
export function sourceName(source: string, mapDir: string, webDir: string): string | null {
  const file = source.split("?")[0]!;
  if (!file || file.includes("\0")) return null;
  const path = relative(webDir, resolve(mapDir, file)).split(sep).join("/");
  const packages = path.lastIndexOf("node_modules/");
  if (packages >= 0) {
    const parts = path.slice(packages + "node_modules/".length).split("/");
    const name = parts[0]?.startsWith("@") ? parts.slice(0, 2).join("/") : parts[0];
    return name ? `node_modules/${name}` : null;
  }
  return path.startsWith("src/") ? `web/${path}` : null;
}

/** The index the manager reads: the source files, and each script file's runs by its name. */
export interface SourceOffsets {
  files: string[];
  scripts: Record<string, number[]>;
}

/** Writes the index to out when it is set (PERSONA_WEB_OFFSETS), and each script with its map under maps when that is set
 *  (PERSONA_WEB_SOURCEMAPS); does nothing otherwise. Either way no map stays in the bundle. */
export function sourceOffsets(out = process.env.PERSONA_WEB_OFFSETS, maps = process.env.PERSONA_WEB_SOURCEMAPS): Plugin {
  let webDir = "";
  let outDir = "";
  return {
    name: "source-offsets",
    apply: "build",
    config: () => (out || maps ? { build: { sourcemap: "hidden" } } : undefined),
    configResolved(config) {
      webDir = config.root;
      outDir = resolve(config.root, config.build.outDir);
    },
    generateBundle: {
      order: "post",
      handler(_, bundle) {
        if (!out && !maps) return;
        if (maps) {
          for (const item of Object.values(bundle)) {
            const map = item.type === "chunk" ? bundle[`${item.fileName}.map`] : undefined;
            if (item.type !== "chunk" || map?.type !== "asset") continue;
            mkdirSync(resolve(maps, posix.dirname(item.fileName)), { recursive: true });
            writeFileSync(resolve(maps, item.fileName), item.code);
            writeFileSync(resolve(maps, `${item.fileName}.map`), map.source);
          }
        }
        if (!out) {
          for (const name of Object.keys(bundle)) if (name.endsWith(".map")) delete bundle[name];
          return;
        }
        const index: SourceOffsets = { files: [], scripts: {} };
        const ids = new Map<string, number>();
        for (const item of Object.values(bundle)) {
          if (item.type !== "chunk" || !item.map) continue;
          const mapDir = resolve(outDir, posix.dirname(item.fileName));
          const sources = item.map.sources.map((s) => {
            const name = s == null ? null : sourceName(s, mapDir, webDir);
            if (name === null) return -1;
            if (!ids.has(name)) ids.set(name, index.files.push(name) - 1);
            return ids.get(name)!;
          });
          index.scripts[posix.basename(item.fileName)] = scriptRuns(item.code, decodeMappings(item.map.mappings), (s) => sources[s] ?? -1);
        }
        for (const name of Object.keys(bundle)) if (name.endsWith(".map")) delete bundle[name];
        mkdirSync(dirname(out), { recursive: true });
        writeFileSync(out, JSON.stringify(index) + "\n");
      },
    },
  };
}
