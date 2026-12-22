// @vitest-environment jsdom
// Collapsible summary and localized rendering for inbox auto-forward notices (#19486).
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { displayLines, type DisplayLine, type FeedItem } from "../../lib/feed";
import { closePanel, getPanel } from "../../lib/panel";
import { refresh } from "../../lib/store";
import type { Todo } from "../../lib/todos";
import { chatLines } from "../../lib/turns";
import { groupAssistantLines, HandoffGroupStateContext, InboxForwardFeedRun, isAutomatedBackgroundFeed, isInboxAutoForward } from "./Handoff";
import { InboxForwardGroup, InboxForwardLine, parseInboxAutoForward } from "./InboxForwardGroup";
import { FeedLineView } from "./Tasks";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const BASE_TIME = Date.parse("2026-12-01T10:00:00Z");
const iso = (sec: number) => new Date(BASE_TIME + sec * 1000).toISOString();

const TODOS: Todo[] = [
  { id: "todo-alpha", title: "Review release checklist", created_at: iso(-300), updated_at: iso(-300) },
  { id: "todo-beta", title: "Fix billing sync", created_at: iso(-240), updated_at: iso(-240) },
  { id: "todo-gamma", title: "Prepare weekly notes", created_at: iso(-180), updated_at: iso(-180) },
  { id: "todo-delta", title: "Verify API patch", created_at: iso(-120), updated_at: iso(-120) },
];

function forwardItem(
  id: string,
  todoId: string,
  status: string,
  sender: string,
  inboxItem: string,
  sec: number,
  extra: { canonicalUrl?: string; reason?: string; rawBody?: Record<string, unknown> } = {},
): FeedItem {
  const url = extra.canonicalUrl ?? "";
  let summary = `Inbox auto-forward (${status}): ${url} from ${sender} (${inboxItem})`;
  if (extra.reason) summary += ` — ${extra.reason}`;
  return {
    id,
    conversation: "main",
    at: iso(sec),
    kind: "routed",
    ref: todoId,
    body: {
      text: summary,
      from: "assistant",
      inbox_item: inboxItem,
      canonical_url: url,
      todo_forward_status: status,
      ...(extra.reason ? { reason: extra.reason } : {}),
      ...(extra.rawBody ?? {}),
    },
  };
}

let host: HTMLDivElement;
let root: Root;
const click = (el: Element | null) => act(() => { (el as HTMLElement).click(); });

