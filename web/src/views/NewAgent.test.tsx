// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Machine } from "../lib/types";

const TWO: Machine[] = [{ id: "first", name: "First computer", online: true }, { id: "second", name: "Second computer", online: true }];
const state = vi.hoisted(() => ({ loaded: true, features: [] as string[], machines: [] as Machine[] }));
// one assistant: its computers are the store's (lib/current-assistant.ts reads the roster, which this store stand-in has none of)
vi.mock("../lib/current-assistant", async () => {
  const store = (await import("../lib/store")) as unknown as { useStore: <T>(select: (s: { machines: unknown[] }) => T) => T };
  return { useScopedMachines: () => store.useStore((s) => s.machines) };
});
// since #29558 NewAgent's Add computer entry loads ui-placements-client, which subscribes to these when it loads; no test sends one
vi.mock("../lib/store", () => ({ getState: () => state, useStore: (selector: (value: { machines: Machine[] }) => unknown) => selector(state), hubHas: () => false, onUIPlacementMessage: () => () => {}, onHubEvent: () => () => {}, onAppSocket: () => () => {} }));
vi.mock("react-dom", async (original) => ({ ...(await original<typeof import("react-dom")>()), createPortal: (children: React.ReactNode) => children }));

import { NewAgent } from "./NewAgent";
import { t } from "../i18n";
import { resetModelListsForTests } from "../lib/session-models";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Pending = { path: string; signal?: AbortSignal | null; answer: (value: unknown) => void; reject: (error: unknown) => void };
let pending: Pending[];
let host: HTMLDivElement;
let root: Root;
const flush = () => act(async () => { await Promise.resolve(); });
const dirs = (name: string) => ({ path: `/projects/${name}`, entries: [{ name, path: `/projects/${name}/child` }] });
const clickMachine = (name: string) => act(() => [...host.querySelectorAll("button")].find((button) => button.textContent?.trim() === name)!.click());

