import { describe, expect, it } from "vitest";
import type { Session } from "./types";
import {
  firstStartBlocker,
  isResolvingTildeFolder,
  recentDirFolder,
  recentSessionFolder,
  validAbsoluteFolder,
  type StartBlockerInput,
} from "./new-agent-start";

const ready = (overrides: Partial<StartBlockerInput> = {}): StartBlockerInput => ({
  hasPickedMachine: true,
  targetOnline: true,
  loadingModels: false,
  presetUnavailable: false,
  presetNeedsModels: false,
  presetCatalogFailed: false,
  execBlocked: false,
  startOrchProblem: false,
  workspaceCurrent: true,
  desktopScratch: false,
  cwd: "/home/me/app",
  directoryBlocked: false,
  waitingForDefaultFolder: false,
  resolvingFolder: false,
  documentBlocked: false,
  documentContextCurrent: true,
  needsFirst: false,
  hasPrompt: false,
  hasProjectDocument: false,
  ...overrides,
});

describe("validAbsoluteFolder", () => {
  it("accepts POSIX, Windows drive, and UNC absolute paths and rejects relative or blank paths", () => {
    expect(validAbsoluteFolder(" /home/me/code ")).toBe("/home/me/code");
    expect(validAbsoluteFolder("C:\\Users\\me")).toBe("C:\\Users\\me");
    expect(validAbsoluteFolder("\\\\server\\share\\repo")).toBe("\\\\server\\share\\repo");
    expect(validAbsoluteFolder("")).toBe("");
    expect(validAbsoluteFolder("   ")).toBe("");
    expect(validAbsoluteFolder("sample-project")).toBe("");
    expect(validAbsoluteFolder("~/code")).toBe("");
  });
});

describe("recentDirFolder", () => {
  it("prefers primary project folders over worktrees and ignores relative or Codex scratch folders", () => {
    expect(recentDirFolder([
      { path: "relative-dir", name: "rel" },
      { path: "/Users/me/Documents/Codex/2026-11-12/temp", name: "temp" },
      { path: "/srv/app_worktrees/feat-1", name: "feat-1" },
      { path: "/srv/work/project", name: "project" },
    ])).toBe("/srv/work/project");
  });

  it("falls back to a worktree folder when only worktrees exist", () => {
    expect(recentDirFolder([{ path: "/srv/app_worktrees/feat-1", name: "feat-1" }])).toBe("/srv/app_worktrees/feat-1");
  });
});

describe("recentSessionFolder", () => {
  const session = (overrides: Partial<Session>): Session => ({
    machine_id: "pc",
    session_id: "s",
    title: "Session",
    cwd: "/home/me/app",
    status: "idle",
    ...overrides,
  });

  it("picks the newest non-assistant, non-deleted, primary project directory for the target machine", () => {
    const picked = recentSessionFolder([
      session({ machine_id: "other", session_id: "o", cwd: "/other/repo", updated_at: "2026-12-02T12:00:00Z" }),
      session({ session_id: "a", cwd: "/home/me/.persona/assistant", assistant: true, updated_at: "2026-12-02T12:00:00Z" }),
      session({ session_id: "archived", cwd: "/home/me/closed", archived: true, updated_at: "2026-12-02T12:00:00Z" }),
      session({ session_id: "d", cwd: "/home/me/deleted", deleted: true, updated_at: "2026-12-02T12:00:00Z" }),
      session({ session_id: "w", cwd: "/home/me/app_worktrees/wt1", updated_at: "2026-12-02T11:00:00Z" }),
      session({ session_id: "old", cwd: "/home/me/old-app", updated_at: "2026-12-01T08:00:00Z" }),
      session({ session_id: "new", cwd: "/home/me/new-app", updated_at: "2026-12-02T09:00:00Z" }),
    ], "pc");
    expect(picked).toBe("/home/me/new-app");
  });
});

