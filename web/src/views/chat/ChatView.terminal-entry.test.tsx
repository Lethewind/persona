// @vitest-environment jsdom
// The way to an Agent's terminal from its chat (#7343, #26115): on its page the terminal button switches in place.
// From a task or Agent's side panel it drills into the terminal on desktop and opens the terminal page on narrow screens.
// While the conversation is shown, the button carries the attention dot when the terminal waits on a
// dialog: herdr calls the agent blocked, or a send here was refused with dialog_open.
import { openAgentMore } from "../../test/agent-menu";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
const media = vi.hoisted(() => {
  const state = { phone: false };
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  globalThis.IntersectionObserver ??= class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } } as unknown as typeof IntersectionObserver;
  window.matchMedia = ((query: string) => ({
    get matches() { return state.phone && /max-width: (639|767|1023)px/.test(query); },
    media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  return state;
});
vi.mock("../../lib/store", async (load) => ({
  ...(await load<typeof import("../../lib/store")>()),
  listenSession: () => () => {},
}));
vi.mock("../../lib/panel", async (load) => ({ ...(await load<typeof import("../../lib/panel")>()), usePanel: () => null }));
vi.mock("../session/TerminalPanel", () => ({ TerminalPanel: ({ onUnsupported }: { onUnsupported: () => void }) => <div data-test-terminal onClick={onUnsupported} /> }));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }) }));

import { applyCompleteSessions, reset, setOutbox } from "../../lib/store";
import { closePanel, getPanel, openPanel, popPanel, subscribePanel } from "../../lib/panel";
import type { Session } from "../../lib/types";
import { initI18n, t } from "../../i18n";
import { ChatView } from "../shell/chat/ChatView";
import { SidePanel } from "../shell/overlays/SidePanel";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const row = (x: Partial<Session> = {}): Session => ({ machine_id: "mac", session_id: "s1", title: "Checks", cwd: "/code", agent: "codex", status: "idle", state: "idle", ...x }) as Session;
const settle = () => act(async () => { await new Promise((r) => setTimeout(r, 0)); });

let host: HTMLDivElement;
let root: Root;
beforeEach(async () => {
  media.phone = false;
  await initI18n("en");
  localStorage.clear();
  vi.stubGlobal("fetch", vi.fn((url: string) => Promise.resolve(new Response(JSON.stringify(String(url).includes("/items") ? { items: [], to_seq: 0 } : {}), { status: 200, headers: { "Content-Type": "application/json" } }))));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  closePanel();
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

async function open(view: React.ReactElement, session = row()) {
  act(() => applyCompleteSessions([session]));
  act(() => root.render(view));
  for (let i = 0; i < 6; i++) await settle();
}
const backToChat = () => Array.from(host.querySelectorAll("button")).find((button) => button.textContent === t("agentmenus.back_to_chat"))!;
const terminalButton = () => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("lib-terminals.terminal")}"]`);
const dot = () => terminalButton()?.parentElement?.querySelector("[data-terminal-waits]") ?? null;
const agent = { kind: "agent", mid: "mac", sid: "s1" } as const;
const agentPanel = (onClose = closePanel) => <SidePanel deps={{
  panel: getPanel,
  subscribePanel,
  narrow: media.phone,
  closeOnBack: false,
  closePanel: onClose,
  renderPanel: (current, actions) => current.kind === "agent"
    ? <ChatView mid={current.mid} sid={current.sid} panel={{ kind: "agent", onClose: actions.onClose }} />
    : null,
}} />;
async function menuItems(): Promise<string[]> {
  act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`)!.click());
  await settle();
  openAgentMore();
  const items = [...document.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')].map((x) => x.textContent ?? "");
  act(() => document.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })));
  return items;
}

it.each(["en", "zh-Hans", "ja"])("on the agent's page: localized terminal entries, no dot while nothing waits (%s)", async (lang) => {
  await initI18n(lang);
  expect(t("lib-terminals.terminal")).not.toBe("lib-terminals.terminal");
  await open(<ChatView mid="mac" sid="s1" inPage />);
  expect(terminalButton()).not.toBeNull();
  expect(dot()).toBeNull();
  // The desktop's existing toolbar button owns Terminal; the phone puts it in ⋯.
  expect((await menuItems()).some((x) => x.includes(t("lib-terminals.terminal")))).toBe(false);

  media.phone = true;
  await open(<ChatView key={`phone-${lang}`} mid="mac" sid="s1" inPage />);
  expect((await menuItems()).some((x) => x.includes(t("lib-terminals.terminal")))).toBe(true);
});

it("drills into the terminal on desktop and keeps the Agent panel in Back history", async () => {
  const router = await import("../../lib/router");
  const navigate = vi.spyOn(router, "navigate").mockImplementation(() => {});
  const onClose = vi.fn();
  try {
    openPanel(agent);
    await open(agentPanel(onClose));
    expect(terminalButton()).not.toBeNull();
    expect((await menuItems()).some((x) => x.includes(t("lib-terminals.terminal")))).toBe(false);
    act(() => terminalButton()!.click());
    expect(getPanel()).toEqual({ kind: "terminal", mid: "mac", sid: "s1" });
    expect(navigate).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
    act(() => { expect(popPanel()).toBe(true); });
    expect(getPanel()).toEqual(agent);
  } finally {
    navigate.mockRestore();
  }
});

it("the side panel's localized terminal menu item opens the terminal page and closes the panel", async () => {
  await initI18n("zh-Hans");
  media.phone = true;
  const router = await import("../../lib/router");
  const navigate = vi.spyOn(router, "navigate").mockImplementation(() => {});
  const onClose = vi.fn(closePanel);
  try {
    openPanel(agent);
    await open(agentPanel(onClose));
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.more_actions")}"]`)!.click());
    await settle();
    openAgentMore();
    const item = [...document.querySelectorAll<HTMLElement>('[role="menu"] [role="menuitem"]')]
      .find((x) => x.textContent?.includes(t("lib-terminals.terminal")));
    expect(item).toBeDefined();
    act(() => item!.click());
    expect(navigate).toHaveBeenCalledWith({ name: "session", mid: "mac", sid: "s1", view: "term" });
    expect(onClose).toHaveBeenCalledOnce();
  } finally {
    navigate.mockRestore();
  }
});

