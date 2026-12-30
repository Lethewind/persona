// @vitest-environment jsdom
// The two rare lines of a transcript that come after the first screen: the engine switch and a card answer's receipt. A chat
// opened before their chunk is in, or with the network gone, keeps the line's room and the shell; the line comes later.
import { act, Component, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ENGINE_DIVIDER_HEIGHT } from "./chat/virtual/estimate";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const net = vi.hoisted(() => ({ down: false, failed: 0 }));
const orFail = vi.hoisted(() => <T,>(part: () => T): T => {
  if (!net.down) return part();
  net.failed += 1;
  throw new TypeError("Failed to fetch dynamically imported module: https://persona.example/assets/line.js");
});
vi.mock("./chat/EngineSwitchDivider", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./chat/EngineSwitchDivider")>();
  return { get EngineSwitchDivider() { return orFail(() => actual.EngineSwitchDivider); } };
});
vi.mock("./chat/CardReplyNote", async (importOriginal) => {
  const actual = await importOriginal<typeof import("./chat/CardReplyNote")>();
  return { get CardReplyNote() { return orFail(() => actual.CardReplyNote); } };
});

// What stands for PageBoundary: the shell going down shows here.
class Shell extends Component<{ children: ReactNode }, { down: boolean }> {
  state = { down: false };
  static getDerivedStateFromError() {
    return { down: true };
  }
  render() {
    return this.state.down ? <div data-testid="shell-down" /> : this.props.children;
  }
}

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  vi.resetModules();
  net.down = false;
  net.failed = 0;
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
  vi.spyOn(console, "error").mockImplementation(() => {});
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
});
const settle = async (done: () => boolean) => {
  for (let i = 0; i < 100 && !done(); i++) await act(async () => { await new Promise((r) => setTimeout(r, 20)); });
};

const divider = () => host.querySelector("[data-engine-switch]");
const note = () => host.querySelector("[data-card-reply]");
const sw = { from: "claude", to: "codex", resumed: false, text: "" };
const reply = { view: "a1/0", action: "submit", values: {}, text: "Choose B" };

async function draw(parts: typeof import("./after-paint")) {
  await act(async () => {
    root.render(
      <Shell>
        <div data-testid="chat" />
        <parts.EngineSwitchDivider sw={sw} id="x" mid="m" sid="s" />
        <parts.CardReplyNote reply={reply} attached loaded mid="m" sid="s" />
      </Shell>,
    );
  });
}

describe("the engine switch line and a card answer's receipt, prefetched after the first render", () => {
  it("draw in the same render once preloadAfterPaint has fetched them", async () => {
    const parts = await import("./after-paint");
    await parts.preloadAfterPaint();
    net.down = true;
    act(() => root.render(<Shell><parts.EngineSwitchDivider sw={sw} id="x" mid="m" sid="s" /><parts.CardReplyNote reply={reply} attached={false} loaded mid="m" sid="s" /></Shell>));
    expect(divider()).not.toBeNull();
    expect(note()).not.toBeNull();
    expect(net.failed).toBe(0);
  });

  it("keep their room and the chat when their chunk cannot be had, and draw once the browser is back online", async () => {
    net.down = true;
    const parts = await import("./after-paint");
    await draw(parts);
    await settle(() => net.failed >= 2);
    expect(host.querySelector("[data-testid=shell-down]")).toBeNull();
    expect(host.querySelector("[data-testid=chat]")).not.toBeNull();
    const [room, under] = [...host.querySelectorAll<HTMLElement>("div[aria-hidden]")];
    expect(room.style.height).toBe(`${ENGINE_DIVIDER_HEIGHT}px`);
    expect(under.className).toBe("-mt-2 h-5"); // as high as the line under its card
    expect(divider()).toBeNull();

    net.down = false;
    await act(async () => { window.dispatchEvent(new Event("online")); });
    await settle(() => divider() !== null && note() !== null);
    expect(divider()).not.toBeNull();
    expect(note()).not.toBeNull();
    expect(host.querySelectorAll("div[aria-hidden]")).toHaveLength(0);
  });
});
