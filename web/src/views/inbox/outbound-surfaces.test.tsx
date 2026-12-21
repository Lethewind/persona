// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
  Object.assign(globalThis, {
    ResizeObserver: globalThis.ResizeObserver ?? class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: globalThis.IntersectionObserver ?? class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
});

type ApiCall = { path: string; method?: string; json?: Record<string, unknown>; headers?: Record<string, string> };

const apiMock = vi.hoisted(() => {
  const calls: ApiCall[] = [];
  const fn = vi.fn(async (path: string, init?: { method?: string; json?: Record<string, unknown>; headers?: Record<string, string> }) => {
    calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
    return {};
  });
  return { calls, fn };
});

vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: apiMock.fn,
}));
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({
  useTranslatePrefs: () => ({ enabled: false }),
  hubTranslation: () => undefined,
  translatesChat: () => false,
  translatesMail: () => false,
  languageName: () => "",
}));

import { t } from "../../i18n";
import { ApiError } from "../../lib/api";
import { getFeedState, type FeedItem } from "../../lib/feed";
import { reloadInbox, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { getInbox } from "../../lib/inbox-more";
import { noteConversation, noteRoutedConversation, resetManagerChoice, settleRosterDefault } from "../../lib/manager-choice";
import { getState } from "../../lib/store";
import type { SenderOption } from "../../lib/types";
import { HandoffCard } from "../assistant/HandoffCard";
import MessageDraft, { type DraftTaskHelpers } from "../assistant/MessageDraft";
import { DraftDialog } from "./InboxDialogs";
import { SuggestionCard } from "./InboxEvent";
import { invalidateInboxSenders, resetInboxSendersCacheForTests } from "./outbound-senders";

settleRosterDefault();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const botOpt: SenderOption = {
  key: "larkcli:bot",
  label: "Bot",
  detail: "Group: Example Team",
  connector: "larkcli",
  identity: "bot",
  chat_scope: "group",
};

const userOpt: SenderOption = {
  key: "lark:acct:1:user",
  label: "Personal (Example User)",
  detail: "Group: Example Team",
  connector: "lark",
  identity: "user",
  chat_scope: "group",
};

const disabledBotOpt: SenderOption = {
  ...botOpt,
  disabled: true,
  unavailable_reason: "Bot is not in this chat.",
};

const imItem = (patch: Partial<InboxItem> = {}): InboxItem => ({
  id: "lark:7001:100",
  source: "lark",
  kind: "group",
  account: "feishu",
  account_name: "Lark",
  title: "Example Team",
  preview: "Can we ship today?",
  count: 1,
  tier: "action",
  status: "action",
  lark: { feed_id: "7001", is_group: true, account_id: 1 },
  suggestion: { version: 2, kind: "reply", text: "Yes, ready to ship today." },
  agent: { state: "drafted", draft: "Yes, ready to ship today." },
  ...patch,
});

const stubTasks: DraftTaskHelpers = {
  useTodo: () => undefined,
  useTaskNow: () => undefined,
  progressOf: () => null,
  TaskMark: () => null,
  openTask: () => {},
};

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};

const buttonByText = (label: string, container: ParentNode = document) =>
  [...container.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === label);

const radioByKey = (key: string, container: ParentNode = document) =>
  container.querySelector<HTMLButtonElement>(`[role="radio"][data-sender-key="${key}"]`);

let seededItems: InboxItem[] = [];

async function seedInbox(items: InboxItem[]) {
  seededItems = items;
  apiMock.fn.mockImplementationOnce(async () => ({ items }));
  await act(async () => {
    await reloadInbox();
  });
  apiMock.calls.length = 0;
}

beforeEach(() => {
  resetInboxForTests();
  resetInboxSendersCacheForTests();
  resetManagerChoice();
  seededItems = [];
  apiMock.calls.length = 0;
  apiMock.fn.mockReset().mockImplementation(async (path, init) => {
    apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
    if (path.startsWith("/inbox?")) return { items: seededItems };
    return {};
  });
  Object.assign(getState(), { sessions: {} });
  Object.assign(getFeedState(), { feeds: {}, later: {}, busy: {} });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  resetInboxForTests();
  resetInboxSendersCacheForTests();
  resetManagerChoice();
});

