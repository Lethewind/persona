// @vitest-environment jsdom
// Inbox events on the page (docs/web/web.md "Inbox"): the "In progress" section and the rows' marks, the detail's summary → suggestion
// card → recap → handling chain, "Edit" / "Say something", "Original"; and an older hub's items (none of the fields) exactly as before.
// Driven by the fake hub's fixture (scripts/mock/inbox_events.json).
import { installedMailbox, preloadMailbox } from "../../test/installed-mailbox";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
  // a Feishu item's chat draws under its event (LarkThread): what jsdom lacks
  Object.assign(globalThis, {
    ResizeObserver: globalThis.ResizeObserver ?? class { observe() {} unobserve() {} disconnect() {} },
    IntersectionObserver: globalThis.IntersectionObserver ?? class { observe() {} unobserve() {} disconnect() {} takeRecords() { return []; } },
  });
  globalThis.CSS ??= { escape: (s: string) => s } as unknown as typeof CSS;
});

const calls = vi.hoisted(() => ({
  list: [] as { path: string; method?: string; json?: unknown; headers?: unknown }[],
  items: [] as unknown[],
  suggestion: undefined as (() => Promise<unknown>) | undefined,
  handoff: undefined as (() => Promise<unknown>) | undefined,
  detail: undefined as unknown,
  retry: undefined as (() => Promise<unknown>) | undefined,
}));
vi.mock("../../lib/api", async (orig) => ({
  ...(await orig<typeof import("../../lib/api")>()),
  api: (path: string, init?: { method?: string; json?: unknown; headers?: unknown }) => {
    calls.list.push({ path, method: init?.method, json: init?.json, headers: init?.headers });
    if (path === "/managers" && currentRoster()) return Promise.resolve(currentRoster());
    if (path.startsWith("/inbox?")) return Promise.resolve({ items: calls.items });
    if (/^\/inbox\/[^/]+$/.test(path)) return Promise.resolve(calls.detail);
    if (path === "/mail/accounts") return Promise.resolve({ accounts: [] });
    if (path.startsWith("/mail/messages/")) {
      const uid = Number(path.split("/").pop()?.split("?")[0]);
      return Promise.resolve({ message: { uid, text: `mail body ${uid}`, seen: false } });
    }
    if (path.endsWith("/suggestion")) return calls.suggestion ? calls.suggestion() : Promise.reject(new Error("offline"));
    if (path.endsWith("/handoff")) return calls.handoff ? calls.handoff() : Promise.reject(new Error("offline"));
    if (path.endsWith("/retry")) return calls.retry ? calls.retry() : Promise.reject(new Error("offline"));
    return Promise.resolve({});
  },
}));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
// the store's first snapshot is in (the list waits for it), with no agents waiting
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});
vi.mock("../../lib/extension-slots", () => ({ useInboxItemPlace: () => undefined }));
vi.mock("../../lib/translate", () => ({ useTranslatePrefs: () => ({ enabled: false }), hubTranslation: () => undefined, translatesChat: () => false, translatesMail: () => false, languageName: () => "" }));

import type { InboxItem } from "../../lib/inbox";
import { itemKey, resetInboxForTests, useInbox } from "../../lib/inbox";
import { getInbox, replaceItem } from "../../lib/inbox-more";
import { when, whenExact } from "../../lib/format";
import { inboxReturnTo } from "../../lib/inbox-nav";
import { sourceLine } from "../../lib/inbox-page";
import { rowMeta } from "../../lib/inbox-now";
import { chainRows, type ChainEntry } from "../../lib/inbox-events";
import { ApiError } from "../../lib/api";
import { initI18n } from "../../i18n";
import enInboxEvent from "../../i18n/locales/en/inbox-inboxevent.json";
import { resetMailForTests } from "../../lib/mail";
import { getState } from "../../lib/store";
import type { AgentState, Session } from "../../lib/types";
import { stateName } from "../../lib/state-labels";
import { toast } from "../../ui/atoms";
import { closePanel, getPanel } from "../../lib/panel";
import { SidePanel } from "../shell/overlays/SidePanel";
import { InboxDetail } from "./InboxDetail";
import { chainIconMeaning, EventBody, EventMark, SuggestionCard } from "./InboxEvent";
import { InboxList } from "./InboxList";
import { currentRoster, resetRoster, setRoster } from "../../lib/managers";
import { settleRosterDefault } from "../../lib/manager-choice";
import { taskID } from "../../lib/task-core-wire";
import { publishInboxWorkRoster } from "../../test/inbox-work-fixture";

// the roster's default is known, as once the app has read it: an item's page draws at once
settleRosterDefault();

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const fixture = JSON.parse(readFileSync(join(__dirname, "../../../../scripts/mock/inbox_events.json"), "utf8")) as { items: InboxItem[] };
const showcase = JSON.parse(readFileSync(join(__dirname, "../../../../spec/fixtures/inbox/showcase.json"), "utf8")) as { items: InboxItem[]; sessions: Session[] };
const timeline = JSON.parse(readFileSync(join(__dirname, "../../../../spec/fixtures/inbox/timeline.json"), "utf8")) as {
  cases: {
    name: string;
    input: {
      item: { id?: string; chain: ChainEntry[] };
      sessions?: { machine_id: string; session_id: string; title?: string; state: AgentState }[];
    };
    expected: {
      folded: string[];
      expanded: string[];
      steps: { id: string; icon: string; reported: boolean }[];
      live_state?: { id: string; session_state: AgentState }[];
    };
  }[];
};
const byId = (id: string) => fixture.items.find((x) => x.id === id)!;
const reply = byId("lark:oc_demo1:100");
const urgent = byId("lark:oc_demo2:200");
const waiting = byId("lark:oc_demo3:300");
const agentSuggestion = byId("mail:a1:contract:88");
const failed = byId("lark:oc_demo6:600");
const conclusion = byId("lark:oc_demo7:700");
const managerDone = byId("mail:a1:notice:110");
const legacy = (it: InboxItem): InboxItem => {
  const { status: _s, urgent: _u, recap: _r, handling: _h, suggestion: _g, chain: _c, related: _rel, now: _n, ...rest } = it;
  // an older hub never files as the manager
  return rest.done_by === "manager" ? { ...rest, done_by: "user" } : rest;
};
/** An item with no source page of its own (no chat, no mail): its body is the preview, so "Original" needs no reads. */
const plain = (it: InboxItem): InboxItem => ({ ...it, lark: undefined, mail: undefined });

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const buttons = () => [...host.querySelectorAll("button")].map((b) => b.textContent?.trim() ?? "");
const press = async (text: string) => {
  const b = [...host.querySelectorAll("button")].find((x) => x.textContent?.trim() === text);
  if (!b) throw new Error(`no button ${text}: ${buttons().join(" | ")}`);
  await act(async () => b.click());
};

