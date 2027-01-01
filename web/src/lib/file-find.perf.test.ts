import { afterEach, describe, expect, it, vi } from "vitest";
import { createFileSearch, MAX_FILE_HITS } from "./file-find";
import type { FileHit } from "./file-hits";

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

describe("the best matches without ranking them all", () => {
  let seed = 7;
  const int = (n: number) => (seed = (seed * 48271) % 2147483647) % n;
  const pick = <T,>(from: readonly T[]) => from[int(from.length)];
  const parts = ["app", "App", "AppView", "src", "lib", "store", "a", "b", "ab", "foo_bar", "\u0130s", "\u6587\u4ef6"];
  const path = () => Array.from({ length: 1 + int(4) }, () => pick(parts) + pick(["", "", ...parts])).join("/") + pick(["", ".ts", ".md"]);

  const byRank = (a: FileHit, b: FileHit) => b.score - a.score || a.path.length - b.path.length || (a.path < b.path ? -1 : a.path > b.path ? 1 : 0);
  /** What a search answers, the plain way: score every file on its own, sort them all, take the first ones. */
  const plain = (files: string[], query: string, limit: number) =>
    files
      .flatMap((file) => createFileSearch([file]).search(query))
      .sort(byRank)
      .slice(0, Math.max(0, Math.trunc(limit)) || 0);

  it("lists what sorting every match would, for any limit and while the query is typed on", () => {
    for (let round = 0; round < 12; round++) {
      const files = Array.from({ length: pick([1, 60, 150]) }, path);
      files.push(...files.slice(0, 20)); // the same path twice: a tie in everything
      const search = createFileSearch(files);
      for (const query of ["a", "ap", "app", "app s", "s", "st", "b a", "\u0130", "\u6587\u4ef6", "zz"])
        for (const limit of [50, pick([0, 1, 49, 51, 1000, NaN, -2, 2.7])]) expect(search.search(query, limit), `${round} ${query} ${limit}`).toEqual(plain(files, query, limit));
    }
  });
  it("never orders more files than it lists", () => {
    const files = Array.from({ length: 300 }, (_, i) => `dir/file${i}.ts`);
    const ordered: number[] = [];
    for (const name of ["sort", "toSorted", "splice"] as const) {
      const real = Array.prototype[name] as (...args: unknown[]) => unknown;
      vi.spyOn(Array.prototype, name).mockImplementation(function (this: unknown[], ...args: unknown[]) {
        ordered.push(this.length);
        return real.apply(this, args) as never;
      });
    }
    expect(createFileSearch(files).search("file")).toHaveLength(MAX_FILE_HITS);
    expect(Math.max(...ordered)).toBeLessThanOrEqual(MAX_FILE_HITS);
  });
});

describe("laying a term over the stretch it can stand in", () => {
  it("finds the same places whatever file was scored before", () => {
    const files = ["a/a/a/a/a/a/a/aaaa", "xxxaa", "xxxxaxa.b", "b/xaxxa/xx", "xAxA/xxxxxxx"];
    const found = createFileSearch(files).search("aa").map((h) => `${h.path} ${h.score.toFixed(2)} ${h.matched}`);
    expect(found).toEqual(["a/a/a/a/a/a/a/aaaa 35.64 12,14", "xAxA/xxxxxxx 16.41 1,3", "xxxaa 11.90 3,4", "xxxxaxa.b 4.62 4,6", "b/xaxxa/xx -3.05 3,6"]);
  });
  it("leaves the rest of a long path alone", async () => {
    const Real = Float64Array;
    let cells = 0;
    const counted = (n: number) => new Proxy(new Real(n), { get: (row, key) => Reflect.get(row, key), set: (row, key, value) => (cells++, Reflect.set(row, key, value)) });
    vi.stubGlobal("Float64Array", function (n: number) {
      return counted(n);
    });
    vi.resetModules(); // the rows are kept between searches: a module of its own makes them here
    const fresh = await import("./file-find");
    expect(fresh.createFileSearch([`${"folder/".repeat(60)}zip.ts`]).search("zip")).toHaveLength(1);
    expect(cells).toBe(2 * 3 * 3); // scored, then marked: three letters over three places, not over 426
  });
});