it("an agent herdr calls blocked lights the terminal button, on its page and in the panel", async () => {
  await open(<ChatView mid="mac" sid="s1" inPage />, row({ status: "blocked", state: "needs_you" }));
  expect(dot()).not.toBeNull();
  act(() => {
    openPanel(agent);
    root.render(agentPanel());
  });
  for (let i = 0; i < 6; i++) await settle();
  expect(dot()).not.toBeNull();
});

it("a send refused because a dialog has the terminal lights the terminal button", async () => {
  await open(<ChatView mid="mac" sid="s1" inPage />);
  expect(dot()).toBeNull();
  act(() => setOutbox("mac/s1", [{ id: "m1", text: "go on", images: [], at: Date.now(), state: "failed", error: "x", code: "dialog_open" }]));
  await settle();
  expect(dot()).not.toBeNull();
  const openTerminal = [...host.querySelectorAll<HTMLButtonElement>('[role="alert"] button')].find((b) => b.textContent === "Open terminal");
  expect(openTerminal).toBeDefined();
});

it("a dialog refusal offers no current-session shortcut when the chat has no terminal", async () => {
  await open(<ChatView mid="mac" sid="s1" inPage />, row({ capabilities: { read: true, terminal: false } as Session["capabilities"] }));
  act(() => setOutbox("mac/s1", [{ id: "m1", text: "go on", images: [], at: Date.now(), state: "failed", code: "dialog_open" }]));
  await settle();
  expect(host.querySelector('[role="alert"]')?.textContent).not.toContain("Open terminal");
});

it("an offline agent, or a chat that cannot show a terminal, offers none in the panel", async () => {
  openPanel(agent);
  await open(agentPanel(), row({ status: "offline", state: "offline", capabilities: { read: true, terminal: false } as Session["capabilities"] }));
  expect(terminalButton()).toBeNull();
});

it("keeps the chosen terminal mounted across a temporary inventory or session metadata gap", async () => {
  const { navigate } = await import("../../lib/router");
  act(() => navigate({ name: "session", mid: "mac", sid: "s1", view: "term" }, true));
  localStorage.setItem("persona.sessionView", JSON.stringify({ "mac/s1": "term" }));
  await open(<ChatView mid="mac" sid="s1" inPage terminalAvailable />);
  const terminal = host.querySelector("[data-test-terminal]");
  expect(terminal).not.toBeNull();
  // A failed pane inventory read used to withdraw the terminal, show chat, and discard xterm.
  act(() => root.render(<ChatView mid="mac" sid="s1" inPage terminalAvailable={false} />));
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBe(terminal);
  expect(terminal!.closest("[inert]")).toBeNull();
  // A transient history projection must not reset the view either.
  act(() => applyCompleteSessions([row({ source_kind: "codex_history", capabilities: { read: true } })]));
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBe(terminal);
  expect(terminal!.closest("[inert]")).toBeNull();
  // A failed native Codex home scan can also return an unknown row with all controls cleared.
  act(() => applyCompleteSessions([row({ status: "unknown", capabilities: { read: false, send: false, terminal: false } })]));
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBe(terminal);
  expect(terminal!.closest("[inert]")).toBeNull();
  act(() => applyCompleteSessions([row()]));
  act(() => root.render(<ChatView mid="mac" sid="s1" inPage terminalAvailable />));
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBe(terminal);
  // Choosing chat still works and retains the terminal for a quick return.
  const chat = host.querySelector<HTMLButtonElement>(`button[aria-label="${t("chat-chatview.chat")}"]`);
  expect(chat).not.toBeNull();
  act(() => chat!.click());
  await settle();
  expect(terminal!.closest("[inert]")).not.toBeNull();
});