beforeEach(() => {
  resetInboxForTests();
  resetMailForTests();
  Object.assign(getState(), { sessions: {} });
  calls.list = [];
  calls.items = [];
  calls.suggestion = undefined;
  calls.handoff = undefined;
  calls.detail = undefined;
  calls.retry = undefined;
  vi.mocked(toast).mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
// the app's side panel beside the page (App.tsx), for the tests that open a chat item's conversation in it
let panel: { host: HTMLDivElement; root: Root } | undefined;
const mountSidePanel = () => {
  const panelHost = document.createElement("div");
  document.body.append(panelHost);
  panel = { host: panelHost, root: createRoot(panelHost) };
  act(() => panel!.root.render(<SidePanel />));
  return panelHost;
};
afterEach(() => {
  act(() => closePanel());
  act(() => root.unmount());
  host.remove();
  if (panel) {
    act(() => panel!.root.unmount());
    panel.host.remove();
    panel = undefined;
  }
});

it("opens timeline task and personal to-do links on their own pages, and removes the disabled module link", async () => {
  publishInboxWorkRoster();
  const event: InboxItem = {
    ...plain(reply), manager: "assistant", suggestion: undefined, related: [],
    linked_tasks: [{ id: taskID("task"), title: "Task", phase: "done", via: "link" }],
    linked_personal_todos: [{ id: "todo", title: "To-do", done: true }],
    chain: [
      { id: "task-entry", kind: "done", text: "Filed with task", link: { type: "todo", id: "task" } },
      { id: "todo-entry", kind: "done", text: "Added to to-dos", by: "todo", link: { type: "todo", id: "todo" } },
    ],
  };
  const button = (id: string) => host.querySelector<HTMLButtonElement>(`[data-chain-id="${id}"] button`)!;
  try {
    await act(async () => root.render(<EventBody item={event} onSource={() => {}} />));
    act(() => button("task-entry").click());
    expect(location.pathname + location.search).toBe("/tasks/task?manager=assistant");
    act(() => button("todo-entry").click());
    expect(location.pathname + location.search).toBe("/personal-todos/items/todo?manager=assistant");
    await act(async () => root.render(<EventBody item={{ ...event, manager: "work" }} onSource={() => {}} />));
    expect(button("todo-entry").disabled).toBe(true);
    expect(button("todo-entry").textContent).toContain("Added to to-dos");
    await act(async () => root.render(<EventBody item={{ ...event, manager: "legacy" }} onSource={() => {}} />));
    act(() => button("todo-entry").click());
    expect(location.pathname + location.search).toBe("/todos?id=todo");
  } finally {
    act(() => setRoster(null));
    settleRosterDefault();
    history.replaceState(null, "", "/");
  }
});

describe("a handoff suggestion in the open Inbox", () => {
  const suggestion = { kind: "handoff", target_title: "Launch", machine_id: "m1", session_id: "s-target", text: "Review the dates", version: 7 };
  const item = { ...plain(reply), now: "confirm_handoff", suggestion };
  const confirmed = { ...item, suggestion: undefined };
  const path = "/inbox/lark:oc_demo1:100/suggestion";

  function LoadedCards({ show, detail = false }: { show: boolean; detail?: boolean }) {
    const current = useInbox((state) => state.items[0]);
    if (!show || !current) return null;
    if (detail) return <EventBody item={current} onSource={() => {}} />;
    return <><EventMark it={current} />{current.suggestion && <SuggestionCard item={current} suggestion={current.suggestion} />}</>;
  }

  beforeEach(async () => {
    calls.items = [item];
    await act(async () => root.render(<LoadedCards show={false} />));
    calls.list = [];
    await act(async () => root.render(<LoadedCards show />));
  });

  it("shows the destination in both surfaces without a request, then confirms the displayed version once", async () => {
    expect(calls.list).toEqual([]);
    expect(host.querySelector("[data-event-mark]")?.textContent).toContain("Launch");
    expect(host.querySelector("[data-suggestion]")?.textContent).toContain("Launch");
    calls.suggestion = async () => confirmed;
    const button = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "转交")!;
    await act(async () => { button.click(); button.click(); });
    expect(calls.list).toEqual([expect.objectContaining({ path, method: "POST", json: expect.objectContaining({ version: 7, action: "confirm" }) })]);
    expect(toast).toHaveBeenCalledWith("已转交", "ok");
  });

  it("keeps the processing conversation available while waiting for confirmation", async () => {
    await act(async () => root.render(<LoadedCards show detail />));
    expect(host.querySelector('[data-event-now="confirm_handoff"]')?.textContent).toContain("处理对话");
  });

  it("identifies an untitled main chat only on its own manager and machine", async () => {
    const unnamed = { ...suggestion, target_title: "" };
    const assistant = getState().assistant;
    Object.assign(getState(), { assistant: { manager: "team", main: unnamed.session_id, main_machine_id: "m1", machine_id: "m2", conversations: [] } });
    try {
      for (const [manager, machine, target] of [["team", "m1", "主对话"], ["other", "m1", "未命名会话"], ["team", "m2", "未命名会话"]]) {
        const proposed = { ...unnamed, machine_id: machine };
        const current = { ...item, manager, suggestion: proposed };
        await act(async () => root.render(<><EventMark it={current} /><SuggestionCard item={current} suggestion={proposed} /></>));
        expect(host.querySelector("[data-event-mark]")?.textContent).toContain(target);
        expect(host.querySelector("[data-suggestion]")?.textContent).toContain(target);
      }
      expect(calls.list).toEqual([]);
    } finally {
      Object.assign(getState(), { assistant });
    }
  });

  it("names the proposed destination when the AI needs the user's judgment", async () => {
    const proposal = { ...suggestion, handback: true };
    const current = { ...item, now: "decide", suggestion: proposal };
    await act(async () => root.render(<><EventMark it={current} /><SuggestionCard item={current} suggestion={proposal} /></>));
    expect(host.querySelector("[data-event-mark]")?.textContent).toContain("Launch");
    expect(buttons()).toContain("确认");
    expect(buttons()).not.toContain("转交");
  });

  it.each([
    ["suggestion_stale", "建议已更新", "info"],
    ["handoff_target_unavailable", "目标会话已不可用，未转交。", "error"],
  ])("updates the open card after %s without a success receipt", async (code, message, tone) => {
    await act(async () => root.render(<LoadedCards show detail />));
    calls.suggestion = async () => { throw new ApiError(409, code, { code, item: confirmed }); };
    await press("转交");
    expect(toast).toHaveBeenCalledWith(message, tone);
    expect(toast).not.toHaveBeenCalledWith(expect.any(String), "ok");
    expect(buttons()).not.toContain("转交");
  });

  it("returns a rejected proposal to the AI", async () => {
    calls.suggestion = async () => confirmed;
    await press("驳回");
    expect(toast).toHaveBeenCalledWith("已驳回，交回 AI", "ok");
    expect(toast).not.toHaveBeenCalledWith("已转交", "ok");
  });
});

describe("extension attribution on reply confirmation cards", () => {
  afterEach(async () => { await initI18n("zh-Hans"); });

  it.each([
    ["en", "Extension: Calendar Tools"],
    ["zh-Hans", "扩展：Calendar Tools"],
    ["ja", "拡張機能：Calendar Tools"],
  ])("shows the publisher only in the card header in %s", async (lang, label) => {
    await initI18n(lang);
    const suggestion = { ...reply.suggestion!, published_by_extension: "calendar-tools", published_by_extension_name: "Calendar Tools" };
    const item = { ...plain(reply), now: undefined, suggestion };
    await act(async () => root.render(<><EventMark it={item} /><SuggestionCard item={item} suggestion={suggestion} /></>));
    expect(host.querySelector("[data-suggestion] > p")?.textContent).toContain(label);
    expect(host.querySelector("[data-event-mark]")?.textContent).not.toContain("Calendar Tools");
    expect(host.textContent).not.toContain("calendar-tools");
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toContain(suggestion.text);
  });

  it("uses the ID for a blank name and adds no markup to assistant drafts", () => {
    const render = (fields: Partial<NonNullable<InboxItem["suggestion"]>>) => {
      const suggestion = { ...reply.suggestion!, ...fields };
      return renderToStaticMarkup(<SuggestionCard item={{ ...plain(reply), suggestion }} suggestion={suggestion} />);
    };
    expect(render({ published_by_extension_name: " ", published_by_extension: "calendar-tools" })).toContain("扩展：calendar-tools");
    expect(render({ published_by_extension_name: " ", published_by_extension: " " })).toBe(render({}));
  });
});

describe("a reply suggestion whose conversation received new messages", () => {
  const item = { ...reply, now: "confirm_reply", suggestion: { ...reply.suggestion!, text: "I can send the estimate on Thursday." } };
  const updated = { ...item, preview: "We moved the review to Friday.",
    chain: [...(item.chain ?? []), { id: "new", kind: "received", text: "We moved the review to Friday.", link: { type: "source", position: "104" } }] };
  const context = "Can you send the estimate on Friday?";
  const outdated = { ...updated, suggestion: { ...updated.suggestion, target_stale: true } };
  const warning = "会话有新消息，原回复建议已过期，请先查看或重新起草。";
  const onSource = vi.fn();
  const requestCount = () => calls.list.filter((c) => c.path.endsWith("/suggestion")).length;
  const send = () => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "发送");

  function LoadedEvent() {
    const current = useInbox((state) => state.items[0]);
    return current ? <EventBody item={current} onSource={onSource} /> : null;
  }

  beforeEach(async () => {
    onSource.mockClear();
    calls.items = [item];
    await act(async () => root.render(<LoadedEvent />));
  });

  it.each([false, true])("replaces Send after a same-version conflict (editor: %s) and sends a fresh draft", async (editor) => {
    const edit = "I can send the updated estimate on Thursday.";
    if (editor) {
      await press("修改");
      const area = host.querySelector<HTMLTextAreaElement>("[data-suggestion-editor]")!;
      const setValue = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
      await act(async () => {
        setValue.call(area, edit);
        area.dispatchEvent(new Event("input", { bubbles: true }));
      });
    }
    calls.suggestion = async () => {
      throw new ApiError(409, warning, { code: "reply_target_changed", delivered: "none", retryable: false, item: editor ? outdated : updated });
    };
    expect(send()?.disabled).toBe(false);
    await press("发送");
    expect(host.querySelector('[data-suggestion] [role="status"]')?.textContent).toBe(warning);
    expect(Object.keys(getInbox().uncertainReplies)).toHaveLength(0);
    expect(!send() || send()!.disabled).toBe(true);
    expect(requestCount()).toBe(1);
    if (editor) {
      const area = host.querySelector<HTMLTextAreaElement>("[data-suggestion-editor]")!;
      expect(area.value).toBe(edit);
      expect(area.readOnly).toBe(true);
      expect(area.classList).not.toContain("bg-field");
      expect(area.classList).not.toContain("resize-y");
    } else {
      expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe(item.suggestion.text);
    }

    await press("查看新消息");
    expect(onSource).toHaveBeenCalledWith({ position: "104" });
    calls.detail = { ...outdated, context };
    calls.handoff = async () => ({ item: outdated, session: { machine_id: "m1", session_id: "assistant" } });
    await press("重新起草");
    const redraft = calls.list.find((c) => c.path.endsWith("/handoff"));
    expect(redraft?.json).toMatchObject({ text: expect.stringContaining(context), reuse_pending: true });
    expect(host.textContent).toContain(warning);
    expect(requestCount()).toBe(1);

    const fresh = { ...updated, suggestion: { ...item.suggestion, version: item.suggestion.version + 1, text: "Friday works for me." } };
    await act(async () => replaceItem(fresh));
    calls.suggestion = async () => ({ ...fresh, suggestion: undefined });
    expect(send()?.disabled).toBe(false);
    await press("发送");
    expect(calls.list.filter((c) => c.path.endsWith("/suggestion")).at(-1)?.json).toMatchObject({ version: fresh.suggestion.version, action: "confirm" });
    expect(requestCount()).toBe(2);
  });

  it("shows a projected outdated draft before confirmation and can dismiss it", async () => {
    await act(async () => replaceItem(outdated));
    expect(host.textContent).toContain(warning);
    expect(host.querySelector('[data-event-now="confirm_reply"]')?.textContent).toContain("回复草稿已过期");
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe(item.suggestion.text);
    expect(!send() || send()!.disabled).toBe(true);
    expect(requestCount()).toBe(0);
    calls.suggestion = async () => ({ ...outdated, suggestion: undefined });
    await press("忽略草稿");
    expect(calls.list.filter((c) => c.path.endsWith("/suggestion")).at(-1)?.json).toMatchObject({ version: item.suggestion.version, action: "reject" });
    expect(host.querySelector("[data-suggestion]")).toBeNull();
  });
});

