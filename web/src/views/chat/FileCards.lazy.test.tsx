// @vitest-environment jsdom
/// <reference types="node" />
// File cards, document cards, and inline MediaPlayer (FileCards.tsx, lib/documents.ts, ui/Media.tsx) load on intent
// only when a message attaches files or an answer names file paths, keeping their code and startup namespaces off
// every cold first screen.
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import startup from "../../i18n/startup-namespaces.json";
import { startupMatcher } from "../../i18n/startup-keys";
import { loadPages } from "../../lib/lazy-page";
import type { PathStat } from "../../lib/path-presence";
import { LazyFileCards, LazyReplyFiles } from "./LazyFileCards";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const stats: Record<string, PathStat> = {
  "/w/report.docx": { kind: "file", size: 2048 },
};
vi.mock("../../lib/path-presence", async (orig) => ({
  ...(await orig<typeof import("../../lib/path-presence")>()),
  usePathLinks: () => ({ stat: (p: string) => stats[p], key: "k" }),
}));

const read = (file: string) => readFileSync(new URL(file, import.meta.url), "utf8");

const here = dirname(fileURLToPath(import.meta.url));
// The test lives at <root>/web/src/views/chat, four directories below the repository root.
const repoRoot = resolve(here, "../../../..");
// The modules that must stay behind the lazy boundary, compared as canonical extensionless paths. Matching the
// resolved identity instead of a literal relative string keeps the guard effective when a host moves one directory
// deeper (Messages.tsx now lives in views/shell/chat).
const deferredModules = new Set([
  resolve(repoRoot, "web/src/views/chat/FileCards"),
  resolve(repoRoot, "web/src/lib/documents"),
  resolve(repoRoot, "web/src/ui/Media"),
]);

// Runtime static import specifiers only: an `import type` declaration is erased and cannot pull code into the graph,
// and a dynamic import(...) has no `from` clause and is not matched. Multiline clauses are covered.
function staticImportSpecifiers(source: string): string[] {
  const specifiers: string[] = [];
  const pattern = /(?:^|[\n;])[ \t]*import[ \t]+(?!type\b)(?:[^;"']*?\bfrom[ \t]+)?["']([^"']+)["']/gm;
  for (const match of source.matchAll(pattern)) specifiers.push(match[1]);
  return specifiers;
}

function resolvesToDeferred(sourceFile: string, specifier: string): boolean {
  if (!specifier.startsWith(".")) return false;
  const sourcePath = fileURLToPath(new URL(sourceFile, import.meta.url));
  const resolved = resolve(dirname(sourcePath), specifier).replace(/\.(?:tsx?|jsx?|mjs|cjs)$/, "");
  return deferredModules.has(resolved);
}

function deferredStaticImports(file: string, source: string): string[] {
  return staticImportSpecifiers(source).filter((specifier) => resolvesToDeferred(file, specifier));
}

describe("FileCards stays off the first screen", () => {
  it("keeps static imports of FileCards, documents, and Media off first-screen chat views and their namespaces out of startup", () => {
    // Messages moved one directory deeper (views/shell/chat), so its lazy FileCards helper is one level up.
    for (const [file, lazyPattern] of [
      ["./SegmentView.tsx", "\\./LazyFileCards"],
      ["../shell/chat/Messages.tsx", "\\.\\./\\.\\./chat/LazyFileCards"],
      ["./SourceMessage.tsx", "\\./LazyFileCards"],
    ] as const) {
      const source = read(file);
      expect(deferredStaticImports(file, source), `${file} must not statically import a deferred module`).toEqual([]);
      expect(source, file).toMatch(new RegExp(`from\\s+["']${lazyPattern}["']`));
    }

    const lazy = read("./LazyFileCards.tsx");
    expect(deferredStaticImports("./LazyFileCards.tsx", lazy),
      "LazyFileCards must only import FileCards dynamically").toEqual([]);
    expect(lazy).toContain('lazyPage(() => import("./FileCards").then((m) => m.FileCards))');
    expect(lazy).toContain('lazyPage(() => import("./FileCards").then((m) => m.ReplyFiles))');
    expect(lazy).not.toMatch(/lazyPage\([^)]*\.\/FileCards[^)]*idle\s*:\s*true/);

    expect(startup).not.toContain("lib-documents");
    expect(startup).not.toContain("ui-media");
    const inStartup = startupMatcher(startup);
    for (const key of ["lib-documents.word", "lib-documents.pdf", "lib-documents.other", "ui-media.video_unplayable", "ui-media.download"]) {
      expect(inStartup(key), key).toBe(false);
    }
  });

  it("resolves the deferred-module guard from each source file's own directory depth", () => {
    // Self-proof for the moved host: the deeper shell/chat path must catch the extra level of ../.. that the old
    // literal regex missed, while ordinary lazy/type imports stay allowed.
    const deepFile = "../shell/chat/Messages.tsx";
    const deepOffenders = deferredStaticImports(deepFile, [
      'import { FileCards } from "../../chat/FileCards";',
      'import { documents } from "../../../lib/documents";',
      'import { Media } from "../../../ui/Media";',
      'import type { FileCardsProps } from "../../chat/FileCards";',
      'import { LazyFileCards } from "../../chat/LazyFileCards";',
      'const x = import("../../../lib/documents");',
    ].join("\n"));
    expect(deepOffenders).toEqual([
      "../../chat/FileCards",
      "../../../lib/documents",
      "../../../ui/Media",
    ]);

    // The shallow chat views keep using one-level relative specifiers.
    expect(deferredStaticImports("./SegmentView.tsx", 'import { FileCards } from "./FileCards";')).toEqual(["./FileCards"]);
    expect(deferredStaticImports("./SourceMessage.tsx", 'import { documents } from "../../lib/documents";'))
      .toEqual(["../../lib/documents"]);
    expect(deferredStaticImports("./LazyFileCards.tsx", 'import { Media } from "../../ui/Media";'))
      .toEqual(["../../ui/Media"]);
    // A specifier with an explicit extension resolves to the same canonical module.
    expect(deferredStaticImports("./SegmentView.tsx", 'import { FileCards } from "./FileCards.tsx";'))
      .toEqual(["./FileCards.tsx"]);
  });
});

describe("LazyFileCards and LazyReplyFiles runtime loading", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    vi.stubGlobal("localStorage", { getItem: () => "tok" });
    vi.stubGlobal("ResizeObserver", class { observe() {} disconnect() {} });
    host = document.createElement("div");
    document.body.append(host);
    root = createRoot(host);
  });

  afterEach(async () => {
    await act(async () => root.unmount());
    host.remove();
    vi.unstubAllGlobals();
  });

  it("renders nothing when there are no attached files or reply paths", async () => {
    await act(async () => {
      root.render(
        <>
          <LazyFileCards files={[]} mid="m1" />
          <LazyReplyFiles text="Plain reply with no file paths." mid="m1" cwd="/w" />
        </>,
      );
    });
    expect(host.innerHTML).toBe("");
  });

  it("loads FileCards and ReplyFiles on demand and renders them", async () => {
    await act(async () => {
      root.render(
        <>
          <LazyFileCards files={[{ kind: "file", path: "/u/spec.pdf", name: "spec.pdf", size: 128 }]} mid="m1" />
          <LazyReplyFiles text="Saved `/w/report.docx`." mid="m1" cwd="/w" />
        </>,
      );
    });
    await act(async () => {
      await loadPages();
    });
    expect(host.textContent).toContain("spec.pdf");
    expect(host.querySelector('[data-testid="document-card"]')?.textContent).toContain("report.docx");
  });
});