describe("isResolvingTildeFolder", () => {
  it("detects tilde input that is still debouncing or loading", () => {
    expect(isResolvingTildeFolder("~/code", "", false)).toBe(true);
    expect(isResolvingTildeFolder("~/code", "~/code", true)).toBe(true);
    expect(isResolvingTildeFolder("~/code", "~/code", false)).toBe(false);
    expect(isResolvingTildeFolder("sample-project", "", true)).toBe(false);
  });
});

describe("firstStartBlocker", () => {
  it("returns null when every start requirement is satisfied", () => {
    expect(firstStartBlocker(ready())).toBeNull();
    expect(firstStartBlocker(ready({ cwd: "", directoryBlocked: false, desktopScratch: true }))).toBeNull();
    expect(firstStartBlocker(ready({ needsFirst: true, hasPrompt: true }))).toBeNull();
    expect(firstStartBlocker(ready({ needsFirst: true, hasProjectDocument: true }))).toBeNull();
  });

  it("maps every disabling condition to a concrete reason and marks Advanced fields", () => {
    expect(firstStartBlocker(ready({ targetOnline: false, hasPickedMachine: false }))?.code).toBe("machine_missing");
    expect(firstStartBlocker(ready({ targetOnline: false, hasPickedMachine: true }))?.code).toBe("machine_offline");
    expect(firstStartBlocker(ready({ loadingModels: true }))).toMatchObject({ code: "loading_models", transient: true });
    expect(firstStartBlocker(ready({ presetUnavailable: true }))?.code).toBe("preset_unavailable");
    expect(firstStartBlocker(ready({ presetNeedsModels: true }))).toMatchObject({ code: "preset_needs_models", transient: true });
    expect(firstStartBlocker(ready({ presetCatalogFailed: true }))?.code).toBe("preset_catalog_failed");
    expect(firstStartBlocker(ready({ execBlocked: true }))?.code).toBe("execution_blocked");
    expect(firstStartBlocker(ready({ startOrchProblem: true }))?.code).toBe("orchestrator_invalid");
    expect(firstStartBlocker(ready({ workspaceCurrent: false }))).toMatchObject({ code: "workspace_changed", advancedField: "workspace" });
    expect(firstStartBlocker(ready({ cwd: "", directoryBlocked: true, waitingForDefaultFolder: true }))).toMatchObject({ code: "loading_folders", transient: true });
    expect(firstStartBlocker(ready({ cwd: "", directoryBlocked: true, waitingForDefaultFolder: false }))).toMatchObject({ code: "folder_missing", advancedField: "folder" });
    expect(firstStartBlocker(ready({ cwd: "~/code", directoryBlocked: true, resolvingFolder: true }))).toMatchObject({ code: "resolving_folder", advancedField: "folder", transient: true });
    expect(firstStartBlocker(ready({ cwd: "sample-project", directoryBlocked: true, resolvingFolder: false }))).toMatchObject({ code: "folder_invalid", advancedField: "folder" });
    expect(firstStartBlocker(ready({ documentBlocked: true, documentContextCurrent: false }))?.code).toBe("document_changed");
    expect(firstStartBlocker(ready({ documentBlocked: true, documentContextCurrent: true }))?.code).toBe("document_unsupported");
    expect(firstStartBlocker(ready({ needsFirst: true, hasPrompt: false, hasProjectDocument: false }))?.code).toBe("prompt_required");
  });

  it("prioritizes offline computer and loading models ahead of folder blockers", () => {
    expect(firstStartBlocker(ready({ targetOnline: false, cwd: "", directoryBlocked: true }))?.code).toBe("machine_offline");
    expect(firstStartBlocker(ready({ loadingModels: true, cwd: "", directoryBlocked: true }))?.code).toBe("loading_models");
  });
});

it("skips cache directories for automatic suggestions but permits an explicit path", () => {
  const cached = "/home/me/.cache/tool/run";
  expect(validAbsoluteFolder(cached)).toBe(cached);
  expect(recentDirFolder([{ path: cached, name: "run" }, { path: "/home/me/.cache-tools", name: "tools" }])).toBe("/home/me/.cache-tools");
  expect(recentSessionFolder([{ machine_id: "box", cwd: cached } as Session], "box")).toBe("");
});