beforeEach(() => {
  state.machines = TWO;
  localStorage.clear();
  pending = [];
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
    if (!String(input).includes("/dirs?")) return Promise.resolve(new Response("{}"));
    return new Promise<Response>((resolve, reject) => pending.push({ path: String(input), signal: init?.signal, answer: (value) => resolve(new Response(JSON.stringify(value))), reject }));
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  act(() => root.render(<NewAgent open onClose={() => {}} />));
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("NewAgent directory requests", () => {
  it("keeps the current machine's directories when an old answer arrives last", async () => {
    await flush();
    const first = pending[0]!;
    clickMachine("Second computer");
    await flush();
    const second = pending.at(-1)!;
    expect(second.path).toContain("/machines/second/dirs?");
    await act(async () => second.answer(dirs("current-folder")));
    expect(host.textContent).toContain("current-folder");
    await act(async () => first.answer(dirs("stale-folder")));
    expect(host.textContent).not.toContain("stale-folder");
    expect(host.textContent).toContain("current-folder");
    expect(first.signal?.aborted).toBe(true);
  });

  it("keeps the current directories when a cancelled request rejects", async () => {
    await flush();
    const first = pending[0]!;
    clickMachine("Second computer");
    await flush();
    await act(async () => pending.at(-1)!.answer(dirs("current-folder")));
    await act(async () => first.reject(new DOMException("Aborted", "AbortError")));
    expect(host.textContent).toContain("current-folder");
  });

  it("keeps the directory spinner until the current request finishes", async () => {
    await flush();
    const first = pending[0]!;
    clickMachine("Second computer");
    await flush();
    // the folder field is under Advanced options, a fold that mounts its fields when it opens
    const advanced = host.querySelector<HTMLButtonElement>('[data-testid="new-agent-advanced"] > button[aria-expanded]')!;
    if (advanced.getAttribute("aria-expanded") === "false") act(() => advanced.click());
    const spinner = () => host.querySelector('span[style*="width: 10px"]');
    expect(spinner()).not.toBeNull();
    await act(async () => first.reject(new DOMException("Aborted", "AbortError")));
    expect(spinner()).not.toBeNull();
    await act(async () => pending.at(-1)!.answer(dirs("current-folder")));
    expect(spinner()).toBeNull();
  });

  it("does not request the previous machine's saved folder on the newly selected machine", async () => {
    localStorage.setItem("new.machine", "first");
    localStorage.setItem("new.cwd.first", "/Users/dev/Chats");
    localStorage.setItem("new.cwd.second", "/srv/work");
    pending = [];
    act(() => root.render(<NewAgent open onClose={() => {}} key="cross-machine-dirs" />));
    await flush();

    const firstRequests = pending.filter((p) => p.path.includes("/machines/first/dirs?"));
    expect(firstRequests.length).toBeGreaterThan(0);
    expect(firstRequests.map((p) => new URL(p.path, "http://hub.invalid").searchParams.get("path"))).toEqual(["/Users/dev/Chats"]);

    clickMachine("Second computer");
    await flush();

    const secondRequests = pending.filter((p) => p.path.includes("/machines/second/dirs?"));
    expect(secondRequests.length).toBeGreaterThan(0);
    expect(secondRequests.map((p) => new URL(p.path, "http://hub.invalid").searchParams.get("path"))).toEqual(["/srv/work"]);
  });
});

describe("NewAgent with no computer", () => {
  it("says why the 电脑 field is empty and offers 添加电脑 instead of a form that cannot start", async () => {
    state.machines = [];
    act(() => root.render(<NewAgent open onClose={() => {}} key="none" />));
    await flush();
    const empty = document.body.querySelector('[data-testid="new-agent-no-computer"]');
    expect(empty?.textContent).toContain("还没有电脑");
    expect([...empty!.querySelectorAll("button")].map((b) => b.textContent?.trim())).toContain("添加电脑");
    expect(document.body.textContent).not.toContain("选一个目录");
  });
});

describe("NewAgent with an Inbox item (#5933)", () => {
  it("shows the item's card, forwarded from where it came, over the first message, and the ask in the box", async () => {
    const forward = { id: "inbox:lark:f1:1", kind: "context" as const, title: "Lark · Example", url: "", text: "Example: is it merged?" };
    act(() => root.render(<NewAgent open onClose={() => {}} preset={{ forwards: [forward], prompt: "Look into it" }} key="inbox" />));
    await flush();
    const card = document.body.querySelector("[data-new-agent-forward]");
    expect(card?.textContent).toContain("Lark · Example");
    expect(card?.textContent).toContain("Example: is it merged?");
    expect(card?.textContent).toContain("转发自 Lark · Example");
    expect([...document.body.querySelectorAll("textarea")].some((t) => t.value.startsWith("Look into it"))).toBe(true);
  });
});

describe("NewAgent draft persistence under storage pressure", () => {
  it("keeps the box mounted when its prompt draft write hits a full localStorage", async () => {
    const quotaError = () => {
      const err = new Error("QuotaExceededError");
      err.name = "QuotaExceededError";
      throw err;
    };
    const original = Storage.prototype.setItem;
    const spy = vi.spyOn(Storage.prototype, "setItem").mockImplementation(function (this: Storage, key: string, value: string) {
      if (key === "draft:new-agent") quotaError();
      return original.call(this, key, value);
    });
    try {
      expect(() => act(() => root.render(<NewAgent open onClose={() => {}} preset={{ prompt: "Check this machine" }} key="quota" />))).not.toThrow();
      await flush();
      expect(localStorage.getItem("draft:new-agent")).toBeNull(); // the failed write stayed quiet, nothing half-written
      expect([...document.body.querySelectorAll("textarea")].some((t) => t.value.startsWith("Check this machine"))).toBe(true);
    } finally {
      spy.mockRestore();
    }
  });
});

describe("NewAgent Orchestrator role validation (#18756)", () => {
  it("disables Start and blocks POST /api/v1/sessions when an Orchestrator role is invalid", async () => {
    resetModelListsForTests();
    const posts: string[] = [];
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      if (init?.method === "POST" && url.includes("/api/v1/sessions")) {
        posts.push(url);
        return new Response(JSON.stringify({ session: { session_id: "s-1" } }));
      }
      if (url.includes("/model-config/purposes/")) return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      if (url.includes("/launchers/agy-work/models")) {
        return new Response(JSON.stringify({
          agent: "agy",
          models: [
            {
              id: "gemini-pro-orchestrator-neon",
              name: "Orchestrator (Neon)",
              orchestrator: { default_planner: "gemini-4-neon-high", default_executor: "claude-4" },
            },
            { id: "gemini-4-neon-high", name: "Gemini 4 Neon (High)" },
            { id: "claude-4", name: "Claude 4" },
          ],
        }));
      }
      if (url.includes("/launchers")) {
        return new Response(JSON.stringify({
          launchers: [{ name: "agy-work", agent: "agy", agent_type: "agy" }],
          tiers: [
            {
              name: "orch",
              launcher: "agy-work",
              model: "gemini-pro-orchestrator-neon",
              orchestrator: { planner: "gemini-pro-orchestrator-neon" },
              description: "Orchestrator preset",
            },
          ],
        }));
      }
      if (url.includes("/dirs?")) return new Response(JSON.stringify({ path: "/code/app", entries: [] }));
      return new Response("{}");
    }));

    localStorage.setItem("new.cwd.first", "/code/app");
    act(() => root.render(<NewAgent open onClose={() => {}} key="orch" />));
    for (let i = 0; i < 12; i++) await flush();

    const textarea = document.body.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!.call(textarea, "hello");
      textarea.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const pill = document.body.querySelector<HTMLButtonElement>('[data-testid="new-agent-model"] [data-model-pill]')!;
    expect(pill).not.toBeNull();
    act(() => pill.click());
    await act(async () => { await vi.dynamicImportSettled(); });
    for (let i = 0; i < 10; i++) await flush();
    // four-dimension picker: New Agent opens on model + effort; the presets are in the engine & channel view
    act(() => document.body.querySelector<HTMLButtonElement>('[data-panel-view="models"] [data-panel-view-toggle]')?.click());
    for (let i = 0; i < 4; i++) await flush();

    const tierRow = [...document.body.querySelectorAll<HTMLElement>("[data-panel-row]")].find((el) => el.textContent?.includes("orch"))!;
    expect(tierRow).toBeDefined();
    act(() => tierRow.click());
    for (let i = 0; i < 10; i++) await flush();

    const startBtn = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("newagent.start"))!;
    expect(startBtn.disabled).toBe(true);
    act(() => startBtn.click());
    await flush();
    expect(posts).toHaveLength(0);

    const plannerSelect = document.body.querySelector<HTMLSelectElement>('[data-testid="orchestrator-planner-model"]')!;
    expect(plannerSelect).not.toBeNull();
    act(() => {
      plannerSelect.value = "gemini-4-neon";
      plannerSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(startBtn.disabled).toBe(false);
  });
});