describe("opening an Inbox handling conversation", () => {
  const link = { type: "session" as const, machine_id: "m1", session_id: "inbox-chat" };
  const item: InboxItem = {
    ...plain(reply), id: "larkcli:chat:100", now: "looking", suggestion: undefined,
    handling: { owner: "manager", state: "looking", machine_id: link.machine_id, session_id: link.session_id },
    chain: [{ id: "handling", kind: "handling", text: "助手处理", link }],
  };
  const itemPath = "/inbox/larkcli%3Achat%3A100";

  beforeEach(() => {
    Object.assign(getState(), { sessions: {}, sessionSummaries: [], assistant: { machine_id: "m1", conversations: [] } });
    history.replaceState(null, "", itemPath);
  });

  afterEach(() => {
    Object.assign(getState(), { sessions: {}, sessionSummaries: [], assistant: null });
    resetRoster();
    settleRosterDefault();
    history.replaceState(null, "", "/");
  });

  it.each(["处理对话", "助手处理"])("opens %s in Persona and remembers the Inbox item with no cached session", async (button) => {
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press(button);
    expect(location.pathname + location.search).toBe("/persona/inbox-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it.each(["处理对话", "助手处理"])("keeps %s on the Agent page when a cached session is non-assistant", async (button) => {
    getState().sessions[link.machine_id] = [
      { machine_id: link.machine_id, session_id: link.session_id, assistant: false, title: "Agent", cwd: "", status: "idle" },
    ];
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press(button);
    expect(location.pathname + location.search).toBe("/s/m1/inbox-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it("opens an uncached Agent handling session on its session page", async () => {
    const handling = { ...item.handling, state: "agent", machine_id: "m1", session_id: "agent-chat" };
    act(() => root.render(<EventBody item={{ ...item, handling, chain: undefined }} onSource={() => {}} />));
    await press("处理对话");
    expect(location.pathname + location.search).toBe("/s/m1/agent-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it.each(["处理对话", "Agent suggestion"])("keeps %s on the Agent page when the chain identifies the uncached session as an Agent", async (button) => {
    const chain = [
      { id: "agent", kind: "agent", text: "Handed to Agent", link },
      { id: "suggestion", kind: "handling", text: "Agent suggestion", detail: "Suggested reply", link },
    ];
    act(() => root.render(<EventBody item={{ ...item, chain }} onSource={() => {}} />));
    await press(button);
    expect(location.pathname + location.search).toBe("/s/m1/inbox-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it("opens the uncached Assistant handling conversation while its child Agent is working", async () => {
    const handling = { ...item.handling!, state: "agent" };
    const chain = [...item.chain!, { id: "agent", kind: "agent", text: "Child Agent", link: { ...link, session_id: "child-agent" } }];
    act(() => root.render(<EventBody item={{ ...item, handling, chain }} onSource={() => {}} />));
    await press("处理对话");
    expect(location.pathname + location.search).toBe("/persona/inbox-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it("uses the cached conversation's manager when the Assistant owns the session", async () => {
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Persona", online: true }, { id: "work", name: "Work", online: true }] });
    const session = { machine_id: link.machine_id, session_id: link.session_id, assistant: false, manager: "work", title: "Handling", cwd: "", status: "idle" };
    getState().sessions[link.machine_id] = [session];
    getState().assistant!.conversations = [session];
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press("处理对话");
    expect(location.pathname + location.search).toBe("/persona/inbox-chat?machine=m1&manager=work");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it.each(["处理对话", "助手处理"])("opens %s in its space when the session is only in session summaries", async (button) => {
    getState().sessionSummaries = [
      { machine_id: link.machine_id, session_id: link.session_id, assistant: true, space: "notes", title: "Handling", cwd: "", status: "idle" },
    ];
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press(button);
    expect(location.pathname + location.search).toBe("/tracks/notes/inbox-chat");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id });
  });

  it.each(["处理对话", "助手处理"])("opens %s on the conversation's computer for another manager", async (button) => {
    setRoster({ default: "assistant", managers: [{ id: "assistant", name: "Persona", online: true }, { id: "work", name: "Work", online: true }] });
    history.replaceState(null, "", `${itemPath}?manager=work`);
    act(() => root.render(<EventBody item={{ ...item, manager: "work" }} onSource={() => {}} />));
    await press(button);
    expect(location.pathname + location.search).toBe("/persona/inbox-chat?machine=m1&manager=work");
    expect(inboxReturnTo(history.state)).toEqual({ id: item.id, manager: "work" });
  });

  it("names the handling computer when it differs from the only assistant's computer", async () => {
    Object.assign(getState(), { assistant: { machine_id: "hub", conversations: [] } });
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press("处理对话");
    expect(location.pathname + location.search).toBe("/persona/inbox-chat?machine=m1");
  });

  it.each([{ kind: "agent" }, { kind: "handling", detail: "Agent suggestion" }])("keeps a linked Agent's $kind entry on its session page", async (entry) => {
    act(() => root.render(<EventBody item={{ ...item, chain: [{ ...entry, id: "agent", text: "Agent", link: { ...link, session_id: "agent-chat" } }] }} onSource={() => {}} />));
    await press("Agent");
    expect(location.pathname + location.search).toBe("/s/m1/agent-chat");
  });
});

describe("收件箱事件：详情", () => {
  it("keeps an unknown reply's actual payload readonly without Send or Edit", () => {
    const item: InboxItem = { ...reply, suggestion_attempts: [{ version: 2, status: "unknown", retryable: false,
      text: "实际确认过的修改稿", at: "2026-11-18T13:00:00Z", conversation: reply.suggestion!.conversation }] };
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    expect(buttons()).not.toContain("发送");
    expect(buttons()).not.toContain("修改");
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe("实际确认过的修改稿");
    expect(host.textContent).toContain("请先到原会话确认");
  });
  it.each(["sending", "sent"] as const)("shows actual %s words without a send/edit control in the Inbox", status => {
    const item: InboxItem = { ...reply, suggestion_attempts: [{ version: 2, status, retryable: false,
      text: "实际确认的修改稿", at: "2026-11-18T13:00:00Z", conversation: reply.suggestion!.conversation }] };
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    expect(buttons()).not.toContain("发送");
    expect(buttons()).not.toContain("修改");
    expect(buttons()).not.toContain("重试");
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe("实际确认的修改稿");
    expect(host.querySelector("time")?.dateTime).toBe("2026-11-18T13:00:00Z");
  });
  it("offers frozen-payload Retry only for confirmed retryable non-delivery", async () => {
    const item: InboxItem = { ...reply, suggestion_attempts: [{ version: 2, status: "failed", retryable: true, retry_after: 5,
      text: "实际确认的修改稿", at: "2026-11-18T13:00:00Z", conversation: reply.suggestion!.conversation }] };
    calls.items = [item];
    const { reloadInbox } = await import("../../lib/inbox");
    await act(async () => { await reloadInbox(); });
    calls.suggestion = async () => ({ ...item, suggestion: undefined });
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    expect(buttons()).not.toContain("发送");
    expect(buttons()).not.toContain("修改");
    expect(host.textContent).toContain("5 秒后重试");
    await press("重试");
    const req = calls.list.find(x => x.path.endsWith("/suggestion"))?.json;
    expect(req).toMatchObject({ version: 2, action: "confirm" });
    expect((req as { text?: string }).text).toBeUndefined();
    act(() => root.render(<EventBody item={{ ...item, suggestion_attempts: [{ ...item.suggestion_attempts![0], retryable: false }] }} onSource={() => {}} />));
    expect(buttons()).not.toContain("重试");
  });
  it("removes Retry after its response and readback are lost, despite an older failed receipt", async () => {
    const item: InboxItem = { ...reply, suggestion_attempts: [{ version: 2, status: "failed", retryable: true,
      text: "实际确认的修改稿", at: "2026-11-18T13:00:00Z", conversation: reply.suggestion!.conversation }] };
    calls.items = [item];
    const { reloadInbox } = await import("../../lib/inbox");
    await act(async () => { await reloadInbox(); });
    calls.suggestion = async () => { throw new TypeError("response lost"); };
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    await press("重试");
    expect(buttons()).not.toContain("重试");
    expect(buttons()).not.toContain("发送");
    expect(host.textContent).toContain("请先到原会话确认");
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe("实际确认的修改稿");
  });
  it("calls the section Timeline in English", () => {
    expect(enInboxEvent.chain).toBe("Timeline");
  });
  it("matches every shared timeline case, including via and reported icons", () => {
    for (const c of timeline.cases) {
      const chain = c.input.item.chain;
      expect(chainRows(chain, false).map((e) => e.id), c.name).toEqual(c.expected.folded);
      expect(chainRows(chain, true).map((e) => e.id), c.name).toEqual(c.expected.expanded);
      for (const step of c.expected.steps) {
        const entry = chain.find((e) => e.id === step.id)!;
        expect(chainIconMeaning(entry), `${c.name}/${step.id}`).toBe(step.icon);
        expect(entry.kind === "reported", `${c.name}/${step.id}`).toBe(step.reported);
      }
    }
    expect(chainIconMeaning({ kind: "agent" })).toBe("agents");
    expect(chainIconMeaning({ kind: "agent_stopped" })).toBe("agents");
  });
  it("matches every shared live_state expectation, with no state on older Agent steps or handling", async () => {
    for (const c of timeline.cases.filter((x) => x.expected.live_state)) {
      const sessions: Record<string, Session[]> = {};
      for (const s of c.input.sessions ?? []) {
        (sessions[s.machine_id] ??= []).push({ ...s, title: s.title ?? s.session_id, cwd: "/work", status: s.state } as Session);
      }
      Object.assign(getState(), { sessions });
      const item = { ...plain(reply), id: c.input.item.id ?? c.name, handling: undefined, suggestion: undefined, now: undefined, chain: c.input.item.chain };
      act(() => root.render(<EventBody item={item} onSource={() => {}} />));
      if (c.input.item.chain.length > 3) await press(`展开全部（${c.input.item.chain.length}）`);
      for (const entry of c.input.item.chain) {
        const expected = c.expected.live_state?.find((x) => x.id === entry.id);
        const state = host.querySelector(`[data-chain-id="${entry.id}"] [data-chain-agent-state]`);
        expect(state?.textContent, `${c.name}/${entry.id}`).toBe(expected ? stateName(expected.session_state) : undefined);
      }
    }
  });
  it("draws 摘要, then the reply suggestion and 总结, then all three chain entries without a toggle", async () => {
    act(() => root.render(<EventBody item={reply} onSource={() => {}} />));
    const text = host.textContent ?? "";
    expect(text.indexOf(reply.summary!)).toBeLessThan(text.indexOf("建议回复"));
    expect(text.indexOf("建议回复")).toBeLessThan(text.indexOf(reply.recap!));
    expect(text.indexOf(reply.recap!)).toBeLessThan(text.indexOf("处理时间线"));
    expect(host.querySelector("[data-suggestion-text]")?.textContent).toBe(reply.suggestion!.text);
    expect(buttons()).toEqual(expect.arrayContaining(["驳回", "修改", "发送"]));
    expect(buttons()).not.toContain("补充说明");
    expect([...host.querySelectorAll("[data-chain-entry]")].map((e) => e.getAttribute("data-chain-entry"))).toEqual(["received", "triaged", "handling"]);
    expect(host.querySelector("[data-chain-toggle]")).toBeNull();
  });
  it("puts nowText and its conversation link before the summary, suggestion and background", () => {
    const item = { ...reply, now: "confirm_reply" } as InboxItem;
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    const status = host.querySelector("[data-event-now]")!;
    expect(status.getAttribute("data-event-now")).toBe("confirm_reply");
    expect(status.textContent).toContain("等你确认回复");
    expect(status.textContent).toContain("处理对话");
    const text = host.textContent ?? "";
    expect(text.indexOf("等你确认回复")).toBeLessThan(text.indexOf(item.summary!));
    expect(text.indexOf(item.summary!)).toBeLessThan(text.indexOf("建议回复"));
    expect(text.indexOf("建议回复")).toBeLessThan(text.indexOf(item.recap!));
    expect(text.indexOf(item.recap!)).toBeLessThan(text.indexOf("处理时间线"));
  });
  it("orders a locally constructed open item as status, summary, suggestion, recap and timeline", () => {
    const item: InboxItem = {
      id: "local:suggestion-order",
      source: "mail",
      kind: "mail",
      account: "local",
      account_name: "Local",
      title: "Review the proposal",
      preview: "Please review the proposal",
      count: 1,
      now: "confirm_reply",
      handling: { owner: "manager", state: "looking", machine_id: "local-machine", session_id: "local-session" },
      summary: "The proposal is ready for review.",
      suggestion: { version: 1, kind: "reply", text: "Thanks, I will review it." },
      recap: "The sender asked for feedback yesterday.",
      chain: [{ id: "local-triaged", kind: "triaged", text: "Sorted for review" }],
    };
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    const selectors = ["[data-event-now]", "[data-event-summary]", "[data-suggestion]", "[data-event-recap]", "[data-event-chain]"];
    const ordered = selectors.map((selector) => {
      const element = host.querySelector(selector);
      expect(element, selector).not.toBeNull();
      return element!;
    });
    for (let i = 1; i < ordered.length; i++) {
      expect(ordered[i - 1].compareDocumentPosition(ordered[i]) & Node.DOCUMENT_POSITION_FOLLOWING, `${selectors[i - 1]} before ${selectors[i]}`).not.toBe(0);
    }
    expect(ordered[0].getAttribute("data-event-now")).toBe("confirm_reply");
    expect(ordered[0].textContent).toContain("等你确认回复");
    expect(buttons()).toContain("处理对话");
    expect(buttons()).not.toContain("补充说明");
  });
  it("uses rowMeta without a time and moves the source control into the small line (查看对话 for a chat); an older item keeps sourceLine and its time", () => {
    const embedded = { ...showcase.items[0], lark: reply.lark };
    act(() => root.render(<InboxDetail item={embedded} loaded />));
    expect(host.querySelector("[data-detail-meta] span")?.textContent).toBe("订单群 · 张三：好的，我看一下新的");
    expect(host.querySelector("[data-detail-meta] button")?.textContent).toBe("查看对话");
    expect(host.querySelector("[data-detail-meta] button")?.getAttribute("aria-expanded")).toBe("false");
    expect(host.querySelector('[data-event-body="embedded"]')).toBeNull();
    expect(host.querySelector("[data-event-now]")?.textContent).toContain("等张三确认新报价");
    expect(host.querySelector("[data-event-now]")?.textContent).toContain("问更正后的报价行不行");

    const withWhere = { ...plain(reply), id: "where-source", where: "订单群" } as InboxItem;
    act(() => root.render(<InboxDetail item={withWhere} loaded />));
    const current = host.querySelector("[data-detail-meta]")!;
    expect(current.querySelector("span")?.textContent).toBe(rowMeta(withWhere));
    expect(current.querySelector("time")).toBeNull();
    expect(current.querySelector("button")?.textContent).toBe("看原文");
    expect([...host.querySelectorAll("button")].filter((b) => b.textContent?.trim() === "看原文")).toHaveLength(1);

    const old = { ...plain(reply), id: "old-source" };
    act(() => root.render(<InboxDetail item={old} loaded />));
    const legacy = host.querySelector("[data-detail-meta]")!;
    expect(legacy.querySelector("span")?.textContent).toBe(sourceLine(old));
    // the time by the one time rule (#23234), its exact form for screen readers after it
    const time = when(old.updated_at);
    expect(legacy.textContent).toBe(`${sourceLine(old)}${sourceLine(old) && time ? ` · ${time}` : time}${whenExact(old.updated_at)}看原文`);
    expect(legacy.querySelector("button")?.textContent).toBe("看原文");
  });
  it("renders showcase sc-1 folded and expanded, with reported apart and the Agent's live state", async () => {
    Object.assign(getState(), { sessions: { m1: showcase.sessions } });
    act(() => root.render(<EventBody item={showcase.items[0]} onSource={() => {}} />));
    const ids = () => [...host.querySelectorAll("[data-chain-id]")].map((e) => e.getAttribute("data-chain-id"));
    expect(ids()).toEqual(["c5", "c6", "c7"]);
    const reported = host.querySelector('[data-chain-id="c5"]')!;
    expect(reported.getAttribute("data-chain-reported")).toBe("");
    expect(reported.textContent).toContain("助手说明");
    expect(reported.querySelector('[data-chain-icon="reported"]')).not.toBeNull();
    expect(reported.querySelector('[data-chain-glyph="chat"]')).not.toBeNull();
    await press("展开全部（7）");
    expect(ids()).toEqual(["c1", "c2", "c3", "c4", "c5", "c6", "c7"]);
    expect(host.querySelector('[data-chain-id="c1"] [data-chain-glyph="link"]')).not.toBeNull();
    expect(host.querySelector('[data-chain-id="c3"] [data-chain-glyph="code"]')).not.toBeNull();
    expect(host.querySelector('[data-chain-id="c4"] [data-chain-glyph="code"]')).not.toBeNull();
    expect(host.querySelector('[data-chain-id="c2"] [data-chain-agent-state]')).toBeNull();
    expect(host.querySelector('[data-chain-id="c3"] [data-chain-agent-state]')).toBeNull();
    expect(host.querySelector('[data-chain-id="c4"] [data-chain-agent-state]')?.textContent).toBe("完成未看");
    await press("收起");
    expect(ids()).toEqual(["c5", "c6", "c7"]);
  });
  it("uses trimmed reported detail with full expansion, falls back to legacy text, and keeps other details expandable", async () => {
    const item: InboxItem = {
      ...plain(reply),
      chain: [
        { id: "reported-detail", kind: "reported", text: "Assistant says: duplicated legacy words", detail: "  First line\nSecond line  " },
        { id: "reported-legacy", kind: "reported", text: "Assistant says: legacy words" },
        { id: "other-detail", kind: "triaged", text: "Sorted", detail: "The basis" },
      ],
    };
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    const row = (id: string) => host.querySelector(`[data-chain-id="${id}"]`)!;
    expect(row("reported-detail").querySelector("button span.truncate")?.textContent).toBe("First line\nSecond line");
    expect(row("reported-detail").textContent).not.toContain("Assistant says: duplicated legacy words");
    expect(row("reported-detail").querySelector("button")!.disabled).toBe(false);
    expect(row("reported-detail").querySelector("button")!.getAttribute("aria-expanded")).toBe("false");
    await act(async () => row("reported-detail").querySelector("button")!.click());
    expect(row("reported-detail").querySelector("[data-chain-detail]")?.textContent).toBe("  First line\nSecond line  ");
    expect(row("reported-legacy").querySelector("button span.truncate")?.textContent).toBe("Assistant says: legacy words");
    expect(row("reported-legacy").querySelector("button")!.disabled).toBe(true);
    const other = row("other-detail");
    expect(other.querySelector("button")!.disabled).toBe(false);
    await act(async () => other.querySelector("button")!.click());
    expect(other.querySelector("[data-chain-detail]")?.textContent).toBe("The basis");
    act(() => root.render(<EventBody item={{ ...item, chain: [{ id: "reported-legacy", kind: "reported", text: "Assistant says: legacy words", detail: " \n " }] }} onSource={() => {}} />));
    expect(row("reported-legacy").querySelector("button span.truncate")?.textContent).toBe("Assistant says: legacy words");
  });
  it("draws an assistant row's text as Markdown, and an older row's chain message without its marks (#9041)", async () => {
    const assistant: InboxItem = {
      ...plain(reply), id: "assistant:s3", source: "assistant", kind: "assistant_post", handling: undefined, suggestion: undefined, now: undefined, recap: undefined,
      summary: "Briefing · Mon Today: one tutorial. Classes Tutorial Short quiz", preview: "Briefing · Mon Today: one tutorial…",
      body: "**Briefing · Mon**\nToday: one tutorial.\n\n**Classes**\n- **Tutorial**\n- Short quiz",
      chain: [{ id: "c1", kind: "received", text: "1 new message", count: 1, messages: [{ text: "**Briefing · Mon** Today: one tutorial. **Classes** - **Tut…" }] }],
    };
    act(() => root.render(<EventBody item={assistant} onSource={() => {}} />));
    const text = host.querySelector("[data-event-text]")!;
    expect(text.querySelector("strong")?.textContent).toBe("Briefing · Mon");
    expect(text.querySelectorAll("li")).toHaveLength(2);
    expect(text.textContent).not.toContain("**");
    expect(host.querySelector("[data-event-summary]")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-chain-id="c1"] button')!.click());
    expect(host.querySelector('[data-chain-id="c1"] [data-chain-detail]')?.textContent).toBe("**Briefing · Mon** Today: one tutorial. **Classes** - **Tut…");
    expect(host.querySelector('[data-chain-id="c1"] [data-chain-detail] p')?.className).toContain("line-clamp-3"); // its whole text is above
    act(() => root.render(<EventBody item={{ ...assistant, body: undefined, summary: "**Briefing · Mon** Today: one tutorial. **Classes** - **Tutorial** - Short quiz" }} onSource={() => {}} />));
    expect(host.querySelector("[data-event-text] strong")?.textContent).toBe("Briefing · Mon");
    expect(host.querySelector('[data-chain-id="c1"] [data-chain-detail]')?.textContent).toBe("Briefing · Mon Today: one tutorial. Classes Tut…");
  });
  it("gives an assistant row's received entry one arrow: it goes to the conversation, its text is above (#9930)", () => {
    const assistant: InboxItem = {
      ...plain(reply), id: "assistant:s4", source: "assistant", kind: "assistant_post", handling: undefined, suggestion: undefined, now: undefined, recap: undefined,
      body: "Today: one tutorial.",
      chain: [{ id: "c1", kind: "received", text: "1 new message", count: 1, link: { type: "source", url: "https://hub.example.com/persona/c-1" }, messages: [{ text: "Today: one tutorial." }] }],
    };
    act(() => root.render(<EventBody item={assistant} onSource={() => {}} />));
    expect(host.querySelectorAll('[data-chain-id="c1"] button')).toHaveLength(1);
    // another source's entry that goes somewhere keeps its messages, opened beside it
    act(() => root.render(<EventBody item={{ ...assistant, source: "github" }} onSource={() => {}} />));
    expect(host.querySelectorAll('[data-chain-id="c1"] button')).toHaveLength(2);
  });
  it("opens assistant report links on the source machine from the Inbox item", async () => {
    const item: InboxItem = {
      ...plain(reply), id: "assistant:report", source: "assistant", kind: "assistant_post",
      summary: "Daily report", body: "[Daily report](/tmp/daily.html)", suggestion: undefined,
      handling: undefined, agent: undefined, chain: undefined, connector: { thread: "m1/report-session" },
    };
    const reportHref = async (post: InboxItem) => {
      await act(async () => root.render(<EventBody item={post} onSource={() => {}} />));
      return host.querySelector("[data-event-text] a")?.getAttribute("href");
    };
    expect(await reportHref(item)).toBe("/machines/m1/html?path=%2Ftmp%2Fdaily.html");
    expect(await reportHref({ ...item, handling: { owner: "manager", state: "looking", machine_id: "m2", session_id: "s2" } }))
      .toBe("/machines/m2/html?path=%2Ftmp%2Fdaily.html");
    expect(await reportHref({ ...item, agent: { machine_id: "m3", session_id: "s3", state: "idle" } }))
      .toBe("/machines/m3/html?path=%2Ftmp%2Fdaily.html");
    expect(await reportHref({ ...item, connector: undefined, chain: [
      { id: "link", kind: "session", text: "Conversation", link: { type: "session", machine_id: "m4", session_id: "s4" } },
    ] })).toBe("/machines/m4/html?path=%2Ftmp%2Fdaily.html");
  });
  it("labels each kind's buttons", () => {
    act(() => root.render(<EventBody item={agentSuggestion} onSource={() => {}} />));
    expect(buttons()).toEqual(expect.arrayContaining(["驳回", "修改", "开始"]));
    act(() => root.render(<EventBody item={conclusion} onSource={() => {}} />));
    expect(buttons()).toEqual(expect.arrayContaining(["驳回", "知道了"]));
    expect(buttons()).not.toContain("修改");
    act(() => root.render(<EventBody item={{ ...reply, suggestion: { ...reply.suggestion!, handback: true } }} onSource={() => {}} />));
    expect(buttons()).toEqual(expect.arrayContaining(["驳回", "修改", "确认"]));
    expect(host.textContent).toContain("需要你判断");
  });
  it("says 「AI 正在准备建议」 for 急事, why it failed, and what a working one waits for", () => {
    act(() => root.render(<EventBody item={urgent} onSource={() => {}} />));
    expect(host.querySelector("[data-event-preparing]")?.textContent).toContain("AI 正在准备建议");
    expect(host.querySelector("[data-suggestion]")).toBeNull();
    act(() => root.render(<EventBody item={failed} onSource={() => {}} />));
    expect(host.querySelector("[data-event-failed]")?.textContent).toContain("处理超时了");
    expect(buttons()).toContain("再试一次");
    act(() => root.render(<EventBody item={waiting} onSource={() => {}} />));
    expect(host.querySelector('[data-event-handling="waiting"]')?.textContent).toContain("等待对方回复");
    expect(host.querySelector("[data-event-related]")?.textContent).toContain("评审材料");
  });
  it("说一句 without a suggestion sends version zero, the words and the item's manager", async () => {
    const item: InboxItem = { ...failed, manager: "m-work", handling: undefined };
    calls.suggestion = () => Promise.resolve({ ...item, handling: { owner: "manager", state: "looking" } });
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    expect(buttons()).not.toContain("再试一次");
    await press("补充说明");
    const input = host.querySelector<HTMLInputElement>("[data-event-say-input]")!;
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(input, "接着看一下");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await press("补充说明");
    await flush();
    const sent = calls.list.find((c) => c.path.endsWith("/suggestion"));
    expect(sent?.path).toBe("/inbox/lark:oc_demo6:600/suggestion");
    expect(sent?.json).toMatchObject({ version: 0, action: "instruct", text: "接着看一下" });
    expect(sent?.headers).toEqual({ "X-Persona-Manager": "m-work" });
    expect(host.querySelector("[data-event-say]")).toBeNull();
    expect(vi.mocked(toast).mock.calls.at(-1)).toEqual(["已交给 AI，正在重新生成建议", "ok"]);
  });
  it("retries failed handling on the item's manager and shows the accepted state", async () => {
    const item: InboxItem = { ...plain(failed), manager: "m-work", now: "failed" };
    const retried: InboxItem = { ...item, now: "looking", handling: { owner: "manager", state: "looking" } };
    calls.items = [item];
    const Detail = () => <InboxDetail item={useInbox((s) => s.items[0])} loaded />;
    let resolveRetry!: (item: InboxItem) => void;
    calls.retry = () => new Promise((resolve) => { resolveRetry = resolve; });
    act(() => root.render(<Detail />));
    await flush();
    expect(buttons()).toContain("再试一次");
    expect(buttons()).not.toContain("补充说明");
    await press("再试一次");
    const button = host.querySelector<HTMLButtonElement>('[data-testid="inbox-retry"]')!;
    expect(button.disabled).toBe(true);
    expect(button.getAttribute("aria-busy")).toBe("true");
    await act(async () => button.click());
    expect(calls.list.filter((c) => c.method === "POST")).toEqual([
      { path: "/inbox/lark:oc_demo6:600/retry", method: "POST", headers: { "X-Persona-Manager": "m-work" } },
    ]);
    await act(async () => resolveRetry(retried));
    expect(host.querySelector('[data-event-handling="looking"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="inbox-retry"]')).toBeNull();
    expect(vi.mocked(toast).mock.calls.at(-1)).toEqual(["已请 AI 重新处理", "ok"]);
  });
  it("a stale retry refreshes the item and says why", async () => {
    calls.retry = () => Promise.reject(new ApiError(409, "这件事已经不需要重试", { code: "inbox_retry_stale" }));
    act(() => root.render(<EventBody item={failed} onSource={() => {}} />));
    await press("再试一次");
    await flush();
    expect(calls.list.some((c) => c.path.startsWith("/inbox?sources=all"))).toBe(true); // the list again, a delta when it can
    expect(vi.mocked(toast).mock.calls.at(-1)).toEqual(["这件事已经不需要重试", "info"]);
  });
  it("keeps a failed item retryable after a request failure and hides Retry for running and filed items", async () => {
    act(() => root.render(<EventBody item={failed} onSource={() => {}} />));
    await press("再试一次");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="inbox-retry"]')?.disabled).toBe(false);
    expect(vi.mocked(toast).mock.calls.at(-1)).toEqual(["无法重试：offline", "error"]);
    act(() => root.render(<EventBody item={{ ...failed, now: "failed", handling: { owner: "manager", state: "looking" } }} onSource={() => {}} />));
    expect(host.querySelector('[data-testid="inbox-retry"]')).toBeNull();
    act(() => root.render(<EventBody item={{ ...failed, done_at: failed.updated_at }} onSource={() => {}} />));
    expect(host.querySelector('[data-testid="inbox-retry"]')).toBeNull();
  });
  it("修改: edits the text and confirms it, or 说一句话 goes back as an instruction", async () => {
    act(() => root.render(<EventBody item={reply} onSource={() => {}} />));
    await press("修改");
    const area = host.querySelector<HTMLTextAreaElement>("[data-suggestion-editor]")!;
    expect(area.value).toBe(reply.suggestion!.text);
    expect(area.classList).toContain("resize-y");
    expect(area.classList).toContain("max-h-[45vh]");
    expect(area.rows).toBe(2);
    const say = host.querySelector<HTMLInputElement>("[data-suggestion-say]")!;
    const sayButton = () => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "补充说明")!;
    expect(sayButton().disabled).toBe(true);
    // a React-controlled input: set the value through the native setter, then fire input
    const setValue = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setValue.call(say, "别这么回，先问时间");
      say.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(sayButton().disabled).toBe(false);
    await act(async () => sayButton().click());
    await flush();
    const sent = calls.list.find((c) => c.path.endsWith("/suggestion"));
    expect(sent?.path).toBe("/inbox/lark:oc_demo1:100/suggestion");
    expect(sent?.json).toMatchObject({ version: 2, action: "instruct", text: "别这么回，先问时间" });
    // it did not go through (offline here): the editor stays with the words
    expect(host.querySelector("[data-suggestion-editor]")).not.toBeNull();
  });

  it("fits the editor to wrapped text on open", async () => {
    const longReply = {
      ...reply,
      suggestion: { ...reply.suggestion!, text: "我把确认过的时间和交付安排都写在这里，方便会前对照。".repeat(7) },
    };
    act(() => root.render(<EventBody item={longReply} onSource={() => {}} />));
    const height = vi.spyOn(HTMLTextAreaElement.prototype, "scrollHeight", "get").mockReturnValue(204);
    try {
      await press("修改");
      const area = host.querySelector<HTMLTextAreaElement>("[data-suggestion-editor]")!;
      expect(area.value).toBe(longReply.suggestion.text);
      expect(area.style.getPropertyValue("--reply-draft-height")).toBe("204px");
    } finally {
      height.mockRestore();
    }
  });
  it("a chain entry goes to its source at its position, or opens its messages in place", async () => {
    const onSource = vi.fn();
    act(() => root.render(<EventBody item={reply} onSource={onSource} />));
    const received = host.querySelector('[data-chain-entry="received"]')!;
    await act(async () => received.querySelector("button")!.click());
    expect(onSource).toHaveBeenCalledWith({ position: "100", uid: undefined });
    await act(async () => received.querySelector<HTMLButtonElement>("button[aria-label]")!.click());
    expect(received.querySelector("[data-chain-detail]")?.textContent).toContain("客户催报价了");
    const triaged = host.querySelector('[data-chain-entry="triaged"]')!;
    await act(async () => triaged.querySelector("button")!.click());
    expect(triaged.querySelector("[data-chain-detail]")?.textContent).toBe("需要你 · 私聊直接提问");
  });
  it("opens on the event, 看原文 shows the item's own page, 看处理 goes back", async () => {
    act(() => root.render(<InboxDetail item={plain(reply)} loaded />));
    expect(host.querySelector("[data-event-body]")).not.toBeNull();
    expect(host.textContent).not.toContain(reply.preview);
    await press("看原文");
    expect(host.querySelector("[data-event-body]")).toBeNull();
    expect(host.textContent).toContain(reply.preview);
    await press("看处理");
    expect(host.querySelector("[data-event-body]")).not.toBeNull();
  });
  it("a Feishu item starts with its chat closed; 查看对话 opens it in the side panel and a chain entry focuses its message (#3262)", async () => {
    const item: InboxItem = { ...reply, lark: { ...reply.lark!, start_position: "102" } };
    const around = () => calls.list.map((c) => c.path).filter((p) => p.includes("around="));
    const reports = () => calls.list.filter((c) => c.method === "POST" && /\/lark\/conversations\/[^/]+\/read(?:\?|$)/.test(c.path));
    const chatShown = () => {
      const p = getPanel();
      return p?.kind === "inbox-chat" && p.key === itemKey(item);
    };
    const settle = async () => {
      await flush();
      await act(async () => { await vi.dynamicImportSettled(); }); // the panel's body is a lazy chunk
      await flush();
    };
    const panelHost = mountSidePanel();
    act(() => root.render(<InboxDetail item={item} loaded />));
    await settle();
    expect(host.querySelector('[data-event-body="embedded"]')).toBeNull();
    expect(buttons()).toContain("查看对话");
    expect(getPanel()).toBeNull();
    expect(around()).toEqual([]); // the closed chat has not read its conversation
    expect(reports()).toEqual([]);
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="inbox-original-row-toggle"]')!.click());
    await settle();
    expect(chatShown()).toBe(true);
    expect(panelHost.querySelector("[data-side-panel]")).not.toBeNull();
    expect(host.querySelector('[data-event-body="embedded"]')).toBeNull(); // beside the event, not under it
    expect(around().at(-1)).toContain("around=102"); // the chat, at the first new message
    const received = host.querySelector('[data-chain-entry="received"]')!;
    await act(async () => received.querySelector("button")!.click());
    await settle();
    expect(chatShown()).toBe(true); // the panel stays open
    expect(around().at(-1)).toContain("around=100");
  });
  it.skipIf(!installedMailbox)("a mail item expands inline read-only without auto-marking seen; a chain entry opens that UID and Mark as read writes flags (#5471, #36556)", async () => {
    await preloadMailbox("Body");
    const item: InboxItem = { ...agentSuggestion, mail: { ...agentSuggestion.mail!, uids: [88, 89] } };
    const reads = () => calls.list.map((c) => c.path).filter((p) => p.startsWith("/mail/messages/") && !p.endsWith("/flags"));
    const flags = () => calls.list.map((c) => c.path).filter((p) => p.endsWith("/flags"));
    act(() => root.render(<InboxDetail item={item} loaded />));
    await flush();
    expect(host.querySelector('[data-event-body="embedded"]')).not.toBeNull();
    expect(reads()).toEqual(["/mail/messages/a1/89?mailbox=INBOX"]);
    expect(flags()).toEqual([]);
    expect(host.textContent).toContain("mail body 89");
    const received = host.querySelector('[data-chain-entry="received"]')!;
    await act(async () => received.querySelector("button")!.click());
    await flush();
    expect(host.querySelector('[data-event-body="embedded"]')).not.toBeNull();
    expect(reads().at(-1)).toBe("/mail/messages/a1/88?mailbox=INBOX");
    expect(flags()).toEqual([]);
    expect(host.textContent).toContain("mail body 88");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="mail-mark-read"]')!.click());
    await flush();
    expect(flags()).toEqual(["/mail/messages/a1/88/flags"]);
    await press("查看最新邮件");
    await flush();
    expect(reads().at(-1)).toBe("/mail/messages/a1/89?mailbox=INBOX");
    expect(host.textContent).toContain("mail body 89");
    expect(buttons()).not.toContain("查看最新邮件");
  });
  it("an older hub's item: no event body, no 看原文, the AI 分身's draft as before", () => {
    const old = renderToStaticMarkup(<InboxDetail item={plain(legacy(reply))} loaded />);
    expect(old).not.toContain("data-event-body");
    expect(old).not.toContain("看原文");
    expect(old).toContain("查看草稿");
    expect(old).toContain(reply.preview);
    // with a suggestion the draft is the suggestion: not offered twice
    expect(renderToStaticMarkup(<InboxDetail item={plain(reply)} loaded />)).not.toContain("查看草稿");
  });
});

describe("收件箱事件：已处理", () => {
  it("uses nowText and the processing-conversation link for a done item, without open-item actions", () => {
    const item = { ...managerDone, now: "done_manager" } as InboxItem;
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    const status = host.querySelector("[data-event-now]")!;
    expect(status.textContent).toContain("助手看完，不用管");
    expect(status.textContent).toContain("处理对话");
    expect(host.querySelector("[data-event-manager-done]")).toBeNull();
    expect(buttons()).not.toContain("补充说明");
    expect(buttons()).not.toContain("再试一次");
  });
  it("keeps the manager's legacy words and puts its processing conversation on the same line", async () => {
    act(() => root.render(<EventBody item={managerDone} onSource={() => {}} />));
    const status = host.querySelector('[data-event-handling="done"]')!;
    expect(status.textContent).toContain("已由助手处理");
    expect(status.textContent).toContain("处理对话");
    expect(host.querySelector("[data-event-manager-done]")).toBeNull();
    expect(host.querySelector("[data-suggestion]")).toBeNull();
    expect(buttons()).not.toContain("补充说明");
    expect(buttons()).not.toContain("再试一次");
    const done = host.querySelector('[data-chain-entry="done"]')!;
    expect(done.textContent).toContain("管理者看完，不用管");
    expect(done.querySelector("button")!.disabled).toBe(true); // no link, nothing to expand
    expect(done.querySelector("svg path")?.getAttribute("d")).toBeTruthy();
  });
  it("gives an older done item with a conversation that link alone, and no open-item actions", () => {
    const item = { ...managerDone, id: "old-user-done", done_by: "user" } as InboxItem;
    act(() => root.render(<EventBody item={item} onSource={() => {}} />));
    expect(buttons()).toContain("处理对话");
    expect(host.querySelector("[data-event-handling]")).toBeNull();
    expect(host.querySelector("[data-event-manager-done]")).toBeNull();
    expect(buttons()).not.toContain("补充说明");
    expect(buttons()).not.toContain("再试一次");
  });
  it("leaves an older done item without a conversation on its legacy presentation", () => {
    const manager = { ...managerDone, handling: undefined };
    act(() => root.render(<EventBody item={manager} onSource={() => {}} />));
    expect(host.querySelector("[data-event-manager-done]")?.textContent).toBe("已由助手处理");
    expect(host.textContent).not.toContain("处理对话");
    const user = { ...manager, id: "old-user-no-conversation", done_by: "user" } as InboxItem;
    act(() => root.render(<EventBody item={user} onSource={() => {}} />));
    expect(host.querySelector("[data-event-manager-done]")).toBeNull();
    expect(host.querySelector("[data-event-handling]")).toBeNull();
    expect(host.textContent).not.toContain("处理对话");
    expect(buttons()).not.toContain("补充说明");
    expect(buttons()).not.toContain("再试一次");
  });
  it("a conclusion in 知悉即可 stays listed with its card until 知道了", () => {
    act(() => root.render(<EventBody item={conclusion} onSource={() => {}} />));
    expect(host.querySelector('[data-suggestion="conclusion"]')).not.toBeNull();
  });
});

describe("收件箱事件：列表", () => {
  // the section bar opens on 需要你 (#9053): these cases read every section, 全部
  const showAll = () => act(() => host.querySelector<HTMLButtonElement>('[data-bar-choice="all"]')!.click());
  it("has 进行中 between 需要你 and 知悉即可, marks the rows, and draws a suggestion instead of the draft", async () => {
    calls.items = fixture.items;
    act(() => root.render(<InboxList />));
    await flush();
    showAll();
    const titles = [...host.querySelectorAll("[data-section-title]")].map((s) => s.textContent);
    expect(titles).toEqual(["需要你", "进行中", "知悉即可", "已折叠", "已处理"]);
    const row = (id: string) => host.querySelector(`[data-item="${id}"]`)!;
    expect(row(reply.id).querySelector('[data-event-mark="suggestion"]')?.textContent).toContain("建议回复");
    expect(row(reply.id).textContent).not.toContain("AI 分身草拟的回复"); // the mirrored draft is not drawn too
    expect(row(urgent.id).querySelector('[data-event-mark="preparing"]')?.textContent).toContain("AI 正在准备建议");
    expect(row(waiting.id).querySelector('[data-event-mark="working"]')?.textContent).toBe("等待对方回复");
    expect(row(failed.id).querySelector('[data-event-mark="failed"]')).not.toBeNull();
    expect(row(managerDone.id).querySelector('[data-event-mark="manager-done"]')?.textContent).toBe("已由助手处理");
    expect(row(conclusion.id).closest("[data-section]")?.getAttribute("data-section")).toBe("fyi");
    // In progress never folds: no toggle on its title, its rows always shown
    const working = host.querySelector('[data-section="working"]')!;
    expect(working.querySelector("[aria-expanded]:not([data-row-action])")).toBeNull(); // a row's to-do menu is not a fold
    expect(working.querySelector(`[data-item="${waiting.id}"]`)).not.toBeNull();
    expect(host.querySelector('[data-section="action"] [aria-expanded]')).not.toBeNull();
  });
  it("draws the five shared showcase rows with their state words and icons", async () => {
    calls.items = showcase.items;
    act(() => root.render(<InboxList />));
    await flush();
    showAll();
    const mark = (id: string) => host.querySelector(`[data-item="${id}"] [data-event-mark="now"]`)!;
    expect(mark("sc-1").getAttribute("data-event-icon")).toBe("clock");
    expect(mark("sc-1").textContent).toContain("等张三确认新报价");
    expect(mark("sc-2").getAttribute("data-event-icon")).toBe("needs-you");
    expect(mark("sc-2").textContent).toBe("等你确认回复");
    expect(host.querySelector('[data-item="sc-2"]')?.textContent).not.toContain("约，中午见。");
    expect(mark("sc-3").getAttribute("data-event-icon")).toBe("none");
    expect(mark("sc-3").textContent).toBe("知悉即可");
    expect(mark("sc-4").getAttribute("data-event-icon")).toBe("needs-you");
    expect(mark("sc-4").textContent).toBe("看过 3 次还没动静，还要跟吗？");
    expect(mark("sc-5").getAttribute("data-event-icon")).toBe("check");
    expect(mark("sc-5").textContent).toBe("你回过了");
  });
  it("an older hub's list: the four sections and the draft card as before", async () => {
    calls.items = fixture.items.map(legacy);
    act(() => root.render(<InboxList />));
    await flush();
    showAll();
    const titles = [...host.querySelectorAll("[data-section-title]")].map((s) => s.textContent);
    expect(titles).toEqual(["需要你", "知悉即可", "已折叠", "已处理"]);
    expect(host.querySelector("[data-event-mark]")).toBeNull();
    expect(host.querySelector(`[data-item="${reply.id}"]`)?.textContent).toContain("AI 分身草拟的回复");
  });
});

describe("kind=agent suggestion metadata badges and edit overrides", () => {
  it("shows new-agent, readonly, tier, and model badges and lets the user toggle readonly before confirming", async () => {
    const suggestion = {
      version: 5, kind: "agent" as const, text: "Inspect release dashboard metrics",
      tier: "bulk", model: "claude-haiku-4-5", readonly: true,
    };
    const item = { ...plain(reply), now: "confirm_agent", suggestion };
    replaceItem(item);
    await act(async () => root.render(<EventBody item={item} onSource={() => {}} />));

    expect(host.querySelector('[data-agent-mode="new"]')?.textContent).toContain("新开 Agent");
    expect(host.querySelector("[data-agent-readonly]")?.textContent).toContain("只读");
    expect(host.querySelector('[data-agent-tier="bulk"]')?.textContent).toContain("bulk");
    expect(host.querySelector('[data-agent-model="claude-haiku-4-5"]')?.textContent).toContain("claude-haiku-4-5");
    expect(buttons()).toContain("开始");

    // Open Edit, toggle readonly off, edit prompt, and confirm.
    const editBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "修改")!;
    act(() => editBtn.click());
    const toggle = host.querySelector<HTMLButtonElement>('[data-agent-controls] button[role="switch"]')!;
    act(() => toggle.click());
    expect(host.querySelector("[data-agent-readonly]")).toBeNull();

    calls.list = [];
    calls.suggestion = async () => ({ ...item, suggestion: undefined });
    const confirmBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "开始")!;
    await act(async () => confirmBtn.click());
    expect(calls.list).toEqual([expect.objectContaining({
      method: "POST",
      json: expect.objectContaining({ version: 5, action: "confirm", readonly: false }),
    })]);
  });

  it("shows continue-agent badge and lets the user confirm directly or switch to starting a new readonly Agent", async () => {
    const suggestion = {
      version: 8, kind: "agent" as const, text: "Add summary column to the table",
      machine_id: "box", session_id: "ag-existing-1", target_title: "Weekly report",
    };
    const item = { ...plain(reply), now: "confirm_agent", suggestion };
    replaceItem(item);
    await act(async () => root.render(<EventBody item={item} onSource={() => {}} />));

    expect(host.querySelector("[data-suggestion]")?.textContent).toContain("Weekly report");
    expect(host.querySelector('[data-agent-mode="continue"]')?.textContent).toContain("继续原 Agent");
    expect(host.querySelector("[data-agent-readonly]")).toBeNull();
    expect(buttons()).toContain("继续");

    // Open Edit -> toggle "改为新开 Agent" -> readonly switch appears -> confirm sends start_new=true & readonly=true.
    const editBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "修改")!;
    act(() => editBtn.click());
    const switches1 = host.querySelectorAll<HTMLButtonElement>('[data-agent-controls] button[role="switch"]');
    expect(switches1).toHaveLength(1);
    act(() => switches1[0].click());
    expect(host.querySelector('[data-agent-mode="new"]')).not.toBeNull();
    expect(buttons()).toContain("开始");
    const switches2 = host.querySelectorAll<HTMLButtonElement>('[data-agent-controls] button[role="switch"]');
    expect(switches2).toHaveLength(2);
    act(() => switches2[1].click());
    expect(host.querySelector("[data-agent-readonly]")).not.toBeNull();

    calls.list = [];
    calls.suggestion = async () => ({ ...item, suggestion: undefined });
    const confirmBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "开始")!;
    await act(async () => confirmBtn.click());
    expect(calls.list).toEqual([expect.objectContaining({
      method: "POST",
      json: expect.objectContaining({ version: 8, action: "confirm", start_new: true, readonly: true }),
    })]);
    expect(toast).toHaveBeenCalledWith("Agent 已启动", "ok");
  });
});
