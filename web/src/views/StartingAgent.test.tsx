// @vitest-environment jsdom
// The page of an agent being started names its launcher by the provider's display name, the startup ID in the line's
// tooltip (#5029); an rc alias reads as before. The field to change it on a failed start keeps the startup ID.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../i18n";
import { setToken } from "../lib/api";
import { getState } from "../lib/store";
import type { AgentLaunch } from "../lib/new-agent";

vi.mock("../lib/store", async (original) => ({
  ...(await original<typeof import("../lib/store")>()),
  useStore: (select: (s: { machines: { id: string; name: string }[] }) => unknown) => select({ machines: [{ id: "mac", name: "Mac" }] }),
}));

import { forgetProviderNames } from "../lib/provider-names";
import { StartingAgent } from "./StartingAgent";

// the app's own confirmation (#18014)
const askConfirm = vi.hoisted(() => vi.fn(async (_request: { title: string; message?: string; confirmLabel: string }) => false));
vi.mock("../ui/confirm", () => ({ askConfirm }));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const launch = (o: Partial<AgentLaunch>): AgentLaunch => ({
  id: "l1", machineId: "mac", cwd: "/code/app", launcher: "", text: "", attachments: [], phase: "failed", error: "busy", uploaded: {},
  startOpId: "o1", startPromptOpId: "o2", messageId: "m1", ...o,
});
let host: HTMLDivElement;
let root: Root;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const line = () => host.querySelector<HTMLElement>("header p")!;

beforeEach(() => {
  forgetProviderNames();
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ providers: [{ id: "launcher.relay-example-com", name: "我的中转 站", kind: "launcher" }] }), { status: 200 })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  vi.useRealTimers();
  getState().launches = {};
});

describe("starting an agent", () => {
  it("names a provider by its display name, its ID in the tooltip; the field keeps the ID", async () => {
    act(() => root.render(<StartingAgent launch={launch({ launcher: "relay-example-com", model: "glm-5" })} />));
    await flush();
    expect(line().textContent).toBe("Mac · /code/app · 我的中转 站 · glm-5");
    expect(line().title).toBe("Mac · /code/app · 我的中转 站 (relay-example-com) · glm-5");
    expect(host.querySelector("input")!.value).toBe("relay-example-com");
  });

  it("opens a picture going with the first message full size, and Esc leaves the failed start as it was (#26878)", async () => {
    vi.stubGlobal("ResizeObserver", class { observe() {} unobserve() {} disconnect() {} });
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    const picture = { id: "p", name: "shot.png", mime: "image/png", file: new File(["x"], "shot.png", { type: "image/png" }), url: "blob:shot" };
    const notes = { id: "d", name: "notes.txt", mime: "text/plain", file: new File(["x"], "notes.txt") };
    const opener = (name: string) => document.querySelector<HTMLButtonElement>(`button[aria-label="${t("ui-viewableattachmenttray.open", { name })}"]`);
    const viewer = () => document.querySelector<HTMLElement>("[role=dialog][data-viewer-backdrop]");
    act(() => root.render(<StartingAgent launch={launch({ attachments: [picture, notes] })} />));
    await flush();
    expect(opener("notes.txt")).toBeNull();
    await act(async () => opener("shot.png")!.click());
    await act(async () => { await vi.dynamicImportSettled(); });
    await flush();
    expect(viewer()?.querySelector('img[src="blob:shot"]')).not.toBeNull();
    await act(async () => void document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    expect(viewer()).toBeNull();
    expect(host.querySelectorAll("[data-attachment-id]")).toHaveLength(2);
    expect([...host.querySelectorAll("button")].some((b) => b.textContent?.includes(t("startingagent.retry")))).toBe(true);
  });

  it("names an rc alias by its ID, with no tooltip", async () => {
    act(() => root.render(<StartingAgent launch={launch({ launcher: "cc_glm" })} />));
    await flush();
    expect(line().textContent).toBe("Mac · /code/app · cc_glm");
    expect(line().hasAttribute("title")).toBe(false);
  });

  it("discards a definitively failed start, and never offers that while the hub may already have started one", async () => {
    const item = launch({ text: "unsent" });
    getState().launches[item.id] = item;
    act(() => root.render(<StartingAgent launch={item} />));
    await flush();
    expect(host.textContent).toContain(t("startingagent.discard_hint"));
    const dismiss = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("startingagent.discard"))!;
    act(() => dismiss.click());
    expect(getState().launches[item.id]).toBeUndefined();
    act(() => root.render(<StartingAgent launch={launch({ id: "u1", uncertain: true })} />));
    await flush();
    expect([...host.querySelectorAll<HTMLButtonElement>("button")].some((b) => b.textContent?.trim() === t("startingagent.discard"))).toBe(false);
  });
});

