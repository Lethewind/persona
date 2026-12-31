// @vitest-environment jsdom
// Coverage for #38552:
// - Staged /agents/new page in web/src/pages/staged-new-agent/ with zero premature POST /sessions
// - Sidebar preset handoff (Space +, Group +, Worktree workspace, plain + reuse),
//   consecutive preset switching via presetRev while already on /agents/new
// - Quick Empty Start action (visible when first message optional, hidden when required)
// - Pre-session config strip popovers (computer, folder, more options, recent setups)
// - Bottom composer alignment with core/composer.actions while input & send stay host-protected
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { credentialOwner } from "../../lib/api";
import { defaultManager } from "../../lib/manager-choice";
import type { NewAgentPreset } from "../../lib/new-agent";
import { recentSetupsKey, type RecentSetup } from "../../lib/recent-setups";
import { href, parse } from "../../lib/router";
import { resetModelListsForTests } from "../../lib/session-models";
import type { Machine, Session } from "../../lib/types";
import type { PublicPlacements } from "../../lib/ui-placements-client";
import {
  uIPlacementID, uIPlacementManagerID, uIPlacementRegionID, uIPlacementRevision, uIPlacementScope,
  type UIPlacementBucket, type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";

const state = vi.hoisted(() => ({
  loaded: true,
  features: [] as string[],
  machines: [] as Machine[],
  sessions: {} as Record<string, Session[]>,
  sessionSummaries: [] as Session[],
  placements: undefined as PublicPlacements | undefined,
  compact: false,
}));

vi.mock("../../lib/current-assistant", async () => {
  const store = (await import("../../lib/store")) as unknown as { useStore: <T>(select: (s: { machines: unknown[] }) => T) => T };
  return { useScopedMachines: () => store.useStore((s) => s.machines) };
});

vi.mock("../../lib/store", () => ({
  getState: () => state,
  useStore: (selector: (value: typeof state) => unknown) => selector(state),
  hubHas: (features: string[], feature: string, unknown = false) => (features.length ? features.includes(feature) : unknown),
  onUIPlacementMessage: () => () => {},
  onHubEvent: () => () => {},
  onAppSocket: () => () => {},
}));

vi.mock("../../lib/ui-placements-client", async (original) => ({
  ...(await original<typeof import("../../lib/ui-placements-client")>()),
  usePublicUIPlacements: () => state.placements,
}));

const launched = vi.hoisted(() => [] as Record<string, unknown>[]);
vi.mock("../../lib/new-agent", async (original) => ({
  ...(await original<typeof import("../../lib/new-agent")>()),
  launchAgent: (input: Record<string, unknown>) => {
    launched.push(input);
    return "local-staged-1";
  },
}));

import { StagedNewAgentPage } from "./StagedNewAgentPage";
import { storeFirstMessageDraft } from "./useFirstMessageDraft";
import {
  AGENTS_LAUNCH_BAR_REGION,
  AGENTS_LAUNCH_COMPARE_RUNS,
  AGENTS_LAUNCH_EMPTY_START,
  AGENTS_LAUNCH_ENGINE_HOST,
  AGENTS_LAUNCH_MACHINE,
  AGENTS_LAUNCH_RECENT_SETUPS,
  AGENTS_LAUNCH_WORKSPACE,
  AGENTS_LAUNCH_WORKTREE,
  DEFAULT_LAUNCH_BAR_LAYOUT,
  projectAgentsLaunchBar,
} from "./launch-bar-layout";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

function makeSnapshot(buckets: UIPlacementBucket[]): PublicPlacements {
  return {
    layout: {
      owner: { kind: "hub_public", hub_scope: "test", manager_id: uIPlacementManagerID("mgr") },
      revision: uIPlacementRevision("rev-1"),
      baseline: buckets,
      overrides: [],
    },
    recommendation: { digest: "digest-1", baseline: buckets },
    effective: buckets,
  };
}

function makeBucket(region: string, entries: [string, UIPlacementVisibility][], scope = "web:regular"): UIPlacementBucket {
  return {
    region_id: uIPlacementRegionID(region),
    scope: uIPlacementScope(scope),
    entries: entries.map(([id, visibility]) => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] },
    })),
  };
}

let host: HTMLDivElement;
let root: Root;
/** What was created: asking which computer suits this start is a POST too, and creates nothing. */
let posts: string[];
const creates = (url: string, init?: RequestInit) => init?.method === "POST" && !url.includes("/assistant/placement/recommend");
let launchers: { name: string; agent: string; prompt_optional?: boolean }[];
const flush = () => act(async () => { for (let i = 0; i < 10; i++) await Promise.resolve(); });
const q = <T extends HTMLElement = HTMLElement>(sel: string) => document.body.querySelector<T>(sel);

