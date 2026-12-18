// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { t } from "../../i18n";
import { FRESH_SESSION_EVENT, type FreshSessionChange } from "../../lib/compaction";
import { ApiError } from "../../lib/api";
import type { ItemsEvent } from "../../lib/store";
import { watchAutoFreshSegment, type AutoFreshSection } from "./AutoFreshSegmentNotice";

const { read, listen } = vi.hoisted(() => ({ read: vi.fn(), listen: vi.fn() }));
vi.mock("../../lib/conversation-switch", () => ({ conversationSwitchState: read }));
vi.mock("../../lib/store", () => ({ listenSession: listen }));

const section = { enabled: true, epoch: 3, last_auto_fresh_segment: 3, last_auto_fresh_segment_after_seq: 30 };
const switching = { ...section, switch: { phase: "active" } };
let result: AutoFreshSection | undefined;
let controller: AbortController;
const unlisten = vi.fn();

beforeEach(() => {
  read.mockReset();
  listen.mockReset().mockReturnValue(unlisten);
  unlisten.mockClear();
  controller = new AbortController();
  result = undefined;
});

afterEach(() => {
  controller.abort();
  vi.useRealTimers();
});

const watch = async () => {
  watchAutoFreshSegment({ mid: "demo", sid: "main", manager: "personal", scope: "main" }, controller.signal,
    (value) => { result = value; });
  await Promise.resolve();
};

it("only exposes a confirmed section with a valid boundary and scopes the read to its assistant", async () => {
  read.mockResolvedValueOnce({ enabled: true, epoch: 2, last_auto_fresh_segment: 2 });
  await watch();
  expect(result).toBeUndefined();
  expect(read).toHaveBeenLastCalledWith({ session_id: "main", machine_id: "demo" }, expect.any(AbortSignal), "personal");

  const { reconnected } = listen.mock.calls[0]![2];
  read.mockResolvedValueOnce(section);
  reconnected();
  await Promise.resolve();
  expect(result).toMatchObject({ ordinal: 3, afterSeq: 30 });

  read.mockResolvedValueOnce({ ...section, enabled: false });
  reconnected();
  await Promise.resolve();
  expect(result).toBeUndefined();
});

it("keeps manual and automatic dividers in order, including an empty session and a legacy duplicate", async () => {
  read.mockResolvedValueOnce({ ...section, epoch: 4, fresh_sessions: [
    { ordinal: 2, after_seq: 12, kind: "reference" },
    { ordinal: 3, after_seq: 30, kind: "auto" },
    { ordinal: 4, after_seq: 30, kind: "none" },
  ] });
  await watch();
  const labels = (oldest: number, collapsed = false) => result!.insertDivider([], oldest, result!, collapsed)
    .map((line) => {
      const div = document.createElement("div");
      if (line.kind === "auto_section") div.innerHTML = renderToStaticMarkup(line.divider);
      return div.querySelector('[role="separator"]')?.textContent;
    });
  const fresh = t("assistant-assistantchat.segment_fresh");
  expect(labels(0)).toEqual([t("assistant-assistantchat.segment_continued"),
    t("assistant-assistantchat.fresh_section_notice", { number: 3 }), fresh]);
  expect(labels(0, true)).toEqual([fresh]);
  expect(labels(32)).toEqual([]);
});

it("restores the previous section on failure and ignores events from other chats", async () => {
  read.mockResolvedValue(section);
  await watch();
  const change = (phase: FreshSessionChange["phase"], sid = "main") => window.dispatchEvent(new CustomEvent<FreshSessionChange>(
    FRESH_SESSION_EVENT, { detail: { mid: "demo", sid, manager: "personal", operation: "switch", carry: "none", epoch: 3, phase } },
  ));
  change("starting", "another");
  expect(result?.pending).toBe(false);
  change("starting");
  expect(result).toMatchObject({ pending: true, manual: { kind: "none" } });
  change("failed");
  expect(result?.manual).toBeUndefined();
  expect(result).toMatchObject({ ordinal: 3, pending: false });
});

it("refreshes an empty-section bridge under the same history and waits for acceptance", async () => {
  vi.useFakeTimers();
  const active = { enabled: true, epoch: 3, switch: { phase: "active" } };
  read.mockResolvedValueOnce({ enabled: true, epoch: 2 }).mockResolvedValueOnce(active).mockResolvedValueOnce(section);
  await watch();
  const receive: (event: ItemsEvent) => void = listen.mock.calls[0]![2].items;
  receive({ machine_id: "demo", session_id: "main", history: "chat", items: [], from_seq: 29, to_seq: 30 });
  expect(read).toHaveBeenCalledTimes(1);
  receive({ machine_id: "demo", session_id: "main", history: "chat", items: [], from_seq: 30, to_seq: 30 });
  await Promise.resolve();
  expect(result).toBeUndefined();
  await vi.advanceTimersToNextTimerAsync();
  expect(result).toMatchObject({ ordinal: 3, afterSeq: 30 });
  expect(read).toHaveBeenCalledTimes(3);
});

it("backs off and stops reading a switch that stays active", async () => {
  vi.useFakeTimers();
  read.mockResolvedValue({ enabled: true, epoch: 2, switch: { phase: "active" } });
  await watch();

  for (const [index, delay] of [2_000, 4_000, 8_000, 16_000].entries()) {
    await vi.advanceTimersByTimeAsync(delay - 1);
    expect(read).toHaveBeenCalledTimes(index + 1);
    await vi.advanceTimersByTimeAsync(1);
    expect(read).toHaveBeenCalledTimes(index + 2);
  }
  await vi.advanceTimersByTimeAsync(120_000);
  expect(read).toHaveBeenCalledTimes(5);
});

it("keeps the confirmed section through a failed read and updates it when the switch settles", async () => {
  vi.useFakeTimers();
  read.mockResolvedValueOnce(switching)
    .mockRejectedValueOnce(new TypeError("Network unavailable"))
    .mockResolvedValueOnce({ ...section, last_auto_fresh_segment: 4, last_auto_fresh_segment_after_seq: 40 });
  await watch();

  await vi.advanceTimersByTimeAsync(2_000);
  expect(result).toMatchObject({ ordinal: 3, afterSeq: 30 });
  await vi.advanceTimersByTimeAsync(4_000);
  expect(result).toMatchObject({ ordinal: 4, afterSeq: 40 });
  await vi.advanceTimersByTimeAsync(60_000);
  expect(read).toHaveBeenCalledTimes(3);
});

it("clears the confirmed section and stops retrying when access is refused", async () => {
  vi.useFakeTimers();
  read.mockResolvedValueOnce(switching)
    .mockRejectedValueOnce(new ApiError(403, "Forbidden", { code: "forbidden" }));
  await watch();

  await vi.advanceTimersByTimeAsync(2_000);
  expect(result).toBeUndefined();
  await vi.advanceTimersByTimeAsync(60_000);
  expect(read).toHaveBeenCalledTimes(2);
});

it("cancels a pending read and unsubscribes when the conversation changes", async () => {
  let resolve!: (value: typeof section) => void;
  read.mockImplementationOnce(() => new Promise((done) => { resolve = done; }));
  await watch();
  controller.abort();
  resolve(section);
  await Promise.resolve();
  expect(result).toBeUndefined();
  expect(read.mock.calls[0]![1].aborted).toBe(true);
  expect(unlisten).toHaveBeenCalledOnce();
});
