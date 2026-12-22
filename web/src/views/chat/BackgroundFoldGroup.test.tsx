// @vitest-environment jsdom
import { act, createRef } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { currentLanguage, initI18n } from "../../i18n";
import { lineOfItem } from "../../lib/chat-search";
import { displayLines, type DisplayLine, type FeedItem } from "../../lib/feed";
import { splitBackgroundActivity } from "../../lib/quiet-activity";
import { reset } from "../../lib/store";
import { emptyTaskIndex } from "../../lib/tasks";
import { chatLines } from "../../lib/turns";
import type { Item } from "../../lib/types";
import { groupAssistantLines, isSettledDispatchedFeed, type BackgroundFoldEntry, type BackgroundFoldLine, type FoldGroupLines, type ServerBackgroundFoldLine } from "../assistant/Handoff";
import type { Todo } from "../../lib/todos";
import { ChatContext } from "./chat-context";
import { BackgroundFoldGroup, countBackgroundGroup, summarizeBackgroundGroup } from "./BackgroundFoldGroup";
import type { ExpandedBackgroundFold } from "./useTranscript";
import { forgetExpanded } from "./expanded";
import { forgetReveals, revealItem, undoReveals } from "./search-reveal";
import { VirtualTranscriptRows } from "./virtual/VirtualTranscriptRows";
import type { VirtualTranscriptController, VirtualTranscriptRow } from "./virtual/types";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
window.matchMedia ??= ((media: string) => ({
  matches: false, media, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false,
})) as typeof window.matchMedia;

const at = (iso: string) => iso;
const supervisionInput = (id: string, seq: number, ts: string): Item => ({
  id, seq, ts, role: "user", kind: "text",
  // i18n-ignore: fixed synthetic supervision protocol marker
  text: '📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\nInspect fictional task.',
  source: { kind: "supervision" },
});
const relayInput = (id: string, seq: number, ts: string, title = "Release desk"): Item => ({
  id, seq, ts, role: "user", kind: "text",
  text: `<persona-context kind="context" title="来自对话「${title}」" url="">\n这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n</persona-context>\nFictional relay update.`,
  source: { kind: "conversation", conversation_id: "side-1", title },
});
const answer = (id: string, seq: number, ts: string, text: string): Item => ({
  id, seq, ts, role: "assistant", kind: "text", text,
});
const ownerMsg = (id: string, seq: number, ts: string, text: string): Item => ({
  id, seq, ts, role: "user", kind: "text", text, client_msg_id: `owner-${seq}`,
});

function buildFoldLines(items: Item[], opts: { live?: boolean } = {}): BackgroundFoldLine[] {
  return chatLines(items, { background: true, main: true, pushGrading: true, live: opts.live })
    .filter((l): l is BackgroundFoldLine => l.kind === "supervision" && l.foldCategory !== undefined);
}

const origLang = currentLanguage();
let host: HTMLDivElement;
let root: Root;

beforeEach(async () => {
  await initI18n("zh-Hans");
  forgetExpanded();
  forgetReveals();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  forgetExpanded();
  forgetReveals();
  reset();
  vi.useRealTimers();
  await initI18n(origLang);
});

function renderGroup(
  lines: FoldGroupLines,
  opts: {
    scope?: string;
    id?: string;
    entries?: readonly BackgroundFoldEntry[];
    feedByLine?: ReadonlyMap<string, readonly FeedItem[]>;
    expandBackgroundFold?: (fold: Item, options?: { continueFrom?: number }) => Promise<ExpandedBackgroundFold | null>;
    backgroundFoldCache?: ReadonlyMap<string, ExpandedBackgroundFold>;
  } = {},
) {
  const scope = opts.scope ?? "mac/s1:";
  const id = opts.id ?? lines[0]?.id ?? opts.entries?.[0]?.id ?? "group-1";
  act(() => root.render(
    <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope }}>
      <BackgroundFoldGroup
        id={id}
        lines={lines}
        entries={opts.entries}
        feedByLine={opts.feedByLine}
        mid="mac"
        sid="s1"
        expandFold={async () => {}}
        expandBackgroundFold={opts.expandBackgroundFold}
        backgroundFoldCache={opts.backgroundFoldCache}
      />
    </ChatContext.Provider>,
  ));
}

const toggleBtn = () => host.querySelector<HTMLButtonElement>('[data-testid="background-fold-toggle"]')!;

