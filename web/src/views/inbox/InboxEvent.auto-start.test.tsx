// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false, media: query, onchange: null,
    addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});
const sent = vi.hoisted(() => ({ calls: [] as { path: string; json?: Record<string, unknown> }[] }));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { json?: Record<string, unknown> }) => {
    sent.calls.push({ path, json: init?.json });
    return Promise.resolve({ id: "i1" });
  },
}));
import { initI18n } from "../../i18n";
import type { InboxItem } from "../../lib/inbox";
import { autoStartNotice } from "../../lib/inbox-events";
import { SuggestionCard } from "./InboxEvent";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("en");
  sent.calls = [];
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

describe("auto-start agent suggestion hint", () => {
  it("renders countdown hint on kind=agent with auto_start_at while keeping Start and Reject actions", async () => {
    const future = new Date(Date.now() + 5 * 60_000).toISOString();
    const item = {
      id: "i1",
      source: "lark",
      title: "Metrics Group",
      suggestion: {
        version: 2,
        kind: "agent",
        text: "Prepare Q4 revenue breakdown",
        auto_start_at: future,
      },
    } as unknown as InboxItem;

    act(() => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    const hint = host.querySelector("[data-auto-start-hint]");
    expect(hint?.textContent).toContain("Auto-starts Agent at");

    // Start button remains available to launch immediately.
    const startBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Start");
    expect(startBtn).toBeTruthy();
    await act(async () => startBtn!.click());
    expect(sent.calls.find((c) => c.path.endsWith("/suggestion"))?.json).toMatchObject({ version: 2, action: "confirm" });

    // Reject button remains available to cancel auto-start.
    const rejectBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Reject");
    expect(rejectBtn).toBeTruthy();
    await act(async () => rejectBtn!.click());
    expect(sent.calls.filter((c) => c.path.endsWith("/suggestion")).at(-1)?.json).toMatchObject({ version: 2, action: "reject" });
  });

  it("hides countdown hint for non-agent, handback, or conversation suggestions", () => {
    const future = new Date(Date.now() + 5 * 60_000).toISOString();
    expect(autoStartNotice({ kind: "reply", auto_start_at: future })).toBe("");
    expect(autoStartNotice({ kind: "agent", handback: true, auto_start_at: future })).toBe("");
    expect(autoStartNotice({ kind: "agent", conversation: { machine_id: "m", session_id: "s" }, auto_start_at: future })).toBe("");
    expect(autoStartNotice({ kind: "agent", auto_start_at: new Date(Date.now() - 10_000).toISOString() })).toBe("Auto-starting Agent shortly");
  });

  it("explains work_hours and manual pause reasons clearly on kind=agent cards", () => {
    expect(autoStartNotice({ kind: "agent", auto_start_paused: "work_hours" })).toContain("Work hours");
    expect(autoStartNotice({ kind: "agent", auto_start_paused: "manual" })).toContain("proposal only");
    expect(autoStartNotice({ kind: "reply", auto_start_paused: "work_hours" })).toBe("");

    const item = {
      id: "i2",
      source: "lark",
      title: "Support Group",
      suggestion: {
        version: 1,
        kind: "agent",
        text: "Investigate intermittent latency",
        auto_start_paused: "work_hours",
      },
    } as unknown as InboxItem;
    act(() => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    const hint = host.querySelector("[data-auto-start-hint]");
    expect(hint?.textContent).toContain("Work hours");
    expect([...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Start")).toBeTruthy();
  });

  it("shows second-level HH:MM:SS precision for sub-minute auto_start_at deadlines", () => {
    const now = new Date(2026, 11, 11, 10, 5, 10);
    const soon = new Date(2026, 11, 11, 10, 5, 40).toISOString();
    expect(autoStartNotice({ kind: "agent", auto_start_at: soon }, now)).toContain("10:05:40");
  });
});
