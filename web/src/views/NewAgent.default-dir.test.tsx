// @vitest-environment jsdom
// Regression tests for Web New Agent default directory fallback and Start disabled reasons (#21299):
// - A computer with no remembered localStorage directory defaults to its most recently used project
//   directory (node recent dirs or session history, primary folders ahead of worktrees) or falls back
//   to the node-reported home directory so Start is ready without opening Advanced options.
// - Any condition that disables Start displays a concise reason beside Start, and blockers owned by
//   fields inside Advanced options automatically expand Advanced options and highlight/focus the field.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Machine, Session } from "../lib/types";
import { t } from "../i18n";

const state = vi.hoisted(() => ({
  loaded: true,
  features: [] as string[],
  machines: [] as Machine[],
  sessions: {} as Record<string, Session[]>,
  sessionSummaries: [] as Session[],
}));

vi.mock("../lib/current-assistant", async () => {
  const store = (await import("../lib/store")) as unknown as { useStore: <T>(select: (s: { machines: unknown[] }) => T) => T };
  return { useScopedMachines: () => store.useStore((s) => s.machines) };
});
// since #29558 NewAgent's Add computer entry loads ui-placements-client, which subscribes to these when it loads; no test sends one
vi.mock("../lib/store", () => ({
  getState: () => state,
  useStore: (selector: (value: typeof state) => unknown) => selector(state),
  hubHas: () => false,
  onUIPlacementMessage: () => () => {},
  onHubEvent: () => () => {},
  onAppSocket: () => () => {},
}));
vi.mock("react-dom", async (original) => ({
  ...(await original<typeof import("react-dom")>()),
  createPortal: (children: React.ReactNode) => children,
}));

const launched = vi.hoisted(() => [] as Record<string, unknown>[]);
vi.mock("../lib/new-agent", async (original) => ({
  ...(await original<typeof import("../lib/new-agent")>()),
  launchAgent: (input: Record<string, unknown>) => {
    launched.push(input);
    return "local-default-dir";
  },
}));

import { NewAgent } from "./NewAgent";
import { resetModelListsForTests } from "../lib/session-models";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (value: unknown, status = 200) =>
  new Response(JSON.stringify(value), { status, headers: { "Content-Type": "application/json" } });

type Deferred = { url: string; resolve: (res: Response) => void };

let host: HTMLDivElement;
let root: Root;
let opening = 0;
let statHandler: (path: string) => Response | Promise<Response>;
let dirsHandler: (mid: string, path: string) => Response | Promise<Response>;
let launchersHandler: (mid: string) => Response | Promise<Response>;

