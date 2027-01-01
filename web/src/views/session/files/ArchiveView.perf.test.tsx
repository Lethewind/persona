// @vitest-environment jsdom
// Opening a large archive sorts with one collator and builds its tree once; a draw makes one date format for all its rows.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
const built = vi.hoisted(() => ({ trees: 0, walks: 0 }));
vi.mock("./archive", async (original) => {
  const real = await original<typeof import("./archive")>();
  return {
    ...real,
    buildArchiveTree: (...args: Parameters<typeof real.buildArchiveTree>) => { built.trees++; return real.buildArchiveTree(...args); },
    allFolderPaths: (...args: Parameters<typeof real.allFolderPaths>) => { built.walks++; return real.allFolderPaths(...args); },
  };
});
import { initI18n, t } from "../../../i18n";
import type { FileContent } from "../../../lib/files";
import { buildArchiveTree, type ArchiveEntry } from "./archive";
import { ArchiveView } from "./ArchiveView";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
const entry = (path: string, mtime?: string): ArchiveEntry => ({ path, name: path.slice(path.lastIndexOf("/") + 1), is_dir: false, size: 1, size_known: true, mtime });
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  vi.stubGlobal("matchMedia", (media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
  await initI18n("ja"); // not the language of the machine the test runs on
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it("sorts names as localeCompare with the same options does", () => {
  const parts = ["a", "A", "b", "\u00e9", "e", "\u00df", "ss", "I", "i", "\u0131", "\u0130", "\u4e2d", "\u6587", "\u30a2", "\u{1f600}", "1", "2", "10", "02", "-", "_", " ", "."];
  let seed = 11;
  const pick = (n: number) => (seed = (seed * 48271) % 0x7fffffff) % n;
  for (let round = 0; round < 200; round++) {
    const names = [...new Set(Array.from({ length: 12 }, () => Array.from({ length: 1 + pick(4) }, () => parts[pick(parts.length)]).join("")))];
    const want = [...names].sort((a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: "base" }));
    expect(buildArchiveTree(names.map((name) => entry(name))).map((node) => node.path)).toEqual(want);
  }
});

it("builds the tree once per open and one date format per draw, and dates every row as before", async () => {
  const entries = [...Array.from({ length: 30 }, (_, i) => entry(`pkg/file-${i}.txt`, new Date(Date.UTC(2026, 5, 15, 10, i)).toISOString())), entry("pkg/none.txt"), entry("pkg/odd.txt", "not a time"), entry("pkg/sub/deep.txt")];
  vi.stubGlobal("fetch", vi.fn(async () => Response.json({ path: "/work/a.zip", name: "a.zip", format: "zip", size: 1, revision: "r", max_entry_bytes: 1, total_entries: entries.length, entries })));
  built.trees = 0;
  const Format = Intl.DateTimeFormat;
  const formats = vi.spyOn(Intl, "DateTimeFormat").mockImplementation(function (...args: ConstructorParameters<typeof Format>) { return new Format(...args); } as never);
  await act(async () => root.render(<ArchiveView mid="m1" cwd="/work" file={{ path: "/work/a.zip", name: "a.zip" } as FileContent} onDownload={() => {}} fallback={null} />));
  await vi.waitFor(() => expect(host.querySelector('[data-archive-row="pkg/file-3.txt"]')).not.toBeNull());
  expect(built.trees).toBe(1);

  const button = (label: string) => [...host.querySelectorAll("button")].find((b) => b.textContent === label)!;
  const rows = () => host.querySelectorAll("[data-archive-row]").length;
  const some = rows();
  formats.mockClear();
  await act(async () => button(t("session-files-archiveview.expand_all")).click());
  expect(formats.mock.calls.length).toBeLessThanOrEqual(2); // a window may draw once more when it measures itself
  formats.mockRestore();
  expect(rows()).toBe(some + 1);
  expect(button(t("session-files-archiveview.collapse_all"))).toBeDefined();

  const when = new Intl.DateTimeFormat("ja", { year: "numeric", month: "2-digit", day: "2-digit", hour: "2-digit", minute: "2-digit" });
  const text = (path: string) => host.querySelector(`[data-archive-row="${path}"]`)!.textContent;
  expect(text("pkg/file-3.txt")).toContain(when.format(new Date(Date.UTC(2026, 5, 15, 10, 3))));
  for (const path of ["pkg/none.txt", "pkg/odd.txt"]) expect(text(path)).toMatch(/\u2014$/);
  await act(async () => button(t("session-files-archiveview.collapse_all")).click());
  expect(rows()).toBe(1);
  expect(built).toEqual({ trees: 1, walks: 1 });
});