beforeEach(() => {
  resetModelListsForTests();
  state.machines = [
    { id: "mac", name: "MacBook", online: true, home: "/Users/me", engine_hosts: ["herdr", "orca"], engine_default: "herdr" },
    { id: "server", name: "Build Server", online: true, home: "/srv/home", engine_hosts: ["herdr", "paseo"], engine_default: "herdr" },
  ];
  state.sessions = {};
  state.sessionSummaries = [];
  state.placements = undefined;
  state.compact = false;
  launched.length = 0;
  posts = [];
  launchers = [{ name: "claude", agent: "claude" }];
  localStorage.clear();
  localStorage.setItem("new.machine", "mac");
  localStorage.setItem("new.cwd.mac", "/Users/me/code/remembered");
  localStorage.setItem("new.mode.mac", "plan");
  vi.stubGlobal("matchMedia", (query: string) => ({
    get matches() { return state.compact && query.includes("max-width"); },
    media: query,
    addEventListener() {},
    removeEventListener() {},
  }));
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input);
    if (creates(url, init)) posts.push(url);
    if (url.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
    if (url.includes("/launchers/") && url.includes("/models")) return json({ agent: launchers[0]?.agent ?? "claude", models: [] });
    if (url.includes("/launchers")) return json({ launchers });
    if (url.endsWith("/worktree/status")) return json({ path: "/Users/me/code/remembered", dirty: 0, unmerged: 0 });
    if (url.includes("/dirs?")) {
      const parsed = new URL(url, "http://hub.invalid");
      const p = parsed.searchParams.get("path") || "/Users/me";
      return json({ path: p, parent: "/", entries: [] });
    }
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

describe("Staged /agents/new page, quick empty start, and sidebar preset handoff (#38552)", () => {
  it("parses and formats /agents/new as a dedicated frontend staged route", () => {
    expect(parse("/agents/new")).toEqual({ name: "agent-new" });
    expect(href({ name: "agent-new" })).toBe("/agents/new");
  });

  it("creates zero sessions on open/leave and supports Quick Empty Start when first message is optional", async () => {
    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();

    expect(q('[data-testid="new-agent-page"]')).not.toBeNull();
    expect(posts).toHaveLength(0);

    const strip = q('[data-testid="new-agent-config-strip"]')!;
    const pinnedIds = [...strip.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
    expect(pinnedIds).toEqual([
      AGENTS_LAUNCH_MACHINE,
      AGENTS_LAUNCH_WORKSPACE,
      AGENTS_LAUNCH_EMPTY_START,
    ]);

    // Leaving without starting posts nothing.
    act(() => root.render(<StagedNewAgentPage open={false} onClose={() => {}} />));
    await flush();
    expect(posts).toHaveLength(0);
    expect(launched).toHaveLength(0);

    // Reopening and clicking Quick Empty Start launches immediately with empty text and remembered mode.
    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-quick-start"]')!.click());
    expect(launched).toHaveLength(1);
    expect(launched[0]).toMatchObject({
      machineId: "mac",
      cwd: "/Users/me/code/remembered",
      permissionMode: "plan",
      text: "",
      attachments: [],
    });
  });

  it("puts the message before configuration and sends the draft once", async () => {
    storeFirstMessageDraft("Review the latest changes");
    act(() => root.render(<StagedNewAgentPage open />));
    await flush();
    const input = q<HTMLTextAreaElement>("textarea[data-composer-input]")!;
    const strip = q('[data-testid="new-agent-config-strip"]')!;
    expect(input.compareDocumentPosition(strip) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(q('[data-testid="new-agent-quick-start"]')).toBeNull();
    expect(posts).toHaveLength(0);
    const send = q<HTMLButtonElement>('[data-testid="new-agent-start"]')!;
    act(() => { send.click(); send.click(); });
    expect(launched).toMatchObject([{ text: "Review the latest changes" }]);
    expect(localStorage.getItem("draft:new-agent")).toBeNull();
  });

  it("hides Quick Empty Start when the launcher requires a first message", async () => {
    launchers = [{ name: "codex", agent: "codex", prompt_optional: false }];
    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-quick-start"]')).toBeNull();
  });

  it("updates computer, folder, and workspace across consecutive sidebar + triggers and resets on plain +", async () => {
    const readFolder = () => {
      const trigger = q<HTMLButtonElement>('[data-testid="new-agent-folder-trigger"]')!;
      const wasOpen = trigger.getAttribute("aria-expanded") === "true";
      if (!wasOpen) act(() => trigger.click());
      const val = q<HTMLInputElement>("input[placeholder]")?.value ?? q('[data-testid="new-agent-workspace"]')?.textContent ?? "";
      if (!wasOpen) act(() => trigger.click());
      return val;
    };

    // 1. Space A + on MacBook
    const spaceA: NewAgentPreset = { machineId: "mac", cwd: "/Users/me/code/space-a" };
    act(() => root.render(<StagedNewAgentPage open preset={spaceA} presetRev={1} onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-trigger"]')?.textContent).toContain("MacBook");
    expect(readFolder()).toBe("/Users/me/code/space-a");

    // 2. Group B + on the SAME machine while already on /agents/new
    const groupB: NewAgentPreset = { machineId: "mac", cwd: "/Users/me/code/group-b" };
    act(() => root.render(<StagedNewAgentPage open preset={groupB} presetRev={2} onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-trigger"]')?.textContent).toContain("MacBook");
    expect(readFolder()).toBe("/Users/me/code/group-b");

    // 3. Worktree workspace menu on Build Server
    const worktreePreset: NewAgentPreset = {
      workspace: {
        machineId: "server",
        workspaceId: "ws-feat",
        host: "paseo",
        cwd: "/srv/code/feat",
        label: "Feature Worktree",
        owner: credentialOwner(),
        manager: defaultManager(),
      },
    };
    act(() => root.render(<StagedNewAgentPage open preset={worktreePreset} presetRev={3} onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-trigger"]')?.textContent).toContain("Build Server");
    expect(q('[data-testid="new-agent-folder-trigger"]')?.textContent).toContain("Feature Worktree");
    expect(readFolder()).toContain("/srv/code/feat");

    // 4. Plain sidebar + (preset: null) resets workspace lock and restores remembered folder on the machine
    localStorage.setItem("new.cwd.server", "/srv/code/remembered-server");
    act(() => root.render(<StagedNewAgentPage open preset={null} presetRev={4} onClose={() => {}} />));
    await flush();
    expect(readFolder()).toBe("/srv/code/remembered-server");
    expect(q('[data-testid="new-agent-folder-trigger"]')?.textContent).not.toContain("Feature Worktree");
  });

  it("renders recent setups on empty open, fills fields without auto-starting, and opens Options popover when secondary controls are enabled", async () => {
    const recent: RecentSetup = {
      machine: "server", cwd: "/srv/code/app", launcher: "claude",
      model: "", agent_type: "claude", mode: "", effort: "", at: "2026-12-20T00:00:00Z",
    };
    localStorage.setItem(recentSetupsKey(), JSON.stringify([recent]));
    state.placements = makeSnapshot([
      makeBucket(AGENTS_LAUNCH_BAR_REGION, [
        [AGENTS_LAUNCH_MACHINE, "pinned"],
        [AGENTS_LAUNCH_WORKSPACE, "pinned"],
        [AGENTS_LAUNCH_EMPTY_START, "pinned"],
        [AGENTS_LAUNCH_RECENT_SETUPS, "pinned"],
        [AGENTS_LAUNCH_WORKTREE, "more"],
        [AGENTS_LAUNCH_COMPARE_RUNS, "more"],
        [AGENTS_LAUNCH_ENGINE_HOST, "more"],
      ]),
    ]);

    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();

    const card = q<HTMLButtonElement>('[data-recent-setup]');
    expect(card).not.toBeNull();
    act(() => card!.click());
    await flush();
    expect(launched).toHaveLength(0);
    expect(q('[data-testid="new-agent-machine-trigger"]')?.textContent).toContain("Build Server");

    // Open More Options popover
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-more-trigger"]')!.click());
    expect(q('[data-testid="new-agent-more-popover"]')).not.toBeNull();
    expect(q('[data-testid="start-host"]')).not.toBeNull();
  });

  it("aligns bottom composer optional controls with core/composer.actions while keeping input and send protected", async () => {
    state.placements = makeSnapshot([
      makeBucket("core/composer.actions", [
        ["core/composer.open-attachments", "hidden"],
        ["core/composer.permission-mode", "hidden"],
        ["core/composer.model", "hidden"],
      ]),
    ]);

    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();

    expect(q('[data-ui-placement="core/composer.open-attachments"]')).toBeNull();
    expect(q('[data-ui-placement="core/composer.permission-mode"]')).toBeNull();
    expect(q('[data-ui-placement="core/composer.model"]')).toBeNull();
    // Host-protected input and send button remain mounted and usable.
    expect(q("[data-composer-input]")).not.toBeNull();
    expect(q('[data-testid="new-agent-start"]')).not.toBeNull();
  });

  it("projects core/agents.launch-bar live visibility, custom ordering, and graceful fallback", async () => {
    // 1. No snapshot falls back to DEFAULT_LAUNCH_BAR_LAYOUT.
    expect(projectAgentsLaunchBar(undefined, "regular")).toEqual(DEFAULT_LAUNCH_BAR_LAYOUT);

    // 2. Bucket limit demotes excess pinned controls to secondaryControls cleanly.
    const limited = projectAgentsLaunchBar(
      makeSnapshot([{
        ...makeBucket(AGENTS_LAUNCH_BAR_REGION, [
          [AGENTS_LAUNCH_MACHINE, "pinned"],
          [AGENTS_LAUNCH_WORKSPACE, "pinned"],
          [AGENTS_LAUNCH_EMPTY_START, "pinned"],
          [AGENTS_LAUNCH_RECENT_SETUPS, "pinned"],
        ]),
        limit: 2,
      }]),
      "regular",
    );
    expect(limited.pinnedBar).toEqual([AGENTS_LAUNCH_MACHINE, AGENTS_LAUNCH_WORKSPACE]);
    expect(limited.secondaryControls).toContain(AGENTS_LAUNCH_EMPTY_START);

    // 3. Live projection in StagedNewAgentPage: hide recent setups & empty start,
    // move machine to More, promote engine-host & worktree ahead of workspace.
    const recent: RecentSetup = {
      machine: "server", cwd: "/srv/code/app", launcher: "claude",
      model: "", agent_type: "claude", mode: "", effort: "", at: "2026-12-20T00:00:00Z",
    };
    localStorage.setItem(recentSetupsKey(), JSON.stringify([recent]));
    state.placements = makeSnapshot([
      makeBucket(AGENTS_LAUNCH_BAR_REGION, [
        [AGENTS_LAUNCH_ENGINE_HOST, "pinned"],
        [AGENTS_LAUNCH_WORKTREE, "pinned"],
        [AGENTS_LAUNCH_WORKSPACE, "pinned"],
        [AGENTS_LAUNCH_MACHINE, "more"],
        [AGENTS_LAUNCH_EMPTY_START, "hidden"],
        [AGENTS_LAUNCH_RECENT_SETUPS, "hidden"],
        [AGENTS_LAUNCH_COMPARE_RUNS, "hidden"],
      ]),
    ]);

    vi.useFakeTimers();
    try {
      act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
      await flush();
      await act(async () => {
        vi.advanceTimersByTime(450);
      });
      await flush();

      // Recent setups and Quick Empty Start are hidden.
      expect(q('[data-testid="recent-setups"]')).toBeNull();
      expect(q('[data-testid="new-agent-quick-start"]')).toBeNull();

      // Strip shows promoted engine-host and worktree before workspace in projected order.
      const strip = q('[data-testid="new-agent-config-strip"]')!;
      const pinnedIds = [...strip.querySelectorAll<HTMLElement>("[data-ui-placement]")].map((el) => el.dataset.uiPlacement);
      expect(pinnedIds).toEqual([
        AGENTS_LAUNCH_ENGINE_HOST,
        AGENTS_LAUNCH_WORKTREE,
        AGENTS_LAUNCH_WORKSPACE,
      ]);

      // Machine was moved to More Options popover and clicking it opens the machine selector popover.
      act(() => q<HTMLButtonElement>('[data-testid="new-agent-more-trigger"]')!.click());
      const moreMachineBtn = q<HTMLButtonElement>(`[data-testid="new-agent-more-popover"] [data-ui-placement="${AGENTS_LAUNCH_MACHINE}"]`);
      expect(moreMachineBtn).not.toBeNull();
      act(() => moreMachineBtn!.click());
      expect(q('[data-testid="new-agent-machine-popover"]')).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps blocked machine and workspace controls reachable even when hidden in UI placements", async () => {
    state.machines = [
      { id: "mac", name: "MacBook", online: false, home: "/Users/me", engine_hosts: ["herdr"], engine_default: "herdr" },
      { id: "server", name: "Build Server", online: true, home: "/srv/home", engine_hosts: ["herdr"], engine_default: "herdr" },
    ];
    localStorage.setItem("new.machine", "mac");
    localStorage.setItem("new.cwd.mac", "relative/not-absolute");
    state.placements = makeSnapshot([
      makeBucket(AGENTS_LAUNCH_BAR_REGION, [
        [AGENTS_LAUNCH_MACHINE, "hidden"],
        [AGENTS_LAUNCH_WORKSPACE, "hidden"],
        [AGENTS_LAUNCH_EMPTY_START, "hidden"],
        [AGENTS_LAUNCH_RECENT_SETUPS, "hidden"],
        [AGENTS_LAUNCH_WORKTREE, "hidden"],
        [AGENTS_LAUNCH_COMPARE_RUNS, "hidden"],
        [AGENTS_LAUNCH_ENGINE_HOST, "hidden"],
      ]),
    ]);

    // Preset targeting a workspace + offline machine: both controls stay fail-closed reachable.
    const preset: NewAgentPreset = {
      machineId: "mac",
      workspace: {
        machineId: "mac",
        workspaceId: "ws-offline",
        host: "paseo",
        cwd: "/Users/me/ws",
        label: "Offline Workspace",
        owner: credentialOwner(),
        manager: defaultManager(),
      },
    };
    act(() => root.render(<StagedNewAgentPage open preset={preset} presetRev={1} onClose={() => {}} />));
    await flush();

    expect(q('[data-testid="new-agent-machine-trigger"]')).not.toBeNull();
    expect(q('[data-testid="new-agent-folder-trigger"]')).not.toBeNull();
  });

  it("removes redundant effort select from MoreOptionsPopover, hides empty More trigger, and keeps hidden active host controllable", async () => {
    // Launcher exposes effort options via the model catalog, and machine has a remembered non-default host.
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (creates(url, init)) posts.push(url);
      if (url.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
      if (url.includes("/launchers/") && url.includes("/models")) {
        return json({ agent: "claude", models: [{ id: "claude-sonnet", efforts: ["low", "high"] }] });
      }
      if (url.includes("/launchers")) return json({ launchers: [{ name: "claude", agent: "claude" }] });
      if (url.endsWith("/worktree/status")) return json({ path: "/Users/me/code/remembered", dirty: 0, unmerged: 0 });
      if (url.includes("/dirs?")) return json({ path: "/Users/me/code/remembered", parent: "/Users/me/code", entries: [] });
      return json({});
    }));
    localStorage.setItem("new.launcher.mac", "claude");

    state.placements = makeSnapshot([
      makeBucket(AGENTS_LAUNCH_BAR_REGION, [
        [AGENTS_LAUNCH_MACHINE, "pinned"],
        [AGENTS_LAUNCH_WORKSPACE, "pinned"],
        [AGENTS_LAUNCH_EMPTY_START, "pinned"],
        [AGENTS_LAUNCH_RECENT_SETUPS, "hidden"],
        [AGENTS_LAUNCH_WORKTREE, "hidden"],
        [AGENTS_LAUNCH_COMPARE_RUNS, "hidden"],
        [AGENTS_LAUNCH_ENGINE_HOST, "hidden"],
      ]),
    ]);

    act(() => root.render(<StagedNewAgentPage open preset={{ machineId: "mac", host: "orca" }} presetRev={1} onClose={() => {}} />));
    await flush();

    // Active non-default host stays reachable through both its indicator and More popover,
    // while effort stays unified inside NewAgentModel (no duplicate effort select in More).
    const hostIndicator = q<HTMLButtonElement>('[data-testid="new-agent-host-indicator"]');
    expect(hostIndicator).not.toBeNull();
    act(() => hostIndicator!.click());
    expect(q(`[data-testid="new-agent-more-popover"] [data-ui-placement="${AGENTS_LAUNCH_ENGINE_HOST}"]`)).not.toBeNull();
    expect(q('[data-testid="new-agent-more-popover"] [data-testid="new-agent-effort"]')).toBeNull();

    // Switching back to default host clears the last active item in More, so the empty More trigger hides.
    const defaultHostBtn = [...document.body.querySelectorAll<HTMLButtonElement>('[data-testid="start-host"] button')][0];
    act(() => defaultHostBtn.click());
    await flush();
    expect(q('[data-testid="new-agent-host-indicator"]')).toBeNull();
    expect(q('[data-testid="new-agent-more-trigger"]')).toBeNull();
  });

  it("renders frameless ghost config strip triggers and compact frameless MoreOptions rows", async () => {
    state.placements = makeSnapshot([
      makeBucket(AGENTS_LAUNCH_BAR_REGION, [
        [AGENTS_LAUNCH_MACHINE, "pinned"],
        [AGENTS_LAUNCH_WORKSPACE, "pinned"],
        [AGENTS_LAUNCH_EMPTY_START, "pinned"],
        [AGENTS_LAUNCH_RECENT_SETUPS, "pinned"],
        [AGENTS_LAUNCH_WORKTREE, "more"],
        [AGENTS_LAUNCH_COMPARE_RUNS, "more"],
        [AGENTS_LAUNCH_ENGINE_HOST, "more"],
      ]),
    ]);
    vi.useFakeTimers();
    try {
      vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (creates(url, init)) posts.push(url);
        if (url.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
        if (url.includes("/launchers/") && url.includes("/models")) {
          return json({ agent: "claude", models: [{ id: "claude-sonnet", efforts: ["low", "high"] }] });
        }
        if (url.includes("/launchers")) return json({ launchers: [{ name: "claude", agent: "claude" }] });
        if (url.endsWith("/worktree/status")) {
          return json({ path: "/Users/me/code/remembered", checkouts: "/Users/me/code/.worktrees", dirty: 0, unmerged: 0 });
        }
        if (url.includes("/dirs?")) return json({ path: "/Users/me/code/remembered", parent: "/Users/me/code", entries: [] });
        return json({});
      }));

      act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
      await flush();
      await act(async () => {
        vi.advanceTimersByTime(450);
      });
      await flush();

      // Config strip triggers use lightweight ghost styling (h-7 rounded-lg, no border/bg-surface card shell).
      for (const testId of ["new-agent-machine-trigger", "new-agent-folder-trigger", "new-agent-more-trigger", "new-agent-quick-start"]) {
        const btn = q<HTMLButtonElement>(`[data-testid="${testId}"]`)!;
        expect(btn).not.toBeNull();
        expect(btn.className).toContain("h-7");
        expect(btn.className).toContain("rounded-lg");
        expect(btn.className).not.toContain("rounded-full");
        expect(btn.className).not.toContain("border-line");
        expect(btn.className).not.toContain("bg-surface");
      }

      // Open More Options popover: frameless worktree row puts hint in title and reveals branch/path only when toggled on.
      act(() => q<HTMLButtonElement>('[data-testid="new-agent-more-trigger"]')!.click());
      const popover = q<HTMLElement>('[data-testid="new-agent-more-popover"]')!;
      expect(popover).not.toBeNull();
      expect(popover.querySelector('[data-testid="new-agent-effort"]')).toBeNull();

      const wtSection = popover.querySelector<HTMLElement>('[data-testid="new-agent-worktree"]')!;
      expect(wtSection.className).not.toContain("bg-inset");
      expect(wtSection.textContent).not.toContain(t("newagent.worktree_hint"));
      expect(wtSection.querySelector(`[title="${t("newagent.worktree_hint")}"]`)).not.toBeNull();
      expect(wtSection.querySelector("[data-worktree-branch]")).toBeNull();

      const wtSwitch = wtSection.querySelector<HTMLButtonElement>('button[role="switch"]')!;
      act(() => wtSwitch.click());
      expect(wtSection.querySelector("[data-worktree-branch]")).not.toBeNull();
      expect(wtSection.querySelector("[data-worktree-path]")).not.toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });

  it("keeps the computer of a start on its way when the hub's answer about Auto comes late (#41717)", async () => {
    state.placements = makeSnapshot([makeBucket(AGENTS_LAUNCH_BAR_REGION, [
      [AGENTS_LAUNCH_MACHINE, "pinned"], [AGENTS_LAUNCH_WORKSPACE, "pinned"], [AGENTS_LAUNCH_WORKTREE, "pinned"],
    ])]);
    const reply = globalThis.fetch;
    let answer!: (r: Response) => void, added!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (url.includes("/assistant/placement/recommend")) return new Promise<Response>((r) => { answer = r; });
      if (url.endsWith("/worktree/add")) return new Promise<Response>((r) => { added = r; });
      return reply(input, init);
    }));
    storeFirstMessageDraft("Start here");
    await act(async () => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await act(async () => { await new Promise((r) => setTimeout(r, 450)); }); // the folder's repository is looked up
    await flush();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-worktree-pill"]')!.click());
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-start"]')!.click());
    answer(json({ auto_machine_id: "server", recommendations: [{ machine_id: "server", name: "Build Server", eligible: true, summary: "" }] }));
    await flush();
    expect(q('[data-testid="new-agent-machine-trigger"]')?.textContent).toContain("MacBook");
    added(json({ path: "/Users/me/code/wt" }));
    await flush();
    expect(launched).toMatchObject([{ machineId: "mac", cwd: "/Users/me/code/wt", text: "Start here" }]);
  });

  it("keeps where to open the Agent when it was chosen before the hub's answer about Auto (#41717)", async () => {
    state.placements = makeSnapshot([makeBucket(AGENTS_LAUNCH_BAR_REGION, [
      [AGENTS_LAUNCH_MACHINE, "pinned"], [AGENTS_LAUNCH_WORKSPACE, "pinned"], [AGENTS_LAUNCH_ENGINE_HOST, "pinned"],
    ])]);
    const reply = globalThis.fetch;
    let answer!: (r: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) =>
      String(input).includes("/assistant/placement/recommend") ? new Promise<Response>((r) => { answer = r; }) : reply(input, init)));
    storeFirstMessageDraft("Start here");
    await act(async () => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-host-pill"]')!.click());
    act(() => [...document.body.querySelectorAll<HTMLButtonElement>('[data-testid="start-host"] button')][1].click());
    answer(json({ auto_machine_id: "server", recommendations: [{ machine_id: "server", name: "Build Server", eligible: true, summary: "" }] }));
    await flush();
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-start"]')!.click());
    expect(launched).toMatchObject([{ machineId: "mac", host: "orca" }]);
  });

  it("silences healthy machine recommendations, moves headroom into trigger tooltip, and shows frameless notices only for actionable/error states", async () => {
    let dispatchMode: "healthy" | "fallback" | "none" | "error" = "healthy";
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (creates(url, init)) posts.push(url);
      if (url.includes("/assistant/placement/recommend")) {
        if (dispatchMode === "healthy") {
          return json({
            complete: true,
            excluded_count: 0,
            machines: [],
            auto_machine_id: "server",
            hub_fallback: false,
            recommendations: [
              { machine_id: "server", name: "Build Server", eligible: true, rank: 1, summary: "32 GiB free RAM, 0 active" },
              { machine_id: "mac", name: "MacBook", eligible: false, rank: 2, summary: "RAM below 4 GiB" },
            ],
          });
        }
        if (dispatchMode === "fallback") {
          return json({
            complete: true,
            excluded_count: 0,
            machines: [],
            auto_machine_id: "mac",
            hub_fallback: false,
            recommendations: [
              { machine_id: "mac", name: "MacBook", eligible: true, rank: 1, is_hub: true, summary: "14 GiB free RAM" },
            ],
          });
        }
        if (dispatchMode === "none") {
          return json({
            complete: true,
            excluded_count: 0,
            machines: [],
            auto_machine_id: "",
            hub_fallback: false,
            recommendations: [
              { machine_id: "mac", name: "MacBook", eligible: false, summary: "RAM below 4 GiB" },
            ],
          });
        }
        return json({ error: "unavailable" }, 503);
      }
      if (url.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
      if (url.includes("/launchers/") && url.includes("/models")) return json({ agent: "claude", models: [] });
      if (url.includes("/launchers")) return json({ launchers });
      if (url.includes("/dirs?")) return json({ path: "/srv/home", parent: "/", entries: [] });
      return json({});
    }));

    // 1. Healthy auto-recommended state: strip is silent, headroom is on machine trigger tooltip & popover.
    act(() => root.render(<StagedNewAgentPage open key="healthy" onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-recommendation"]')).toBeNull();
    const machineTrigger = q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!;
    expect(machineTrigger.title).toContain("32 GiB free RAM, 0 active");

    // Switching manually to MacBook (ineligible & non-recommended) shows frameless inline notice below config strip with one-click switch.
    act(() => machineTrigger.click());
    expect(q('[data-testid="new-agent-machine-popover"]')?.textContent).toContain("32 GiB free RAM, 0 active");
    act(() => q<HTMLButtonElement>('[data-machine-chip="mac"]')!.click());
    await flush();

    const strip = q('[data-testid="new-agent-config-strip"]')!;
    const notice = q<HTMLElement>('[data-testid="new-agent-machine-recommendation"]')!;
    expect(notice).not.toBeNull();
    expect(strip.compareDocumentPosition(notice) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(notice.className).not.toContain("bg-inset");
    expect(notice.className).not.toContain("shadow-hairline");
    expect(notice.textContent).toContain("RAM below 4 GiB");
    expect(notice.textContent).toContain(t("newagent.machine_rec_manual_hint", { name: "Build Server" }));

    // One-click switch back to recommended machine silences the notice again.
    act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-rec-switch"]')!.click());
    await flush();
    expect(q('[data-testid="new-agent-machine-recommendation"]')).toBeNull();

    // 2. Hub auto-selection stays silent like any other healthy computer (headroom on trigger tooltip).
    dispatchMode = "fallback";
    act(() => root.render(<StagedNewAgentPage open key="fallback" onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-recommendation"]')).toBeNull();
    expect(q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')?.title).toContain("14 GiB free RAM");

    // 3. No matching machine shows frameless warning text.
    dispatchMode = "none";
    act(() => root.render(<StagedNewAgentPage open key="none" onClose={() => {}} />));
    await flush();
    expect(q('[data-testid="new-agent-machine-recommendation"]')?.textContent).toContain(t("newagent.machine_rec_no_match"));

    // 4. Error shows inline retry and recovers to silence when healthy.
    dispatchMode = "error";
    act(() => root.render(<StagedNewAgentPage open key="error" onClose={() => {}} />));
    await flush();
    const errorNotice = q<HTMLElement>('[data-testid="new-agent-machine-recommendation"]')!;
    expect(errorNotice.textContent).toContain(t("newagent.machine_rec_unavailable"));
    dispatchMode = "healthy";
    const retryBtn = [...errorNotice.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("newagent.retry"))!;
    act(() => retryBtn.click());
    await flush();
    expect(q('[data-testid="new-agent-machine-recommendation"]')).toBeNull();
  });

  it("does not request the previous machine's saved folder on the newly selected machine", async () => {
    const dirRequests: { machine: string; path: string }[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (creates(url, init)) posts.push(url);
      if (url.includes("/model-config/purposes/")) return json({ error: "not found" }, 404);
      if (url.includes("/launchers/") && url.includes("/models")) return json({ agent: "claude", models: [] });
      if (url.includes("/launchers")) return json({ launchers });
      const match = /\/machines\/([^/]+)\/dirs\?/.exec(url);
      if (match) {
        const parsed = new URL(url, "http://hub.invalid");
        const p = parsed.searchParams.get("path") ?? "";
        dirRequests.push({ machine: match[1], path: p });
        if (match[1] === "server" && p.startsWith("/Users/")) {
          return json({ error: "open " + p + ": no such file or directory", code: "internal" }, 502);
        }
        return json({ path: p || (match[1] === "mac" ? "/Users/me" : "/srv/home"), parent: "/", entries: [] });
      }
      return json({});
    }));

    act(() => root.render(<StagedNewAgentPage open onClose={() => {}} />));
    await flush();
    expect(dirRequests.filter((r) => r.machine === "mac").map((r) => r.path)).toEqual(["/Users/me/code/remembered"]);

    act(() => q<HTMLButtonElement>('[data-testid="new-agent-machine-trigger"]')!.click());
    act(() => q<HTMLButtonElement>('[data-machine-chip="server"]')!.click());
    await flush();

    expect(dirRequests.filter((r) => r.machine === "server").map((r) => r.path)).toEqual([""]);
  });
});

describe("a bot's own folder on the page (#50538)", () => {
  // the first home is where the bots' app keeps them, the second is known only from the bot's own session
  const bot = (cwd: string, home = true) => ({ machine_id: "mac", session_id: `bot-${cwd}`, title: "Helper", cwd, status: "idle", bot: { id: "b", name: "Helper", home } }) as Session;
  const reason = () => q("#new-agent-start-reason");
  const start = () => q<HTMLButtonElement>('[data-testid="new-agent-quick-start"], [data-testid="new-agent-start"]');
  const folder = () => q('[data-testid="new-agent-folder-trigger"]')?.textContent ?? "";
  const show = async (preset?: NewAgentPreset) => {
    storeFirstMessageDraft("Look around");
    act(() => root.render(<StagedNewAgentPage open preset={preset} />));
    await flush();
  };
  const send = () => act(() => q<HTMLButtonElement>('[data-testid="new-agent-start"]')!.click());
  const recent = (...paths: string[]) => {
    const plain = fetch;
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => (String(input).includes("/dirs?")
      ? json({ path: "/Users/me", parent: "/", entries: [], recent: paths.map((path) => ({ path, name: "" })) }) : plain(input, init))));
  };
  beforeEach(() => { state.sessions = { mac: [bot("/custom/bot"), bot("/work/app", false)] }; });

  it.each(["/Users/me/.orca/bots/one", "/custom/bot", "/custom/bot/notes"])("starts nothing in %s and says why", async (cwd) => {
    await show({ machineId: "mac", cwd });
    expect(reason()?.dataset.blockerCode).toBe("bot_folder");
    expect(reason()?.textContent).toContain(t("newagent.bot_folder"));
    expect(start()?.disabled).toBe(true);
    send();
    expect(launched).toHaveLength(0);
  });

  it("reads the home from the sessions of a paged list too", async () => {
    state.sessions = {};
    state.sessionSummaries = [bot("/custom/bot")];
    await show({ machineId: "mac", cwd: "/custom/bot" });
    expect(reason()?.dataset.blockerCode).toBe("bot_folder");
  });

  it.each([["server", "/custom/bot"], ["mac", "/work/app"], ["mac", "/custom/bottle"]])("starts on %s in %s, which is no bot's home there", async (machineId, cwd) => {
    await show({ machineId, cwd });
    expect(reason()).toBeNull();
    send();
    expect(launched).toMatchObject([{ machineId, cwd }]);
  });

  it("does not come up with one by itself: not the last start's, a session's or the computer's newest", async () => {
    localStorage.setItem("new.cwd.mac", "/custom/bot");
    state.sessions.mac.push({ machine_id: "mac", session_id: "guest", title: "Notes", cwd: "/custom/bot", status: "idle", updated_at: "2026-12-02T12:00:00Z" } as Session);
    recent("/custom/bot", "/Users/me/.orca/bots/two", "/work/app");
    await show();
    expect(folder()).toContain("app");
    send();
    expect(launched).toMatchObject([{ machineId: "mac", cwd: "/work/app" }]);
  });
});