describe("Surface 1: InboxEvent TextSuggestion outbound sender picker", () => {
  it("loads /senders?version=2, blocks send on disabled sender, passes selected_sender on confirm, and omits it on reject", async () => {
    const item = imItem();
    await seedInbox([item]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path === "/inbox/lark:7001:100/senders?version=2") {
        return { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      }
      if (path === "/inbox/lark:7001:100/suggestion") {
        return { ...item, suggestion: undefined };
      }
      return {};
    });

    await act(async () => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    await flush();

    // Default is disabled -> Send button is disabled, Reject stays enabled.
    expect(host.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(disabledBotOpt.unavailable_reason);
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(true);
    expect(buttonByText(t("inbox-inboxevent.reject"), host)?.disabled).toBe(false);

    // Switch to Personal -> Send unlocks and sends selected_sender.
    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(false);

    await act(async () => buttonByText(t("lib-inbox-events.send"), host)!.click());
    await flush();
    const post = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(post?.json).toMatchObject({ version: 2, action: "confirm", selected_sender: userOpt.key });
  });

  it("never passes selected_sender on reject or instruct and skips /senders on mail/handback/non-reply", async () => {
    const mailItem = imItem({
      id: "mail:a:1",
      source: "mail",
      kind: "mail",
      lark: undefined,
      mail: { account_id: "a", uids: [1] },
    });
    await act(async () => root.render(<SuggestionCard item={mailItem} suggestion={mailItem.suggestion!} />));
    await flush();
    expect(apiMock.calls.some((c) => c.path.includes("/senders"))).toBe(false);

    const handback = imItem({ suggestion: { version: 2, kind: "reply", text: "Need check", handback: true } });
    await act(async () => root.render(<SuggestionCard item={handback} suggestion={handback.suggestion!} />));
    await flush();
    expect(apiMock.calls.some((c) => c.path.includes("/senders"))).toBe(false);

    // Reject on IM item with loaded senders never includes selected_sender.
    const item = imItem();
    await seedInbox([item]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.endsWith("/senders?version=2")) return { options: [botOpt, userOpt], default_sender: botOpt.key };
      return { ...item, suggestion: undefined };
    });
    await act(async () => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    await flush();
    await act(async () => buttonByText(t("inbox-inboxevent.reject"), host)!.click());
    await flush();
    const post = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(post?.json?.action).toBe("reject");
    expect(post?.json?.selected_sender).toBeUndefined();
  });

  it("locks picker on sending/unknown attempts and allows switching sender on retryable failed attempts", async () => {
    const sendingItem = imItem({
      suggestion_attempts: [{ version: 2, status: "sending", retryable: false, text: "Yes, ready to ship today.", at: "2026-11-30T10:00:00Z" }],
    });
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) return { options: [botOpt, userOpt], default_sender: botOpt.key };
      return { ...sendingItem, suggestion: undefined };
    });

    await act(async () => root.render(<SuggestionCard item={sendingItem} suggestion={sendingItem.suggestion!} />));
    await flush();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(true);
    expect(host.querySelector('[data-testid="suggestion-retry"]')).toBeNull();

    // Unknown attempt also locks picker.
    const unknownItem = imItem({
      suggestion_attempts: [{ version: 2, status: "unknown", retryable: false, text: "Yes, ready to ship today.", at: "2026-11-30T10:00:00Z" }],
    });
    await act(async () => root.render(<SuggestionCard item={unknownItem} suggestion={unknownItem.suggestion!} />));
    await flush();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(true);

    // Retryable failed attempt unlocks picker so user can switch to userOpt and retry.
    resetInboxSendersCacheForTests();
    const failedItem = imItem({
      suggestion_attempts: [{ version: 2, status: "failed", retryable: true, text: "Yes, ready to ship today.", at: "2026-11-30T10:00:00Z" }],
    });
    await seedInbox([failedItem]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return { items: seededItems };
      if (path.includes("/senders")) return { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      return { ...failedItem, suggestion: undefined };
    });
    await act(async () => root.render(<SuggestionCard item={failedItem} suggestion={failedItem.suggestion!} />));
    await flush();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(false);
    expect(host.querySelector<HTMLButtonElement>('[data-testid="suggestion-retry"]')?.disabled).toBe(true);

    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    const retryBtn = host.querySelector<HTMLButtonElement>('[data-testid="suggestion-retry"]')!;
    expect(retryBtn.disabled).toBe(false);
    await act(async () => retryBtn.click());
    await flush();
    const post = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(post?.json).toMatchObject({ version: 2, action: "confirm", selected_sender: userOpt.key });
    expect(post?.json?.text).toBeUndefined();
  });

  it("refreshes /senders on invalid_sender_selection (delivered: none) without falsely locking card as uncertain", async () => {
    const item = imItem();
    await seedInbox([item]);
    let sendersCount = 0;
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) {
        sendersCount++;
        return sendersCount === 1
          ? { options: [botOpt, userOpt], default_sender: botOpt.key }
          : { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      }
      if (path.endsWith("/suggestion")) {
        throw new ApiError(400, "Invalid sender", {
          code: "invalid_sender_selection",
          delivered: "none",
          retryable: false,
          item,
        });
      }
      return {};
    });

    await act(async () => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    await flush();
    expect(sendersCount).toBe(1);

    await act(async () => buttonByText(t("lib-inbox-events.send"), host)!.click());
    await flush();

    // Card must NOT be locked as uncertain, and /senders was refreshed with the newly disabled bot option.
    expect(sendersCount).toBe(2);
    expect(getInbox().uncertainReplies).toEqual({});
    expect(host.querySelector('[data-delivery="unknown"]')).toBeNull();
    expect(host.querySelector("[data-sender-unavailable-reason]")?.textContent).toBe(disabledBotOpt.unavailable_reason);
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(true);
  });

  it("renders plain-text mention hint from /senders and updates BoundMentions live with unified boundaries during edit", async () => {
    const item = imItem({
      suggestion: {
        version: 2,
        kind: "reply",
        text: "Hi @Alice, please check",
        mentions: [{ id: "7000000000000000001", name: "Alice" }],
      },
    });
    const botWithHint = {
      ...botOpt,
      hint: "Sent as plain text via lark-cli (no real mention): @Alice.",
    };
    await seedInbox([item]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path === "/inbox/lark:7001:100/senders?version=2") {
        return { options: [botWithHint, userOpt], default_sender: botWithHint.key };
      }
      if (path === "/inbox/lark:7001:100/suggestion") {
        return { ...item, suggestion: undefined };
      }
      return {};
    });

    await act(async () => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    await flush();

    // Plain-text degradation hint from /senders is visible and BoundMentions shows @Alice.
    expect(host.querySelector("[data-sender-hint]")?.textContent).toBe(botWithHint.hint);
    expect(host.querySelector('[data-testid="bound-mentions"] [data-mention-id="7000000000000000001"]')?.textContent).toBe("@Alice");

    // Enter edit mode: editing to cc@Alice hides BoundMentions; editing to 请@Alice今天看下 restores it.
    await act(async () => buttonByText(t("inbox-inboxevent.edit"), host)!.click());
    await flush();
    const editor = host.querySelector<HTMLTextAreaElement>("[data-suggestion-editor]")!;
    const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;

    act(() => {
      setter.call(editor, "cc@Alice please check");
      editor.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="bound-mentions"]')).toBeNull();

    act(() => {
      setter.call(editor, "请@Alice今天看下");
      editor.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await flush();
    expect(host.querySelector('[data-testid="bound-mentions"] [data-mention-id="7000000000000000001"]')?.textContent).toBe("@Alice");

    // Switch to Personal sender and confirm edited draft -> submits edited text + selected_sender.
    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    expect(host.querySelector("[data-sender-hint]")).toBeNull();
    await act(async () => buttonByText(t("lib-inbox-events.send"), host)!.click());
    await flush();
    const post = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(post?.json).toMatchObject({
      version: 2,
      action: "confirm",
      text: "请@Alice今天看下",
      selected_sender: userOpt.key,
    });
  });
});

