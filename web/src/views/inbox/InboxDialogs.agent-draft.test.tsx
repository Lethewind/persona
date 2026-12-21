// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((media: string) => ({ matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
const request = vi.hoisted(() => vi.fn<(path: string, init?: unknown) => Promise<unknown>>());
vi.mock("../../lib/api", async (original) => ({
  ...await original<typeof import("../../lib/api")>(),
  api: request,
}));
vi.mock("../../lib/router", () => ({ routeAt: () => null, navigate: vi.fn() }));
vi.mock("../../ui/atoms", async (original) => ({
  ...await original<typeof import("../../ui/atoms")>(),
  toast: vi.fn(),
}));
vi.mock("../NewAgentModel", () => ({
  NewAgentModel: (props: {
    mid: string;
    launchers: { name: string }[];
    tiers: { name: string; launcher: string; model?: string; effort?: string }[];
    ready: boolean;
    onRetry?: () => void;
    onChoice: (c: { launcher: string; model: string; effort: string }) => void;
    onPreset: (name: string) => void;
    onFollow: () => void;
  }) => (
    <div
      data-testid="mock-model-picker"
      data-mid={props.mid}
      data-ready={String(props.ready)}
      data-launchers={props.launchers.map((l) => l.name).join(",")}
    >
      {props.tiers.map((tier) => (
        <button key={tier.name} type="button" data-testid={`pick-tier-${tier.name}`} onClick={() => props.onPreset(tier.name)}>
          {tier.name}
        </button>
      ))}
      <button type="button" data-testid="pick-agy-sonnet" onClick={() => props.onChoice({ launcher: "agy", model: "claude-sonnet-4-6", effort: "high" })}>
        agy-sonnet
      </button>
      <button type="button" data-testid="pick-follow" onClick={() => props.onFollow()}>
        follow
      </button>
      {props.onRetry && (
        <button type="button" data-testid="picker-retry" onClick={props.onRetry}>
          retry
        </button>
      )}
    </div>
  ),
}));

import { t } from "../../i18n";
import { resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { itemPath, itemRequest } from "../../lib/inbox-more";
import { navigate } from "../../lib/router";
import { getState } from "../../lib/store";
import { DraftDialog } from "./InboxDialogs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const item = (patch: Partial<InboxItem> = {}): InboxItem => ({
  id: "chatconn:item_101",
  source: "chatconn",
  kind: "dm",
  account: "chatconn",
  account_name: "Team Chat",
  title: "Alice",
  preview: "Can we confirm the Project Alpha release window?",
  count: 1,
  agent: { state: "drafted", draft: "Existing quick draft" },
  ...patch,
});

let host: HTMLDivElement;
let root: Root;

