// @vitest-environment jsdom
import { act } from "react";
import { createRoot } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { t } from "../../i18n";
import { FRESH_SESSION_EVENT, type FreshSessionChange } from "../../lib/compaction";
import { ApiError } from "../../lib/api";
import type { ItemsEvent } from "../../lib/store";
import type { DisplayLine, FeedItem } from "../../lib/feed";
import type { ChatLine } from "../../lib/turns";
import type { Item } from "../../lib/types";
import {
  AutoFreshSegmentNotice,
  shouldShowCollapseEarlierPill,
  watchAutoFreshSegment,
  type AutoFreshSection,
} from "./AutoFreshSegmentNotice";

const { read, listen } = vi.hoisted(() => ({ read: vi.fn(), listen: vi.fn() }));
vi.mock("../../lib/conversation-switch", () => ({ conversationSwitchState: read,
  sharedConversationSwitchState: (session: unknown, _history: unknown, signal: AbortSignal, manager?: string) => read(session, signal, manager) }));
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
  const inserted = (oldest: number, collapsed = false) => result!.insertDivider([], oldest, result!, collapsed);
  const labels = (oldest: number, collapsed = false) => inserted(oldest, collapsed)
    .map((line) => {
      const div = document.createElement("div");
      if (line.kind === "auto_section") div.innerHTML = renderToStaticMarkup(line.divider);
      return div.querySelector('[role="separator"]')?.textContent;
    });
  const fresh = t("assistant-assistantchat.segment_fresh");
  expect(labels(0)).toEqual([t("assistant-assistantchat.segment_continued"),
    t("assistant-assistantchat.fresh_section_notice", { number: 3 }), fresh]);
  expect(inserted(0).map((line) => (line.kind === "auto_section" ? line.sectionKind : undefined))).toEqual([
    "reference",
    "auto",
    "none",
  ]);
  expect(inserted(0).map((line) => {
    const div = document.createElement("div");
    if (line.kind === "auto_section") div.innerHTML = renderToStaticMarkup(line.divider);
    return div.querySelector('[role="separator"]')?.getAttribute("data-section-kind");
  })).toEqual(["reference", "auto", "none"]);
  expect(labels(0, true)).toEqual([fresh]);
  expect(labels(32)).toEqual([]);
});

const foldRow = (id: string, seq: number, through: number): DisplayLine => ({
  kind: "chat",
  id,
  line: {
    kind: "background_fold",
    id,
    item: {
      id, seq, role: "assistant", kind: "fold",
      fold: { items: 4, tools: 1, thoughts: 0, through_seq: through, through_id: `r${through}`, scope: "background", rounds: 1 },
    } as Item,
  } as ChatLine,
});

const feedRow = (id: string, at: string): DisplayLine => {
  const item: FeedItem = { id, conversation: "main", at, kind: "message", body: { text: id } };
  return { kind: "feed", id: `feed-${id}`, item };
};

const rowIds = (rows: DisplayLine[]) => rows.map((row) => (row.kind === "auto_section" ? "divider" : row.id));

it("puts a divider between per-round fold anchors and keeps a legacy merged fold visible when collapsed", async () => {
  read.mockResolvedValueOnce({
    ...section,
    fresh_sessions: [{ ordinal: 3, after_seq: 15, kind: "none" }],
  });
  await watch();
  const a = foldRow("fold-a", 10, 13);
  const b = foldRow("fold-b", 20, 23);

  expect(rowIds(result!.insertDivider([a, b], 15, result!))).toEqual(["fold-a", "divider", "fold-b"]);
  for (const oldestSeq of [15, 16]) {
    expect(rowIds(result!.insertDivider([a, b], oldestSeq, result!, true))).toEqual(["divider", "fold-b"]);
  }

  // An older hub merged A+B into one span. The boundary lies inside [seq, through_seq), so the divider goes before
  // that row and collapsed mode must retain both the divider and the row containing the new section.
  const legacy = foldRow("fold-legacy", 10, 23);
  expect(rowIds(result!.insertDivider([legacy], 15, result!, true))).toEqual(["divider", "fold-legacy"]);
});

