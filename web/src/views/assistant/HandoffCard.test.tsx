// @vitest-environment jsdom
// A hand-off conversation's write-back as a card in the chat (#5932), and the "Wrap up" chips over its composer.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FeedItem } from "../../lib/feed";
import { uncertainReplyKey, type InboxItem } from "../../lib/inbox";
import type { InboxSuggestionAttempt } from "../../lib/inbox-events";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const box = vi.hoisted(() => ({ items: [] as unknown[], history: [] as unknown[], loadRoutedItem: vi.fn(), acted: [] as unknown[][], handed: [] as unknown[][], uncertain: {} as Record<string, InboxSuggestionAttempt> }));
vi.mock("../../lib/inbox", async (load) => {
  const real = await load<typeof import("../../lib/inbox")>();
  const state = () => ({ items: box.items as InboxItem[], history: box.history as InboxItem[], loaded: true, routing: [], sending: [], uncertainReplies: box.uncertain });
  return {
    ...real,
    useInbox: <T,>(select: (s: ReturnType<typeof state>) => T) => select(state()),
  };
});
vi.mock("../../lib/inbox-more", async (load) => ({
  ...(await load<typeof import("../../lib/inbox-more")>()),
  loadRoutedItem: box.loadRoutedItem,
  suggestionAct: (...a: unknown[]) => {
    box.acted.push(a);
    return Promise.resolve(true);
  },
  handOffToMain: (...a: unknown[]) => {
    box.handed.push(a);
    return Promise.resolve({ machine_id: "server", session_id: "m1" });
  },
}));

import { chooseManager, resetManagerChoice } from "../../lib/manager-choice";

import { HandoffCard, WrapUpRows } from "./HandoffCard";
import { conversationWrapUps } from "../../lib/handoff-card";
import { useScope } from "../../lib/current-assistant";
import { useInbox } from "../../lib/inbox";
import { t } from "../../i18n";

const feed: FeedItem = {
  id: "f1", conversation: "m1", at: "2026-11-13T09:00:00Z", kind: "inbox_suggestion", ref: "lark:f1:100",
  body: { version: 2, kind: "reply", text: "周五上午给你", recap: "示例客户要报价，已定周五", title: "示例客户", source: "lark", account: "飞书" },
};
const open = (patch: Record<string, unknown> = {}) => ({
  id: "lark:f1:100", source: "lark", kind: "dm", title: "示例客户", preview: "", count: 1, tier: "action",
  suggestion: { version: 2, kind: "reply", text: "周五上午给你", conversation: { machine_id: "server", session_id: "m1" } },
  handoffs: [{ machine_id: "server", session_id: "m1", at: "2026-11-13T09:00:00Z" }],
  ...patch,
});

let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  resetManagerChoice();
  box.items = [];
  box.history = [];
  box.loadRoutedItem.mockClear();
  box.acted = [];
  box.handed = [];
  box.uncertain = {};
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const draw = (node: React.ReactNode) => act(() => root.render(node));

/** The Wrap up tray as the capsule row drives it (#24989): views/assistant/Tasks.tsx reads the Inbox store with
 *  conversationWrapUps and hands the items to the rows, so the tests drive the same selector the product does. */
function WrapUpTray({ conversation }: { conversation: string }) {
  const scope = useScope();
  const items = useInbox((s) => conversationWrapUps(s.items, s.history, scope, conversation));
  return <WrapUpRows items={items} />;
}