describe("BackgroundFoldGroup", () => {
  const threeRoundItems: Item[] = [
    supervisionInput("s1-u#0", 1, at("2026-12-08T09:10:00Z")),
    { id: "s1-tu#0", seq: 2, ts: at("2026-12-08T09:10:02Z"), role: "assistant", kind: "tool_use", tool_use_id: "c1", tool_name: "Read", tool_input: { file_path: "/tmp/fictional.txt" } },
    { id: "s1-tr#0", seq: 3, ts: at("2026-12-08T09:10:03Z"), role: "user", kind: "tool_result", tool_use_id: "c1", text: "ok" },
    answer("s1-a#0", 4, at("2026-12-08T09:10:10Z"), "First supervision conclusion."),
    supervisionInput("s2-u#0", 5, at("2026-12-08T09:20:00Z")),
    answer("s2-a#0", 6, at("2026-12-08T09:20:05Z"), "Second supervision conclusion."),
    relayInput("r1-u#0", 7, at("2026-12-08T09:30:00Z")),
    answer("r1-a#0", 8, at("2026-12-08T09:30:12Z"), "Relay sync archived."),
  ];

  it("stays collapsed by default with zero expanded DOM nodes and restrained single-line summary", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    expect(foldLines).toHaveLength(3);
    const feed: FeedItem[] = [{ id: "f-routed", kind: "routed", conversation: "s1", at: at("2026-12-08T09:10:05Z"), body: { from: "assistant", text: "Routed internal note" } }];
    const split = splitBackgroundActivity(foldLines, feed);
    const feedByLine = new Map(split.activity.map((e) => [e.line.id, e.feed]));

    renderGroup(foldLines, { feedByLine });

    const btn = toggleBtn();
    expect(btn.getAttribute("aria-expanded")).toBe("false");
    expect(btn.className).toContain("touch-hit");
    expect(btn.className).toContain("pointer-coarse:min-h-11");
    expect(btn.className).toContain("text-ink-3");
    expect(btn.textContent).toContain("后台汇报 · 3 条（督办 2 · 对话同步 1）");
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();
    expect(host.querySelector("[data-supervision]")).toBeNull();
    expect(host.textContent).not.toContain("First supervision conclusion.");
    expect(host.textContent).not.toContain("Relay sync archived.");
    expect(host.textContent).not.toContain("Routed internal note");

    // Single round and running round summaries + en/ja localization
    const single = buildFoldLines([relayInput("only-u#0", 1, at("2026-12-08T09:40:00Z")), answer("only-a#0", 2, at("2026-12-08T09:40:05Z"), "Done")]);
    expect(summarizeBackgroundGroup(single)).toBe("后台汇报 · 对话同步");
    const running: BackgroundFoldLine[] = [...foldLines, { ...single[0]!, id: "live-round", live: true }];
    expect(summarizeBackgroundGroup(running)).toBe("后台处理中 · 4 条汇报");
    renderGroup(running);
    expect(host.querySelector('[data-shape="arc"]')).not.toBeNull();

    await initI18n("en");
    expect(summarizeBackgroundGroup(foldLines)).toBe("Background reports · 3 (Supervision 2 · Conversation sync 1)");
    expect(summarizeBackgroundGroup(single)).toBe("Background report · Conversation sync");
    expect(summarizeBackgroundGroup(running)).toBe("Working in the background · 4 reports");

    await initI18n("ja");
    expect(summarizeBackgroundGroup(foldLines)).toBe("バックグラウンド報告 · 3件（進捗チェック 2 · 会話同期 1）");
    expect(summarizeBackgroundGroup(single)).toBe("バックグラウンド報告 · 会話同期");
    expect(summarizeBackgroundGroup(running)).toBe("バックグラウンド処理中 · 4件の報告");
  });

  it("shows that supervision has recorded progress when another segment starts in the same round", () => {
    const input = supervisionInput("input#0", 1, "2026-12-08T09:50:00Z");
    const runningSingle: BackgroundFoldLine = { ...buildFoldLines([input])[0]!, live: true };
    renderGroup([runningSingle]);
    act(() => toggleBtn().click());
    const row = () => host.querySelector('[data-supervision="running"]');
    expect(row()?.textContent).toContain("正在后台处理…");

    const progressed: BackgroundFoldLine = {
      ...buildFoldLines([
        input,
        answer("progress#0", 2, "2026-12-08T09:50:10Z", "The first check is complete."),
        { id: "wake#-1", seq: 3, ts: "2026-12-08T09:50:20Z", role: "system", kind: "notice", wake: true, text: "Background task updated" },
        { id: "t1#0", seq: 4, ts: "2026-12-08T09:50:21Z", role: "assistant", kind: "tool_use", tool_use_id: "running", tool_name: "Read" },
      ])[0]!,
      live: true,
    };
    renderGroup([progressed]);

    expect(host.querySelectorAll("[data-supervision]")).toHaveLength(1);
    expect(row()?.textContent).toContain("已有进展");
    expect(row()?.textContent).not.toContain("The first check is complete.");
  });

  it("expands on click to reveal all rounds, feed cards and tool steps, then collapses cleanly on second click", async () => {
    vi.useFakeTimers();
    const foldLines = buildFoldLines(threeRoundItems);
    const feed: FeedItem[] = [{ id: "f-routed", kind: "routed", conversation: "s1", at: at("2026-12-08T09:10:05Z"), body: { from: "assistant", text: "Routed internal note" } }];
    const split = splitBackgroundActivity(foldLines, feed);
    const feedByLine = new Map(split.activity.map((e) => [e.line.id, e.feed]));

    renderGroup(foldLines, { feedByLine });
    act(() => toggleBtn().click());

    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    const body = host.querySelector("[data-background-fold-body]");
    expect(body).not.toBeNull();
    expect(host.querySelectorAll("[data-background-fold-item]")).toHaveLength(3);
    expect(host.querySelector('[data-activity-feed="routed"]')).not.toBeNull();

    // Open the first inner SupervisionLine to verify full reply and collapsed tool steps (2.3 rule preserved)
    await act(async () => {
      host.querySelector<HTMLButtonElement>("[data-supervision] > button")!.click();
      await vi.dynamicImportSettled();
    });
    expect(host.querySelector("[data-answer]")?.textContent).toBe("First supervision conclusion.");
    expect(host.querySelector('[data-work-group] > button')?.getAttribute("aria-expanded")).toBe("false");

    // Second click collapses and lazy body unmounts after Collapse settles
    act(() => toggleBtn().click());
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
    act(() => { vi.advanceTimersByTime(500); });
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();
  });

  it("shows readable one-line outcomes and reserves accent mentions for supervision roles", () => {
    const time = at("2026-12-08T09:30:00Z");
    const lines = buildFoldLines([
      supervisionInput("s1-u#0", 1, time),
      { id: "s1-tu#0", seq: 2, role: "assistant", kind: "tool_use", tool_use_id: "c1", tool_name: "supervision_finish", tool_input: { visibility: "silent", summary: "**Recorded** [PR #42](https://example.com/pull/42)" } },
      { id: "s1-tr#0", seq: 3, role: "user", kind: "tool_result", tool_use_id: "c1", text: '{"visibility":"silent"}' },
      supervisionInput("s2-u#0", 4, time),
      { id: "s2-tu#0", seq: 5, role: "assistant", kind: "tool_use", tool_use_id: "c2", tool_name: "task_review", tool_input: { verdict: "accepted" } },
      { id: "s2-tr#0", seq: 6, role: "user", kind: "tool_result", tool_use_id: "c2", text: '{"background":true,"task_title":"Release notes"}' },
      { id: "n-u#0", seq: 7, role: "user", kind: "text", text: "Internal notice", source: { kind: "notice", title: "Persona" } },
      answer("n-a#0", 8, time, "**Update published.**"),
    ]);
    expect(lines).toHaveLength(3);
    renderGroup(lines);
    expect(toggleBtn().textContent).toContain("后台汇报 · 3 条（督办 2 · 任务通知 1）");
    act(() => toggleBtn().click());

    const headers = [...host.querySelectorAll<HTMLButtonElement>("[data-supervision] > button")];
    expect(headers.map((row) => row.textContent)).toEqual([
      "@督办巡检 · Recorded PR #42", "@督办巡检 · 已验收：Release notes", "任务通知 · Update published.",
    ]);
    expect(headers.every((row) => row.classList.contains("pointer-coarse:min-h-11"))).toBe(true);
    expect(headers[0].querySelector("span.bg-accent-tint")?.textContent).toBe("@督办巡检");
    expect(headers[2].querySelector("span.bg-inset")?.textContent).toBe("任务通知");
    expect(host.textContent).not.toContain("@Persona");
    expect(host.querySelector("[data-supervision-trace]")).toBeNull();
  });

  it("mounts an offscreen group for a reveal issued before the window mounts and releases each member pin separately", async () => {
    const lines = buildFoldLines(threeRoundItems);
    const owner = lineOfItem(lines, threeRoundItems, "r1-a#0");
    expect(owner).toBe(lines[2]!.id);
    const controller = createRef<VirtualTranscriptController>();
    const rows: VirtualTranscriptRow[] = Array.from({ length: 60 }, (_, i) => ({ key: String(i), estimate: 120, node: null }));
    const id = lines[0]!.id;
    rows[30] = {
      key: id, members: lines, kind: "background_group",
      node: <BackgroundFoldGroup id={id} lines={lines} mid="mac" sid="s1" expandFold={async () => {}} />,
    };
    const scope = "mac/s1:";
    const draw = (revealLineId?: string) => root.render(
      <ChatContext.Provider value={{ tasks: emptyTaskIndex(), subagents: [], scope }}>
        <VirtualTranscriptRows rows={rows} scroller={host} controllerRef={controller}
          measurements={{ sessionKey: "mac/s1", widthBucket: 20 }} revealLineId={revealLineId} />
      </ChatContext.Provider>,
    );
    revealItem(scope, "r1-a#0");
    await act(async () => draw(owner));
    await act(async () => { await vi.dynamicImportSettled(); });
    const virtual = controller.current!;
    expect(lines.map((line) => virtual.indexOfLine(line.id))).toEqual([30, 30, 30]);
    expect(virtual.offsetOfLine(owner!)).toBeGreaterThan(0);
    expect(virtual.mountedElement(owner!)).toBe(virtual.mountedElement(id));
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector(`[data-line="${owner}"]`)?.textContent).toContain("Relay sync archived.");
    await act(async () => { undoReveals(); draw(); });
    // Expanded controls retain their own pin until the observer sees the disclosure close.
    await act(async () => { await new Promise(requestAnimationFrame); });
    expect(host.querySelector("[data-background-fold-group]")).toBeNull();
    await act(async () => virtual.pinLine(lines[1]!.id));
    expect(virtual.isMounted(owner!)).toBe(true);
    await act(async () => { virtual.pinLine(owner!); virtual.unpinLine(lines[1]!.id); });
    expect(virtual.isMounted(id)).toBe(true);
    await act(async () => virtual.unpinLine(owner!));
    expect(virtual.isMounted(id)).toBe(false);
  });

  it("auto-expands via useReveal on in-chat search hit and closes on undoReveals", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    renderGroup(foldLines, { scope: "mac/s1:" });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Different scope must not expand this group
    act(() => { revealItem("mac/other:", "r1-a#0"); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Matching scope + hidden item id opens group and inner SupervisionLine
    await act(async () => {
      revealItem("mac/s1:", "r1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-background-fold-body]")).not.toBeNull();
    expect(host.textContent).toContain("Relay sync archived.");

    // undoReveals closes it back
    act(() => { undoReveals(); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
  });

  it("isolates expansion state per scope and guards against ABA session-switch and unmount races", async () => {
    const foldLines = buildFoldLines(threeRoundItems);
    const id = foldLines[0]!.id;

    // Open in session A via user click
    renderGroup(foldLines, { scope: "mac/sessionA:", id });
    act(() => toggleBtn().click());
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Switch to session B with identical group id -> must be collapsed (zero cross-session leak)
    renderGroup(foldLines, { scope: "mac/sessionB:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");

    // Trigger reveal in session B -> opens B and registers undo bound to B's generation
    await act(async () => {
      revealItem("mac/sessionB:", "s1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // ABA switch: B -> A -> B (without calling undoReveals in between)
    renderGroup(foldLines, { scope: "mac/sessionA:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    renderGroup(foldLines, { scope: "mac/sessionB:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Firing the stale undo from the earlier B mount must NOT clobber the re-entered B generation
    act(() => { undoReveals(); });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");

    // Unmount cleanup: reveal on fresh scope C, unmount, then fire undoReveals -> no error and no state clobber
    renderGroup(foldLines, { scope: "mac/sessionC:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("false");
    await act(async () => {
      revealItem("mac/sessionC:", "s1-a#0");
      await vi.dynamicImportSettled();
    });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
    await act(async () => root.unmount());
    expect(() => act(() => { undoReveals(); })).not.toThrow();
    // Re-create root and verify C stayed true (unmounted undo did not mutate C's persisted state)
    root = createRoot(host);
    renderGroup(foldLines, { scope: "mac/sessionC:", id });
    expect(toggleBtn().getAttribute("aria-expanded")).toBe("true");
  });
});

describe("groupAssistantLines background coalescing across empty day dividers", () => {
  it("merges consecutive background rounds across an empty calendar day without leaving an orphan day divider", () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-11-01T10:00:00Z"), "Day 1 request"),
      answer("a1#0", 2, at("2026-11-01T10:00:10Z"), "Day 1 reply"),
      supervisionInput("bg1#0", 3, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 4, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 5, at("2026-11-02T10:00:00Z")),
      answer("bg2-a#0", 6, at("2026-11-02T10:00:10Z"), "Bg 2"),
      ownerMsg("u2#0", 7, at("2026-11-03T10:00:00Z"), "Day 3 request"),
      answer("a2#0", 8, at("2026-11-03T10:00:10Z"), "Day 3 reply"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    const disp = displayLines(lines, []);
    const grouped = groupAssistantLines(disp);
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "chat",
      "bg:2",
      "day-2026-11-03",
      "chat",
    ]);
  });

  it("preserves the bridged day divider when visible owner content follows on that same day", () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-11-01T10:00:00Z"), "Day 1 request"),
      answer("a1#0", 2, at("2026-11-01T10:00:10Z"), "Day 1 reply"),
      supervisionInput("bg1#0", 3, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 4, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 5, at("2026-11-02T08:00:00Z")),
      answer("bg2-a#0", 6, at("2026-11-02T08:00:10Z"), "Bg 2"),
      ownerMsg("u2#0", 7, at("2026-11-02T10:00:00Z"), "Day 2 request"),
      answer("a2#0", 8, at("2026-11-02T10:00:10Z"), "Day 2 reply"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    const grouped = groupAssistantLines(displayLines(lines, []));
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "chat",
      "bg:2",
      "day-2026-11-02",
      "chat",
    ]);
  });

  it("drops a trailing empty day divider after coalesced tail background rounds and splits on visible cards", () => {
    const items: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-11-01T15:00:00Z")),
      answer("bg1-a#0", 2, at("2026-11-01T15:00:10Z"), "Bg 1"),
      relayInput("bg2#0", 3, at("2026-11-02T09:00:00Z")),
      answer("bg2-a#0", 4, at("2026-11-02T09:00:10Z"), "Bg 2"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    const grouped = groupAssistantLines(displayLines(lines, []));
    expect(grouped.map((g) => (g.kind === "day" ? g.id : g.kind === "background_group" ? `bg:${g.lines.length}` : g.kind))).toEqual([
      "day-2026-11-01",
      "bg:2",
    ]);

    // A visible decision/message feed card between background rounds keeps two distinct groups
    const card: FeedItem = { id: "card-1", conversation: "s1", at: at("2026-11-01T18:00:00Z"), kind: "message", body: { text: "Needs decision" } };
    const splitByCard = groupAssistantLines(displayLines(lines, [card]));
    expect(splitByCard.filter((g) => g.kind === "background_group")).toHaveLength(2);

    // Legacy supervision lines without foldCategory stay ordinary chat rows
    const legacy = chatLines([supervisionInput("leg#0", 1, at("2026-11-01T15:00:00Z")), answer("leg-a#0", 2, at("2026-11-01T15:00:10Z"), "Ok")], { main: false });
    const legacyDisp: DisplayLine[] = [{ kind: "chat", id: legacy[0]!.id, line: legacy[0]! }];
    expect(groupAssistantLines(legacyDisp)).toEqual(legacyDisp);
  });
});

describe("groupAssistantLines coalescing automated feed notices and auto-section dividers (#34981)", () => {
  const inboxForward = (id: string, ts: string, status = "forwarded"): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "routed",
    ref: "todo-1",
    body: {
      from: "assistant",
      todo_forward_status: status,
      inbox_item: `github:${id}`,
      text: `Inbox auto-forward (${status}): https://example.com/pr/1 from CI (github:${id})`,
    },
  });
  const prEventRouted = (id: string, ts: string, text = "[Persona PR Event — automated hub notification]\nChecks updated"): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "routed",
    ref: "todo-1",
    body: { from: "assistant", text },
  });
  const ownerAnswerRelay = (id: string, ts: string, extra: Record<string, unknown> = {}): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "routed",
    ref: "todo-1",
    body: { relay: "answer", answer: "Approve PR", text: "The user chose:\nApprove PR", ...extra },
  });
  const userRouted = (id: string, ts: string): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "routed",
    ref: "todo-1",
    body: { text: "Please re-run tests after rebasing." },
  });
  const sectionLine = (ordinal: number, sectionKind: "auto" | "reference" | "summary" | "none"): DisplayLine => ({
    kind: "auto_section",
    id: `fresh-section:${ordinal}`,
    sectionKind,
    divider: <div role="separator" data-auto-fresh-section data-section-kind={sectionKind}>Section {ordinal}</div>,
  });

  const serverFold = (id: string, seq: number, through: number): DisplayLine => {
    const line: ServerBackgroundFoldLine = {
      kind: "background_fold",
      id,
      item: {
        id, seq, role: "assistant", kind: "fold",
        fold: { items: 4, tools: 1, thoughts: 0, through_seq: through, through_id: `r${through}`, scope: "background", rounds: 1, categories: [{ kind: "patrol", count: 1 }] },
      } as Item,
    };
    return { kind: "chat", id, line };
  };

  it("coalesces adjacent per-round server folds but splits at standalone cards and non-auto dividers", () => {
    const a = serverFold("fold-a", 10, 13);
    const b = serverFold("fold-b", 20, 23);
    const groupIds = (rows: ReturnType<typeof groupAssistantLines>) => rows.map((row) => (
      row.kind === "background_group" ? `group:${row.lines.map((line) => line.id).join(",")}` : row.kind
    ));

    const adjacent = groupAssistantLines([a, b], { coalesceBackground: true });
    expect(groupIds(adjacent)).toEqual(["group:fold-a,fold-b"]);
    const merged = adjacent[0] as Extract<(typeof adjacent)[number], { kind: "background_group" }>;
    expect(merged.entries?.map((entry) => entry.id)).toEqual(["fold-a", "fold-b"]);
    expect(countBackgroundGroup(merged.lines, merged.entries)).toBe(2);
    expect(summarizeBackgroundGroup(merged.lines, merged.entries)).toContain("2");

    const manual = sectionLine(2, "none");
    expect(groupIds(groupAssistantLines([a, manual, b], { coalesceBackground: true })))
      .toEqual(["group:fold-a", "auto_section", "group:fold-b"]);
    const auto = sectionLine(3, "auto");
    expect(groupIds(groupAssistantLines([a, auto, b], { coalesceBackground: false })))
      .toEqual(["group:fold-a", "auto_section", "group:fold-b"]);
    const coalescedAuto = groupAssistantLines([a, auto, b], { coalesceBackground: true });
    expect(groupIds(coalescedAuto)).toEqual(["group:fold-a,fold-b"]);
    const autoGroup = coalescedAuto[0] as Extract<(typeof coalescedAuto)[number], { kind: "background_group" }>;
    expect(autoGroup.entries?.map((entry) => entry.id)).toEqual(["fold-a", "fresh-section:3", "fold-b"]);

    const card: DisplayLine = {
      kind: "feed",
      id: "feed-card-between",
      item: { id: "card-between", conversation: "s1", at: "2026-12-10T09:15:00Z", kind: "message", body: { text: "Standalone" } },
    };
    const split = groupAssistantLines([a, card, b], { coalesceBackground: true });
    expect(groupIds(split)).toEqual(["group:fold-a", "feed", "group:fold-b"]);

    // Loading an older page prepends A and the card without duplicating the already-loaded B.
    const older = groupAssistantLines([a, card, b], { coalesceBackground: true });
    const renderedFoldIds = older.flatMap((row) => row.kind === "background_group" ? row.lines.map((line) => line.id) : []);
    expect(renderedFoldIds).toEqual(["fold-a", "fold-b"]);
    expect(new Set(renderedFoldIds).size).toBe(renderedFoldIds.length);
  });

  it("coalesces interleaved inbox auto-forwards, automated sentByPersona routed receipts, and auto-section dividers into one chronological BackgroundFoldGroup", async () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-12-10T09:00:00Z"), "Keep an eye on the release PR."),
      answer("a1#0", 2, at("2026-12-10T09:00:05Z"), "Watching the release PR."),
      supervisionInput("bg1#0", 3, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 4, at("2026-12-10T09:10:10Z"), "First background check clear."),
      relayInput("bg2#0", 5, at("2026-12-10T09:30:00Z")),
      answer("bg2-a#0", 6, at("2026-12-10T09:30:10Z"), "Second background check clear."),
      ownerMsg("u2#0", 7, at("2026-12-10T10:00:00Z"), "What is the current status?"),
      answer("a2#0", 8, at("2026-12-10T10:00:05Z"), "Everything is green."),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    const fLead = inboxForward("f-lead", at("2026-12-10T09:08:00Z"), "queued");
    const fMid = prEventRouted("f-mid", at("2026-12-10T09:20:00Z"));
    const fTail = inboxForward("f-tail", at("2026-12-10T09:35:00Z"), "forwarded");

    const base = displayLines(lines, [fLead, fMid, fTail]);
    const bg2Index = base.findIndex((d) => d.kind === "chat" && d.line.kind === "supervision" && d.line.id === "seg:bg2#0");
    const withSection: DisplayLine[] = [
      ...base.slice(0, bg2Index),
      sectionLine(2, "auto"),
      ...base.slice(bg2Index),
    ];

    // Without coalesceBackground (legacy / Full log gate off): auto_section and feed rows stay separate
    const legacyGrouped = groupAssistantLines(withSection, { coalesceBackground: false });
    expect(legacyGrouped.filter((g) => g.kind === "background_group")).toHaveLength(2);
    expect(legacyGrouped.some((g) => g.kind === "auto_section")).toBe(true);

    // With coalesceBackground: all 5 automated entries + internal auto_section coalesce into one group
    const grouped = groupAssistantLines(withSection, { coalesceBackground: true });
    const groups = grouped.filter((g): g is Extract<typeof g, { kind: "background_group" }> => g.kind === "background_group");
    expect(groups).toHaveLength(1);
    expect(grouped.some((g) => g.kind === "auto_section")).toBe(false);
    expect(groups[0]!.entries?.map((e) => (e.kind === "chat" ? `chat:${e.line.id}` : `${e.kind}:${e.id}`))).toEqual([
      "feed:feed-f-lead",
      "chat:seg:bg1#0",
      "feed:feed-f-mid",
      "auto_section:fresh-section:2",
      "chat:seg:bg2#0",
      "feed:feed-f-tail",
    ]);

    // Summary localization across zh-Hans, en, ja (counts 2 rounds + 3 feeds = 5; excludes structural auto_section)
    const bgLines = groups[0]!.lines as readonly BackgroundFoldLine[];
    const entries = groups[0]!.entries!;
    expect(summarizeBackgroundGroup(bgLines, entries)).toBe("后台汇报 · 5 条（督办 1 · 对话同步 1 · 自动转发 2 · 自动转达 1）");
    await initI18n("en");
    expect(summarizeBackgroundGroup(bgLines, entries)).toBe("Background reports · 5 (Supervision 1 · Conversation sync 1 · Auto-forward 2 · Auto-routed 1)");
    await initI18n("ja");
    expect(summarizeBackgroundGroup(bgLines, entries)).toBe("バックグラウンド報告 · 5件（進捗チェック 1 · 会話同期 1 · 自動転送 2 · 自動送信 1）");
    await initI18n("zh-Hans");

    // Collapsed by default, expands in exact chronological order, and preserves useReveal search reveal
    renderGroup(bgLines, { id: groups[0]!.id, entries, scope: "mac/coalesce:" });
    const groupEl = host.querySelector("[data-background-fold-group]")!;
    expect(groupEl.getAttribute("data-background-fold-count")).toBe("5");
    expect(groupEl.getAttribute("data-background-fold-state")).toBe("collapsed");
    expect(host.querySelector("[data-background-fold-body]")).toBeNull();

    await act(async () => {
      toggleBtn().click();
      await vi.dynamicImportSettled();
    });
    expect(groupEl.getAttribute("data-background-fold-state")).toBe("expanded");
    const bodyChildren = [...host.querySelector("[data-background-fold-body]")!.children];
    expect(bodyChildren.map((el) => el.getAttribute("data-background-fold-item") ?? `section:${el.getAttribute("data-background-fold-section")}`)).toEqual([
      "feed-f-lead",
      "seg:bg1#0",
      "feed-f-mid",
      "section:fresh-section:2",
      "seg:bg2#0",
      "feed-f-tail",
    ]);
    expect(host.querySelector('[data-section-kind="auto"]')?.textContent).toContain("Section 2");

    // Collapse back and verify useReveal opens both the coalesced group and the target inner round
    act(() => { toggleBtn().click(); });
    expect(groupEl.getAttribute("data-background-fold-state")).toBe("collapsed");
    await act(async () => {
      revealItem("mac/coalesce:", "bg2-a#0");
      await vi.dynamicImportSettled();
    });
    expect(groupEl.getAttribute("data-background-fold-state")).toBe("expanded");
    expect(host.textContent).toContain("Second background check clear.");
    act(() => { undoReveals(); });
    expect(groupEl.getAttribute("data-background-fold-state")).toBe("collapsed");
  });

  it("keeps a failed Inbox forward receipt out of background groups and splits the run around it", () => {
    const items: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 2, at("2026-12-10T09:10:05Z"), "Bg 1"),
      supervisionInput("bg2#0", 3, at("2026-12-10T09:20:00Z")),
      answer("bg2-a#0", 4, at("2026-12-10T09:20:05Z"), "Bg 2"),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    const ok1 = inboxForward("f-ok-1", at("2026-12-10T09:11:00Z"), "forwarded");
    const failed = inboxForward("f-failed", at("2026-12-10T09:15:00Z"), "failed");
    const fallback = inboxForward("f-fallback", at("2026-12-10T09:16:00Z"), "fallback");
    const ok2 = inboxForward("f-ok-2", at("2026-12-10T09:21:00Z"), "resumed");
    const grouped = groupAssistantLines(displayLines(lines, [ok1, failed, fallback, ok2]), { coalesceBackground: true });
    const groups = grouped.filter((g): g is Extract<typeof g, { kind: "background_group" }> => g.kind === "background_group");
    expect(groups).toHaveLength(2);
    const entryIds = groups.flatMap((g) => g.entries?.map((e) => e.id) ?? []);
    expect(entryIds).toContain("feed-f-ok-1");
    expect(entryIds).toContain("feed-f-ok-2");
    expect(entryIds).not.toContain("feed-f-failed");
    expect(entryIds).not.toContain("feed-f-fallback");
    expect(grouped).toContainEqual(expect.objectContaining({ kind: "feed", item: failed }));
    expect(grouped).toContainEqual(expect.objectContaining({ kind: "feed", item: fallback }));
  });

  it("never folds manual section dividers, owner answer relays, user-authored routed messages, decision cards, or standalone auto-sections", () => {
    const items: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 2, at("2026-12-10T09:10:05Z"), "Bg 1"),
      supervisionInput("bg2#0", 3, at("2026-12-10T09:20:00Z")),
      answer("bg2-a#0", 4, at("2026-12-10T09:20:05Z"), "Bg 2"),
    ];
    const [bg1, bg2] = buildFoldLines(items);
    const dBg1: DisplayLine = { kind: "chat", id: bg1!.id, line: bg1! };
    const dBg2: DisplayLine = { kind: "chat", id: bg2!.id, line: bg2! };

    for (const kind of ["reference", "summary", "none"] as const) {
      const grouped = groupAssistantLines([dBg1, sectionLine(2, kind), dBg2], { coalesceBackground: true });
      expect(grouped.map((g) => g.kind), `manual section ${kind}`).toEqual(["background_group", "auto_section", "background_group"]);
    }

    // Missing sectionKind fails visible (treated as non-auto)
    const unknownSection: DisplayLine = { kind: "auto_section", id: "fresh-section:9", divider: <div role="separator">Section 9</div> };
    expect(groupAssistantLines([dBg1, unknownSection, dBg2], { coalesceBackground: true }).map((g) => g.kind))
      .toEqual(["background_group", "auto_section", "background_group"]);

    // Owner answer relays (even if body.from were unexpectedly "assistant") and user-authored routed messages stay inline
    for (const feedItem of [
      ownerAnswerRelay("ra-1", at("2026-12-10T09:15:00Z")),
      ownerAnswerRelay("ra-2", at("2026-12-10T09:15:00Z"), { from: "assistant" }),
      userRouted("ur-1", at("2026-12-10T09:15:00Z")),
      { id: "ans-1", conversation: "s1", at: at("2026-12-10T09:15:00Z"), kind: "answered", ref: "todo-1", body: { answer: "Yes" } } satisfies FeedItem,
      { id: "msg-1", conversation: "s1", at: at("2026-12-10T09:15:00Z"), kind: "message", ref: "todo-1", body: { text: "Decision needed" } } satisfies FeedItem,
    ]) {
      const grouped = groupAssistantLines([dBg1, { kind: "feed", id: `feed-${feedItem.id}`, item: feedItem }, dBg2], { coalesceBackground: true });
      expect(grouped.map((g) => g.kind), feedItem.id).toEqual(["background_group", "feed", "background_group"]);
    }

    // Standalone auto-section between owner messages stays visible
    const ownerLines = chatLines([
      ownerMsg("o1#0", 1, at("2026-12-10T09:00:00Z"), "First question"),
      answer("oa1#0", 2, at("2026-12-10T09:00:05Z"), "First answer"),
      ownerMsg("o2#0", 3, at("2026-12-10T10:00:00Z"), "Second question"),
      answer("oa2#0", 4, at("2026-12-10T10:00:05Z"), "Second answer"),
    ], { background: true, main: true, pushGrading: true });
    const standalone = groupAssistantLines([
      { kind: "chat", id: ownerLines[0]!.id, line: ownerLines[0]! },
      sectionLine(2, "auto"),
      { kind: "chat", id: ownerLines[1]!.id, line: ownerLines[1]! },
    ], { coalesceBackground: true });
    expect(standalone.map((g) => g.kind)).toEqual(["chat", "auto_section", "chat"]);
  });

  it("folds standalone bursts of consecutive automated routing receipts while keeping single receipts inline and preserving failedAnchorIds", () => {
    const r1 = prEventRouted("pr-1", at("2026-12-10T09:10:00Z"));
    const r2 = prEventRouted("pr-2", at("2026-12-10T09:11:00Z"));
    const f1 = inboxForward("fw-1", at("2026-12-10T09:12:00Z"));
    const f2 = inboxForward("fw-2", at("2026-12-10T09:13:00Z"));

    // Single standalone routed receipt stays inline (preserves clear user-visible handoff)
    const single = groupAssistantLines([{ kind: "feed", id: "feed-pr-1", item: r1 }], { coalesceBackground: true });
    expect(single.map((g) => g.kind)).toEqual(["feed"]);

    // Plain same-day contiguous inbox auto-forward run keeps specialized inbox_forward_run
    const pureInbox = groupAssistantLines([
      { kind: "feed", id: "feed-fw-1", item: f1 },
      { kind: "feed", id: "feed-fw-2", item: f2 },
    ], { coalesceBackground: true });
    expect(pureInbox.map((g) => g.kind)).toEqual(["inbox_forward_run"]);

    // 2+ consecutive automated PR-event / mixed routing receipts fold into a BackgroundFoldGroup
    const burst = groupAssistantLines([
      { kind: "feed", id: "feed-pr-1", item: r1 },
      { kind: "feed", id: "feed-pr-2", item: r2 },
      { kind: "feed", id: "feed-fw-1", item: f1 },
    ], { coalesceBackground: true });
    expect(burst.map((g) => g.kind)).toEqual(["background_group"]);
    const burstGroup = burst[0]!;
    expect(burstGroup.kind === "background_group" && burstGroup.entries?.length).toBe(3);

    // Failed outbox anchor on a later background round breaks the coalesced run before that round
    const [bg1, bg2] = buildFoldLines([
      supervisionInput("a1#0", 1, at("2026-12-10T09:10:00Z")),
      answer("a1-a#0", 2, at("2026-12-10T09:10:05Z"), "Bg 1"),
      supervisionInput("a2#0", 3, at("2026-12-10T09:20:00Z")),
      answer("a2-a#0", 4, at("2026-12-10T09:20:05Z"), "Bg 2"),
    ]);
    const anchored = groupAssistantLines([
      { kind: "chat", id: bg1!.id, line: bg1! },
      { kind: "feed", id: "feed-pr-1", item: r1 },
      { kind: "chat", id: bg2!.id, line: bg2! },
    ], { coalesceBackground: true, failedAnchorIds: new Set([bg2!.id]) });
    expect(anchored.map((g) => g.kind)).toEqual(["background_group", "background_group"]);
    expect(anchored[0]!.kind === "background_group" && anchored[0]!.lines.map((l) => l.id)).toEqual([bg1!.id]);
    expect(anchored[1]!.kind === "background_group" && anchored[1]!.lines.map((l) => l.id)).toEqual([bg2!.id]);
  });
});