it("places a feed card arriving after the transcript on the correct side of the divider exactly once", async () => {
  read.mockResolvedValueOnce({
    ...section,
    fresh_sessions: [{ ordinal: 3, after_seq: 15, kind: "none", started_at: "2026-12-21T10:00:15Z" }],
  });
  await watch();
  const a = foldRow("fold-a", 10, 13);
  const b = foldRow("fold-b", 20, 23);

  const earlier = feedRow("card-earlier", "2026-12-21T10:00:14Z");
  const beforeStart = result!.insertDivider([a, earlier, b], 0, result!);
  expect(rowIds(beforeStart)).toEqual(["fold-a", "feed-card-earlier", "divider", "fold-b"]);

  const onStart = feedRow("card-on-start", "2026-12-21T10:00:15Z");
  const afterArrival = result!.insertDivider([a, onStart, b], 0, result!);
  expect(rowIds(afterArrival)).toEqual(["fold-a", "divider", "feed-card-on-start", "fold-b"]);
  expect(new Set(afterArrival.map((row) => row.id)).size).toBe(afterArrival.length);

  const collapsed = result!.insertDivider([a, onStart, b], 15, result!, true);
  expect(rowIds(collapsed)).toEqual(["divider", "feed-card-on-start", "fold-b"]);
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

it("shows the collapse hint on the top notice only when expanded and attaches the inline button only to the active manual divider", async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  read.mockResolvedValue({
    ...section,
    epoch: 4,
    fresh_sessions: [
      { ordinal: 2, after_seq: 12, kind: "reference" },
      { ordinal: 3, after_seq: 20, kind: "auto" },
      { ordinal: 4, after_seq: 30, kind: "none" },
    ],
  });
  await watch();

  const onCollapse = vi.fn();
  const expandedRows = result!.insertDivider([], 0, result!, false, onCollapse);
  expect(expandedRows).toHaveLength(3);

  // Earlier manual and auto dividers stay plain separators with no inline collapse button.
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  try {
    await act(async () => {
      root.render(
        <div>
          {expandedRows.map((row) => (row.kind === "auto_section" ? <div key={row.id}>{row.divider}</div> : null))}
        </div>,
      );
    });
    const separators = [...host.querySelectorAll('[role="separator"]')];
    expect(separators.map((el) => el.textContent)).toEqual([
      t("assistant-assistantchat.segment_continued"),
      t("assistant-assistantchat.fresh_section_notice", { number: 3 }),
      t("assistant-assistantchat.segment_fresh"),
    ]);
    const collapseButtons = host.querySelectorAll<HTMLButtonElement>("[data-collapse-earlier-divider]");
    expect(collapseButtons).toHaveLength(1);
    expect(collapseButtons[0]!.closest('[role="separator"]')).toBeNull();
    expect(collapseButtons[0]!.textContent).toContain(t("assistant-assistantchat.segment_collapse"));
    await act(async () => { collapseButtons[0]!.click(); });
    expect(onCollapse).toHaveBeenCalledOnce();

    // Collapsed state removes the inline collapse button.
    const collapsedRows = result!.insertDivider([], 0, result!, true, onCollapse);
    expect(collapsedRows).toHaveLength(1);
    await act(async () => {
      root.render(<div>{collapsedRows[0]!.kind === "auto_section" ? collapsedRows[0]!.divider : null}</div>);
    });
    expect(host.querySelector("[data-collapse-earlier-divider]")).toBeNull();

    // Top AutoFreshSegmentNotice shows trailing collapse text only while expanded.
    const onToggle = vi.fn();
    await act(async () => {
      root.render(
        <AutoFreshSegmentNotice mid="demo" sid="main" manager="personal" scope="main" tailSeq={30}
          onSection={() => {}} expanded={false} onToggleExpanded={onToggle} />,
      );
    });
    const collapsedBtn = host.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")!;
    expect(collapsedBtn.getAttribute("aria-expanded")).toBe("false");
    expect(collapsedBtn.textContent).not.toContain(t("assistant-assistantchat.segment_collapse"));

    await act(async () => {
      root.render(
        <AutoFreshSegmentNotice mid="demo" sid="main" manager="personal" scope="main" tailSeq={30}
          onSection={() => {}} expanded={true} onToggleExpanded={onToggle} />,
      );
    });
    const expandedBtn = host.querySelector<HTMLButtonElement>("[data-earlier-sessions-toggle]")!;
    expect(expandedBtn.getAttribute("aria-expanded")).toBe("true");
    expect(expandedBtn.textContent).toContain(t("assistant-assistantchat.segment_earlier"));
    expect(expandedBtn.textContent).toContain(t("assistant-assistantchat.segment_collapse"));
  } finally {
    act(() => root.unmount());
    host.remove();
  }
});

it("shows the floating collapse pill only when browsing expanded earlier history in both static and virtualized lists", () => {
  const rect = (top: number, height: number): DOMRect => ({
    top, bottom: top + height, left: 0, right: 400, width: 400, height, x: 0, y: top, toJSON: () => ({}),
  });
  const scroller = document.createElement("div");
  Object.defineProperty(scroller, "clientHeight", { configurable: true, value: 600 });
  scroller.getBoundingClientRect = () => rect(0, 600);

  const topToggle = document.createElement("button");
  topToggle.setAttribute("data-earlier-sessions-toggle", "");
  const divider = document.createElement("div");
  divider.setAttribute("data-manual-boundary", "true");
  scroller.append(topToggle, divider);

  // Top toggle visible -> hide.
  topToggle.getBoundingClientRect = () => rect(12, 44);
  divider.getBoundingClientRect = () => rect(1200, 28);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller })).toBe(false);

  // Top toggle scrolled above viewport & boundary strictly below viewport -> show.
  topToggle.getBoundingClientRect = () => rect(-120, 44);
  divider.getBoundingClientRect = () => rect(700, 28);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller })).toBe(true);

  // Collapsed or search open -> hide.
  expect(shouldShowCollapseEarlierPill({ expanded: false, scroller })).toBe(false);
  expect(shouldShowCollapseEarlierPill({ expanded: true, searchOpen: true, scroller })).toBe(false);

  // Boundary enters viewport -> hide (inline divider button takes over).
  divider.getBoundingClientRect = () => rect(560, 28);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller })).toBe(false);

  // Boundary scrolled above viewport (inside new session) -> hide.
  divider.getBoundingClientRect = () => rect(-80, 28);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller })).toBe(false);

  // Virtualized list: boundary unmounted, decide from virtualizer range.
  divider.remove();
  scroller.scrollTop = 400;
  expect(shouldShowCollapseEarlierPill({
    expanded: true, scroller, boundaryRange: { start: 1200, end: 1248 },
  })).toBe(true);
  // Boundary inside viewport [400, 1000] -> hide.
  expect(shouldShowCollapseEarlierPill({
    expanded: true, scroller, boundaryRange: { start: 950, end: 998 },
  })).toBe(false);
  // Boundary above viewport -> hide.
  expect(shouldShowCollapseEarlierPill({
    expanded: true, scroller, boundaryRange: { start: 200, end: 248 },
  })).toBe(false);

  // Fallback to mounted virtual row indices, ignoring offscreen pinned rows.
  const earlierRow = document.createElement("div");
  earlierRow.setAttribute("data-virtual-row", "");
  earlierRow.setAttribute("data-virtual-index", "8");
  earlierRow.getBoundingClientRect = () => rect(100, 120);
  const pinnedTailRow = document.createElement("div");
  pinnedTailRow.setAttribute("data-virtual-row", "");
  pinnedTailRow.setAttribute("data-virtual-index", "55");
  pinnedTailRow.getBoundingClientRect = () => rect(1600, 120);
  scroller.append(earlierRow, pinnedTailRow);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller, boundaryRowIndex: 30 })).toBe(true);

  const newSessionRow = document.createElement("div");
  newSessionRow.setAttribute("data-virtual-row", "");
  newSessionRow.setAttribute("data-virtual-index", "34");
  newSessionRow.getBoundingClientRect = () => rect(240, 120);
  scroller.append(newSessionRow);
  expect(shouldShowCollapseEarlierPill({ expanded: true, scroller, boundaryRowIndex: 30 })).toBe(false);
});