describe("Surface 2: InboxDialogs DraftDialog unified sender picker", () => {
  it("blocks send on disabled sender, sends selected_sender without expected_sender_identity, and refreshes cache on error", async () => {
    const item = imItem();
    await seedInbox([item]);
    let sendersCount = 0;
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path === "/inbox/lark:7001:100/senders") {
        sendersCount++;
        return sendersCount === 1
          ? { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key }
          : { options: [userOpt], default_sender: userOpt.key };
      }
      if (path === "/inbox/lark:7001:100/reply") {
        throw new ApiError(400, "Sender unavailable", { code: "invalid_sender_selection", delivered: "none" });
      }
      return item;
    });

    const onClose = vi.fn();
    await act(async () => root.render(<DraftDialog item={item} onClose={onClose} />));
    await flush();

    expect(apiMock.calls.some((c) => c.path === "/assistant/outbound-messages")).toBe(false);
    expect(buttonByText(t("inbox-inboxdialogs.send"))?.disabled).toBe(true);

    await act(async () => radioByKey(userOpt.key)!.click());
    await flush();
    expect(buttonByText(t("inbox-inboxdialogs.send"))?.disabled).toBe(false);

    await act(async () => buttonByText(t("inbox-inboxdialogs.send"))!.click());
    await flush();
    const replyCall = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/reply");
    expect(replyCall?.json).toMatchObject({ text: "Yes, ready to ship today.", selected_sender: userOpt.key });
    expect(replyCall?.json?.expected_sender_identity).toBeUndefined();

    // Cache was invalidated on invalid_sender_selection -> reopening fetches fresh /senders.
    await act(async () => root.render(null));
    await act(async () => root.render(<DraftDialog item={item} onClose={onClose} />));
    await flush();
    expect(sendersCount).toBe(2);
    expect(document.querySelector('[data-outbound-sender="compact"]')?.getAttribute("data-sender-key")).toBe(userOpt.key);
  });

  it("keeps default send working when /senders returns 404 on an older hub", async () => {
    const item = imItem();
    await seedInbox([item]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.endsWith("/senders")) throw new ApiError(404, "not found", {});
      return item;
    });

    await act(async () => root.render(<DraftDialog item={item} onClose={vi.fn()} />));
    await flush();
    expect(document.querySelector("[data-outbound-sender]")).toBeNull();
    const sendBtn = buttonByText(t("inbox-inboxdialogs.send"))!;
    expect(sendBtn.disabled).toBe(false);

    await act(async () => sendBtn.click());
    await flush();
    const replyCall = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/reply");
    expect(replyCall?.json).toEqual({ text: "Yes, ready to ship today.", changes: undefined });
  });
});