beforeEach(async () => {
  await initI18n("zh-Hans");
  vi.stubGlobal(
    "fetch",
    vi.fn((url: string) =>
      Promise.resolve(
        new Response(JSON.stringify(String(url).includes("/todos") ? { todos: TODOS } : {}), {
          headers: { "Content-Type": "application/json" },
        }),
      ),
    ),
  );
  await refresh();
  closePanel();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  closePanel();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

describe("isInboxAutoForward & parseInboxAutoForward (#19486)", () => {
  it("coalesces only the fallback receipt represented by a promoted source", () => {
    const text = [
      'Inbox auto-forward fallback for task "Review" (todo-alpha)',
      "Canonical URL: https://example.com/review",
      "Fallback reason: Agent unavailable",
      "",
      "<persona-untrusted-inbox-event>",
      "source: github",
      "inbox_item_id: github:example",
      "---",
      "Fictional review event",
      "</persona-untrusted-inbox-event>",
    ].join("\n");
    const feed = [
      forwardItem("matched", "todo-alpha", "fallback", "Alice", "github:example", 2),
      forwardItem("other-task", "todo-beta", "fallback", "Alice", "github:example", 3),
      forwardItem("other-event", "todo-alpha", "fallback", "Alice", "github:other", 4),
      forwardItem("retry", "todo-alpha", "forwarded", "Alice", "github:example", 5),
    ];
    const rows = (original: string, promoted: boolean) => groupAssistantLines(displayLines(chatLines([
      { id: "notice#0", seq: 1, ts: iso(1), role: "user", kind: "text", text: original, source: { kind: "notice", title: "Task Review" } },
      { id: "answer#0", seq: 2, ts: iso(2), role: "assistant", kind: "text", text: "The review is ready.", supervision_user: promoted },
    ], { main: true, background: true, pushGrading: true }), feed));
    const visibleIds = (grouped: ReturnType<typeof groupAssistantLines>) => grouped.flatMap((row) =>
      row.kind === "feed" ? [row.item.id] : row.kind === "inbox_forward_run" ? row.items.map((item) => item.id) : []);

    // Fallback/failed receipts stay standalone; the promoted source still suppresses only its matching duplicate.
    expect(visibleIds(rows(text, true))).toEqual(["other-task", "other-event", "retry"]);
    expect(visibleIds(rows(text, false))).toEqual(feed.map((item) => item.id));
    expect(visibleIds(rows(text.replace("inbox_item_id: github:example\n", ""), true))).toEqual(feed.map((item) => item.id));
  });

  it("recognizes structured and legacy inbox auto-forward items while ignoring ordinary routed items", () => {
    const structured = forwardItem("f1", "todo-alpha", "queued", "Alice", "chat:abc123", 1);
    const legacy: FeedItem = {
      id: "f2",
      conversation: "main",
      at: iso(2),
      kind: "routed",
      ref: "todo-alpha",
      body: { text: "Inbox auto-forward (forwarded):  from Bob (mail:def456)", from: "assistant" },
    };
    const ordinaryPersona: FeedItem = {
      id: "f3",
      conversation: "main",
      at: iso(3),
      kind: "routed",
      ref: "todo-alpha",
      body: { text: "Please run the test suite.", from: "assistant" },
    };
    const userRouted: FeedItem = {
      id: "f4",
      conversation: "main",
      at: iso(4),
      kind: "routed",
      ref: "todo-alpha",
      body: { text: "Inbox auto-forward (queued): from Alice (chat:abc123)" },
    };
    const taskFeed: FeedItem = { id: "f5", conversation: "main", at: iso(5), kind: "task", ref: "todo-alpha" };

    expect(isInboxAutoForward(structured)).toBe(true);
    expect(isInboxAutoForward(legacy)).toBe(true);
    expect(isInboxAutoForward(ordinaryPersona)).toBe(false);
    expect(isInboxAutoForward(userRouted)).toBe(false);
    expect(isInboxAutoForward(taskFeed)).toBe(false);
  });

  it("allows only confirmed successful Inbox receipts into automated background aggregation", () => {
    for (const status of ["forwarded", "queued", "resumed"]) {
      expect(isAutomatedBackgroundFeed(forwardItem(`ok-${status}`, "todo-alpha", status, "CI", "github:1", 1)), status).toBe(true);
    }
    for (const status of ["failed", "fallback", "uncertain", "delivered", "unknown"]) {
      expect(isAutomatedBackgroundFeed(forwardItem(`bad-${status}`, "todo-alpha", status, "CI", "github:1", 1)), status).toBe(false);
    }
    const missingStatus: FeedItem = {
      ...forwardItem("legacy-missing", "todo-alpha", "", "CI", "github:1", 1),
      body: { from: "assistant", text: "Inbox auto-forward (): legacy receipt without a verdict" },
    };
    expect(isInboxAutoForward(missingStatus)).toBe(true);
    expect(isAutomatedBackgroundFeed(missingStatus)).toBe(false);
    expect(isAutomatedBackgroundFeed({
      id: "ordinary", conversation: "main", at: iso(1), kind: "routed",
      body: { from: "assistant", text: "Automated PR event" },
    })).toBe(true);
  });

  it("parses sender, status, inbox item id, canonical url, and reason cleanly without leaking raw ids", () => {
    const withEmptyUrl = parseInboxAutoForward(
      forwardItem("f1", "todo-alpha", "fallback", "Alice", "source:fa6bb606faecb55e", 1, {
        reason: "No running agent available",
      }),
    );
    expect(withEmptyUrl).toMatchObject({
      status: "fallback",
      sender: "Alice",
      inboxItemId: "source:fa6bb606faecb55e",
      reason: "No running agent available",
      todoId: "todo-alpha",
    });

    const withParensSender = parseInboxAutoForward(
      forwardItem("f2", "todo-beta", "forwarded", "Carol (Ops)", "github:pr42", 2, {
        canonicalUrl: "https://github.com/example/repo/pull/42",
      }),
    );
    expect(withParensSender).toMatchObject({
      status: "forwarded",
      sender: "Carol (Ops)",
      inboxItemId: "github:pr42",
      canonicalUrl: "https://github.com/example/repo/pull/42",
    });

    const legacyNoFields = parseInboxAutoForward({
      id: "f3",
      conversation: "main",
      at: iso(3),
      kind: "routed",
      ref: "todo-gamma",
      body: {
        from: "assistant",
        text: "Inbox auto-forward (failed):  from Dan (mail:9988) — delivery refused",
      },
    });
    expect(legacyNoFields).toMatchObject({
      status: "failed",
      sender: "Dan",
      reason: "delivery refused",
    });

    const explicitSender = parseInboxAutoForward(
      forwardItem("f4", "todo-delta", "resumed", "Old Name", "chat:77", 4, {
        rawBody: { sender: "Preferred Sender" },
      }),
    );
    expect(explicitSender.sender).toBe("Preferred Sender");
    expect(explicitSender.status).toBe("resumed");

    const unknownStatus = parseInboxAutoForward(forwardItem("f5", "todo-delta", "custom_future", "Eve", "chat:88", 5));
    expect(unknownStatus.status).toBe("unknown");
  });
});

describe("groupAssistantLines inbox auto-forward coalescing (#19486)", () => {
  it("groups 2+ consecutive confirmed inbox auto-forwards and leaves fallback receipts standalone", () => {
    const f1 = forwardItem("f1", "todo-alpha", "forwarded", "Alice", "chat:1", 1);
    const f2 = forwardItem("f2", "todo-beta", "queued", "Bob", "chat:2", 2);
    const ordinary: FeedItem = { id: "r1", conversation: "main", at: iso(3), kind: "routed", ref: "todo-alpha", body: { from: "assistant", text: "Check logs" } };
    const f3 = forwardItem("f3", "todo-gamma", "forwarded", "Carol", "chat:3", 4);
    const f4 = forwardItem("f4", "todo-delta", "fallback", "Dan", "chat:4", 5);
    const f5 = forwardItem("f5", "todo-alpha", "queued", "Eve", "chat:5", 6);

    const lines: DisplayLine[] = [
      { kind: "feed", id: "feed-f1", item: f1 },
      { kind: "feed", id: "feed-f2", item: f2 },
      { kind: "feed", id: "feed-r1", item: ordinary },
      { kind: "feed", id: "feed-f3", item: f3 },
      { kind: "day", id: "day-2", date: new Date("2026-12-02T00:00:00Z") },
      { kind: "feed", id: "feed-f4", item: f4 },
      { kind: "feed", id: "feed-f5", item: f5 },
    ];

    const grouped = groupAssistantLines(lines);
    expect(grouped.map((g) => g.kind)).toEqual(["inbox_forward_run", "feed", "feed", "day", "feed", "feed"]);
    expect(grouped[0]).toMatchObject({ kind: "inbox_forward_run", id: "feed-f1", items: [f1, f2] });
    expect(grouped[2]).toMatchObject({ kind: "feed", id: "feed-f3", item: f3 });
    expect(grouped[4]).toMatchObject({ kind: "feed", id: "feed-f4", item: f4 });
    expect(grouped[5]).toMatchObject({ kind: "feed", id: "feed-f5", item: f5 });
  });
});

describe("InboxForwardGroup & InboxForwardLine UI (#19486)", () => {
  it("collapses 9 consecutive forwards across 4 tasks into one localized summary and expands to full details with links", () => {
    const items = [
      forwardItem("f1", "todo-alpha", "fallback", "Alice", "source:id1", 1, { reason: "No running agent available" }),
      forwardItem("f2", "todo-beta", "forwarded", "Bob", "source:id2", 2),
      forwardItem("f3", "todo-alpha", "forwarded", "Carol", "source:id3", 3),
      forwardItem("f4", "todo-alpha", "forwarded", "Dan", "source:id4", 4),
      forwardItem("f5", "todo-gamma", "queued", "Eve", "source:id5", 5),
      forwardItem("f6", "todo-alpha", "queued", "Frank", "source:id6", 6),
      forwardItem("f7", "todo-alpha", "queued", "Grace", "source:id7", 7),
      forwardItem("f8", "todo-alpha", "queued", "Heidi", "source:id8", 8),
      forwardItem("f9", "todo-delta", "forwarded", "Ivan", "source:id9", 9),
    ];

    act(() => root.render(<InboxForwardGroup items={items} groupKey={items[0].id} />));

    const group = host.querySelector('[data-testid="inbox-forward-group"]')!;
    expect(group.getAttribute("data-inbox-forward-count")).toBe("9");
    expect(group.getAttribute("data-inbox-forward-state")).toBe("collapsed");
    expect(host.textContent).toContain("已自动转发 9 条收件箱消息给 4 个任务");
    expect(host.textContent).toContain("1 条已转交督办");
    expect(host.textContent).not.toContain("Inbox auto-forward");
    expect(host.textContent).not.toContain("source:id1");
    expect(host.querySelectorAll('[data-testid="inbox-forward-row"]')).toHaveLength(0);

    // Expand to inspect every row
    click(host.querySelector('[data-testid="inbox-forward-toggle"]'));
    expect(group.getAttribute("data-inbox-forward-state")).toBe("expanded");
    expect(host.querySelector('[data-testid="inbox-forward-toggle"]')?.getAttribute("aria-expanded")).toBe("true");

    const rows = host.querySelectorAll('[data-testid="inbox-forward-row"]');
    expect(rows).toHaveLength(9);
    expect(host.textContent).not.toContain("Inbox auto-forward");
    expect(host.textContent).not.toContain("source:id1");
    expect(host.textContent).toContain("Review release checklist");
    expect(host.textContent).toContain("已转交督办");
    expect(host.textContent).toContain("已转发");
    expect(host.textContent).toContain("已排队");
    expect(host.textContent).toContain("来自 Alice");
    expect(host.textContent).toContain("No running agent available");

    // Task button opens the task panel
    const taskButtons = host.querySelectorAll('[data-testid="inbox-forward-task-link"]');
    expect(taskButtons.length).toBe(9);
    click(taskButtons[0]);
    expect(getPanel()).toMatchObject({ kind: "task", todo: "todo-alpha" });

    // Original message link points to /inbox/<encoded-id>
    const sourceLinks = host.querySelectorAll<HTMLAnchorElement>('[data-testid="inbox-forward-source-link"]');
    expect(sourceLinks).toHaveLength(9);
    expect(sourceLinks[0].getAttribute("href")).toBe("/inbox/source%3Aid1");
    expect(sourceLinks[0].textContent).toContain("查看原消息");
  });

  it("names the single task in the summary when all consecutive forwards target one task", () => {
    const items = [
      forwardItem("f1", "todo-alpha", "forwarded", "Alice", "source:id1", 1),
      forwardItem("f2", "todo-alpha", "queued", "Bob", "source:id2", 2),
      forwardItem("f3", "todo-alpha", "resumed", "Carol", "source:id3", 3),
    ];

    act(() => root.render(<InboxForwardGroup items={items} groupKey={items[0].id} />));
    expect(host.textContent).toContain("已自动转发 3 条收件箱消息给「Review release checklist」");
    expect(host.querySelector("[data-inbox-forward-fallback]")).toBeNull();
    expect(host.querySelector("[data-inbox-forward-failed]")).toBeNull();
  });

  it("preserves expand state across live additions via HandoffGroupStateContext", () => {
    const state = new Map<string, boolean>();
    const first = [
      forwardItem("f1", "todo-alpha", "forwarded", "Alice", "source:id1", 1),
      forwardItem("f2", "todo-beta", "queued", "Bob", "source:id2", 2),
    ];
    act(() =>
      root.render(
        <HandoffGroupStateContext.Provider value={state}>
          <InboxForwardGroup items={first} groupKey="f1" />
        </HandoffGroupStateContext.Provider>,
      ),
    );
    click(host.querySelector('[data-testid="inbox-forward-toggle"]'));
    expect(host.querySelectorAll('[data-testid="inbox-forward-row"]')).toHaveLength(2);

    const grown = [...first, forwardItem("f3", "todo-gamma", "failed", "Carol", "source:id3", 3, { reason: "offline" })];
    act(() =>
      root.render(
        <HandoffGroupStateContext.Provider value={state}>
          <InboxForwardGroup items={grown} groupKey="f1" />
        </HandoffGroupStateContext.Provider>,
      ),
    );
    expect(host.querySelectorAll('[data-testid="inbox-forward-row"]')).toHaveLength(3);
    expect(host.textContent).toContain("1 条转发失败");
  });

  it("renders a standalone auto-forward notice with localized copy and source link", async () => {
    const item = forwardItem("f-one", "todo-alpha", "queued", "Alice", "source:one", 1, {
      reason: "Agent busy",
    });
    const onOpenTask = vi.fn();
    act(() => root.render(<InboxForwardLine item={item} title="Review release checklist" onOpenTask={onOpenTask} />));

    expect(host.textContent).toContain("已自动转发给「Review release checklist」");
    expect(host.textContent).toContain("来自 Alice");
    expect(host.textContent).toContain("已排队");
    expect(host.textContent).not.toContain("Inbox auto-forward");
    expect(host.textContent).not.toContain("source:one");

    click(host.querySelector('[data-testid="inbox-forward-task-link"]'));
    expect(onOpenTask).toHaveBeenCalledTimes(1);

    click(host.querySelector('[data-testid="inbox-forward-toggle"]'));
    expect(host.querySelector('[data-testid="inbox-forward-detail"]')?.textContent).toContain("Agent busy");
    expect(host.querySelector<HTMLAnchorElement>('[data-testid="inbox-forward-source-link"]')?.getAttribute("href")).toBe("/inbox/source%3Aone");

    // Also verifies FeedLineView routes standalone auto-forward items to InboxForwardFeedLine instead of raw SentLine
    await act(async () => {
      root.render(<FeedLineView item={item} simplified />);
      await Promise.resolve();
    });
    expect(host.querySelector('[data-testid="inbox-forward-line"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="sent-line"]')).toBeNull();
  });

  it("falls back to safe external link when inbox_item is missing and rejects unsafe schemes", () => {
    const safeItem: FeedItem = {
      id: "f-ext",
      conversation: "main",
      at: iso(1),
      kind: "routed",
      ref: "todo-alpha",
      body: {
        from: "assistant",
        todo_forward_status: "forwarded",
        canonical_url: "https://github.com/example/repo/issues/99",
        text: "Inbox auto-forward (forwarded): https://github.com/example/repo/issues/99 from Alice",
      },
    };
    const unsafeItem: FeedItem = {
      id: "f-bad",
      conversation: "main",
      at: iso(2),
      kind: "routed",
      ref: "todo-beta",
      body: {
        from: "assistant",
        todo_forward_status: "forwarded",
        canonical_url: "javascript:alert(1)",
        text: "Inbox auto-forward (forwarded): javascript:alert(1) from Bob",
      },
    };

    act(() => root.render(<InboxForwardGroup items={[safeItem, unsafeItem]} groupKey="f-ext" />));
    click(host.querySelector('[data-testid="inbox-forward-toggle"]'));

    const links = host.querySelectorAll<HTMLAnchorElement>('[data-testid="inbox-forward-source-link"]');
    expect(links).toHaveLength(1);
    expect(links[0].getAttribute("href")).toBe("https://github.com/example/repo/issues/99");
    expect(links[0].textContent).toContain("查看链接");
  });

  it("localizes summary and status copy across en, zh-Hans, and ja", async () => {
    const items = [
      forwardItem("f1", "todo-alpha", "forwarded", "Alice", "source:1", 1),
      forwardItem("f2", "todo-beta", "fallback", "Bob", "source:2", 2),
    ];

    await initI18n("en");
    await act(async () => {
      root.render(<InboxForwardFeedRun items={items} />);
      await Promise.resolve();
    });
    expect(host.textContent).toContain("Auto-forwarded 2 inbox messages to 2 tasks");
    expect(host.textContent).toContain("1 sent to supervisor");

    await initI18n("ja");
    act(() => root.render(<InboxForwardGroup items={items} groupKey="f1" />));
    expect(host.textContent).toContain("受信箱のメッセージ 2 件を 2 件のタスクに自動転送しました");
    expect(host.textContent).toContain("1 件を監督へ引き継ぎ");
  });
});
