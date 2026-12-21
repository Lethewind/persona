import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import { decodeMappings, scriptRuns, sourceName, sourceOffsets, type SourceOffsets } from "./source-offsets";

describe("source-offsets", () => {
  let dir = "";
  afterEach(() => {
    if (dir) rmSync(dir, { recursive: true, force: true });
    dir = "";
  });

  it("decodes a source map's mappings into columns and sources", () => {
    // line 1: column 0 from source 0, column 2 from source 1, column 3 from none; line 2: column 1 from source 0
    expect(decodeMappings("AAAA,ECAA,C;CDAA")).toEqual([
      [[0, 0], [2, 1], [3, -1]],
      [[1, 0]],
    ]);
    expect(decodeMappings("")).toEqual([[]]);
    // a column past 15 takes two digits (gB = 16)
    expect(decodeMappings("gBAAA")).toEqual([[[16, 0]]]);
  });

  it("turns them into runs of characters by source file, with the code's end last", () => {
    const lines: [number, number][][] = [[[0, 0], [2, 1]], [[0, 1], [1, -1]]];
    expect(scriptRuns("abc\ndef", lines, (s) => s + 10)).toEqual([0, 10, 2, 11, 5, -1]);
    expect(scriptRuns("abc", [[[0, 0]]], () => 3)).toEqual([0, 3, 3, -1]);
  });

  it("names the app's own files and packages, nothing else", () => {
    const web = "/repo/web";
    const map = "/repo/web/dist/assets";
    expect(sourceName("../../src/views/chat/Composer.tsx", map, web)).toBe("web/src/views/chat/Composer.tsx");
    expect(sourceName("../../src/App.tsx?worker", map, web)).toBe("web/src/App.tsx");
    expect(sourceName("../../node_modules/react-dom/cjs/react-dom.production.js", map, web)).toBe("node_modules/react-dom");
    expect(sourceName("../../node_modules/@codemirror/view/dist/index.js", map, web)).toBe("node_modules/@codemirror/view");
    expect(sourceName("../../node_modules/a/node_modules/b/x.js", map, web)).toBe("node_modules/b");
    expect(sourceName("\0vite/preload-helper.js", map, web)).toBeNull();
    expect(sourceName("../../../schema/wire/x.schema.json", map, web)).toBeNull();
    expect(sourceName("../../vendor/lib.js", map, web)).toBeNull();
  });

  it("writes the index only when asked, and drops the maps from the bundle", () => {
    dir = mkdtempSync(join(tmpdir(), "source-offsets-"));
    const out = join(dir, "offsets.json");
    const bundle = () => ({
      "assets/App-P3jYeJwi.js": {
        type: "chunk",
        fileName: "assets/App-P3jYeJwi.js",
        code: "abc\ndef",
        map: { sources: ["../../src/App.tsx", "\0helper", "../../node_modules/react/index.js"], mappings: "AAAA,ECAA;ACAA,CDAA" },
      },
      "assets/App-P3jYeJwi.js.map": { type: "asset", fileName: "assets/App-P3jYeJwi.js.map" },
      "assets/plain-AbCdEfGh.js": { type: "chunk", fileName: "assets/plain-AbCdEfGh.js", code: "x", map: null },
    });
    const run = (plugin: ReturnType<typeof sourceOffsets>, b: Record<string, unknown>) => {
      (plugin.configResolved as (c: unknown) => void)({ root: "/repo/web", build: { outDir: "dist" } });
      (plugin.generateBundle as { handler: (o: unknown, b: unknown) => void }).handler({}, b);
    };

    const off = sourceOffsets(undefined);
    expect((off.config as () => unknown)()).toBeUndefined();
    const kept = bundle();
    run(off, kept);
    expect(Object.keys(kept)).toContain("assets/App-P3jYeJwi.js.map");

    const on = sourceOffsets(out);
    expect((on.config as () => unknown)()).toEqual({ build: { sourcemap: "hidden" } });
    const b = bundle();
    run(on, b);
    expect(Object.keys(b).sort()).toEqual(["assets/App-P3jYeJwi.js", "assets/plain-AbCdEfGh.js"]);
    const index = JSON.parse(readFileSync(out, "utf8")) as SourceOffsets;
    // "ab" from App.tsx, "c" and the line break from the helper (no file), "d" from React, "ef" from the helper again
    expect(index).toEqual({
      files: ["web/src/App.tsx", "node_modules/react"],
      scripts: { "App-P3jYeJwi.js": [0, 0, 2, -1, 4, 1, 5, -1] },
    });
  });

  it("writes each script with its map for the upload only when asked, and still drops the maps from the bundle", () => {
    dir = mkdtempSync(join(tmpdir(), "source-maps-"));
    const maps = join(dir, "maps");
    const plugin = sourceOffsets(undefined, maps);
    expect((plugin.config as () => unknown)()).toEqual({ build: { sourcemap: "hidden" } });
    const b: Record<string, unknown> = {
      "assets/App-P3jYeJwi.js": { type: "chunk", fileName: "assets/App-P3jYeJwi.js", code: "abc", map: { sources: [], mappings: "" } },
      "assets/App-P3jYeJwi.js.map": { type: "asset", fileName: "assets/App-P3jYeJwi.js.map", source: '{"version":3}' },
      "assets/plain-AbCdEfGh.js": { type: "chunk", fileName: "assets/plain-AbCdEfGh.js", code: "x", map: null },
    };
    (plugin.configResolved as (c: unknown) => void)({ root: "/repo/web", build: { outDir: "dist" } });
    (plugin.generateBundle as { handler: (o: unknown, b: unknown) => void }).handler({}, b);
    expect(Object.keys(b).sort()).toEqual(["assets/App-P3jYeJwi.js", "assets/plain-AbCdEfGh.js"]);
    expect(readFileSync(join(maps, "assets/App-P3jYeJwi.js"), "utf8")).toBe("abc");
    expect(readFileSync(join(maps, "assets/App-P3jYeJwi.js.map"), "utf8")).toBe('{"version":3}');
    expect(() => readFileSync(join(maps, "assets/plain-AbCdEfGh.js"))).toThrow();
  });
});