describe("BackgroundFoldGroup server KindFold(scope='background') lazy expansion and session-memory caching (#35466)", () => {
  const serverFoldItem: Item = {
    id: "bg-fold:10-80",
    seq: 10,
    ts: at("2026-12-10T09:00:00Z"),
    role: "system",
    kind: "fold",
    fold: {
      scope: "background",
      items: 120,
      tools: 30,
      thoughts: 5,
      rounds: 29,
      through_seq: 80,
      until: at("2026-12-10T10:30:00Z"),
      categories: [
        { kind: "patrol", count: 25 },
        { kind: "supervision", count: 3 },
        { kind: "settled_approval", count: 1 },
      ],
    },
  };
  const serverFoldLine: ServerBackgroundFoldLine = { kind: "background_fold", id: serverFoldItem.id, item: serverFoldItem };

  it("summarizes KindFold(scope='background') with rounds & categories and lazily fetches once, reusing session cache on reopen", async () => {
    const cache = new Map<string, ExpandedBackgroundFold>();
    const expandedBatch: Item[] = [
      supervisionInput("det-1#0", 10, at("2026-12-10T09:00:00Z")),
      answer("det-2#0", 11, at("2026-12-10T09:00:05Z"), "Lazy expanded patrol report."),
    ];
    const expandBackgroundFold = vi.fn(async (fold: Item, options?: { continueFrom?: number }): Promise<ExpandedBackgroundFold | null> => {
      if (options?.continueFrom) {
        const moreItems: Item[] = [
          ...cache.get(fold.id)!.items,
          supervisionInput("det-3#0", 40, at("2026-12-10T09:30:00Z")),
          answer("det-4#0", 41, at("2026-12-10T09:30:05Z"), "Continued lazy patrol report."),
        ];
        const next: ExpandedBackgroundFold = { items: moreItems, more: false };
        cache.set(fold.id, next);
        return next;
      }
      const entry: ExpandedBackgroundFold = { items: expandedBatch, more: true, nextFrom: 40 };
      cache.set(fold.id, entry);
      return entry;
    });

    const renderWithCache = () => renderGroup([serverFoldLine], {
      id: serverFoldLine.id,
      entries: [{ kind: "server_fold", id: serverFoldLine.id, line: serverFoldLine }],
      scope: "mac/server-fold:",
      expandBackgroundFold,
      backgroundFoldCache: new Map(cache),
    });

    renderWithCache();
    expect(toggleBtn().textContent).toContain("后台汇报 · 29 条（督办 3 · 定时巡检 25 · 已结案审批 1）");
    expect(host.querySelector("[data-background-fold-group]")?.getAttribute("data-background-fold-count")).toBe("29");
    expect(expandBackgroundFold).not.toHaveBeenCalled();

    // First expand triggers lazy range fetch.
    await act(async () => {
      toggleBtn().click();
      await vi.dynamicImportSettled();
      await Promise.resolve();
    });
    expect(expandBackgroundFold).toHaveBeenCalledTimes(1);
    expect(expandBackgroundFold).toHaveBeenCalledWith(serverFoldItem, undefined);
    renderWithCache();
    expect(host.textContent).toContain("Lazy expanded patrol report.");

    // Compatible with `more: true`: clicking Load more continues from nextFrom.
    const loadMoreBtn = host.querySelector<HTMLButtonElement>(`[data-server-fold-more="${serverFoldItem.id}"]`);
    expect(loadMoreBtn).not.toBeNull();
    await act(async () => {
      loadMoreBtn!.click();
      await Promise.resolve();
    });
    expect(expandBackgroundFold).toHaveBeenCalledTimes(2);
    expect(expandBackgroundFold).toHaveBeenLastCalledWith(serverFoldItem, { continueFrom: 40 });
    renderWithCache();
    expect(host.textContent).toContain("Continued lazy patrol report.");
    expect(host.querySelector(`[data-server-fold-more="${serverFoldItem.id}"]`)).toBeNull();

    // Collapse and re-expand -> served strictly from session memory cache (zero extra fetch!).
    act(() => { toggleBtn().click(); });
    act(() => { toggleBtn().click(); });
    renderWithCache();
    expect(expandBackgroundFold).toHaveBeenCalledTimes(2);
    expect(host.textContent).toContain("Continued lazy patrol report.");
  });
});