const flush = async () => {
  for (let i = 0; i < 10; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

const startButton = () =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("newagent.start"))!;
const startReason = () => host.querySelector<HTMLElement>('[data-testid="new-agent-start-reason"]');
// Advanced options are a fold (DisclosureHeader): aria-expanded says whether it is open; its fields mount when it opens
const advancedHeader = () => host.querySelector<HTMLButtonElement>('[data-testid="new-agent-advanced"] > button[aria-expanded]')!;
const advancedOpen = () => advancedHeader().getAttribute("aria-expanded") === "true";
const toggleAdvanced = () => act(async () => advancedHeader().click());
const folderInput = () =>
  [...host.querySelectorAll<HTMLInputElement>("input")].find(
    (i) => i.placeholder === t("newagent.folder_placeholder") || i.placeholder === t("newagent.folder_placeholder_windows"),
  )!;
/** The folder filled in: a folded Advanced is opened to read its field, and folded again. */
async function folderValue() {
  if (advancedOpen()) return folderInput().value;
  await toggleAdvanced();
  const value = folderInput().value;
  await toggleAdvanced();
  return value;
}
const clearFolderButton = () => host.querySelector<HTMLButtonElement>(`[aria-label="${t("newagent.clear_folder")}"]`);
const machineChip = (name: string) =>
  [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === name)!;

async function openDialog(preset?: { machineId?: string; cwd?: string }) {
  await act(async () => {
    root.render(<NewAgent key={++opening} open preset={preset} onClose={() => {}} />);
  });
  await flush();
}

beforeEach(() => {
  resetModelListsForTests();
  localStorage.clear();
  launched.length = 0;
  state.machines = [{ id: "fresh", name: "Fresh PC", online: true, home: "/home/me" }];
  state.sessions = {};
  state.sessionSummaries = [];
  statHandler = () => json({});
  dirsHandler = () => json({ path: "/home/me", parent: "/home", entries: [], recent: [] });
  launchersHandler = () => json({ launchers: [{ name: "claude", agent: "claude" }] });
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
    const url = new URL(String(input), "http://hub.invalid");
    if (url.pathname.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
    const launchersMatch = /\/machines\/([^/]+)\/launchers$/.exec(url.pathname);
    if (launchersMatch) return launchersHandler(decodeURIComponent(launchersMatch[1]!));
    if (url.pathname.endsWith("/stat")) return statHandler(url.searchParams.get("path") ?? "");
    const dirsMatch = /\/machines\/([^/]+)\/dirs$/.exec(url.pathname);
    if (dirsMatch) return dirsHandler(decodeURIComponent(dirsMatch[1]!), url.searchParams.get("path") ?? "");
    return json({});
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("NewAgent default directory fallback on a new computer (#21299)", () => {
  it("rejects a deleted remembered folder before launching and keeps a verified recent folder", async () => {
    localStorage.setItem("new.cwd.fresh", "/old/project");
    const pending: Deferred[] = [];
    statHandler = (path) => new Promise<Response>((resolve) => pending.push({ url: path, resolve }));
    dirsHandler = () => json({ path: "/home/me", entries: [], recent: [{ path: "/work/app", name: "app" }] });
    await openDialog();
    expect(startButton().disabled).toBe(true);
    expect(pending[0]?.url).toBe("/old/project");
    await act(async () => pending[0]!.resolve(json({ stats: [{ path: "/old/project", kind: "missing", missing_confirmed: true }] })));
    await flush();
    expect(await folderValue()).toBe("/work/app");
    expect(localStorage.getItem("new.cwd.fresh")).toBeNull();
    await act(async () => startButton().click());
    expect(launched.map((l) => l.cwd)).toEqual(["/work/app"]);
  });

  it("does not fall back to a session folder that became a file", async () => {
    state.sessions = { fresh: [{ machine_id: "fresh", cwd: "/old" } as Session] };
    statHandler = (path) => json({ stats: [{ path, kind: "file" }] });
    await openDialog();
    expect(await folderValue()).toBe("/home/me");
  });

  it("preserves a manual edit made while the remembered folder is being checked", async () => {
    localStorage.setItem("new.cwd.fresh", "/old");
    const pending: Deferred[] = [];
    statHandler = (path) => new Promise<Response>((resolve) => pending.push({ url: path, resolve }));
    await openDialog();
    expect(startButton().disabled).toBe(true);
    if (!advancedOpen()) await toggleAdvanced();
    await act(async () => {
      const input = folderInput();
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "/work/new");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => pending[0]!.resolve(json({ stats: [{ path: "/old", kind: "missing", missing_confirmed: true }] })));
    await flush();
    expect(await folderValue()).toBe("/work/new");
    await act(async () => startButton().click());
    expect(launched.map((l) => l.cwd)).toEqual(["/work/new"]);
  });

  it("does not evict a remembered path on a stat timeout", async () => {
    localStorage.setItem("new.cwd.fresh", "/remembered");
    statHandler = (path) => json({ stats: [{ path, kind: "missing" }] });
    await openDialog();
    expect(await folderValue()).toBe("/remembered");
    expect(localStorage.getItem("new.cwd.fresh")).toBe("/remembered");
  });

  it("defaults to the computer's most recent primary project directory when localStorage has no folder", async () => {
    dirsHandler = () => json({
      path: "/home/me",
      parent: "/home",
      entries: [],
      recent: [
        { path: "/srv/app_worktrees/feat-1", name: "feat-1" },
        { path: "/home/me/code/persona", name: "persona" },
      ],
    });

    await openDialog();

    expect(await folderValue()).toBe("/home/me/code/persona");
    expect(advancedOpen()).toBe(false);
    expect(advancedHeader().textContent).toContain("~/code/persona");
    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();

    await act(async () => startButton().click());
    expect(launched).toHaveLength(1);
    expect(launched[0]!.cwd).toBe("/home/me/code/persona");
  });

  it("uses recent non-assistant session history when dirs.recent is empty", async () => {
    state.sessions = {
      fresh: [
        { machine_id: "fresh", session_id: "a1", title: "Assistant", cwd: "/home/me/.persona/assistant", status: "idle", assistant: true, updated_at: "2026-12-02T12:00:00Z" } as Session,
        { machine_id: "fresh", session_id: "s1", title: "Old", cwd: "/home/me/code/old", status: "idle", updated_at: "2026-12-01T08:00:00Z" } as Session,
        { machine_id: "fresh", session_id: "s2", title: "Latest", cwd: "/home/me/code/latest", status: "idle", updated_at: "2026-12-02T10:00:00Z" } as Session,
      ],
    };

    await openDialog();

    expect(await folderValue()).toBe("/home/me/code/latest");
    expect(advancedOpen()).toBe(false);
    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();
  });

  it("falls back to node-reported Machine.home on a brand-new computer with no recent folders or sessions", async () => {
    await openDialog();

    expect(await folderValue()).toBe("/home/me");
    expect(advancedOpen()).toBe(false);
    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();

    await act(async () => startButton().click());
    expect(launched).toHaveLength(1);
    expect(launched[0]!.cwd).toBe("/home/me");
  });

  it("falls back to /dirs home path when Machine.home is absent and keeps Advanced collapsed while loading", async () => {
    state.machines = [{ id: "fresh", name: "Fresh PC", online: true }];
    const pendingDirs: Deferred[] = [];
    dirsHandler = () => new Promise<Response>((resolve) => pendingDirs.push({ url: "dirs", resolve }));

    await openDialog();

    // Still waiting for /dirs: Start shows loading reason without flashing Advanced open.
    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(false);

    await act(async () => {
      pendingDirs[0]!.resolve(json({ path: "/Users/alice", parent: "/Users", entries: [], recent: [] }));
    });
    await flush();

    expect(await folderValue()).toBe("/Users/alice");
    expect(advancedOpen()).toBe(false);
    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();
  });

  it("fills a default folder when switching from a remembered computer to a new computer", async () => {
    state.machines = [
      { id: "old", name: "Old PC", online: true, home: "/home/old" },
      { id: "fresh", name: "Fresh PC", online: true, home: "/home/fresh" },
    ];
    localStorage.setItem("new.machine", "old");
    localStorage.setItem("new.cwd.old", "/work/old-project");
    dirsHandler = (mid) =>
      mid === "fresh"
        ? json({ path: "/home/fresh", parent: "/home", entries: [], recent: [{ path: "/home/fresh/app", name: "app" }] })
        : json({ path: "/work/old-project", parent: "/work", entries: [], recent: [] });

    await openDialog();
    expect(await folderValue()).toBe("/work/old-project");

    await act(async () => machineChip("Fresh PC").click());
    await flush();

    expect(await folderValue()).toBe("/home/fresh/app");
    expect(advancedOpen()).toBe(false);
    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();
  });
});

describe("NewAgent disabled Start reasons and Advanced auto-expand (#21299)", () => {
  it("shows a reason beside Start for offline machine and required first message without opening Advanced", async () => {
    state.machines = [
      { id: "offline", name: "Offline PC", online: false, home: "/home/off" },
    ];
    await openDialog({ machineId: "offline", cwd: "/home/off" });

    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(false);

    // Codex requiring a first message
    state.machines = [{ id: "fresh", name: "Fresh PC", online: true, home: "/home/me" }];
    launchersHandler = () => json({ launchers: [{ name: "codex", agent: "codex", agent_type: "codex", prompt_optional: false }] });
    await openDialog();

    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(false);

    const textarea = host.querySelector<HTMLTextAreaElement>("textarea")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "Check tests");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();

    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();
  });

  it("shows a loading reason beside Start while launchers are loading", async () => {
    const pendingLaunchers: Deferred[] = [];
    launchersHandler = () => new Promise<Response>((resolve) => pendingLaunchers.push({ url: "launchers", resolve }));

    await openDialog();

    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(false);

    await act(async () => {
      pendingLaunchers[0]!.resolve(json({ launchers: [{ name: "claude", agent: "claude" }] }));
    });
    await flush();

    expect(startButton().disabled).toBe(false);
    expect(startReason()).toBeNull();
  });

  it("auto-expands Advanced options and highlights/focuses Folder when no default folder can be resolved", async () => {
    state.machines = [{ id: "fresh", name: "Fresh PC", online: true }];
    dirsHandler = () => json({ error: "unavailable" }, 502);

    await openDialog();

    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(true);
    expect(folderInput().getAttribute("data-start-blocker-field")).toBe("folder");
    expect(folderInput().getAttribute("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(folderInput());
  });

  it("keeps folder empty when manually cleared, explains why Start is disabled, and highlights Folder", async () => {
    await openDialog();
    expect(await folderValue()).toBe("/home/me");
    expect(startButton().disabled).toBe(false);

    if (!advancedOpen()) await toggleAdvanced();
    await act(async () => clearFolderButton()!.click());
    await flush();

    expect(await folderValue()).toBe("");
    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent?.trim()).toBeTruthy();
    expect(advancedOpen()).toBe(true);
    expect(folderInput().getAttribute("data-start-blocker-field")).toBe("folder");
  });

  it("auto-expands Advanced options and highlights Folder when a remembered folder is invalid", async () => {
    localStorage.setItem("new.cwd.fresh", "relative-name");

    await openDialog();

    expect(startButton().disabled).toBe(true);
    expect(startReason()?.textContent).toContain(t("newagent.folder_absolute_required"));
    expect(advancedOpen()).toBe(true);
    expect(folderInput().getAttribute("data-start-blocker-field")).toBe("folder");
    expect(folderInput().getAttribute("aria-invalid")).toBe("true");
  });
});
