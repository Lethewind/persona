// @vitest-environment jsdom
// Phase 3B (#35466): the conversation ··· menu carries the low-frequency session-only "Expand full log /
// Restore default fold" toggle. It is the one place the retired top timeline bar's escape hatch lives.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Session } from "../../lib/types";

vi.hoisted(() => {
  const g = globalThis as Record<string, unknown>;
  g.matchMedia = () => ({ matches: false, addEventListener() {}, removeEventListener() {} });
  g.ResizeObserver = class { observe() {} unobserve() {} disconnect() {} };
  g.IntersectionObserver = class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } };
});

vi.mock("./useTranscript", () => ({ useTranscript: () => ({ items: [], loading: false, error: "", hasMore: false, streaming: "" }) }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

const { Header } = await import("../shell/chat/ChatView");
const { agentMenuLayout } = await import("../AgentMenus");
const { initI18n, t } = await import("../../i18n");

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const session = { machine_id: "hub", session_id: "c1", title: "Release desk", cwd: "/code", status: "idle" } as Session;

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
};

beforeEach(async () => {
  await initI18n("en");
  await agentMenuLayout.load();
  vi.stubGlobal("fetch", vi.fn(async () => new Response("{}", { status: 200, headers: { "Content-Type": "application/json" } })));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const moreButton = () => host.querySelector<HTMLButtonElement>(`header button[aria-label="${t("chat-chatview.more_actions")}"]`);
const menuItems = () => [...document.querySelectorAll<HTMLElement>('[role="menu"] [role^="menuitem"]')];
const foldItem = () => menuItems().find((row) => row.getAttribute("data-menu-key") === "leader-view-full"
  || row.textContent?.includes(t("chat-chatview.expand_full_log"))
  || row.textContent?.includes(t("chat-chatview.restore_default_fold")));

describe("Header full-log menu toggle", () => {
  it("offers Expand full log while folded and calls onToggle", async () => {
    const onToggle = vi.fn();
    act(() => root.render(
      <Header session={session} title={session.title ?? ""} machineName="Hub" siblings={[]} onInterrupt={() => {}}
        assistant main foldLogToggle={{ fullLog: false, onToggle }} />,
    ));
    await flush();
    expect(moreButton()).not.toBeNull();
    await act(async () => moreButton()!.click());
    await flush();

    const item = foldItem();
    expect(item).toBeTruthy();
    expect(item?.textContent).toContain(t("chat-chatview.expand_full_log"));
    expect(item?.textContent).not.toContain(t("chat-chatview.restore_default_fold"));
    await act(async () => item!.click());
    expect(onToggle).toHaveBeenCalledTimes(1);
  });

  it("switches the label to Restore default fold and marks it checked while expanded", async () => {
    const onToggle = vi.fn();
    act(() => root.render(
      <Header session={session} title={session.title ?? ""} machineName="Hub" siblings={[]} onInterrupt={() => {}}
        assistant main foldLogToggle={{ fullLog: true, onToggle }} />,
    ));
    await flush();
    await act(async () => moreButton()!.click());
    await flush();

    const item = foldItem();
    expect(item).toBeTruthy();
    expect(item?.textContent).toContain(t("chat-chatview.restore_default_fold"));
    expect(item?.getAttribute("aria-checked")).toBe("true");
  });

  it("hides the toggle when folding is disabled for the conversation", async () => {
    act(() => root.render(
      <Header session={session} title={session.title ?? ""} machineName="Hub" siblings={[]} onInterrupt={() => {}} />,
    ));
    await flush();
    // Without foldLogToggle the header may still expose a ··· menu; either way the full-log entry must be absent.
    const button = moreButton();
    if (button) {
      await act(async () => button.click());
      await flush();
    }
    expect(foldItem()).toBeFalsy();
  });
});