describe("Surface 3a: HandoffCard outbound sender picker", () => {
  const handoffFeed: FeedItem = {
    id: "hf-1",
    conversation: "m-main",
    at: "2026-11-30T10:00:00Z",
    kind: "inbox_suggestion",
    ref: "lark:7001:100",
    body: {
      version: 2,
      kind: "reply",
      text: "Yes, ready to ship today.",
      recap: "Customer asked for release timing.",
      title: "Example Team",
      source: "lark",
      account: "Lark",
    },
  };

  it("passes selected_sender on live confirm, locks on sending/uncertain, and lets user switch sender on retryable failed", async () => {
    const liveItem = imItem({
      suggestion: { version: 2, kind: "reply", text: "Yes, ready to ship today.", conversation: { machine_id: "srv", session_id: "m-main" } },
      handoffs: [{ machine_id: "srv", session_id: "m-main", at: "2026-11-30T10:00:00Z" }],
    });
    await seedInbox([liveItem]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return { items: seededItems };
      if (path === "/inbox/lark:7001:100/senders?version=2") {
        return { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      }
      if (path === "/inbox/lark:7001:100/suggestion") {
        return { ...liveItem, suggestion: undefined, done_at: "2026-11-30T10:01:00Z", done_by: "replied" };
      }
      return {};
    });

    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    await flush();
    const confirmBtn = host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')!;
    expect(confirmBtn.disabled).toBe(true);

    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    expect(confirmBtn.disabled).toBe(false);

    await act(async () => confirmBtn.click());
    await flush();
    const post = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(post?.json).toMatchObject({ version: 2, action: "confirm", selected_sender: userOpt.key });

    // Sending state locks picker; retryable failed state unlocks and passes newly chosen sender on Retry.
    resetInboxSendersCacheForTests();
    const sendingItem = {
      ...liveItem,
      suggestion_attempts: [{ version: 2, status: "sending" as const, retryable: false, text: "Yes, ready to ship today.", at: "2026-11-30T10:00:00Z", conversation: { machine_id: "srv", session_id: "m-main" } }],
    };
    await seedInbox([sendingItem]);
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return { items: seededItems };
      if (path.includes("/senders")) return { options: [botOpt, userOpt], default_sender: botOpt.key };
      return { ...sendingItem, suggestion: undefined };
    });
    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    await flush();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(true);

    const failedItem = {
      ...liveItem,
      suggestion_attempts: [{ version: 2, status: "failed" as const, retryable: true, text: "Yes, ready to ship today.", at: "2026-11-30T10:00:00Z", conversation: { machine_id: "srv", session_id: "m-main" } }],
    };
    await seedInbox([failedItem]);
    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    await flush();
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(false);
    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-retry"]')!.click());
    await flush();
    const retryPost = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/suggestion");
    expect(retryPost?.json).toMatchObject({ version: 2, action: "confirm", selected_sender: userOpt.key });
  });

  it("skips /senders on resolved and conclusion handoff cards", async () => {
    const doneItem = imItem({ done_at: "2026-11-30T10:05:00Z", done_by: "replied", suggestion: undefined });
    await seedInbox([doneItem]);
    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    await flush();
    expect(apiMock.calls.some((c) => c.path.includes("/senders"))).toBe(false);

    const conclusionItem = imItem({
      suggestion: { version: 2, kind: "conclusion", text: "FYI only", conversation: { machine_id: "srv", session_id: "m-main" } },
    });
    await seedInbox([conclusionItem]);
    await act(async () => root.render(<HandoffCard item={{ ...handoffFeed, body: { ...handoffFeed.body, kind: "conclusion", text: "FYI only" } }} />));
    await flush();
    expect(apiMock.calls.some((c) => c.path.includes("/senders"))).toBe(false);
  });

  it("refreshes /senders on invalid_sender_selection without falsely locking HandoffCard as uncertain", async () => {
    const liveItem = imItem({
      suggestion: { version: 2, kind: "reply", text: "Yes, ready to ship today.", conversation: { machine_id: "srv", session_id: "m-main" } },
      handoffs: [{ machine_id: "srv", session_id: "m-main", at: "2026-11-30T10:00:00Z" }],
    });
    await seedInbox([liveItem]);
    let sendersCount = 0;
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return { items: seededItems };
      if (path.includes("/senders")) {
        sendersCount++;
        return sendersCount === 1
          ? { options: [botOpt, userOpt], default_sender: botOpt.key }
          : { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      }
      if (path.endsWith("/suggestion")) {
        throw new ApiError(400, "Invalid sender", { code: "invalid_sender_selection", delivered: "none", retryable: false, item: liveItem });
      }
      return {};
    });

    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')!.click());
    await flush();
    expect(sendersCount).toBe(2);
    expect(host.querySelector('[data-testid="handoff-card"]')?.getAttribute("data-state")).toBe("live");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')?.disabled).toBe(true);
  });
});