describe("groupAssistantLines Plan A settled dispatched task/plan coalescing (#36137)", () => {
  const startedPlanFeed = (id: string, ts: string, planId = `plan-${id}`): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "plan",
    ref: planId,
    body: {
      plan: {
        id: planId,
        conversation: "s1",
        state: "started",
        tasks: [{ title: "Run verification", prompt: "", machine: "m1", cwd: "/repo" }],
      },
    },
  });
  const openPlanFeed = (id: string, ts: string, planId = `plan-${id}`): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "plan",
    ref: planId,
    body: {
      plan: {
        id: planId,
        conversation: "s1",
        state: "open",
        tasks: [{ title: "Need Start", prompt: "", machine: "m1", cwd: "/repo" }],
      },
    },
  });
  const dispatchedTaskFeed = (id: string, ts: string): FeedItem => ({
    id,
    conversation: "s1",
    at: ts,
    kind: "task",
    ref: `todo-${id}`,
    body: { title: "Completed task" },
  });

  it("merges settled dispatched plan/task strips between and after background rounds without splitting, while keeping open Start cards and owner dispatches visible", () => {
    const items: Item[] = [
      ownerMsg("u1#0", 1, at("2026-12-10T09:00:00Z"), "Kick off work."),
      answer("a1#0", 2, at("2026-12-10T09:00:05Z"), "Started."),
      supervisionInput("bg1#0", 3, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 4, at("2026-12-10T09:10:05Z"), "Bg 1"),
      relayInput("bg2#0", 5, at("2026-12-10T09:20:00Z")),
      answer("bg2-a#0", 6, at("2026-12-10T09:20:05Z"), "Bg 2"),
      ownerMsg("u2#0", 7, at("2026-12-10T10:00:00Z"), "Status?"),
      answer("a2#0", 8, at("2026-12-10T10:00:05Z"), "All done."),
    ];
    const lines = chatLines(items, { background: true, main: true, pushGrading: true });
    // 1. Owner turn's own dispatched plan stays standalone; settled plan + task after bg1/bg2 coalesce into one group.
    const ownerPlan = startedPlanFeed("p-owner", at("2026-12-10T09:00:06Z"));
    const bgMidPlan = startedPlanFeed("p-mid", at("2026-12-10T09:15:00Z"));
    const bgTailTask = dispatchedTaskFeed("t-tail", at("2026-12-10T09:25:00Z"));
    // The live store proves both the plan's task and the standalone task are terminally settled.
    const settledTodos: Todo[] = [
      { id: "todo-p-mid", plan_id: "plan-p-mid", title: "Run verification", created_at: at("2026-12-10T09:15:00Z"), updated_at: at("2026-12-10T09:30:00Z"), done_at: at("2026-12-10T09:30:00Z") },
      { id: "todo-t-tail", title: "Completed task", created_at: at("2026-12-10T09:25:00Z"), updated_at: at("2026-12-10T09:40:00Z"), done_at: at("2026-12-10T09:40:00Z") },
    ];
    const grouped = groupAssistantLines(displayLines(lines, [ownerPlan, bgMidPlan, bgTailTask]), { coalesceBackground: true, todos: settledTodos });
    expect(grouped.map((g) => g.kind)).toEqual(["day", "chat", "feed", "background_group", "chat"]);
    const group = grouped[3]!;
    expect(group.kind === "background_group" && group.entries?.map((e) => e.id)).toEqual([
      "seg:bg1#0",
      "feed-p-mid",
      "seg:bg2#0",
      "feed-t-tail",
    ]);

    // 2. An open Start plan card between bg1 and bg2 stays fail-visible and splits the run.
    const openPlan = openPlanFeed("p-open", at("2026-12-10T09:15:00Z"));
    const splitByOpen = groupAssistantLines(displayLines(lines, [openPlan]), { coalesceBackground: true });
    expect(splitByOpen.filter((g) => g.kind === "background_group")).toHaveLength(2);
    expect(splitByOpen.some((g) => g.kind === "feed" && g.item.id === "p-open")).toBe(true);

    // 3. A live plans override marking a started plan as still open also stays fail-visible.
    const openOverride = {
      "plan-p-mid": {
        id: "plan-p-mid",
        conversation: "s1",
        state: "open" as const,
        tasks: [{ title: "Need Start", prompt: "", machine: "m1", cwd: "/repo" }],
      },
    };
    const splitByLivePlan = groupAssistantLines(displayLines(lines, [bgMidPlan]), {
      coalesceBackground: true,
      plans: openOverride,
    });
    expect(splitByLivePlan.filter((g) => g.kind === "background_group")).toHaveLength(2);
  });

  const ts = "2026-12-10T09:00:00Z";
  // Test rows only need the fields the settlement predicate reads; cast the deep partial to the full wire type.
  const mkTodo = (id: string, patch: Record<string, unknown> = {}): Todo =>
    ({ id, title: id, created_at: ts, updated_at: ts, ...patch }) as unknown as Todo;
  const taskItem = (id: string, ref: string): FeedItem => ({ id, conversation: "s1", at: ts, kind: "task", ref });
  const planItem = (id: string, plan: Record<string, unknown>): FeedItem => ({
    id, conversation: "s1", at: ts, kind: "plan", ref: plan.id as string, body: { plan },
  });
  const startedPlan = (id: string, tasks: unknown[]) => ({ id, conversation: "s1", state: "started" as const, tasks });

  it("isSettledDispatchedFeed folds only proven terminal tasks and fails closed on every open/unknown state", () => {
    const done = mkTodo("t-done", { done_at: ts });
    const cancelled = mkTodo("t-cancelled", { done_at: ts, cancelled_at: ts, done_by: "cancelled" });
    const working = mkTodo("t-working", { agents: [{ machine_id: "m1", session_id: "s1", linked_at: ts }] });
    const queued = mkTodo("t-queued", { view: { reason: "queued" } });
    const interrupted = mkTodo("t-interrupted", { agents: [{ machine_id: "m1", session_id: "s2", linked_at: ts }], view: { section: "working" } });
    const needsYou = mkTodo("t-needs", { view: { section: "needs_you", reason: "ask" } });
    // A failed start is closed with done_at but must still read failed, not settled.
    const failedStart = mkTodo("t-failed", { start_error: "launcher unavailable", done_at: ts });

    expect(isSettledDispatchedFeed(taskItem("f-done", "t-done"), undefined, [done])).toBe(true);
    expect(isSettledDispatchedFeed(taskItem("f-cancelled", "t-cancelled"), undefined, [cancelled])).toBe(true);
    for (const todo of [working, queued, interrupted, needsYou, failedStart]) {
      expect(isSettledDispatchedFeed(taskItem(`f-${todo.id}`, todo.id), undefined, [todo]), todo.id).toBe(false);
    }
    // Missing / unloaded / unknown to-do cannot be proven settled: fail closed.
    expect(isSettledDispatchedFeed(taskItem("f-missing", "t-absent"), undefined, [done])).toBe(false);
    expect(isSettledDispatchedFeed(taskItem("f-notloaded", "t-done"))).toBe(false);
    expect(isSettledDispatchedFeed(taskItem("f-empty", "t-done"), undefined, [])).toBe(false);
    // Main handover dispatches are never absorbed by this predicate.
    const handover: FeedItem = { id: "f-ho", conversation: "s1", at: ts, kind: "task", ref: "t-done", body: { reason: "handover" } };
    expect(isSettledDispatchedFeed(handover, undefined, [done])).toBe(false);
  });

  it("isSettledDispatchedFeed requires every started-plan task terminal and keeps dismissed plans foldable", () => {
    const doneA = mkTodo("todo-a", { plan_id: "plan-x", done_at: ts });
    const doneB = mkTodo("todo-b", { plan_id: "plan-x", done_at: ts });
    const runningB = mkTodo("todo-b", { plan_id: "plan-x", agents: [{ machine_id: "m1", session_id: "s1", linked_at: ts }] });
    const failedB = mkTodo("todo-b", { plan_id: "plan-x", start_error: "boom", done_at: ts });
    const tasks = [
      { title: "A", todo_id: "todo-a" },
      { title: "B", todo_id: "todo-b" },
    ];
    const plan = startedPlan("plan-x", tasks);

    expect(isSettledDispatchedFeed(planItem("p", plan), undefined, [doneA, doneB])).toBe(true);
    expect(isSettledDispatchedFeed(planItem("p", plan), undefined, [doneA, runningB])).toBe(false);
    expect(isSettledDispatchedFeed(planItem("p", plan), undefined, [doneA, failedB])).toBe(false);
    // A task whose to-do cannot be resolved is unknown -> fail closed.
    expect(isSettledDispatchedFeed(planItem("p", plan), undefined, [doneA])).toBe(false);
    // No todo snapshot at all -> cannot prove settlement.
    expect(isSettledDispatchedFeed(planItem("p", plan))).toBe(false);

    // A permission-deferred task waits on the owner even if its row is absent.
    const deferred = startedPlan("plan-d", [{ title: "A", permission_deferred: true }]);
    expect(isSettledDispatchedFeed(planItem("pd", deferred), undefined, [])).toBe(false);

    // An explicitly skipped task is a terminal resolution; an auto-covered task must have a closed covering to-do.
    const skippedPlan = startedPlan("plan-s", [{ title: "Skip me", skipped: true }]);
    expect(isSettledDispatchedFeed(planItem("ps", skippedPlan), undefined, [])).toBe(true);
    const coverOpen = mkTodo("cover-open", { agents: [{ machine_id: "m1", session_id: "s9", linked_at: ts }] });
    const coverDone = mkTodo("cover-done", { done_at: ts });
    const coveredPlan = startedPlan("plan-c", [{ title: "Covered", covered_by: { todo_id: "cover-open" } }]);
    expect(isSettledDispatchedFeed(planItem("pc", coveredPlan), undefined, [coverOpen])).toBe(false);
    const coveredDonePlan = startedPlan("plan-c2", [{ title: "Covered", covered_by: { todo_id: "cover-done" } }]);
    expect(isSettledDispatchedFeed(planItem("pc2", coveredDonePlan), undefined, [coverDone])).toBe(true);

    // A dismissed plan is a terminal plan-level disposition and folds without per-task rows.
    const dismissed = { id: "plan-dx", conversation: "s1", state: "dismissed" as const, tasks: [] };
    expect(isSettledDispatchedFeed(planItem("pdx", dismissed))).toBe(true);
    // An open plan card always stays visible.
    const open = { id: "plan-o", conversation: "s1", state: "open" as const, tasks: [] };
    expect(isSettledDispatchedFeed(planItem("po", open), undefined, [])).toBe(false);
  });

  it("auto-covered tasks persist both skipped and covered_by, so the covering to-do decides settlement (#36137 rework)", () => {
    // Server plan_overlap.go marks a confirmed overlap with Skipped=true AND CoveredBy{TodoID,Auto:true}. The
    // covered_by check must win over the skipped short-circuit.
    const autoCover = startedPlan("plan-auto", [{ title: "Auto covered", skipped: true, covered_by: { todo_id: "cover-auto", auto: true } }]);
    const coverOpen = mkTodo("cover-auto", { agents: [{ machine_id: "m1", session_id: "s9", linked_at: ts }] });
    const coverFailed = mkTodo("cover-auto", { start_error: "launcher unavailable", done_at: ts });
    const coverDone = mkTodo("cover-auto", { done_at: ts });

    expect(isSettledDispatchedFeed(planItem("pa-open", autoCover), undefined, [coverOpen])).toBe(false);
    expect(isSettledDispatchedFeed(planItem("pa-failed", autoCover), undefined, [coverFailed])).toBe(false);
    // Covering row not loaded / absent cannot be proven terminal.
    expect(isSettledDispatchedFeed(planItem("pa-missing", autoCover), undefined, [])).toBe(false);
    expect(isSettledDispatchedFeed(planItem("pa-done", autoCover), undefined, [coverDone])).toBe(true);

    // A pure manual skip (no covered_by todo id) is terminal on its own even with no rows.
    const manualSkip = startedPlan("plan-manual", [{ title: "Manual skip", skipped: true }]);
    expect(isSettledDispatchedFeed(planItem("pm", manualSkip), undefined, [])).toBe(true);

    // Integration: an open covering to-do keeps the plan strip visible and splits the two adjacent background rounds;
    // a closed covering to-do lets all three coalesce into one group.
    const bgItems: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 2, at("2026-12-10T09:10:05Z"), "Bg 1"),
      relayInput("bg2#0", 3, at("2026-12-10T09:20:00Z")),
      answer("bg2-a#0", 4, at("2026-12-10T09:20:05Z"), "Bg 2"),
    ];
    const bgLines = chatLines(bgItems, { background: true, main: true, pushGrading: true });
    const midPlan: FeedItem = {
      id: "plan-auto-mid", conversation: "s1", at: at("2026-12-10T09:15:00Z"),
      kind: "plan", ref: "plan-auto", body: { plan: autoCover },
    };

    const openGrouped = groupAssistantLines(displayLines(bgLines, [midPlan]), { coalesceBackground: true, todos: [coverOpen] });
    expect(openGrouped.filter((g) => g.kind === "background_group")).toHaveLength(2);
    expect(openGrouped.some((g) => g.kind === "feed" && g.item.id === "plan-auto-mid")).toBe(true);

    const doneGrouped = groupAssistantLines(displayLines(bgLines, [midPlan]), { coalesceBackground: true, todos: [coverDone] });
    const doneGroups = doneGrouped.filter((g) => g.kind === "background_group");
    expect(doneGroups).toHaveLength(1);
    expect(doneGroups[0]!.entries?.map((e) => e.id)).toContain("feed-plan-auto-mid");
  });

  it("splits adjacent background folds around an active/failed task but absorbs a terminal one (#36137)", () => {
    const bgItems: Item[] = [
      supervisionInput("bg1#0", 1, at("2026-12-10T09:10:00Z")),
      answer("bg1-a#0", 2, at("2026-12-10T09:10:05Z"), "Bg 1"),
      relayInput("bg2#0", 3, at("2026-12-10T09:20:00Z")),
      answer("bg2-a#0", 4, at("2026-12-10T09:20:05Z"), "Bg 2"),
    ];
    const bgLines = chatLines(bgItems, { background: true, main: true, pushGrading: true });
    const midFeed = dispatchedTaskFeed("t-mid", at("2026-12-10T09:15:00Z"));

    // A still-running task between the rounds splits them into two fold groups and stays a visible feed row.
    const running = mkTodo("todo-t-mid", { agents: [{ machine_id: "m1", session_id: "s1", linked_at: ts }] });
    const activeGrouped = groupAssistantLines(displayLines(bgLines, [midFeed]), { coalesceBackground: true, todos: [running] });
    const activeGroups = activeGrouped.filter((g) => g.kind === "background_group");
    expect(activeGroups).toHaveLength(2);
    expect(activeGrouped.some((g) => g.kind === "feed" && g.item.id === "t-mid")).toBe(true);
    expect(activeGroups.every((g) => g.kind !== "background_group" || !g.entries?.some((e) => e.kind === "feed" && e.id === "feed-t-mid"))).toBe(true);

    // A failed-start task likewise stays visible and splits the run.
    const failed = mkTodo("todo-t-mid", { start_error: "launcher unavailable", done_at: ts });
    const failedGrouped = groupAssistantLines(displayLines(bgLines, [midFeed]), { coalesceBackground: true, todos: [failed] });
    expect(failedGrouped.filter((g) => g.kind === "background_group")).toHaveLength(2);
    expect(failedGrouped.some((g) => g.kind === "feed" && g.item.id === "t-mid")).toBe(true);

    // The same strip with a terminal to-do merges all three into one background group.
    const done = mkTodo("todo-t-mid", { done_at: ts });
    const settledGrouped = groupAssistantLines(displayLines(bgLines, [midFeed]), { coalesceBackground: true, todos: [done] });
    const settledGroups = settledGrouped.filter((g) => g.kind === "background_group");
    expect(settledGroups).toHaveLength(1);
    expect(settledGroups[0]!.entries?.map((e) => e.id)).toContain("feed-t-mid");
  });
});
