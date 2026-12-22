// @vitest-environment jsdom
// A kept message waiting for the current work (#29556): its line says what the conversation is doing and for how long,
// and Send now beside Delete interrupts the turn directly without asking, only where the turn can be interrupted and
// only for a message that waits for that work (not background tasks, a compaction, an away computer or a logical input).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import type { UndeliveredMessage } from "../../lib/types";

const mocks = vi.hoisted(() => ({
  remove: vi.fn<(mid: string, sid: string, m: { id: string }) => Promise<void>>(),
  ask: vi.fn<(request: { title: string; message?: string; confirmLabel: string }) => Promise<boolean>>(),
  toast: vi.fn<(msg: string, tone?: string) => void>(),
}));
vi.mock("../../lib/undelivered-actions", () => ({
  retryUndelivered: vi.fn(),
  deleteUndelivered: mocks.remove,
  stopBackgroundTasksAndSend: vi.fn(),
}));
vi.mock("./SegmentView", () => ({
  UserBubble: ({ msg }: { msg: { text: string } }) => <div data-bubble={msg.text} />,
}));
vi.mock("../../ui/atoms", () => ({ toast: mocks.toast }));
vi.mock("../../ui/confirm", () => ({ askConfirm: mocks.ask }));

const { UndeliveredBubble } = await import("./UndeliveredBubbles");

const now = Date.parse("2026-12-11T09:00:00Z");
const minutesAgo = (n: number) => new Date(now - n * 60_000).toISOString();
const busyLine = "Queued — will send when the current work finishes";
const kept: UndeliveredMessage = { id: "k1", text: "please stop waiting", at: minutesAgo(5), state: "waiting", queued: true, error: busyLine };

describe("a kept message waiting for the current work", () => {
  let host: HTMLDivElement;
  let root: Root;

  beforeEach(() => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval", "setTimeout", "clearTimeout"] });
    vi.setSystemTime(now);
    mocks.remove.mockReset();
    mocks.ask.mockReset();
    mocks.toast.mockReset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    vi.useRealTimers();
  });

  const line = () => host.querySelector('[role="status"] > span, [role="alert"] > span')!.textContent!;
  const buttons = () => [...host.querySelectorAll("button")].map((b) => b.textContent);
  const sendNow = () => host.querySelector<HTMLButtonElement>("[data-undelivered-send-now]");

  it("says what the conversation is doing and for how long, and offers Send now beside Delete", () => {
    const interrupt = vi.fn(async () => {});
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{ interrupt, activity: "Running a command", activityAt: minutesAgo(12) }} />));
    expect(line()).toBe(`${busyLine} · ${t("chat-undeliveredbubbles.wait_activity", { activity: "Running a command", duration: t("lib-format.minutes", { m: 12 }) })}`);
    expect(buttons()).toEqual([t("chat-undeliveredbubbles.send_now"), t("chat-outboxbubbles.delete")]);
    // the minutes move on with the clock
    act(() => vi.advanceTimersByTime(60_000));
    expect(line()).toContain(t("chat-undeliveredbubbles.wait_activity", { activity: "Running a command", duration: t("lib-format.minutes", { m: 13 }) }));
  });

  it("names the step alone in its first minute, and how long the message waited without a step", () => {
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{ activity: "Running a command", activityAt: minutesAgo(0) }} />));
    expect(line()).toBe(`${busyLine} · Running a command`);
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{}} />));
    expect(line()).toBe(`${busyLine} · ${t("chat-undeliveredbubbles.waited", { duration: t("lib-format.minutes", { m: 5 }) })}`);
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={{ ...kept, at: minutesAgo(0) }} />));
    expect(line()).toBe(busyLine);
  });

  it("interrupts the turn immediately without asking, and runs once however often it is tapped while in flight", async () => {
    let finish!: () => void;
    const interrupt = vi.fn(() => new Promise<void>((done) => { finish = done; }));
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{ interrupt }} />));
    act(() => { sendNow()!.click(); sendNow()!.click(); });
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(interrupt).toHaveBeenCalledTimes(1);
    expect(mocks.remove).not.toHaveBeenCalled();
    expect(sendNow()!.disabled).toBe(true);
    expect(sendNow()!.getAttribute("aria-busy")).toBe("true");
    await act(async () => finish());
    expect(sendNow()!.disabled).toBe(false);
    expect(sendNow()!.getAttribute("aria-busy")).toBe("false");
  });

  it("reports an interrupt error and re-enables Send now", async () => {
    const interrupt = vi.fn(async () => { throw new Error("hub offline"); });
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{ interrupt }} />));
    await act(async () => { sendNow()!.click(); });
    expect(mocks.ask).not.toHaveBeenCalled();
    expect(interrupt).toHaveBeenCalledTimes(1);
    expect(mocks.toast).toHaveBeenCalledWith(t("chat-undeliveredbubbles.action_failed", { error: "hub offline" }), "error");
    expect(sendNow()!.disabled).toBe(false);
    expect(sendNow()!.getAttribute("aria-busy")).toBe("false");
  });

  it("offers no Send now where the turn cannot be interrupted, and leaves the line as it is", () => {
    act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={kept} work={{ activity: "Running a command", activityAt: minutesAgo(12) }} />));
    expect(sendNow()).toBeNull();
    expect(buttons()).toEqual([t("chat-outboxbubbles.delete")]);
    expect(line()).not.toContain(t("chat-composer.interrupt"));
  });

  it("offers no Send now and no wait line on a message that does not wait for the current work", () => {
    const work = { interrupt: vi.fn(async () => {}), activity: "Running a command", activityAt: minutesAgo(12) };
    const others: [string, UndeliveredMessage, boolean?][] = [
      ["background tasks", { ...kept, blocker: "background_tasks", background_tasks_count: 1, error: "bg line" }],
      ["a compaction", kept, true],
      ["an away computer", { ...kept, queued: undefined, computer: "Studio", error: "held line" }],
      ["a logical input", { ...kept, queued: undefined, reason: "queued", error: "logical line" }],
      ["a failure", { ...kept, queued: undefined, state: "failed", error: "failed line" }],
    ];
    for (const [why, m, compacting] of others) {
      act(() => root.render(<UndeliveredBubble mid="m" sid="s" m={m} compacting={compacting} work={work} />));
      expect(sendNow(), why).toBeNull();
      expect(line(), why).not.toContain("Running a command");
    }
    expect(work.interrupt).not.toHaveBeenCalled();
  });
});