describe("the hand-off card", () => {
  it("distinguishes same-title handoffs and collapses repeated copies of one item", () => {
    const first = open({ where: "Release operations" });
    const second = open({ id: "lark:f2:100", where: "CLI support" });
    box.items = [first, { ...first }, second];
    box.history = [{ ...second }];
    draw(<WrapUpTray conversation="m1" />);
    const chips = [...host.querySelectorAll('[data-testid="wrap-up-row"]')];
    expect(chips).toHaveLength(2);
    expect(chips[0].textContent).toContain("#1 · Release operations");
    expect(chips[1].textContent).toContain("#2 · CLI support");
    // the title alone on its line, what tells two of one title apart under it: the tray's name says "Wrap up" once
    expect(chips[0].querySelector(".text-sm")?.textContent).toBe("示例客户");
  });

  it("recovers the card and wrap-up chip by id if an older hub omits a folded hand-off", () => {
    const view = (key: string) => <div key={key}><HandoffCard item={feed} /><WrapUpTray conversation="m1" /></div>;
    draw(view("loading"));
    expect(box.loadRoutedItem).toHaveBeenCalledWith(feed.ref, undefined);
    box.history = [open({ status: "noise", now: "folded" })];
    draw(view("loaded"));
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="wrap-up-row"]')).not.toBeNull();
  });

  it("shows the wrap-up chip for a folded hand-off in the attention list", () => {
    box.items = [open({ status: "noise", now: "folded" })];
    draw(<WrapUpTray conversation="m1" />);
    expect(host.querySelector('[data-testid="wrap-up-row"]')).not.toBeNull();
    expect(box.loadRoutedItem).not.toHaveBeenCalled();
  });

  it("shows the summary and an editable reply while the item waits for it, and Send confirms the item's suggestion with the edit", async () => {
    box.items = [open()];
    draw(<HandoffCard item={feed} />);
    // the shell (card audit P1): what it waits for, the item on a line of its own, the question; the summary in Details
    expect(host.querySelector("[data-card-head]")?.textContent).toContain("等你确认发回");
    expect(host.querySelector("[data-card-head]")?.textContent).toContain("示例客户");
    expect(host.textContent).toContain("把这段发回去？");
    // who it goes out as stays on the words that go out (P1: "it still says which identity sends")
    expect(host.querySelector("[data-card-block]")?.textContent).toContain("以你的名义回复「示例客户」");
    expect(host.textContent).not.toContain("示例客户要报价，已定周五");
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-recap"] button')!.click());
    expect(host.textContent).toContain("示例客户要报价，已定周五");
    const area = host.querySelector("textarea")!;
    expect(area.value).toBe("周五上午给你");
    expect(area.classList).toContain("bg-field");
    expect(area.classList).toContain("resize-y");
    expect(document.getElementById(area.getAttribute("aria-describedby")!)?.textContent).toBe("可编辑");
    vi.spyOn(area, "scrollHeight", "get").mockReturnValue(188);
    const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      set.call(area, "周五上午发你报价");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(area.style.getPropertyValue("--reply-draft-height")).toBe("188px");
    const send = host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')!;
    expect(send.textContent).toContain("发送");
    await act(async () => send.click());
    expect(box.acted).toHaveLength(1);
    expect(box.acted[0][1]).toBe("confirm");
    expect(box.acted[0][2]).toBe("周五上午发你报价");
  });

  it("offers Later as the suggestion lists it once the hub declares the card, and always before (#24222)", () => {
    const more = () => host.querySelector(`button[aria-label="${t("assistant-task-actions.more_actions")}"]`);
    box.items = [open({ suggestion: { version: 2, kind: "reply", text: "周五上午给你", conversation: { machine_id: "server", session_id: "m1" }, actions: ["confirm", "edit", "reject"] } })];
    draw(<HandoffCard item={feed} />);
    expect(more(), "a manager before #24104 lists no later, and the card keeps it").not.toBeNull();
    const declared: FeedItem = { ...feed, body: { ...feed.body, card: { card_class: "confirm_send" } } };
    draw(<HandoffCard item={declared} />);
    expect(more()).toBeNull();
    box.items = [open({ suggestion: { version: 2, kind: "reply", text: "周五上午给你", conversation: { machine_id: "server", session_id: "m1" }, actions: ["confirm", "edit", "reject", "later"] } })];
    draw(<HandoffCard item={{ ...declared }} />); // a new item: the card is memoised and the test's inbox does not notify it
    expect(more()).not.toBeNull();
  });

  it("says what went out, without Send, once the reply was sent", () => {
    box.items = [open({ done_at: "2026-11-13T10:00:00Z", done_by: "replied", suggestion: undefined, chain: [{ id: "c1", kind: "confirmed", text: "", detail: "周五上午给你" }] })];
    draw(<HandoffCard item={feed} />);
    expect(host.querySelector('[data-testid="handoff-card"]')?.getAttribute("data-state")).toBe("sent");
    expect(host.textContent).toContain("已以你的名义回复");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.textContent).not.toContain("可编辑");
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
  });

  it("keeps the text but sends the user to Inbox to recover an outdated draft", () => {
    const item = open();
    box.items = [{ ...item, suggestion: { ...item.suggestion, target_stale: true } }];
    draw(<><HandoffCard item={feed} /><WrapUpTray conversation="m1" /></>);
    const area = host.querySelector("textarea")!;
    expect(area.value).toBe(item.suggestion.text);
    expect(area.readOnly).toBe(true);
    expect(area.classList).not.toContain("bg-field");
    expect(area.classList).not.toContain("resize-y");
    expect(host.textContent).not.toContain("可编辑");
    expect(host.querySelector('[role="status"]')?.textContent).toContain("原回复建议已过期");
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
    expect(host.querySelector('[data-testid="wrap-up-wait"]')).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-review"]')).not.toBeNull();
    expect(box.acted).toHaveLength(0);
  });

  it("offers nothing to send once a newer suggestion replaced it", () => {
    box.items = [open({ suggestion: { version: 3, kind: "reply", text: "新的", conversation: { machine_id: "server", session_id: "m1" } } })];
    draw(<HandoffCard item={feed} />);
    expect(host.textContent).toContain("不再是当前建议");
    expect(host.textContent).not.toContain("没有发出");
    expect(host.querySelector('[data-testid="handoff-card"]')?.getAttribute("data-state")).toBe("replaced");
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
  });

  it("does not claim a consumed failed reply was not sent when no delivery receipt survives", () => {
    box.items = [open({ suggestion: undefined, handling: { state: "failed" },
      chain: [{ id: "failed-1", kind: "failed", at: "2026-11-13T09:05:00Z", text: "发送失败" }],
    })];
    draw(<HandoffCard item={feed} />);
    expect(host.textContent).not.toContain("没有发出");
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
  });

  const attempted = (status: "failed" | "unknown" | "sending" | "sent", extra = {}) => ({ version: 2, status, retryable: status === "failed", text: "实际编辑后确认的回复", at: "2026-11-18T13:00:00Z", conversation: { machine_id: "server", session_id: "m1" }, ...extra });
  it("reloads a failed edited reply as immutable actual words and Retry confirms its existing version", async () => {
    box.items = [open({ suggestion_attempts: [attempted("failed", { retry_after: 4 })] })];
    draw(<HandoffCard item={feed} />);
    expect(host.textContent).toContain("实际编辑后确认的回复");
    expect(host.textContent).toContain("4 秒后重试");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
    expect(host.querySelector("time")?.dateTime).toBe("2026-11-18T13:00:00Z");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-retry"]')!.click());
    expect(box.acted[0].slice(1)).toEqual(["confirm", undefined, undefined, 2]);
  });
  it.each(["unknown", "sending"] as const)("shows the %s receipt without Send, Edit, or Retry", status => {
    box.items = [open({ suggestion_attempts: [attempted(status)] })];
    draw(<HandoffCard item={feed} />);
    expect(host.textContent).toContain("实际编辑后确认的回复");
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-retry"]')).toBeNull();
    expect(host.textContent).toContain(status === "unknown" ? "请先到原会话确认" : "请等待结果");
  });
  it("shows a lost retry as unknown even when its earlier failed receipt remains listed", () => {
    const item = open({ suggestion_attempts: [attempted("failed")] }) as InboxItem;
    box.items = [item];
    box.uncertain[uncertainReplyKey(item, 2)] = attempted("unknown");
    draw(<HandoffCard item={feed} />);
    expect(host.querySelector('[data-testid="handoff-card"]')?.getAttribute("data-state")).toBe("uncertain");
    expect(host.querySelector('[data-testid="handoff-card-retry"]')).toBeNull();
    expect(host.textContent).toContain("请先到原会话确认");
  });
  it("keeps an old failed card's status and time, links to the sole current sendable card", async () => {
    box.items = [open({ suggestion: { version: 3, kind: "reply", text: "合法新回复", conversation: { machine_id: "server", session_id: "m1" } }, suggestion_attempts: [attempted("failed")] })];
    const fresh = { ...feed, id: "new-card", body: { ...feed.body, version: 3, text: "合法新回复" } };
    draw(<><HandoffCard item={feed} /><HandoffCard item={fresh} /></>);
    const cards = host.querySelectorAll<HTMLElement>('[data-testid="handoff-card"]');
    expect(cards[0].dataset.state).toBe("failed");
    expect(cards[0].querySelector("time")).not.toBeNull();
    expect(cards[0].querySelector('[data-testid="handoff-card-retry"]')).toBeNull();
    expect(cards[1].dataset.state).toBe("live");
    expect(host.querySelectorAll('[data-testid="handoff-card-confirm"]')).toHaveLength(1);
    cards[1].scrollIntoView = vi.fn();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-current"]')!.click());
    expect(document.activeElement).toBe(cards[1]);
    expect(cards[1].scrollIntoView).toHaveBeenCalled();
  });
  it("does not offer Retry for a non-retryable confirmed failure", () => {
    box.items = [open({ suggestion_attempts: [attempted("failed", { retryable: false })] })];
    draw(<HandoffCard item={feed} />);
    expect(host.querySelector('[data-testid="handoff-card-retry"]')).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')).toBeNull();
  });
  it("uses the actual sent receipt rather than the original proposal", () => {
    box.items = [open({ suggestion: undefined, done_at: "2026-11-18T13:00:00Z", done_by: "replied", suggestion_attempts: [attempted("sent")] })];
    draw(<HandoffCard item={feed} />);
    expect(host.textContent).toContain("实际编辑后确认的回复");
    expect(host.textContent).not.toContain("周五上午给你");
    expect(host.querySelector('[data-testid="handoff-card"]')?.getAttribute("data-state")).toBe("sent");
  });
  it("looks up and focuses only the selected manager's card for an identical item id", async () => {
    chooseManager("other"); // before the roster arrives, the persisted pick already scopes the inbox
    box.items = [open({ manager: "assistant", suggestion_attempts: [attempted("sent", { text: "别的助手" })] }), open({ manager: "other" })];
    draw(<><HandoffCard item={feed} /><WrapUpTray conversation="m1" /></>);
    const card = host.querySelector<HTMLElement>('[data-testid="handoff-card"]')!;
    expect(card.dataset.manager).toBe("other");
    expect(card.dataset.state).toBe("live");
    expect(host.textContent).not.toContain("别的助手");
    card.scrollIntoView = vi.fn();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="wrap-up-row"]')!.click());
    expect(document.activeElement).toBe(card);
    expect(box.handed).toHaveLength(0);
  });
  it("offers Got it for a conclusion worth knowing", () => {
    box.items = [open({ suggestion: { version: 2, kind: "conclusion", text: "只是通知", conversation: { machine_id: "server", session_id: "m1" } } })];
    draw(<HandoffCard item={{ ...feed, body: { ...feed.body, kind: "conclusion", outcome: "fyi", text: "只是通知" } }} />);
    expect(host.querySelector("textarea")).toBeNull();
    expect(host.querySelector('[data-testid="handoff-card-confirm"]')?.textContent).toBe("知道了");
  });

  it("shows bound @ mentions in live state and prunes them live when deleted from the draft", () => {
    const mentions = [{ id: "101", name: "Alice" }, { id: "202", name: "Bob" }];
    box.items = [open({ suggestion: { version: 2, kind: "reply", text: "@Alice @Bob please sync", mentions, conversation: { machine_id: "server", session_id: "m1" } } })];
    draw(<HandoffCard item={{ ...feed, body: { ...feed.body, text: "@Alice @Bob please sync", mentions } }} />);
    const bar = () => host.querySelector('[data-testid="bound-mentions"]');
    expect(bar()?.textContent).toContain("将 @：");
    expect(bar()?.textContent).toContain("@Alice");
    expect(bar()?.textContent).toContain("@Bob");

    const area = host.querySelector("textarea")!;
    const set = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
    act(() => {
      set.call(area, "@Alice please sync, and @Charlie");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(bar()?.textContent).toContain("@Alice");
    expect(bar()?.textContent).not.toContain("@Bob");
    expect(bar()?.textContent).not.toContain("@Charlie");

    // Prefix collision (@AliceSmith) or @Alice only inside inline code must not keep @Alice bound.
    act(() => {
      set.call(area, "@AliceSmith and `@Alice` please sync");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(bar()).toBeNull();
  });

  it("renders Markdown and bound @ mentions once the reply is sent", () => {
    const mentions = [{ id: "101", name: "Alice" }];
    const mdText = "@Alice **Root cause confirmed**: call `fetch_report` and check [docs](https://example.com/doc)";
    box.items = [open({
      suggestion: undefined, done_at: "2026-11-18T13:00:00Z", done_by: "replied",
      suggestion_attempts: [attempted("sent", { text: mdText, mentions })],
    })];
    draw(<HandoffCard item={{ ...feed, body: { ...feed.body, text: mdText, mentions } }} />);
    expect(host.querySelector("strong")?.textContent).toBe("Root cause confirmed");
    expect(host.querySelector("code")?.textContent).toBe("fetch_report");
    const link = host.querySelector<HTMLAnchorElement>("a");
    expect(link?.textContent).toBe("docs");
    expect(link?.getAttribute("href")).toBe("https://example.com/doc");
    const bar = host.querySelector('[data-testid="bound-mentions"]');
    expect(bar?.textContent).toContain("已 @：");
    expect(bar?.textContent).toContain("@Alice");
  });
});

describe("Wrap up chips", () => {
  it("ask the conversation for the final write-back through the item's hand-off", async () => {
    box.items = [open({ suggestion: undefined })];
    draw(<WrapUpTray conversation="m1" />);
    const chip = host.querySelector<HTMLButtonElement>('[data-testid="wrap-up-row"]')!;
    expect(chip.querySelector(".text-sm")?.textContent).toBe("示例客户");
    await act(async () => chip.click());
    expect(box.handed).toHaveLength(1);
    expect((box.handed[0][0] as InboxItem).id).toBe("lark:f1:100");
    expect(box.handed[0][1]).toBe("请进行收尾：整理最终总结，并将回复写回这条收件箱事项。");
  });

  it("reveals the current pending reply instead of starting another hand-off", async () => {
    box.items = [open()];
    draw(<><HandoffCard item={feed} /><WrapUpTray conversation="m1" /></>);
    const card = host.querySelector<HTMLElement>('[data-testid="handoff-card"]')!;
    card.scrollIntoView = vi.fn();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="wrap-up-row"]')!.click());
    expect(box.handed).toHaveLength(0);
    expect(document.activeElement).toBe(card);
    expect(card.scrollIntoView).toHaveBeenCalled();
  });

  it("say a reply waits to be sent, another suggestion waits to be confirmed, and nothing while it is worked on", () => {
    const wait = () => host.querySelector('[data-testid="wrap-up-wait"]')?.textContent ?? null;
    const redraw = () => {
      act(() => root.unmount()); // the chips are memoized on the conversation: start over for each item state
      root = createRoot(host);
      draw(<WrapUpTray conversation="m1" />);
    };
    box.items = [open({ handling: { state: "done" } })];
    redraw();
    expect(wait()).toBe("待发送");
    box.items = [open({ suggestion: { version: 3, kind: "conclusion", text: "已处理" } })];
    redraw();
    expect(wait()).toBe("待确认");
    box.items = [open({ suggestion: undefined, handling: { state: "looking" } })];
    redraw();
    expect(host.querySelector('[data-testid="wrap-up-row"] .text-sm')?.textContent).toBe("示例客户");
    expect(wait()).toBeNull();
  });

  it("does not label an attempted unknown reply as waiting to send", () => {
    box.items = [open({ suggestion_attempts: [{ version: 2, status: "unknown", retryable: false, text: "实际回复", at: "2026-11-18T13:00:00Z" }] })];
    draw(<WrapUpTray conversation="m1" />);
    expect(host.querySelector('[data-testid="wrap-up-wait"]')).toBeNull();
    expect(host.querySelector('[data-testid="wrap-up-row"]')).not.toBeNull();
  });
  it("are gone once the item is handled with nothing waiting for the owner", () => {
    box.items = [open({ suggestion: undefined, handling: { state: "done" } })];
    draw(<WrapUpTray conversation="m1" />);
    expect(host.querySelector('[data-testid="wrap-up-row"]')).toBeNull();
  });

  it("are not drawn in a conversation nothing was handed to", () => {
    box.items = [open()];
    draw(<WrapUpTray conversation="m2" />);
    expect(host.querySelector('[data-testid="wrap-up-row"]')).toBeNull();
  });
});