const typeRetry = (input: HTMLInputElement | HTMLTextAreaElement, value: string) => act(() => {
  const prototype = input.tagName === "TEXTAREA" ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  Object.getOwnPropertyDescriptor(prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
});
async function retryFixture(overrides: Partial<AgentLaunch> = {}, lostReply = false) {
  setToken("synthetic-retry-owner");
  const item = launch({ launcher: "work", text: "Original task", agentType: "traex", inlinePrompt: true, host: "herdr", ...overrides });
  getState().launches[item.id] = item;
  let attempts = 0;
  const fetcher = vi.fn(async (url: string, _init: RequestInit = {}) => {
    if (url.endsWith("/sessions")) {
      if (lostReply && attempts++ === 0) throw new TypeError("Synthetic lost reply");
      return new Response(JSON.stringify({ session: { machine_id: "mac", session_id: "synthetic-started", agent: item.agentType, status: "idle" } }), { status: 200 });
    }
    return new Response(JSON.stringify({ providers: [] }), { status: 200 });
  });
  vi.stubGlobal("fetch", fetcher);
  act(() => root.render(<StartingAgent launch={item} />));
  await flush();
  return { item, fetcher, starts: () => fetcher.mock.calls.filter(([url]) => url.endsWith("/sessions")) };
}
const retry = async (fixture: Awaited<ReturnType<typeof retryFixture>>, count = 1) => {
  const button = [...host.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === t("startingagent.retry"))!;
  act(() => button.click());
  // Delivery is loaded on intent; wait for that module and its request instead of assuming a fixed microtask count.
  await act(async () => vi.waitFor(() => expect(fixture.starts()).toHaveLength(count)));
  await flush();
};

it.each(["launcher", "empty text"])("retires captured TRAE CLI startup when editing %s (#1842)", async (edit) => {
  const fixture = await retryFixture();
  if (edit === "launcher") typeRetry(host.querySelector("input")!, "claude");
  else typeRetry(host.querySelector("textarea")!, " ");
  await retry(fixture);
  expect(fixture.starts()).toHaveLength(1);
  const body = JSON.parse(fixture.starts()[0][1]!.body as string);
  expect(body).toMatchObject({ async: true, host: "herdr" });
  expect(body).not.toHaveProperty("agent_type");
  expect(body).not.toHaveProperty("prompt");
  expect(getState().launches[fixture.item.id].agentType).toBeUndefined();
});

it("retries the same valid TRAE CLI snapshot inline without an ordinary first message", async () => {
  const fixture = await retryFixture();
  await retry(fixture);
  expect(fixture.starts()).toHaveLength(1);
  const body = JSON.parse(fixture.starts()[0][1]!.body as string);
  expect(body).toMatchObject({ launcher: "work", agent_type: "traex", host: "herdr", prompt: "Original task" });
  expect(body).not.toHaveProperty("async");
  expect(fixture.fetcher.mock.calls.filter(([url]) => url.endsWith("/messages"))).toHaveLength(0);
});

it("preserves Codex's optional empty inline retry", async () => {
  const fixture = await retryFixture({ agentType: "codex", text: "" });
  await retry(fixture);
  const body = JSON.parse(fixture.starts()[0][1]!.body as string);
  expect(body).toMatchObject({ agent_type: "codex" });
  expect(body).not.toHaveProperty("async");
  expect(body).not.toHaveProperty("prompt");
});

it("keeps a repeat-only TRAE CLI target locked", async () => {
  const fixture = await retryFixture({ repeatOnly: true });
  expect(host.querySelector("input")).toBeNull();
  expect(host.querySelector("textarea")).toBeNull();
  await retry(fixture);
  const body = JSON.parse(fixture.starts()[0][1]!.body as string);
  expect(body).toMatchObject({ launcher: "work", agent_type: "traex", prompt: "Original task" });
});

it("keeps an uncertain target without dispatch when confirmation is declined", async () => {
  askConfirm.mockClear();
  askConfirm.mockResolvedValueOnce(false);
  const fixture = await retryFixture({ uncertain: true });
  expect(host.querySelector("input")).toBeNull();
  await retry(fixture, 0);
  expect(fixture.starts()).toHaveLength(0);
  expect(askConfirm).toHaveBeenCalledOnce();
  expect(askConfirm.mock.calls[0][0].confirmLabel).not.toBe("");
  expect(getState().launches[fixture.item.id].agentType).toBe("traex");
});

it("replays an inline TRAE CLI attempt with the same operation and payload after a gap", async () => {
  vi.useFakeTimers();
  const fixture = await retryFixture({ startPromptOpId: "00000000-1111-4000-8000-000000000002" }, true);
  await retry(fixture);
  await act(async () => vi.advanceTimersByTimeAsync(500));
  const starts = fixture.starts();
  expect(starts).toHaveLength(2);
  expect(starts[0][1]!.body).toBe(starts[1][1]!.body);
  expect(new Headers(starts[0][1]!.headers).get("X-Persona-Op-Id")).toBe("00000000-1111-4000-8000-000000000002");
  expect(new Headers(starts[1][1]!.headers).get("X-Persona-Op-Id")).toBe("00000000-1111-4000-8000-000000000002");
  expect(fixture.fetcher.mock.calls.filter(([url]) => url.endsWith("/messages"))).toHaveLength(0);
});

it("retries a refused folder with the edited directory and the original draft", async () => {
  const deliver = vi.fn();
  const failed = launch({ text: "Draft", correctFolder: true, workspaceId: "old", desktopProjectId: "stale" });
  let live = failed;
  const put = vi.fn((updated: AgentLaunch) => { live = updated; });
  await act(async () => root.render(<StartingAgent launch={failed} deps={{ getLaunch: () => live, putLaunch: put, deliverLaunch: deliver }} />));
  await flush();
  const folder = host.querySelector<HTMLInputElement>('input[aria-label="' + t("newagent.folder") + '"]');
  expect(folder?.value).toBe(failed.cwd);
  const retry = () => [...host.querySelectorAll("button")].find((b) => b.textContent === t("startingagent.retry"))!;
  const edit = async (value: string) => act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(folder, value);
    folder!.dispatchEvent(new Event("input", { bubbles: true }));
  });
  await edit("relative");
  expect(retry().disabled).toBe(true);
  await edit("/work/next");
  await act(async () => retry().click());
  expect(put.mock.calls[0]?.[0]).toMatchObject({ cwd: "/work/next", workspaceId: undefined, desktopProjectId: undefined, text: "Draft" });
  expect(deliver).toHaveBeenCalledTimes(1);
});

it("sends a corrected path through the store and delivery module once", async () => {
  const fixture = await retryFixture({ agentType: "codex", correctFolder: true, workspaceId: "previous", desktopProjectId: "old" });
  typeRetry(host.querySelector<HTMLInputElement>('input[aria-label="' + t("newagent.folder") + '"]')!, "/work/recovered");
  await retry(fixture);
  const body = JSON.parse(fixture.starts()[0][1]!.body as string);
  expect(body).toMatchObject({ cwd: "/work/recovered", prompt: "Original task" });
  expect(body).not.toHaveProperty("workspace_id");
  expect(body).not.toHaveProperty("desktop_project_id");
  expect(fixture.starts()).toHaveLength(1);
});
