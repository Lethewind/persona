// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("../../../lib/use-fs-live", () => ({ useFsLive: () => {} }));
import { setToken } from "../../../lib/api";
import { t } from "../../../i18n";
import { keepOpen, keptOpen } from "../../../lib/panel-memory";
import type { FileActivity } from "../../../lib/file-activity";
import { FilesTree } from "./FilesTree";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};

beforeEach(() => {
  localStorage.clear();
  setToken("synthetic-A");
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const u = new URL(String(input), "http://local.invalid");
    const p = u.searchParams.get("path");
    if (p === "/work/demo") {
      return Response.json({
        path: "/work/demo",
        entries: [
          { name: "src", dir: true, size: 0 },
          { name: "README.md", dir: false, size: 12 },
        ],
        truncated: false,
      });
    }
    if (p === "/work/demo/src") {
      return Response.json({
        path: "/work/demo/src",
        entries: [{ name: "main.ts", dir: false, size: 24 }],
        truncated: false,
      });
    }
    return Response.json({ path: p ?? "", entries: [], truncated: false });
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  setToken("");
  vi.unstubAllGlobals();
});

describe("FilesTree", () => {
  it("uses unified inset rounded rows, 12px depth indent, neutral folder icons, and bg-hover-2 selection", async () => {
    await act(async () => {
      root.render(
        <FilesTree
          mid="m1"
          sid="s1"
          cwd="/work/demo"
          root="/work/demo"
          reveal={["/work/demo/src"]}
          showHidden={false}
          git={null}
          reloads={0}
          onOpenFile={() => {}}
          onShowHidden={() => {}}
          rowOps={{
            selecting: true,
            isSelected: (p) => p === "/work/demo/src/main.ts",
            toggle: () => {},
            menu: () => {},
          }}
        />,
      );
    });
    await flush();

    const tree = host.querySelector<HTMLElement>('[role="tree"]')!;
    expect(tree.className.split(" ")).toEqual(expect.arrayContaining(["px-1.5", "py-1"]));

    const items = [...host.querySelectorAll<HTMLElement>('[role="treeitem"]')];
    expect(items).toHaveLength(3);

    const [folderRow, nestedFileRow, rootFileRow] = items;
    expect(folderRow.className.split(" ")).toEqual(expect.arrayContaining(["h-7", "rounded-md", "hover:bg-hover"]));
    expect(folderRow.className.split(" ")).not.toContain("bg-hover-2");
    const folderButton = folderRow.querySelector<HTMLButtonElement>("button")!;
    expect(folderButton.style.paddingLeft).toBe("8px");
    expect(folderButton.querySelectorAll("svg").length).toBe(2);
    for (const svg of folderButton.querySelectorAll("svg")) {
      expect(svg.getAttribute("class")).toContain("text-ink-3");
      expect(svg.getAttribute("class")).not.toContain("text-accent");
    }

    expect(nestedFileRow.className.split(" ")).toEqual(expect.arrayContaining(["h-7", "rounded-md", "bg-hover-2", "font-medium", "text-ink"]));
    expect(nestedFileRow.querySelector<HTMLButtonElement>("button")!.style.paddingLeft).toBe("20px");
    expect(nestedFileRow.querySelector<HTMLButtonElement>("button")!.className.split(" ")).toContain("text-tree-row");

    expect(rootFileRow.className.split(" ")).toEqual(expect.arrayContaining(["h-7", "rounded-md", "hover:bg-hover"]));
    expect(rootFileRow.querySelector<HTMLButtonElement>("button")!.style.paddingLeft).toBe("8px");
  });

  it("resets scope without overwriting target session keptOpen, aborts old requests, and fetches the new machine", async () => {
    keepOpen("m2", "s2", ["/work/demo/docs"]);
    const aborted: string[] = [];
    let m1PendingResolve!: (r: Response) => void;
    const m1Pending = new Promise<Response>((res) => { m1PendingResolve = res; });

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), "http://local.invalid");
      const p = u.searchParams.get("path") ?? "";
      init?.signal?.addEventListener("abort", () => aborted.push(`${u.pathname}:${p}`));
      if (u.pathname.startsWith("/api/v1/machines/m1/fs")) {
        if (p === "/work/demo") {
          return Response.json({ path: "/work/demo", entries: [{ name: "src", dir: true, size: 0 }, { name: "m1.txt", dir: false, size: 5 }], truncated: false });
        }
        if (p === "/work/demo/src") return m1Pending;
      }
      if (u.pathname.startsWith("/api/v1/machines/m2/fs")) {
        if (p === "/work/demo") {
          return Response.json({ path: "/work/demo", entries: [{ name: "docs", dir: true, size: 0 }, { name: "m2.txt", dir: false, size: 6 }], truncated: false });
        }
        if (p === "/work/demo/docs") {
          return Response.json({ path: "/work/demo/docs", entries: [{ name: "guide.md", dir: false, size: 12 }], truncated: false });
        }
      }
      return Response.json({ path: p, entries: [], truncated: false });
    }));

    const common = { cwd: "/work/demo", root: "/work/demo", showHidden: false, git: null, reloads: 0, onOpenFile: () => {}, onShowHidden: () => {} };
    await act(async () => root.render(<FilesTree {...common} mid="m1" sid="s1" reveal={["/work/demo/src"]} />));
    await flush();
    expect(host.textContent).toContain("m1.txt");

    // Switch to m2/s2 with the same root="/work/demo" while m1's /src request is still pending.
    await act(async () => root.render(<FilesTree {...common} mid="m2" sid="s2" reveal={[]} />));
    await flush();

    expect(aborted).toContain("/api/v1/machines/m1/fs:/work/demo/src");
    expect(keptOpen("m2", "s2")).toEqual(["/work/demo/docs"]);
    expect(host.textContent).toContain("m2.txt");
    expect(host.textContent).toContain("guide.md");
    expect(host.textContent).not.toContain("m1.txt");

    // Resolving the aborted m1 promise later must not overwrite m2's tree.
    m1PendingResolve(Response.json({ path: "/work/demo/src", entries: [{ name: "stale.ts", dir: false, size: 1 }], truncated: false }));
    await flush();
    expect(host.textContent).not.toContain("stale.ts");
  });

  it("clears failed root and subfolder errors while Retry is in flight", async () => {
    let rootCalls = 0;
    let subCalls = 0;
    let resolveRootRetry!: (r: Response) => void;
    let resolveSubRetry!: (r: Response) => void;
    const rootRetry = new Promise<Response>((res) => { resolveRootRetry = res; });
    const subRetry = new Promise<Response>((res) => { resolveSubRetry = res; });

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://local.invalid");
      const p = u.searchParams.get("path") ?? "";
      if (p === "/work/retry") {
        rootCalls++;
        if (rootCalls === 1) return Response.json({ error: "root down" }, { status: 500 });
        return rootRetry;
      }
      if (p === "/work/retry/sub") {
        subCalls++;
        if (subCalls === 1) return Response.json({ error: "sub down" }, { status: 500 });
        return subRetry;
      }
      return Response.json({ path: p, entries: [], truncated: false });
    }));

    await act(async () => {
      root.render(
        <FilesTree mid="m1" sid="s1" cwd="/work/retry" root="/work/retry" reveal={["/work/retry/sub"]} showHidden={false} git={null} reloads={0} onOpenFile={() => {}} onShowHidden={() => {}} />,
      );
    });
    await flush();
    expect(host.textContent).toContain(t("files-tree.openFailed"));

    // Click root Retry: must immediately transition to loading.
    const rootRetryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("files-tree.retry"))!;
    expect(rootRetryBtn).toBeTruthy();
    await act(async () => rootRetryBtn.click());
    await flush();
    expect(host.textContent).not.toContain(t("files-tree.openFailed"));
    expect(host.textContent).toContain(t("files-tree.loading"));

    resolveRootRetry(Response.json({ path: "/work/retry", entries: [{ name: "sub", dir: true, size: 0 }], truncated: false }));
    await flush();
    expect(host.textContent).toContain("sub down");

    // Click subfolder Retry: must clear inline error to inline loading while pending.
    const subRetryBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("files-tree.retry"))!;
    expect(subRetryBtn).toBeTruthy();
    await act(async () => subRetryBtn.click());
    await flush();
    expect(host.textContent).not.toContain("sub down");
    expect(host.textContent).toContain(t("files-tree.loading"));

    resolveSubRetry(Response.json({ path: "/work/retry/sub", entries: [{ name: "ok.ts", dir: false, size: 8 }], truncated: false }));
    await flush();
    expect(host.textContent).toContain("ok.ts");
  });

  it("shows activity tints and filters to touched files with their ancestor folders", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://local.invalid");
      const p = u.searchParams.get("path") ?? "";
      if (p === "/work/demo") {
        return Response.json({ path: "/work/demo", entries: [{ name: "src", dir: true, size: 0 }, { name: "notes.md", dir: false, size: 3 }], truncated: false });
      }
      if (p === "/work/demo/src") {
        return Response.json({ path: "/work/demo/src", entries: [{ name: "main.ts", dir: false, size: 24 }, { name: "other.ts", dir: false, size: 9 }], truncated: false });
      }
      return Response.json({ path: p, entries: [], truncated: false });
    }));
    const activityByPath = new Map<string, FileActivity>([
      ["/work/demo/notes.md", { path: "/work/demo/notes.md", shown: "notes.md", kinds: ["read"], read: 1, write: 0, commit: 0, lastSeq: 3, lastKind: "read" as const }],
      ["/work/demo/src/main.ts", { path: "/work/demo/src/main.ts", shown: "src/main.ts", kinds: ["write"], read: 0, write: 1, commit: 0, lastSeq: 7, lastKind: "write" as const }],
    ]);

    await act(async () => {
      root.render(
        <FilesTree mid="m1" sid="s1" cwd="/work/demo" root="/work/demo" reveal={[]} showHidden={false} activityByPath={activityByPath} git={null} reloads={0} onOpenFile={() => {}} onShowHidden={() => {}} />,
      );
    });
    await flush();
    const notes = host.querySelector<HTMLButtonElement>('[data-activity="read"]');
    expect(notes).not.toBeNull();
    expect(notes?.textContent).toContain("notes.md");

    // Turn the touched-only filter on: unrelated root file and non-touched nested file disappear.
    await act(async () => {
      root.render(
        <FilesTree mid="m1" sid="s1" cwd="/work/demo" root="/work/demo" reveal={[]} showHidden={false} touchedOnly activityByPath={activityByPath} git={null} reloads={0} onOpenFile={() => {}} onShowHidden={() => {}} />,
      );
    });
    await flush();
    expect(host.textContent).toContain("notes.md");
    expect(host.textContent).toContain("main.ts");
    expect(host.textContent).not.toContain("other.ts");
    // The ancestor folder is forced open so the touched nested file is visible.
    expect(host.querySelector('[data-activity="write"]')?.textContent).toContain("main.ts");
  });
});