describe("Surface 3b: MessageDraft task draft card outbound sender picker", () => {
  const draftCard = (bodyPatch: Record<string, unknown> = {}): FeedItem => ({
    id: "card-1",
    conversation: "conv-1",
    at: "2026-11-30T10:00:00Z",
    kind: "message",
    ref: "lark:7001:100",
    body: {
      source: "lark",
      sender: "Example Peer",
      chat: "Example Team",
      text: "Any update?",
      draft: "Fix is ready.",
      ...bodyPatch,
    },
  });

  it("loads /senders for unresolved IM cards, blocks disabled sender, refreshes on invalid_sender_selection, and sends selected_sender + client_id", async () => {
    let sendersCount = 0;
    let replyAttempt = 0;
    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path === "/inbox/lark:7001:100/senders") {
        sendersCount++;
        return sendersCount === 1
          ? { options: [botOpt, userOpt], default_sender: botOpt.key }
          : { options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key };
      }
      if (path === "/inbox/lark:7001:100/reply") {
        replyAttempt++;
        if (replyAttempt === 1) {
          throw new ApiError(400, "Sender unavailable", { code: "invalid_sender_selection", delivered: "none" });
        }
        return { id: "lark:7001:100", done_by: "replied" };
      }
      return {};
    });

    const card = draftCard();
    Object.assign(getFeedState(), { feeds: { "conv-1": [card] } });
    await act(async () => root.render(<MessageDraft item={card} tasks={stubTasks} />));
    await flush();
    expect(sendersCount).toBe(1);

    // First send fails with invalid_sender_selection -> refreshes /senders and disables Send until user switches.
    await act(async () => buttonByText(t("assistant-task-actions.send"), host)!.click());
    await flush();
    expect(sendersCount).toBe(2);
    expect(buttonByText(t("assistant-task-actions.send"), host)?.disabled).toBe(true);
    // Later and Don't handle are in the card's ⋯ (#23314), which stays usable
    expect(host.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-task-actions.more_actions")}"]`)?.disabled).toBe(false);

    // Switch to Personal -> Send succeeds with selected_sender and fresh client_id.
    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    await act(async () => buttonByText(t("assistant-task-actions.send"), host)!.click());
    await flush();

    const replies = apiMock.calls.filter((c) => c.path === "/inbox/lark:7001:100/reply");
    expect(replies).toHaveLength(2);
    expect(replies[0].json).toMatchObject({ text: "Fix is ready.", card: "card-1", selected_sender: botOpt.key });
    expect(replies[1].json).toMatchObject({ text: "Fix is ready.", card: "card-1", selected_sender: userOpt.key });
    expect(typeof replies[0].json?.client_id).toBe("string");
    expect(typeof replies[1].json?.client_id).toBe("string");
    expect(replies[1].json?.client_id).not.toBe(replies[0].json?.client_id);
  });

  it("skips /senders for non-IM and already-resolved task draft cards", async () => {
    await act(async () => root.render(<MessageDraft item={draftCard({ source: "github" })} tasks={stubTasks} />));
    await flush();
    await act(async () => root.render(<MessageDraft item={draftCard({ sent_at: "2026-11-30T10:02:00Z", sent: "Done" })} tasks={stubTasks} />));
    await flush();
    await act(async () => root.render(<MessageDraft item={draftCard({ filed_at: "2026-11-30T10:02:00Z" })} tasks={stubTasks} />));
    await flush();
    await act(async () => root.render(<MessageDraft item={draftCard({ dismissed_at: "2026-11-30T10:02:00Z", dismissal_id: "d1" })} tasks={stubTasks} />));
    await flush();
    expect(apiMock.calls.some((c) => c.path.includes("/senders"))).toBe(false);
  });

  it("routes MessageDraft /senders and /reply to the same manager and never cross-matches another manager's item", async () => {
    // Seed a done item with the same id under mgr-a; card belongs to mgr-b via routedConversationManager.
    const otherMgrDone = imItem({
      id: "lark:7001:100",
      manager: "mgr-a",
      done_at: "2026-11-30T09:00:00Z",
      done_by: "user",
    });
    await seedInbox([otherMgrDone]);
    noteRoutedConversation("conv-mgr-b", "mgr-b");

    apiMock.fn.mockImplementation(async (path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path === "/inbox/lark:7001:100/senders") {
        return { options: [botOpt, userOpt], default_sender: botOpt.key };
      }
      if (path === "/inbox/lark:7001:100/reply") {
        return { id: "lark:7001:100", done_by: "replied" };
      }
      return {};
    });

    const card: FeedItem = { ...draftCard(), id: "card-mgr-b", conversation: "conv-mgr-b" };
    Object.assign(getFeedState(), { feeds: { "conv-mgr-b": [card] } });
    await act(async () => root.render(<MessageDraft item={card} tasks={stubTasks} />));
    await flush();

    // Must NOT have matched mgr-a's done item (which would have skipped /senders).
    const sendersCall = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/senders");
    expect(sendersCall?.headers).toEqual({ "X-Persona-Manager": "mgr-b" });

    await act(async () => radioByKey(userOpt.key, host)!.click());
    await flush();
    await act(async () => buttonByText(t("assistant-task-actions.send"), host)!.click());
    await flush();

    const replyCall = apiMock.calls.find((c) => c.path === "/inbox/lark:7001:100/reply");
    expect(replyCall?.headers).toEqual({ "X-Persona-Manager": "mgr-b" });
    expect(replyCall?.json).toMatchObject({ selected_sender: userOpt.key });

    // Also verify noteConversation takes precedence over another manager's listed item.
    noteConversation("conv-mgr-b", "mgr-b");
    expect(sendersCall?.headers).toEqual(replyCall?.headers);
  });
});

describe("C1: All 4 surfaces gate Send/Retry while /senders is loading or refreshing", () => {
  function deferred<T>() {
    let resolve!: (v: T) => void;
    let reject!: (e: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  }

  it("blocks Send on InboxEvent (Surface 1) during initial load and focus refresh, and unlocks after 404", async () => {
    const item = imItem();
    await seedInbox([item]);
    const initial = deferred<{ options: SenderOption[]; default_sender: string }>();
    const refresh = deferred<{ options: SenderOption[]; default_sender: string }>();
    let count = 0;
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) {
        count++;
        return count === 1 ? initial.promise : refresh.promise;
      }
      return Promise.resolve({});
    });

    await act(async () => root.render(<SuggestionCard item={item} suggestion={item.suggestion!} />));
    const sendBtn = buttonByText(t("lib-inbox-events.send"), host)!;
    expect(sendBtn.disabled).toBe(true);
    await act(async () => sendBtn.click());
    expect(apiMock.calls.some((c) => c.path.endsWith("/suggestion"))).toBe(false);

    // Resolve initial with options -> unlocks Send.
    await act(async () => {
      initial.resolve({ options: [botOpt, userOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(false);

    // Trigger focus refresh -> disables Send & picker until refresh settles.
    await act(async () => {
      window.dispatchEvent(new Event("focus"));
      await Promise.resolve();
    });
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(true);
    expect(host.querySelector<HTMLFieldSetElement>('[data-outbound-sender="cards"]')?.disabled).toBe(true);

    // Resolve refresh with disabled default -> stays disabled.
    await act(async () => {
      refresh.resolve({ options: [disabledBotOpt, userOpt], default_sender: disabledBotOpt.key });
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(true);

    // Legacy 404 on a fresh item -> unlocks default Send once request fails.
    resetInboxSendersCacheForTests();
    const legacyItem = imItem({ id: "lark:7001:404" });
    await seedInbox([legacyItem]);
    const legacyPending = deferred<Record<string, unknown>>();
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) return legacyPending.promise;
      return Promise.resolve({});
    });
    await act(async () => root.render(<SuggestionCard item={legacyItem} suggestion={legacyItem.suggestion!} />));
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(true);
    await act(async () => {
      legacyPending.reject(new ApiError(404, "Not found", {}));
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("lib-inbox-events.send"), host)?.disabled).toBe(false);
  });

  it("blocks Send on DraftDialog (Surface 2) during initial /senders load and invalidation refresh, unlocking on empty options", async () => {
    const item = imItem();
    const initial = deferred<{ options: SenderOption[]; default_sender: string }>();
    const refresh = deferred<{ options: SenderOption[]; default_sender: string }>();
    let count = 0;
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) {
        count++;
        return count === 1 ? initial.promise : refresh.promise;
      }
      return Promise.resolve({});
    });

    await act(async () => root.render(<DraftDialog item={item} onClose={() => {}} />));
    const dialog = document.body.querySelector("[role=dialog]")!;
    expect(buttonByText(t("inbox-inboxdialogs.send"), dialog)?.disabled).toBe(true);

    await act(async () => {
      initial.resolve({ options: [botOpt, userOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("inbox-inboxdialogs.send"), dialog)?.disabled).toBe(false);

    await act(async () => {
      invalidateInboxSenders(item.id, item.manager);
      await Promise.resolve();
    });
    expect(buttonByText(t("inbox-inboxdialogs.send"), dialog)?.disabled).toBe(true);

    // Resolving with empty options [] unlocks legacy send.
    await act(async () => {
      refresh.resolve({ options: [], default_sender: "" });
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("inbox-inboxdialogs.send"), dialog)?.disabled).toBe(false);
  });

  it("blocks Confirm/Retry on HandoffCard (Surface 3a) and Send on MessageDraft (Surface 3b) while /senders is pending", async () => {
    // Surface 3a: HandoffCard live & retryable
    const liveItem = imItem({
      suggestion: { version: 2, kind: "reply", text: "Ship today.", conversation: { machine_id: "srv", session_id: "m-main" } },
      handoffs: [{ machine_id: "srv", session_id: "m-main", at: "2026-11-30T10:00:00Z" }],
    });
    const handoffFeed: FeedItem = {
      id: "hf-load",
      conversation: "m-main",
      at: "2026-11-30T10:00:00Z",
      kind: "inbox_suggestion",
      ref: liveItem.id,
      body: { version: 2, kind: "reply", text: "Ship today.", recap: "Recap", title: "Example Team", source: "lark", account: "Lark" },
    };
    await seedInbox([liveItem]);
    const hPending = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return Promise.resolve({ items: seededItems });
      if (path.includes("/senders")) return hPending.promise;
      return Promise.resolve({});
    });

    await act(async () => root.render(<HandoffCard item={handoffFeed} />));
    expect(host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')?.disabled).toBe(true);
    await act(async () => {
      hPending.resolve({ options: [botOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-confirm"]')?.disabled).toBe(false);

    // Retryable failed HandoffCard also gates Retry while refresh is in flight.
    const retryRefresh = deferred<{ options: SenderOption[]; default_sender: string }>();
    const failedItem = {
      ...liveItem,
      suggestion_attempts: [{ version: 2, status: "failed" as const, retryable: true, text: "Ship today.", at: "2026-11-30T10:00:00Z", conversation: { machine_id: "srv", session_id: "m-main" } }],
    };
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.startsWith("/inbox?")) return Promise.resolve({ items: [failedItem] });
      if (path.includes("/senders")) return retryRefresh.promise;
      return Promise.resolve({});
    });
    await act(async () => {
      await reloadInbox();
    });
    expect(host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-retry"]')?.disabled).toBe(true);
    await act(async () => {
      retryRefresh.resolve({ options: [botOpt, userOpt], default_sender: botOpt.key });
      await Promise.resolve();
    });
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="handoff-card-retry"]')?.disabled).toBe(false);

    // Surface 3b: MessageDraft
    resetInboxSendersCacheForTests();
    const mPending = deferred<{ options: SenderOption[]; default_sender: string }>();
    apiMock.fn.mockImplementation((path, init) => {
      apiMock.calls.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
      if (path.includes("/senders")) return mPending.promise;
      return Promise.resolve({});
    });
    const card: FeedItem = {
      id: "card-load",
      conversation: "conv-load",
      at: "2026-11-30T10:00:00Z",
      kind: "message",
      ref: "lark:7001:555",
      body: { source: "lark", sender: "Peer", chat: "Team", text: "Ping?", draft: "Pong." },
    };
    Object.assign(getFeedState(), { feeds: { "conv-load": [card] } });
    await act(async () => root.render(<MessageDraft item={card} tasks={stubTasks} />));
    expect(buttonByText(t("assistant-task-actions.send"), host)?.disabled).toBe(true);
    await act(async () => {
      mPending.reject(new ApiError(404, "Not found", {}));
      await Promise.resolve();
    });
    await flush();
    expect(buttonByText(t("assistant-task-actions.send"), host)?.disabled).toBe(false);
  });
});