beforeEach(() => {
  resetInboxForTests();
  vi.mocked(navigate).mockClear();
  request.mockReset();
  Object.assign(getState(), {
    assistant: { machine_id: "mac-studio", conversations: [] },
    machines: [{ id: "mac-studio", name: "Mac Studio", online: true }],
    sessions: {},
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  Object.assign(getState(), { assistant: null, machines: [], sessions: {} });
  resetInboxForTests();
});

// The mode is picked with Segmented (a radiogroup, ui/Tabs.guard.test.ts): Quick draft or Draft with Agent.
const tab = (label: string) =>
  [...document.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent === label)!;

const setTextarea = (el: HTMLTextAreaElement, value: string) => {
  Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
};

describe("DraftDialog on-demand Agent mode", () => {
  it("lazily loads inbox.agent launchers, submits explicit model/effort, and opens the drafting session", async () => {
    const it = item();
    request.mockImplementation(async (path, init) => {
      if (path.includes("/machines/mac-studio/launchers?purpose=inbox.agent")) {
        return {
          launchers: [
            { name: "claude", agent: "claude", display_name: "Claude Code" },
            { name: "agy", agent: "agy", display_name: "Antigravity" },
          ],
          default: { provider: "agy", model: "claude-sonnet-4-6" },
          tiers: [{ name: "core", launcher: "codex", model: "gpt-5.4", effort: "high" }],
          tiers_profile: { id: "default", name: "Default" },
        };
      }
      if (path.startsWith("/model-config/purposes/")) {
        return {
          purpose: { id: "inbox.agent", effective: { provider: "launcher.agy", model: "claude-sonnet-4-6" } },
          providers: [{ id: "launcher.agy", name: "Antigravity" }],
        };
      }
      if (path.includes("/launchers/") && path.endsWith("/models")) {
        return { agent: "agy", models: [{ id: "claude-sonnet-4-6", name: "Claude Sonnet 4.6" }] };
      }
      if (path === `${itemPath(it.id)}/draft-agent`) {
        expect(init).toMatchObject({
          method: "POST",
          headers: itemRequest(it),
          json: {
            instruction: "Confirm Friday morning release",
            launcher: "agy",
            model: "claude-sonnet-4-6",
            effort: "high",
            machine_id: "mac-studio",
          },
        });
        return {
          item: { ...it, chain: [{ id: "c1", kind: "handling", text: "Drafting reply with Agent (agy · claude-sonnet-4-6)" }] },
          session: { machine_id: "mac-studio", session_id: "agy-sess-1" },
        };
      }
      throw new Error(`Unexpected request: ${path}`);
    });

    const onClose = vi.fn();
    await act(async () => root.render(<DraftDialog item={it} onClose={onClose} />));
    expect(request).not.toHaveBeenCalled();

    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="mock-model-picker"]')?.getAttribute("data-ready")).toBe("true");
    });
    expect(document.querySelector('[data-testid="mock-model-picker"]')?.getAttribute("data-launchers")).toBe("claude,agy");

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="pick-agy-sonnet"]')!.click());
    const box = document.querySelector<HTMLTextAreaElement>("#draft-agent-instruction")!;
    await act(async () => setTextarea(box, "Confirm Friday morning release"));

    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')!.click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="draft-agent-started"]')?.getAttribute("role")).toBe("status");
    });

    const openBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("inbox-inboxdialogs.agent_open_session"),
    )!;
    await act(async () => openBtn.click());
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(navigate).toHaveBeenCalled();
  });

  it("submits selected profile tier preset and clears tier/model when following default", async () => {
    const it = item();
    const sentBodies: unknown[] = [];
    request.mockImplementation(async (path, init) => {
      if (path.includes("/machines/mac-studio/launchers?purpose=inbox.agent")) {
        return {
          launchers: [{ name: "codex", agent: "codex" }],
          default: { provider: "codex" },
          tiers: [{ name: "core", launcher: "codex", model: "gpt-5.4", effort: "high" }],
        };
      }
      if (path.startsWith("/model-config/purposes/")) {
        return { purpose: { id: "inbox.agent", effective: { provider: "launcher.codex" } }, providers: [{ id: "launcher.codex", name: "Codex" }] };
      }
      if (path.includes("/launchers/") && path.endsWith("/models")) return { agent: "codex", models: [] };
      if (path.endsWith("/draft-agent")) {
        sentBodies.push((init as { json?: unknown })?.json);
        return { item: it, session: { machine_id: "mac-studio", session_id: "codex-sess-1" } };
      }
      throw new Error(`Unexpected request: ${path}`);
    });

    await act(async () => root.render(<DraftDialog item={it} onClose={() => {}} />));
    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="pick-tier-core"]')).not.toBeNull();
    });
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="pick-tier-core"]')!.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')!.click());
    await vi.waitFor(() => {
      expect(sentBodies).toEqual([
        { instruction: "", tier: "core", launcher: "codex", model: "gpt-5.4", effort: "high", machine_id: "mac-studio" },
      ]);
    });

    // Re-open on another item -> resets state; follow default omits tier/launcher/model/effort.
    const it2 = item({ id: "chatconn:item_202", title: "Bob" });
    await act(async () => root.render(<DraftDialog item={it2} onClose={() => {}} />));
    expect(document.querySelector('[data-testid="draft-agent-started"]')).toBeNull();
    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="pick-follow"]')).not.toBeNull();
    });
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="pick-tier-core"]')!.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="pick-follow"]')!.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')!.click());
    await vi.waitFor(() => {
      expect(sentBodies[1]).toEqual({ instruction: "", machine_id: "mac-studio" });
    });
  });

  it("falls back when assistant.machine_id is offline and degrades cleanly when no machine is online", async () => {
    Object.assign(getState(), {
      assistant: { machine_id: "offline-box", conversations: [] },
      machines: [
        { id: "offline-box", name: "Offline Box", online: false },
        { id: "backup-box", name: "Backup Box", online: true },
      ],
    });
    request.mockImplementation(async (path) => {
      if (path.includes("/machines/backup-box/launchers?purpose=inbox.agent")) {
        return { launchers: [{ name: "claude", agent: "claude" }], default: { provider: "claude" }, tiers: [] };
      }
      if (path.startsWith("/model-config/purposes/")) return { purpose: { id: "inbox.agent", effective: { provider: "launcher.claude" } }, providers: [] };
      if (path.includes("/launchers/") && path.endsWith("/models")) return { agent: "claude", models: [] };
      throw new Error(`Unexpected request: ${path}`);
    });

    await act(async () => root.render(<DraftDialog item={item()} onClose={() => {}} />));
    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="mock-model-picker"]')?.getAttribute("data-mid")).toBe("backup-box");
    });

    // When all machines are offline, shows no-machine alert and disables submit.
    Object.assign(getState(), {
      assistant: { machine_id: "offline-box", conversations: [] },
      machines: [{ id: "offline-box", name: "Offline Box", online: false }],
    });
    await act(async () => root.render(<DraftDialog item={item({ id: "chatconn:item_303" })} onClose={() => {}} />));
    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    expect(document.body.textContent).toContain(t("inbox-inboxdialogs.agent_no_machine"));
    expect(document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')?.disabled).toBe(true);
  });

  it("degrades gracefully when no compatible headless launchers are available", async () => {
    request.mockImplementation(async (path) => {
      if (path.includes("/machines/mac-studio/launchers?purpose=inbox.agent")) {
        return { launchers: [], unavailable: [{ name: "cursor", reason: "Not headless" }], tiers: [] };
      }
      if (path.startsWith("/model-config/purposes/")) return { purpose: { id: "inbox.agent", effective: {} }, providers: [] };
      throw new Error(`Unexpected request: ${path}`);
    });

    await act(async () => root.render(<DraftDialog item={item()} onClose={() => {}} />));
    await act(async () => tab(t("inbox-inboxdialogs.mode_agent")).click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="draft-agent-no-launchers"]')).not.toBeNull();
    });
    expect(document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')?.disabled).toBe(true);
  });

  it("supports launcher load retry, default-model submit on load error, submit error recovery, and keyboard navigation", async () => {
    const it = item();
    let launcherCalls = 0;
    let submitCalls = 0;
    request.mockImplementation(async (path) => {
      if (path.includes("/machines/mac-studio/launchers?purpose=inbox.agent")) {
        launcherCalls++;
        if (launcherCalls === 1) throw new Error("network hiccup");
        return { launchers: [{ name: "claude", agent: "claude" }], default: { provider: "claude" }, tiers: [] };
      }
      if (path.startsWith("/model-config/purposes/")) return { purpose: { id: "inbox.agent", effective: { provider: "launcher.claude" } }, providers: [] };
      if (path.includes("/launchers/") && path.endsWith("/models")) return { agent: "claude", models: [] };
      if (path === `${itemPath(it.id)}/draft-agent`) {
        submitCalls++;
        if (submitCalls === 1) throw new Error("draft agent busy");
        return { item: it, session: { machine_id: "mac-studio", session_id: "claude-sess-2" } };
      }
      throw new Error(`Unexpected request: ${path}`);
    });

    await act(async () => root.render(<DraftDialog item={it} onClose={() => {}} />));

    // ArrowRight moves from Quick draft to Draft with Agent.
    await act(async () => {
      tab(t("inbox-inboxdialogs.mode_quick")).dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowRight", bubbles: true }));
    });
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain(t("inbox-inboxdialogs.agent_launchers_failed"));
    });
    // Submit stays enabled so user can still try default model even if launcher listing failed.
    expect(document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')?.disabled).toBe(false);

    // Retry reloads launchers cleanly.
    const retryBtn = [...document.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent === t("inbox-inboxdialogs.agent_retry"),
    )!;
    await act(async () => retryBtn.click());
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="mock-model-picker"]')?.getAttribute("data-launchers")).toBe("claude");
    });

    // Submit error shows alert without clearing instruction; Ctrl+Enter retries and succeeds.
    const box = document.querySelector<HTMLTextAreaElement>("#draft-agent-instruction")!;
    await act(async () => setTextarea(box, "Verify QA sign-off first"));
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="draft-agent-submit"]')!.click());
    await vi.waitFor(() => {
      expect(document.body.textContent).toContain("draft agent busy");
    });
    expect(box.value).toBe("Verify QA sign-off first");

    await act(async () => {
      box.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", ctrlKey: true, bubbles: true }));
    });
    await vi.waitFor(() => {
      expect(document.querySelector('[data-testid="draft-agent-started"]')).not.toBeNull();
    });
  });
});