it("keeps an explicit terminal URL on an unavailable surface for a history-only cold visit", async () => {
  const { navigate } = await import("../../lib/router");
  act(() => navigate({ name: "session", mid: "mac", sid: "s1", view: "term" }, true));
  await open(<ChatView mid="mac" sid="s1" inPage terminalAvailable={false} />,
    row({ source_kind: "codex_history", capabilities: { read: true } }));
  expect(host.querySelector("[data-test-terminal]")).toBeNull();
  expect(host.querySelector("[data-terminal-unavailable]")).not.toBeNull();
  expect(host.querySelector("[data-terminal-unavailable]")!.closest("[inert]")).toBeNull();
  act(() => applyCompleteSessions([row()]));
  act(() => root.render(<ChatView mid="mac" sid="s1" inPage terminalAvailable />));
  await settle();
  expect(host.querySelector("[data-terminal-unavailable]")).toBeNull();
  expect(host.querySelector("[data-test-terminal]")).not.toBeNull();
  expect(host.querySelector("[data-test-terminal]")!.closest("[inert]")).toBeNull();
});

it.each([false, true])("a blocked message-only session opens chat without a terminal entry (phone %s)", async (phone) => {
  media.phone = phone;
  const { navigate } = await import("../../lib/router");
  act(() => navigate({ name: "session", mid: "mac", sid: "s1", view: "term" }, true));
  await open(<ChatView mid="mac" sid="s1" inPage />, row({
    status: "blocked", state: "needs_you", capabilities: { read: true, send: true, terminal: false },
  }));
  expect(host.querySelector("[data-test-terminal]")).toBeNull();
  const fallback = host.querySelector("[data-terminal-unavailable]");
  expect(fallback?.textContent).toContain(t("chat-chatview.terminal_unsupported"));
  const back = backToChat();
  expect(back.textContent).toContain(t("agentmenus.back_to_chat"));
  act(() => back.click());
  await settle();
  expect(location.search).toContain("view=chat");
  expect(terminalButton()).toBeNull();
  expect((await menuItems()).some((x) => x.includes(t("lib-terminals.terminal")))).toBe(false);
});

it.each(["capabilities", "refusal"])("retires an open terminal when the session denies access through %s", async (source) => {
  const { navigate } = await import("../../lib/router");
  act(() => navigate({ name: "session", mid: "mac", sid: "s1", view: "term" }, true));
  await open(<ChatView mid="mac" sid="s1" inPage />);
  const terminal = host.querySelector<HTMLElement>("[data-test-terminal]")!;
  expect(terminal).not.toBeNull();
  if (source === "capabilities") {
    act(() => applyCompleteSessions([row({ capabilities: { read: true, send: true, terminal: false } })]));
  } else {
    act(() => terminal.click());
  }
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBeNull();
  expect(host.querySelector("[data-terminal-unavailable]")?.textContent).toContain(t("chat-chatview.terminal_unsupported"));
  act(() => backToChat().click());
  await settle();
  expect(location.search).toContain("view=chat");
  expect(terminalButton()).toBeNull();
});

it("keeps a refusal through inventory refreshes but lets the same session open its new terminal", async () => {
  const { navigate } = await import("../../lib/router");
  act(() => navigate({ name: "session", mid: "mac", sid: "s1", view: "term" }, true));
  const legacy = row({ host: "botmux", pane_id: "botmux:s1" });
  await open(<ChatView mid="mac" sid="s1" inPage />, legacy);
  act(() => host.querySelector<HTMLElement>("[data-test-terminal]")!.click());
  await settle();
  act(() => applyCompleteSessions([{ ...legacy, title: "Updated" }]));
  await settle();
  expect(host.querySelector("[data-test-terminal]")).toBeNull();
  act(() => backToChat().click());
  await settle();
  expect(terminalButton()).toBeNull();
  act(() => applyCompleteSessions([row({ host: "herdr", pane_id: "w1:p1", capabilities: { read: true, send: true, terminal: true } })]));
  await settle();
  expect(terminalButton()).not.toBeNull();
  act(() => terminalButton()!.click());
  await settle();
  expect(host.querySelector("[data-test-terminal]")).not.toBeNull();
});
