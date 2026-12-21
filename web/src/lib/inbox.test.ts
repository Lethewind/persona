import { registerTestMailbox } from "../test/mailbox-fixture";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const hub = vi.hoisted(() => ({ listeners: new Map<string, ((message: Record<string, unknown>) => void)[]>() }));
vi.mock("./store", () => ({
  onHubEvent: (type: string, l: (message: Record<string, unknown>) => void) => {
    hub.listeners.set(type, [...(hub.listeners.get(type) ?? []), l]);
    return () => {};
  },
}));
vi.mock("../ui/atoms", () => ({ toast: vi.fn() }));

import { applyInboxDelta, badgeCount, conversationRoute, interactionAsk, interactionAskLine, interactionMuted, interactionTitle, mergeMessages, needFullInbox, needInboxPage, reloadInbox, resetInboxForTests, shortTime, triage, unsentReplies, withToken, type InboxFilter, type InboxItem, type InboxTriage, type LarkMessage } from "./inbox";
import { connectorReference, getInbox, itemPath, loadOlderDone, loadRoutedItem, refreshInbox, setDone, muteCovers } from "./inbox-more";
import { bulkMessage, moveToFolder, muteItem, sendReply, setAllDone, setDocStatus } from "./inbox-writes";
import { kindLabel, sections, waitingAgents } from "./inbox-list";
import { fromLine } from "./inbox-now";
import { labelIsUrgent } from "./inbox-page";
import { bulkScope, bulkScopeName, canDraft, cardText, connectorSources, contextXML, sourceLine, docChangeLine, emojiLabel, mailAccounts, openTitle, openURL, repeatsSummary, handOffMessage, momentText, nextLarkPosition, partRuns, replyLarkMessage, sendLarkMessage, triageBanner, TRIAGE_REASONS, TRIAGE_SETTINGS, listInboxMutes, muteLine, muteShortName, muteTitle, unmuteInbox } from "./inbox-page";
import { lineSummary, markdownBody, markdownInSummary, withoutMarks } from "./inbox-markdown";
import { toast } from "../ui/atoms";
import type { AgentMutes } from "./agent-groups";
import type { AssistantInfo, Interaction, Session } from "./types";

const at = (minutes: number) => new Date(Date.UTC(2026, 9, 30, 10, 0) - minutes * 60_000).toISOString();
const item = (id: string, patch: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "lark", kind: "dm", account: "feishu", account_name: "飞书", title: id, preview: "内容", count: 1, updated_at: at(10), tier: "action", ...patch,
});
const all: InboxFilter = { source: "", kind: "", query: "" };
const ids = (list: { id: string }[]) => list.map((x) => x.id);

const dm = item("lark:f1:1", { kind: "dm", sender: "示例甲", lark: { feed_id: "f1", is_group: false, start_position: "1" }, summary: "问周五能否发布", updated_at: at(5) });
const mention = item("lark:f2:1", { kind: "mention", sender: "示例乙", lark: { feed_id: "f2", is_group: true, start_position: "1" }, updated_at: at(20) });
const atAll = item("lark:f4:1", { kind: "mention", lark: { feed_id: "f4", is_group: true, at_all: true }, tier: "fyi" });
const bot = item("lark:f5:1", { kind: "bot", tier: "noise" });
const group = item("lark:f3:1", { kind: "group", sender: "示例丙", lark: { feed_id: "f3", is_group: true }, tier: "fyi", updated_at: at(1) });
const doc = item("doc:n1:1", { kind: "doc", preview: "示例乙提及了你", doc: { url: "https://example.com/base/demo", type: "base", notice: "mention",
  rows: [{ ref: "t/r1", title: "压测报告", status: [{ field: "f1", name: "状态", value: "进行中", options: [{ name: "进行中" }, { name: "已完成" }] }] }] } });
const comment = item("doc:n2:1", { kind: "doc", doc: { url: "https://example.com/docx/demo", type: "docx", notice: "comment" } });
const moment = item("moment:p1:n1", { kind: "moment", sender: "示例丁", moment: { post_id: "p1", notice: "atInComment" }, tier: "fyi" });
const mail = item("mail:acc1:t1:501", { source: "mail", kind: "mail", account: "acc1", account_name: "个人邮箱", sender: "Lucy", title: "分享改期",
  mail: { account_id: "acc1", mailbox: "INBOX", uids: [500, 501], from: { name: "Lucy", email: "lucy@example.com" } }, tier: "" });
const mail2 = item("mail:acc2:t2:9", { source: "mail", kind: "mail", account: "acc2", account_name: "工作邮箱", tier: "noise",
  mail: { account_id: "acc2", mailbox: "INBOX", uids: [9] } });
const done = item("lark:f6:1", { done_at: at(30), done_by: "user" });
const doneLater = item("lark:f7:1", { done_at: at(2), done_by: "replied", tier: "noise" });

registerTestMailbox();

describe("一件事", () => {
  it("还没分拣的算需要你，角标只数未读未处理", () => {
    expect(triage(item("x", { tier: "" }))).toBe("action");
    expect(triage(item("x", { tier: undefined }))).toBe("action");
    expect(triage(group)).toBe("fyi");
    expect(badgeCount([dm, mention, doc, mail, group, done, doneLater, bot])).toBe(4);
  });

  it("counts only unread Needs you items without filing other sections", () => {
    let items = [item("unread"), item("read-pending", { read: true }),
      item("read-done", { read: true, done_at: at(1) }), item("unread-done", { done_at: at(1) }),
      item("fyi", { tier: "fyi" }), item("working", { status: "working" }), item("noise", { tier: "noise" })];
    expect(badgeCount(items)).toBe(1);
    expect(ids(sections(items, all).tiers.action).sort()).toEqual(["read-pending", "unread"]);
    items = items.map((it) => ({ ...it, read: true }));
    expect(badgeCount(items)).toBe(0);
    const restored = JSON.parse(JSON.stringify(items)) as InboxItem[];
    expect(badgeCount(restored)).toBe(0);
    expect(sections(restored, all).tiers.action).toHaveLength(2);
    expect(restored.find((it) => it.id === "read-pending")?.done_at).toBeUndefined();
    expect(badgeCount([item("promoted", { tier: "fyi", status: "action" })])).toBe(1);
    expect(badgeCount([item("demoted", { status: "fyi" })])).toBe(0);
    expect(badgeCount([item("legacy", { tier: undefined, status: undefined })])).toBe(1);
  });

  it("类型标签：@我 红色，@所有人、评论、公司圈、机器人", () => {
    expect([dm, mention, atAll, bot, doc, comment, moment, mail].map(kindLabel)).toEqual(["私聊", "@我", "@所有人", "机器人", "@我", "评论", "@我", undefined]);
    expect(labelIsUrgent(mention)).toBe(true);
    expect(labelIsUrgent(doc)).toBe(true);
    expect(labelIsUrgent(moment)).toBe(true);
    expect(labelIsUrgent(comment)).toBe(false);
    expect(labelIsUrgent(dm)).toBe(false);
  });

  it("「发件人：内容」：私聊不重复发件人，文档写类型", () => {
    expect(fromLine(dm)).toBe("内容");
    expect(fromLine(group)).toBe("示例丙：内容");
    expect(fromLine(doc)).toBe("多维表格 · 示例乙提及了你");
    expect(fromLine(mail)).toBe("Lucy：内容");
    expect(fromLine(mail, "译文")).toBe("Lucy：译文"); // the hub's translation of a foreign mail's preview
    expect(fromLine(doc, "译文")).toBe("多维表格 · 示例乙提及了你");
    expect(fromLine(moment)).toBe("示例丁：内容");
  });

  it("AI 分身提议的改状态写成一行", () => {
    expect(docChangeLine({ ref: "t/r1", field: "f1", value: "已完成" }, doc.doc)).toBe("状态：进行中 → 已完成 · 压测报告");
    expect(docChangeLine({ ref: "gone", field: "f1", value: "已完成" }, doc.doc)).toBe("已完成");
  });
});

describe("筛选和分段", () => {
  const items = [dm, mention, atAll, bot, group, doc, comment, moment, mail, mail2, done, doneLater];

  it("按 tier 分段、新的在前；已处理按处理时间倒序", () => {
    const s = sections(items, all);
    expect(ids(s.tiers.action)).toEqual([dm.id, doc.id, comment.id, mail.id, mention.id]);
    expect(ids(s.tiers.fyi)).toEqual([group.id, atAll.id, moment.id]);
    expect(ids(s.tiers.noise)).toEqual([bot.id, mail2.id]);
    expect(ids(s.done)).toEqual([doneLater.id, done.id]);
  });

  it("来源：飞书按 source，邮箱按账号", () => {
    const feishu = sections(items, { ...all, source: "feishu" });
    expect(feishu.tiers.action.every((x) => x.source === "lark")).toBe(true);
    expect(ids(sections(items, { ...all, source: "acc2" }).tiers.noise)).toEqual([mail2.id]);
    expect(sections(items, { ...all, source: "acc2" }).tiers.action).toEqual([]);
  });

  it("@我 含文档和 @我 的公司圈，群聊不含机器人（机器人单独一类），Agent 不含任何一件", () => {
    const m = sections(items, { ...all, kind: "mention" });
    expect([...ids(m.tiers.action), ...ids(m.tiers.fyi)].sort()).toEqual([atAll.id, comment.id, doc.id, mention.id, moment.id].sort());
    const g = sections(items, { ...all, kind: "group" });
    expect([...ids(g.tiers.fyi), ...ids(g.tiers.noise)]).toEqual([group.id]);
    const b = sections(items, { ...all, kind: "bot" });
    expect([...ids(b.tiers.fyi), ...ids(b.tiers.noise)]).toEqual([bot.id]);
    const a = sections(items, { ...all, kind: "agent" });
    expect([...a.tiers.action, ...a.tiers.fyi, ...a.tiers.noise, ...a.done]).toEqual([]);
  });

  it("搜索标题、发件人、内容、摘要，不分大小写", () => {
    expect(ids(sections(items, { ...all, query: "周五" }).tiers.action)).toEqual([dm.id]);
    expect(ids(sections(items, { ...all, query: "lucy" }).tiers.action)).toEqual([mail.id]);
    expect(ids(sections(items, { ...all, query: "分享改期" }).tiers.action)).toEqual([mail.id]);
  });

  it("邮箱筛选：没有账号列表时取条目里的账号", () => {
    expect(mailAccounts([], items)).toEqual([{ id: "acc1", email: "个人邮箱" }, { id: "acc2", email: "工作邮箱" }]);
    expect(mailAccounts([{ id: "x", email: "me@example.com" }], items)).toEqual([{ id: "x", email: "me@example.com" }]);
  });
});

describe("等你的 Agent", () => {
  const ix = (id: string, patch: Partial<Interaction> = {}): Interaction => ({ id, machine_id: "m1", session_id: id, kind: "question", created_at: at(5), ...patch });
  const sessions: Record<string, Session[]> = {
    m1: [
      { machine_id: "m1", session_id: "s-space", title: "", cwd: "/tmp/a", status: "blocked", space_name: "项目" },
      { machine_id: "m1", session_id: "s-allowed", title: "", cwd: "/tmp/a", status: "blocked", space_name: "项目" },
      { machine_id: "m1", session_id: "s-persona", title: "", cwd: "/tmp/persona", status: "blocked", assistant: true },
    ],
  };
  const mutes: AgentMutes = { spaces: ["m1/项目"], sessions: ["m1/s-muted"], allowed: ["m1/s-allowed"] };

  it("免打扰的不算：会话自己，或所在空间（单独开了通知的除外）", () => {
    expect(interactionMuted(ix("s-muted"), sessions, mutes)).toBe(true);
    expect(interactionMuted(ix("s-space"), sessions, mutes)).toBe(true);
    expect(interactionMuted(ix("s-allowed"), sessions, mutes)).toBe(false);
    expect(interactionMuted(ix("s-free"), sessions, mutes)).toBe(false);
  });

  it("a child session's card goes by its parent's switch alone (#5120), as the switcher counts it", () => {
    expect(interactionMuted(ix("kid", { folded_under: "s-muted" }), sessions, mutes)).toBe(true);
    expect(interactionMuted(ix("s-muted", { folded_under: "s-free" }), sessions, mutes)).toBe(false);
  });

  it("只在没选来源时出现，Agent 筛选只看它们，老的在前，能搜", () => {
    const list = [ix("s-new", { created_at: at(1), session_title: "新的" }), ix("s-old", { created_at: at(9), summary: "要不要合并" }), ix("s-muted")];
    expect(ids(waitingAgents(list, sessions, mutes, all))).toEqual(["s-old", "s-new"]);
    expect(ids(waitingAgents(list, sessions, mutes, { ...all, kind: "agent" }))).toEqual(["s-old", "s-new"]);
    expect(waitingAgents(list, sessions, mutes, { ...all, source: "feishu" })).toEqual([]);
    expect(waitingAgents(list, sessions, mutes, { ...all, kind: "dm" })).toEqual([]);
    expect(ids(waitingAgents(list, sessions, mutes, { ...all, query: "合并" }))).toEqual(["s-old"]);
  });

  it("等什么、问什么", () => {
    expect(interactionTitle(ix("a"))).toBe("Persona 向你提问");
    expect(interactionTitle(ix("a", { agent: "claude" }))).toBe("Claude 向你提问");
    expect(interactionTitle(ix("a", { kind: "plan" }))).toBe("计划等待你审批");
    expect(interactionTitle(ix("a", { tool_name: "ask_user" }))).toBe("Persona 向你提问");
    expect(interactionTitle(ix("a", { agent: "codex", kind: "permission" }))).toBe("Codex 等待你批准");
    expect(interactionAsk(ix("a", { questions: [{ question: "用哪种格式？", options: [] }] }))).toBe("用哪种格式？");
    expect(interactionAsk(ix("a", { kind: "permission", tool_name: "Bash", tool_input: { command: "swift test" } }))).toBe("swift test");
  });

  it("says what a card asks in one line, a command exactly as the card shows it", () => {
    const command = "find ~/project -maxdepth 3 -not -path '*/.*' | sort | head -100;\n  du -sh ~/project/* __init__.py";
    // a tool approval asks with its command, a terminal prompt with the screen's text: neither is Markdown
    expect(interactionAskLine(ix("a", { kind: "permission", tool_name: "Bash", summary: command }))).toBe("find ~/project -maxdepth 3 -not -path '*/.*' | sort | head -100; du -sh ~/project/* __init__.py");
    expect(interactionAskLine(ix("a", { kind: "permission", tool_name: "Bash", tool_input: { command: "rm *.log **/*.tmp" } }))).toBe("rm *.log **/*.tmp");
    expect(interactionAskLine(ix("a", { kind: "screen", dialog: { question: "Run `ls *.go`?" } as Interaction["dialog"] }))).toBe("Run `ls *.go`?");
    // a question is the agent's Markdown: its marks go
    expect(interactionAskLine(ix("a", { questions: [{ question: "Use **which**\n- framework?", options: [] }] }))).toBe("Use which framework?");
  });

  it("names another agent's card by the name it carries, never the engine's id (#8142)", () => {
    // one of Paseo's providers runs under Paseo's own id; the card carries the provider's label
    expect(interactionTitle(ix("a", { agent: "paseo", agent_label: "Grok", kind: "permission" }))).toBe("Grok 等待你批准");
    expect(interactionTitle(ix("a", { agent: "paseo", agent_label: "Grok" }))).toBe("Grok 向你提问");
    expect(interactionTitle(ix("a", { agent: "dsh", agent_label: "DSH" }))).toBe("DSH 向你提问");
    expect(interactionTitle(ix("a", { agent: "traex", kind: "permission" }))).toBe("TRAE CLI 等待你批准");
  });

  it("助手的会话跳到 Persona，其余跳到会话页", () => {
    const assistant: AssistantInfo = { machine_id: "m1", conversations: [{ machine_id: "m1", session_id: "s-conv", title: "", cwd: "", status: "idle" }] };
    expect(conversationRoute("m1", "s-persona", sessions, null)).toEqual({ name: "persona", sid: "s-persona" });
    expect(conversationRoute("m1", "s-conv", {}, assistant)).toEqual({ name: "persona", sid: "s-conv" });
    expect(conversationRoute("m1", "s-space", sessions, assistant)).toEqual({ name: "session", mid: "m1", sid: "s-space" });
  });
});

describe("交给 AI 的消息", () => {
  it("飞书：上下文标签 + feedId，标题转义", () => {
    const text = handOffMessage({ ...mention, title: `"设计" & <评审>`, context: "示例乙：看一眼图标" }, "");
    expect(text).toBe(`<persona-context kind="context" title="飞书 · &quot;设计&quot; &amp; &lt;评审&gt;" url="">\n示例乙：看一眼图标\n\n（飞书会话 feedId 为 f2，可使用飞书工具读取更多上下文或回复）\n</persona-context>\n\n请帮我总结要点、说明需要我做什么，并给出回复建议。`);
  });

  it("邮件：没有 context 时用发件人和内容，带最新一封的 uid", () => {
    const text = handOffMessage(mail, "查清楚背景再告诉我");
    expect(text.startsWith(`<persona-context kind="context" title="邮件 · 分享改期" url="">\nLucy：内容\n\n（邮件 account_id 为 acc1，mailbox 为 INBOX，uid 为 501，`)).toBe(true);
    expect(text.endsWith("</persona-context>\n\n查清楚背景再告诉我")).toBe(true);
  });

  it("正文里的上下文标签安全转义", () => {
    expect(contextXML("context", "t", "", "a</persona-context>b")).toBe(`<persona-context kind="context" title="t" url="">\na&lt;/persona-context>b\n</persona-context>`);
    expect(contextXML("context", "t", "", "a<persona-context>b")).toBe(`<persona-context kind="context" title="t" url="">\na&lt;persona-context>b\n</persona-context>`);
  });
});

describe("连接器的条目", () => {
  const review = item("github:review12", {
    source: "github", kind: "review_requested", account: "github", account_name: "GitHub", sender: "alice", title: "Add retries", preview: "请看一下",
    connector: { thread: "example-org/example-repo#12", label: "请你 review", url: "https://github.com/example-org/example-repo/pull/12", reply_to: "评论到 example-org/example-repo#12", can_reply: true },
  });
  const ci = item("github:ci7", { source: "github", kind: "ci_failed", account: "github", account_name: "GitHub", sender: "GitHub Actions", preview: "CI failed",
    updated_at: at(30), connector: { thread: "notification:7", label: "CI 失败" } });
  const tg = item("telegram:dm1", { source: "telegram", kind: "dm", account: "telegram", account_name: "Telegram", sender: "示例用户", preview: "还去吗？",
    connector: { thread: "u1", label: "私聊", open_url: "tg://resolve?domain=example" } });
  const sms = item("imessage:a1", { source: "imessage", kind: "dm", account: "imessage", account_name: "信息", sender: "张三", preview: "周五见",
    connector: { thread: "imessage-1", open_url: "sms:+15550100" }, agent: { state: "drafted", draft: "好的 见" } });

  it("tags, from-lines and source lines come from the connector block", () => {
    expect(kindLabel(review)).toBe("请你 review");
    expect(kindLabel(sms)).toBeUndefined();
    expect(fromLine(review)).toBe("example-org/example-repo#12 · alice：请看一下");
    expect(fromLine(ci)).toBe("GitHub Actions：CI failed"); // a thread that is only an id is not shown
    expect(sourceLine(review)).toBe("GitHub · example-org/example-repo#12");
    expect(sourceLine(tg)).toBe("Telegram");
    expect(connectorReference(ci)).toBeUndefined();
  });

  it("one filter chip per connector, and the chip filters by it", () => {
    expect(connectorSources([dm, review, tg, ci, mail])).toEqual([{ id: "github", name: "GitHub" }, { id: "telegram", name: "Telegram" }]);
    expect(ids(sections([dm, review, tg, ci], { ...all, source: "github" }).tiers.action)).toEqual([review.id, ci.id]);
    expect(ids(sections([dm, review], { ...all, source: "feishu" }).tiers.action)).toEqual([dm.id]);
  });

  it("drafts only what the hub can answer; the rest open where they are answered", () => {
    expect([review, ci, tg, dm].map(canDraft)).toEqual([true, false, false, true]);
    expect(openTitle(tg)).toBe("在 Telegram 中回复");
    expect(openTitle(sms)).toBe("在「信息」中回复");
    expect(openTitle(ci)).toBe("打开");
    // a plugin's connector with a link of its own names the connector, never Telegram
    expect(openTitle(item("example:1", { source: "example", account_name: "示例", connector: { thread: "t1", open_url: "https://example.com/t1" } }))).toBe("在示例中打开");
    expect(openTitle(item("example:2", { source: "example", account_name: "Example", connector: { thread: "t2", open_url: "https://example.com/t2" } }))).toBe("在 Example 中打开");
    expect(openURL(sms)).toBe("sms:+15550100&body=%E5%A5%BD%E7%9A%84%20%E8%A7%81");
    expect(openURL(tg)).toBe("tg://resolve?domain=example");
    expect(openURL(ci)).toBeUndefined();
  });

  it("hands off with the connector's name and link", () => {
    const text = handOffMessage({ ...review, context: "PR 的描述" }, "");
    expect(text).toContain('title="GitHub · Add retries"');
    expect(text).toContain("（GitHub：https://github.com/example-org/example-repo/pull/12）");
  });

  it("asks the hub for the connectors' items too", async () => {
    resetInboxForTests();
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    const fetcher = vi.fn().mockResolvedValue({ ok: true, status: 200, text: async () => JSON.stringify({ items: [review] }) });
    vi.stubGlobal("fetch", fetcher);
    await reloadInbox();
    expect(fetcher.mock.calls[0][0]).toBe("/api/v1/inbox?sources=all&folded=omit&since=0");
    expect(getInbox().items.map((x) => x.id)).toEqual([review.id]);
    vi.unstubAllGlobals();
  });
});

describe("小工具", () => {
  it("路径里的冒号原样保留，其余编码", () => {
    expect(itemPath("lark:f1:100")).toBe("/inbox/lark:f1:100");
    expect(itemPath("mail:acc/1:t 1:5")).toBe("/inbox/mail:acc%2F1:t%201:5");
  });

  it("keeps hub media URLs tokenless under any sub-path", () => {
    expect(withToken("/api/v1/lark/media/k", "jd_x")).toBe("/api/v1/lark/media/k");
    expect(withToken("/api/v1/lark/media/k?size=48", "jd_x")).toBe("/api/v1/lark/media/k?size=48");
    expect(withToken("https://example.com/a.png", "jd_x")).toBe("https://example.com/a.png");
    expect(withToken(undefined, "jd_x")).toBeUndefined();
    // under a reverse proxy's sub-path (docs/web/web.md "Subpaths")
    expect(withToken("/api/v1/lark/media/k", "jd_x", "/persona")).toBe("/persona/api/v1/lark/media/k");
    expect(withToken("https://example.com/a.png", "jd_x", "/persona")).toBe("https://example.com/a.png");
  });

  it("时间：今天、昨天、本周、今年、往年", () => {
    const now = new Date(2026, 9, 30, 15, 0);
    expect(shortTime(new Date(2026, 9, 30, 9, 5).toISOString(), now)).toBe("09:05");
    expect(shortTime(new Date(2026, 9, 29, 23, 0).toISOString(), now)).toBe("昨天");
    expect(shortTime(new Date(2026, 9, 27, 12, 0).toISOString(), now)).toBe("周二");
    expect(shortTime(new Date(2026, 6, 1, 12, 0).toISOString(), now)).toBe("7月1日");
    expect(shortTime(new Date(2025, 0, 2, 12, 0).toISOString(), now)).toBe("2025-01-02");
    expect(shortTime("0001-01-01T00:00:00Z", now)).toBe("");
    // the Apple reference date's zero a rewound logical conversation carries (#25251): no pseudo-date, as when() has none
    expect(shortTime("2001-01-01T00:00:00Z", now)).toBe("");
    expect(shortTime(undefined, now)).toBe("");
  });
});

describe("飞书消息", () => {
  it("卡片简化成标题和文字，不要按钮", () => {
    const meta = { title: "构建通知", elements: [
      { tag: "div", text: { content: "版本 2.3.0 的候选包已经构建完成" } },
      { tag: "div", fields: [{ is_short: true, text: { content: "分支：release" } }, { is_short: true, text: { content: "耗时：12 分钟" } }] },
      { tag: "hr" },
      { tag: "action", actions: [{ tag: "button", text: { content: "查看详情" } }] },
    ] };
    expect(cardText(meta)).toEqual({ title: "构建通知", lines: ["版本 2.3.0 的候选包已经构建完成", "分支：release", "耗时：12 分钟"] });
    expect(cardText({ header: { title: { content: "标题" } }, body: { elements: [{ tag: "markdown", content: "**正文**" }] } })).toEqual({ title: "标题", lines: ["**正文**"] });
    expect(cardText(undefined)).toEqual({ title: "", lines: [] });
  });

  it("行内的连在一起，图片、卡片单独一块", () => {
    const runs = partRuns([{ kind: "text", text: "看" }, { kind: "at", text: "@我" }, { kind: "image", url: "/api/v1/lark/media/a" }, { kind: "link", text: "链接", url: "https://example.com" }, { kind: "card" }]);
    expect(runs.map((r) => [r.inline, r.parts.length])).toEqual([[true, 2], [false, 1], [true, 1], [false, 1]]);
  });

  it("按位置排序、同 id 只留一份", () => {
    const m = (id: string, position: string, text = ""): LarkMessage => ({ id, position, text });
    const merged = mergeMessages([m("a", "9"), m("b", "10")], [m("c", "100"), m("b", "10", "新")]);
    expect(merged.map((x) => x.id)).toEqual(["a", "b", "c"]);
    expect(merged[1].text).toBe("新");
  });

  it("表情没有图时写成 [名字]", () => {
    expect(emojiLabel("Lark_Emoji_SMILE_0")).toBe("[SMILE]");
    expect(emojiLabel("THUMBSUP")).toBe("[THUMBSUP]");
    expect(emojiLabel("X", "[微笑]")).toBe("[微笑]");
    expect(momentText({ segments: [{ kind: "text", text: "好" }, { kind: "emoji", key: "THUMBSUP" }] })).toBe("好[THUMBSUP]");
    expect(momentText({ text: "纯文字" })).toBe("纯文字");
  });
});

describe("inbox deltas (#9175)", () => {
  const ok = (body: unknown, etag?: string) => ({ ok: true, status: 200, headers: new Headers(etag ? { ETag: etag } : {}), text: async () => JSON.stringify(body) });
  const notModified = { ok: false, status: 304, headers: new Headers(), text: async () => "" };
  let fetcher: ReturnType<typeof vi.fn>;
  const asked = (i: number) => {
    const [url, init] = fetcher.mock.calls[i];
    const q = new URL(url, "http://hub.example").searchParams;
    return { path: new URL(url, "http://hub.example").pathname, folded: q.get("folded"), since: q.get("since"), tag: new Headers(init?.headers).get("If-None-Match") };
  };
  const a = item("lark:a:1", { manager: "m1", updated_at: at(10) });
  const b = item("lark:b:1", { manager: "m1", updated_at: at(20) });
  const c = item("lark:c:1", { manager: "m2", updated_at: at(5) });
  const folded = { ...bot, status: "noise", now: "folded" } satisfies InboxItem;
  function browserTab() {
    const tab = Object.assign(new EventTarget(), { visibilityState: "visible" });
    vi.stubGlobal("document", tab);
    return (state: "visible" | "hidden") => {
      tab.visibilityState = state;
      tab.dispatchEvent(new Event("visibilitychange"));
    };
  }

  beforeEach(() => {
    resetInboxForTests();
    hub.listeners.clear();
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    fetcher = vi.fn();
    vi.stubGlobal("fetch", fetcher);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("asks for the whole list with since=0, then only what changed since its cursor", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a, b, c], cursor: "m1.one" }));
    await reloadInbox();
    expect(asked(0)).toEqual({ path: "/api/v1/inbox", folded: "omit", since: "0", tag: 'W/"i1-"' });
    expect(ids(getInbox().items)).toEqual([a.id, b.id, c.id]);
    const triage: InboxTriage = { state: "ok", waiting: 0 };
    const changed = { ...b, title: "changed", updated_at: at(1) };
    const fresh = item("lark:d:1", { manager: "m2", updated_at: at(1) });
    fetcher.mockResolvedValueOnce(ok({ items: [changed, fresh], removed: [{ id: a.id, manager: "m1" }], cursor: "m1.two", delta: true, triage }));
    await reloadInbox();
    expect(asked(1)).toMatchObject({ folded: "omit", since: "m1.one" });
    // a left, b changed and moved to the top of its manager's items, d joined m2's, newest first
    expect(ids(getInbox().items)).toEqual([b.id, fresh.id, c.id]);
    expect(getInbox().items[0].title).toBe("changed");
    expect(getInbox().triage).toEqual(triage);
    // nothing changed: an empty delta keeps the list, the same array
    const before = getInbox().items;
    fetcher.mockResolvedValueOnce(ok({ items: [], removed: [], cursor: "m1.two", delta: true }));
    await reloadInbox();
    expect(asked(2)).toMatchObject({ folded: "omit", since: "m1.two" });
    expect(getInbox().items).toBe(before);
  });

  it("switches to a fresh full list once and follows its cursor on pushes and reconnects", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "attention" }, 'W/"i1-attention"'));
    await reloadInbox();
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const held = getInbox().items;
    needFullInbox();
    expect(asked(1)).toEqual({ path: "/api/v1/inbox", folded: null, since: "0", tag: 'W/"i1-"' });
    expect(getInbox().items).toBe(held);
    finish(ok({ items: [a, folded], cursor: "full" }, 'W/"i1-full"'));
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(getInbox().items).toEqual([a, folded]);
    needFullInbox();
    expect(fetcher).toHaveBeenCalledTimes(2);

    fetcher.mockResolvedValueOnce(ok({ items: [], delta: true, cursor: "full.next" }));
    hub.listeners.get("inbox")?.forEach((listen) => listen({}));
    expect(asked(2)).toMatchObject({ folded: null, since: "full", tag: 'W/"i1-full"' });
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    hub.listeners.get("hello")?.forEach((listen) => listen({ resumed: true }));
    expect(fetcher).toHaveBeenCalledTimes(3);
    fetcher.mockResolvedValueOnce(ok({ items: [], delta: true, cursor: "full.next" }));
    hub.listeners.get("hello")?.forEach((listen) => listen({}));
    expect(asked(3)).toMatchObject({ folded: null, since: "full.next" });
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
  });

  it("holds hidden Inbox pushes and reconnects for a single delta on return", async () => {
    const visibility = browserTab();
    vi.useFakeTimers();
    try {
      fetcher.mockResolvedValueOnce(ok({ items: [a, b, c], cursor: "base" }, 'W/"i1-base"'))
        .mockResolvedValue(ok({ items: [{ ...a, title: "changed" }], removed: [c], delta: true, cursor: "next" }));
      needFullInbox();
      await vi.advanceTimersByTimeAsync(60_000);
      expect(fetcher).toHaveBeenCalledTimes(1); // No idle polling.
      visibility("hidden");
      for (let i = 0; i < 24; i++) {
        hub.listeners.get("inbox")?.forEach((listen) => listen({}));
        await vi.advanceTimersByTimeAsync(2_500);
      }
      hub.listeners.get("hello")?.forEach((listen) => listen({}));
      expect(fetcher).toHaveBeenCalledTimes(1);
      expect(getInbox().items).toEqual([a, b, c]);
      visibility("visible");
      expect(asked(1)).toMatchObject({ since: "base", tag: 'W/"i1-base"' });
      await vi.advanceTimersByTimeAsync(0);
      expect(getInbox().items).toEqual([{ ...a, title: "changed" }, b]);
      visibility("hidden");
      hub.listeners.get("hello")?.forEach((listen) => listen({ resumed: true }));
      visibility("visible");
      expect(fetcher).toHaveBeenCalledTimes(2);
      hub.listeners.get("inbox")?.forEach((listen) => listen({}));
      expect(asked(2).since).toBe("next"); // Foreground hints still read immediately.
      await vi.advanceTimersByTimeAsync(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("lets an explicit read cover pending hidden changes and forgets them on reset", async () => {
    const visibility = browserTab();
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "base" }))
      .mockResolvedValueOnce(ok({ items: [b], cursor: "fresh" }));
    needFullInbox();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    visibility("hidden");
    hub.listeners.get("inbox")?.forEach((listen) => listen({}));
    await reloadInbox();
    expect(getInbox().items).toEqual([b]);
    visibility("visible");
    expect(fetcher).toHaveBeenCalledTimes(2);
    visibility("hidden");
    hub.listeners.get("hello")?.forEach((listen) => listen({}));
    resetInboxForTests();
    visibility("visible");
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  it("catches up after the read already in flight at a hidden reconnect fails", async () => {
    const visibility = browserTab();
    let fail!: (reason: Error) => void;
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "base" }))
      .mockReturnValueOnce(new Promise((_, reject) => { fail = reject; }))
      .mockResolvedValueOnce(ok({ items: [b], cursor: "replacement" }));
    needFullInbox();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    const pending = reloadInbox();
    visibility("hidden");
    hub.listeners.get("hello")?.forEach((listen) => listen({}));
    visibility("visible");
    expect(fetcher).toHaveBeenCalledTimes(2);
    fail(new Error("connection lost"));
    await pending;
    expect(fetcher).toHaveBeenCalledTimes(3);
    expect(asked(2).since).toBe("base");
    expect(getInbox()).toMatchObject({ items: [b], loading: false, error: "" });
  });

  it("rechecks visibility before following a push queued during a visible read", async () => {
    const visibility = browserTab();
    let finish!: (v: unknown) => void;
    fetcher.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }))
      .mockResolvedValueOnce(ok({ items: [b], cursor: "replacement" }));
    needFullInbox();
    hub.listeners.get("inbox")?.forEach((listen) => listen({}));
    visibility("hidden");
    finish(ok({ items: [a], cursor: "base" }));
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(fetcher).toHaveBeenCalledTimes(1);
    visibility("visible");
    expect(asked(1).since).toBe("base");
    await vi.waitFor(() => expect(getInbox().items).toEqual([b]));
  });

  it("keeps a hidden hint if the explicit read meant to cover it fails", async () => {
    const visibility = browserTab();
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "base" }))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(ok({ items: [b], cursor: "replacement" }));
    needFullInbox();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    visibility("hidden");
    hub.listeners.get("inbox")?.forEach((listen) => listen({}));
    await reloadInbox();
    expect(getInbox().error).toBeTruthy();
    expect(fetcher).toHaveBeenCalledTimes(2);
    visibility("visible");
    expect(fetcher).toHaveBeenCalledTimes(3);
    expect(asked(2).since).toBe("base");
    await vi.waitFor(() => expect(getInbox()).toMatchObject({ items: [b], error: "" }));
  });

  it.each(["success", "failure"])("discards an in-flight attention %s when the full list is requested", async (outcome) => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "attention" }));
    await reloadInbox();
    let finishAttention: (v: unknown) => void = () => {};
    let finishFull: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finishAttention = r)))
      .mockReturnValueOnce(new Promise((r) => (finishFull = r)));
    const read = reloadInbox();
    needFullInbox();
    finishAttention(outcome === "success"
      ? ok({ items: [b], cursor: "stale" }, 'W/"i1-stale"')
      : { ok: false, status: 503, text: async () => JSON.stringify({ error: "offline" }) });
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
    expect(asked(2)).toMatchObject({ folded: null, since: "0", tag: 'W/"i1-"' });
    expect(getInbox().items).toEqual([a]);
    finishFull(ok({ items: [b, folded], cursor: "full" }));
    await read;
    expect(getInbox().items).toEqual([b, folded]);
  });

  it("starts the full page before a superseded attention request returns", async () => {
    let finish!: (response: unknown) => void;
    fetcher.mockReturnValueOnce(new Promise((resolve) => { finish = resolve; }))
      .mockResolvedValueOnce(ok({ items: [a, folded], cursor: "all" }));
    const read = reloadInbox();
    needInboxPage();
    await read;
    expect(fetcher.mock.calls[0][1].signal.aborted).toBe(true);
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/inbox?sources=all&since=0&first=50");
    finish(ok({ items: [b], cursor: "late" }));
    await Promise.resolve();
    expect(getInbox()).toMatchObject({ items: [a, folded], fullPending: false, loading: false, error: "" });
  });

  it("fills from the exact first-page cursor, including changes and removals since the preview", async () => {
    let fill!: (response: unknown) => void;
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], partial: true, cursor: "preview" }, 'W/"preview"'))
      .mockReturnValueOnce(new Promise((resolve) => { fill = resolve; }))
      .mockResolvedValueOnce(ok({ delta: true, items: [], cursor: "next" }));
    needInboxPage();
    needInboxPage();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/inbox?sources=all&since=preview");
    expect(asked(1).tag).toBe('W/"i1-"');
    expect(getInbox()).toMatchObject({ items: [a, b], loaded: true, fullPending: true, loading: true });
    const changed = { ...a, title: "Updated" };
    fill(ok({ items: [changed, c], removed: [b], delta: true, cursor: "complete" }));
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(getInbox()).toMatchObject({ items: [changed, c], fullPending: false });
    await reloadInbox();
    expect(asked(2).since).toBe("complete");
  });

  it("keeps the preview and holds bulk actions on fill failure until a successful retry", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], partial: true, cursor: "preview" }))
      .mockRejectedValueOnce(new Error("offline"))
      .mockResolvedValueOnce(ok({ items: [b], cursor: "complete" }));
    needInboxPage();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(getInbox()).toMatchObject({ items: [a], fullPending: true });
    expect(getInbox().error).toBeTruthy();
    await reloadInbox();
    expect(asked(2).since).toBe("preview");
    expect(getInbox()).toMatchObject({ items: [b], fullPending: false, error: "" });
  });

  it("never loops on a preview without a cursor or applies a preview validator to the full list", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], partial: true }, 'W/"preview"'))
      .mockResolvedValueOnce(ok({ items: [a, b] }));
    needInboxPage();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(fetcher.mock.calls[1][0]).not.toContain("first=");
    expect(asked(1).tag).toBe('W/"i1-"');
    expect(getInbox()).toMatchObject({ items: [a, b], fullPending: false });
  });

  it("tries a fresh cursor for the full shape after attention fell back to ETags", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a] }, 'W/"i1-attention"'));
    await reloadInbox();
    fetcher.mockResolvedValueOnce(ok({ items: [a, folded], cursor: "full" }));
    needFullInbox();
    expect(asked(1)).toMatchObject({ folded: null, since: "0", tag: 'W/"i1-"' });
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
  });

  it("loads an open folded reference once by id outside the list", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "attention" }));
    await reloadInbox();
    fetcher.mockResolvedValueOnce(ok(folded));
    const read = loadRoutedItem(folded.id, "m1");
    expect(loadRoutedItem(folded.id, "m1")).toBe(read);
    await read;
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(asked(1).path).toBe(`/api/v1/inbox/${folded.id}`);
    expect(new Headers(fetcher.mock.calls[1][1].headers).get("X-Persona-Manager")).toBe("m1");
    expect(getInbox().history).toEqual([{ ...folded, manager: "m1" }]);
    expect(getInbox().items).toEqual([a]);
  });

  it("retries a failed routed read without accepting a different manager's copy", async () => {
    fetcher.mockRejectedValueOnce(new Error("offline"));
    await loadRoutedItem(folded.id, "m1");
    fetcher.mockResolvedValueOnce(ok({ ...folded, manager: "m2" }));
    await loadRoutedItem(folded.id, "m1");
    expect(getInbox().history).toEqual([]);
    fetcher.mockResolvedValueOnce(ok(folded));
    await loadRoutedItem(folded.id, "m1");
    expect(getInbox().history).toEqual([{ ...folded, manager: "m1" }]);
  });

  it("replaces a routed open snapshot if it later arrives in Done history", async () => {
    fetcher.mockResolvedValueOnce(ok(folded));
    const read = loadRoutedItem(folded.id, "assistant");
    expect(loadRoutedItem(folded.id, undefined)).toBe(read);
    await read;
    const done = { ...folded, done_at: at(30) };
    fetcher.mockResolvedValueOnce(ok({ items: [done] }));
    await loadOlderDone([undefined]);
    expect(getInbox().history).toEqual([done]);
  });

  describe("actions on routed folded items", () => {
    const fail = () => ({ ok: false, status: 503, text: async () => JSON.stringify({ error: "offline" }) });
    const hold = () => {
      let finish: (response: unknown) => void = () => {};
      fetcher.mockReturnValueOnce(new Promise((resolve) => (finish = resolve)));
      return finish;
    };
    const snapshot = () => getInbox().history[0];
    const read = async (item = folded, manager?: string) => {
      fetcher.mockResolvedValueOnce(ok(item));
      await loadRoutedItem(item.id, manager);
      expect(getInbox().items).toEqual([]);
      return snapshot();
    };
    const request = (path: string, method: string, body: unknown, manager?: string) => {
      expect(asked(1).path).toBe(`/api/v1/inbox/${path}`);
      const [, init] = fetcher.mock.calls[1];
      expect(init.method).toBe(method);
      expect(JSON.parse(init.body)).toEqual(body);
      if (manager) expect(new Headers(init.headers).get("X-Persona-Manager")).toBe(manager);
    };

    it.each([true, false])("marks a history-only item Done and reconciles success=%s", async (success) => {
      const routed = await read(folded, "m1");
      const finish = hold();
      const pending = setDone(routed, true);
      request(`${routed.id}/done`, "POST", { done: true }, "m1");
      expect(snapshot()).toMatchObject({ done_by: "user", done_at: expect.any(String) });
      const done = { ...folded, done_at: at(0), done_by: "user", version: "v2" };
      finish(success ? ok(done) : fail());
      expect(await pending).toBe(success);
      expect(snapshot()).toEqual(success ? { ...done, manager: "m1" } : routed);
    });

    it("keeps the optimistic mark when the full list arrives with a stamped default copy", async () => {
      const routed = await read();
      const finish = hold();
      const pending = setDone(routed, true);
      const listed = { ...folded, manager: "assistant", title: "Newer list title" };
      fetcher.mockResolvedValueOnce(ok({ items: [listed], cursor: "full" }));
      needFullInbox();
      await vi.waitFor(() => expect(getInbox().loading).toBe(false));
      expect(asked(2).folded).toBeNull();
      expect(getInbox().items[0]).toMatchObject({ ...listed, done_by: "user" });
      finish(fail());
      expect(await pending).toBe(false);
      expect(getInbox().items[0]).toEqual(listed);
      expect(snapshot()).toEqual(routed);
    });

    it("moves a history-only Done item back and asks for the list", async () => {
      const routed = await read({ ...folded, done_at: at(10), done_by: "user" });
      const finish = hold();
      const pending = setDone(routed, false);
      request(`${routed.id}/done`, "POST", { done: false });
      expect(snapshot()).toMatchObject({ done_by: null, done_at: null });
      fetcher.mockResolvedValueOnce(ok({ items: [folded] }));
      finish(ok(folded));
      expect(await pending).toBe(true);
      await vi.waitFor(() => expect(getInbox().items).toEqual([folded]));
      expect(snapshot()).toEqual(folded);
    });

    it.each([true, false])("moves a history-only item to a folder and reconciles success=%s", async (success) => {
      const routed = await read({ ...folded, folder: "Before" }, "m1");
      const finish = hold();
      const pending = moveToFolder(routed, "Saved");
      request(`${routed.id}/folder`, "PUT", { folder: "Saved" }, "m1");
      expect(snapshot()).toMatchObject({ folder: "Saved", folder_by: "user" });
      const moved = { ...routed, folder: "Saved", folder_by: "user", version: "v2" };
      finish(success ? ok(moved) : fail());
      expect(await pending).toBe(success);
      expect(snapshot()).toEqual(success ? moved : routed);
    });

    it("rolls back a failed mute of a history-only item", async () => {
      const sender = { tag: "sender", value: "u1", name: "Example sender" };
      const routed = await read({ ...folded, mutes: [sender] });
      const finish = hold();
      const pending = muteItem(routed, sender);
      request("mutes", "POST", { item_id: routed.id, tag: "sender" });
      expect(snapshot()).toMatchObject({ done_by: "read", reason: "已静音：Example sender" });
      finish(fail());
      await pending;
      expect(snapshot()).toEqual(routed);
    });

    it("restores the prior reply mark and draft after a failed send from history", async () => {
      const routed = await read({ ...folded, done_at: at(10), done_by: "user" });
      const finish = hold();
      const pending = sendReply(folded, "On it");
      request(`${routed.id}/reply`, "POST", { text: "On it" });
      expect(snapshot().done_by).toBe("replied");
      finish(fail());
      expect(await pending).toBe(false);
      expect(snapshot()).toEqual(routed);
      expect(unsentReplies.get(routed.id)).toBe("On it");
    });

    it("rolls back a failed document status change on a history-only item", async () => {
      const routed = await read({ ...doc, status: "noise", now: "folded" });
      const row = routed.doc!.rows![0], status = row.status![0];
      const finish = hold();
      const pending = setDocStatus(routed, row, status, "已完成");
      request(`${routed.id}/doc/status`, "POST", { ref: row.ref, field: status.field, value: "已完成" });
      expect(snapshot().doc?.rows?.[0].status?.[0].value).toBe("已完成");
      finish(fail());
      await pending;
      expect(snapshot()).toEqual(routed);
    });
  });

  it("accepts folded rows from an older hub in the attention shape", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a, folded], cursor: "attention" }));
    await reloadInbox();
    expect(asked(0).folded).toBe("omit");
    expect(getInbox().items).toEqual([a, folded]);
    expect(badgeCount(getInbox().items)).toBe(1);
  });

  it("replaces the list when the hub could not follow the cursor", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], cursor: "m1.one" }));
    await reloadInbox();
    fetcher.mockResolvedValueOnce(ok({ items: [c], cursor: "m1.new" }));
    await reloadInbox();
    expect(ids(getInbox().items)).toEqual([c.id]);
    fetcher.mockResolvedValueOnce(ok({ items: [], removed: [], cursor: "m1.new", delta: true }));
    await reloadInbox();
    expect(asked(2).since).toBe("m1.new");
    expect(ids(getInbox().items)).toEqual([c.id]);
  });

  it("lays a mark still out over a delta", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], cursor: "m1.one" }));
    await reloadInbox();
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const marked = setDone(b, true);
    fetcher.mockResolvedValueOnce(ok({ items: [{ ...a, title: "new" }], removed: [], cursor: "m1.two", delta: true }));
    await reloadInbox();
    expect(getInbox().items.find((x) => x.id === b.id)?.done_by).toBe("user");
    expect(getInbox().items.find((x) => x.id === a.id)?.title).toBe("new");
    finish(ok({ ...b, done_at: at(0), done_by: "user" }));
    expect(await marked).toBe(true);
  });

  it("recovers deltas after an incomplete reconnect response", async () => {
    const start = Date.parse("2026-11-16T10:00:00Z");
    // Keep the response timestamp fixed while waitFor polls for the read to settle.
    const clock = vi.spyOn(Date, "now").mockReturnValue(start);
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], cursor: "m1.before" }));
    needFullInbox();
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(fetcher).toHaveBeenCalledTimes(1);

    fetcher.mockResolvedValueOnce(ok({ items: [a] }));
    hub.listeners.get("hello")?.forEach((listen) => listen({}));
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(fetcher).toHaveBeenCalledTimes(2);
    expect(asked(1).since).toBe("m1.before");
    expect(getInbox().items).toEqual([a]);

    clock.mockReturnValue(start + 4_000);
    fetcher.mockResolvedValueOnce(ok({ items: [a, b] }, 'W/"i1-ready"'));
    await reloadInbox();
    expect(fetcher).toHaveBeenCalledTimes(3);
    expect(asked(2).since).toBeNull();

    clock.mockReturnValue(start + 5_000);
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], cursor: "m1.after" }));
    hub.listeners.get("inbox")?.forEach((listen) => listen({}));
    await vi.waitFor(() => expect(getInbox().loading).toBe(false));
    expect(fetcher).toHaveBeenCalledTimes(4);
    expect(asked(3)).toMatchObject({ folded: null, since: "0", tag: 'W/"i1-ready"' });

    fetcher.mockResolvedValueOnce(ok({ items: [c], removed: [{ id: a.id, manager: a.manager }], cursor: "m1.next", delta: true }));
    await reloadInbox();
    expect(asked(4).since).toBe("m1.after");
    expect(getInbox().items).toEqual([b, c]);
  });

  it("backs off cursor probes while a legacy hub answers with a validator", async () => {
    let now = Date.parse("2026-11-16T10:00:00Z");
    const clock = vi.spyOn(Date, "now").mockReturnValue(now);
    const tag = 'W/"i1-aa"';
    fetcher.mockResolvedValueOnce(ok({ items: [a, b] }, tag)).mockResolvedValue(notModified);
    await reloadInbox();
    expect(asked(0).since).toBe("0");

    for (const delay of [5_000, 10_000, 20_000, 40_000, 60_000, 60_000]) {
      clock.mockReturnValue(now + delay - 1);
      await reloadInbox();
      expect(asked(fetcher.mock.calls.length - 1)).toMatchObject({ since: null, tag });

      now += delay;
      clock.mockReturnValue(now);
      await reloadInbox();
      expect(asked(fetcher.mock.calls.length - 1)).toMatchObject({ since: "0", tag });
    }
    expect(getInbox().items).toEqual([a, b]);
  });

  it("keeps the cursor and the list it names over a refresh", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a, b], cursor: "m1.one" }));
    await reloadInbox();
    fetcher.mockResolvedValueOnce(ok({ items: [a, b, c, folded] }));
    await refreshInbox();
    expect(asked(1)).toMatchObject({ path: "/api/v1/inbox/refresh", folded: null, since: null });
    expect(ids(getInbox().items)).toEqual([a.id, b.id, c.id, folded.id]);
    // the delta is from the list the cursor names, the refresh's new item in it
    fetcher.mockResolvedValueOnce(ok({ items: [c], removed: [], cursor: "m1.two", delta: true }));
    await reloadInbox();
    expect(asked(2)).toMatchObject({ folded: "omit", since: "m1.one" });
    expect(ids(getInbox().items)).toEqual([a.id, b.id, c.id]);
  });

  it("a reset forgets the cursor", async () => {
    fetcher.mockResolvedValueOnce(ok({ items: [a], cursor: "m1.one" }));
    await reloadInbox();
    resetInboxForTests();
    fetcher.mockResolvedValueOnce(ok({ items: [b], cursor: "m1.two" }));
    await reloadInbox();
    expect(asked(1).since).toBe("0");
    expect(ids(getInbox().items)).toEqual([b.id]);
  });

  it("orders a delta as the hub orders its list", () => {
    const tie = item("lark:a:0", { manager: "m1", updated_at: at(10) });
    expect(ids(applyInboxDelta([a, b, c], [tie, item("lark:e:1", { manager: "m3", updated_at: at(0) })], [{ id: c.id, manager: "m2" }])))
      .toEqual([tie.id, a.id, b.id, "lark:e:1"]);
    // the same id under another manager is another item
    expect(ids(applyInboxDelta([a], [], [{ id: a.id, manager: "m2" }]))).toEqual([a.id]);
  });
});

describe("全部清理的文案", () => {
  it("范围和件数", () => {
    expect(bulkScope(["", ""], "", 12)).toBe("全部 · 12 项");
    expect(bulkScope(["飞书", "@我"], "", 3)).toBe("飞书 · @我 · 3 项");
    expect(bulkScope([], " 周报 ", 2)).toBe("搜索「周报」 · 2 项");
    expect(bulkScope(["飞书"], "", 0)).toBe("暂无待处理事项");
  });
  it("范围的名字不带件数", () => {
    expect(bulkScopeName(["飞书", ""], "周报")).toBe("飞书 · 搜索「周报」");
    expect(bulkScopeName([], "")).toBe("全部");
  });
  it("结果", () => {
    expect(bulkMessage("dismiss", { changed: [dm], unchanged: [], skipped: [{ id: "b", reason: "changed" }] })).toBe("已清理 1 项；另有 1 项收到新消息，已保留在收件箱中");
    expect(bulkMessage(true, { changed: [], unchanged: ["a"], skipped: [] })).toBe("暂无可标记项");
    expect(bulkMessage(false, { changed: [], unchanged: [], skipped: [{ id: "a", reason: "missing" }] })).toBe("暂无可移回项");
  });
});

describe("列表状态", () => {
  const ok = (body: unknown) => ({ ok: true, status: 200, text: async () => JSON.stringify(body) });
  const fail = (status: number, error: string) => ({ ok: false, status, text: async () => JSON.stringify({ error }) });
  let fetcher: ReturnType<typeof vi.fn>;

  beforeEach(async () => {
    resetInboxForTests();
    vi.mocked(toast).mockClear();
    vi.stubGlobal("localStorage", { getItem: () => "jd_test" });
    fetcher = vi.fn().mockResolvedValueOnce(ok({ items: [dm, doc, mail] }));
    vi.stubGlobal("fetch", fetcher);
    await reloadInbox();
  });
  afterEach(() => vi.unstubAllGlobals());

  it("记下分拣的状态；老 hub 没有就是 null，恢复 ok 后横幅消失", async () => {
    expect(getInbox().triage).toBeNull();
    const waiting: InboxTriage = { state: "unconfigured", waiting: 3, sources: [{ source: "lark", name: "飞书", state: "unconfigured", waiting: 3 }] };
    fetcher.mockResolvedValueOnce(ok({ items: [dm], triage: waiting }));
    await reloadInbox();
    expect(getInbox().triage).toEqual(waiting);
    expect(triageBanner(getInbox().triage)?.text).toBe("有 3 条飞书消息等待分拣：尚未配置分拣模型");
    fetcher.mockResolvedValueOnce(ok({ items: [dm], triage: { state: "ok", waiting: 0 } }));
    await reloadInbox();
    expect(triageBanner(getInbox().triage)).toBeNull();
    fetcher.mockResolvedValueOnce(ok({ items: [dm] }));
    await reloadInbox();
    expect(getInbox().triage).toBeNull();
  });

  it("a 304 keeps the list it validates, the marks laid over it again", async () => {
    const tagged = (body: unknown, etag: string) => ({ ok: true, status: 200, headers: new Headers({ ETag: etag }), text: async () => JSON.stringify(body) });
    const notModified = { ok: false, status: 304, headers: new Headers(), text: async () => "" };
    const ready: InboxTriage = { state: "ok", waiting: 0 };
    const sent = (i: number) => new Headers(fetcher.mock.calls[i][1].headers).get("If-None-Match");
    expect(sent(0)).toBe('W/"i1-"'); // no validator yet: one no list has
    fetcher.mockResolvedValueOnce(tagged({ items: [dm, mail], triage: ready }, 'W/"i1-aa"'));
    await reloadInbox();
    expect(sent(1)).toBe('W/"i1-"');
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const marked = setDone(dm, true);
    fetcher.mockResolvedValueOnce(notModified);
    await reloadInbox();
    expect(sent(3)).toBe('W/"i1-aa"');
    expect(ids(getInbox().items)).toEqual([dm.id, mail.id]);
    expect(getInbox().items[0].done_by).toBe("user"); // the mark still out, over the kept list
    expect(getInbox().triage).toEqual(ready);
    expect(getInbox().error).toBe("");
    finish(ok({ ...dm, done_at: at(0), done_by: "user" }));
    expect(await marked).toBe(true);
    // The list changed: a full answer with a new validator replaces the kept one; one without forgets it.
    fetcher.mockResolvedValueOnce(tagged({ items: [mail], triage: ready }, 'W/"i1-bb"'));
    await reloadInbox();
    expect(sent(4)).toBe('W/"i1-aa"');
    expect(ids(getInbox().items)).toEqual([mail.id]);
    fetcher.mockResolvedValueOnce(ok({ items: [dm] }));
    await reloadInbox();
    expect(sent(5)).toBe('W/"i1-bb"');
    fetcher.mockResolvedValueOnce(ok({ items: [dm] }));
    await reloadInbox();
    expect(sent(6)).toBe('W/"i1-"');
    expect(ids(getInbox().items)).toEqual([dm.id]);
  });

  it("拉列表；请求进行中再要一次会在之后补一次", async () => {
    expect(getInbox().items.map((x) => x.id)).toEqual([dm.id, doc.id, mail.id]);
    fetcher.mockResolvedValueOnce(ok({ items: [dm] })).mockResolvedValueOnce(ok({ items: [mail] }));
    const a = reloadInbox();
    const b = reloadInbox();
    await Promise.all([a, b]);
    expect(fetcher).toHaveBeenCalledTimes(3);
    expect(getInbox().items.map((x) => x.id)).toEqual([mail.id]);
  });

  it("标已处理先改本地，失败恢复并提示", async () => {
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const p = setDone(dm, true);
    expect(getInbox().items[0].done_at).toBeTruthy();
    expect(getInbox().items[0].done_by).toBe("user");
    finish(fail(500, "boom"));
    await p;
    expect(getInbox().items[0].done_at).toBeUndefined();
    expect(toast).toHaveBeenCalledWith(expect.stringMatching(/^标为已处理失败：.*HTTP 500: boom/), "error");
    const [url, init] = fetcher.mock.calls[1];
    expect(url).toBe("/api/v1/inbox/lark:f1:1/done");
    expect(JSON.parse(init.body)).toEqual({ done: true });
  });

  it("静音：它和同一来源里覆盖到的打开条目先收进已处理，失败恢复", async () => {
    const sender = { tag: "sender", value: "u1", name: "示例甲" };
    const a = item("lark:f9:1", { mutes: [sender] });
    const b = item("lark:f8:1", { mutes: [sender, { tag: "chat", value: "f8", name: "群" }] });
    const other = item("github:x", { source: "github", mutes: [sender] });
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: [a, b, other] }));
    await reloadInbox();
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const p = muteItem(a, sender);
    const [na, nb, no] = getInbox().items;
    expect(na.done_at && nb.done_at).toBeTruthy();
    expect(na.reason).toBe("已静音：示例甲");
    expect(no.done_at).toBeUndefined(); // another source
    finish(fail(503, "assistant_offline"));
    await p;
    expect(getInbox().items.every((x) => !x.done_at)).toBe(true);
    expect(toast).toHaveBeenLastCalledWith(expect.stringContaining("静音失败"), "error");
    const [url, init] = fetcher.mock.calls[1];
    expect(url).toBe("/api/v1/inbox/mutes");
    expect(JSON.parse(init.body)).toEqual({ item_id: a.id, tag: "sender" });

    fetcher.mockResolvedValueOnce(ok({ mute: { id: "m1", source: "lark", ...sender }, settled: 2 }));
    await muteItem(a, sender);
    expect(toast).toHaveBeenLastCalledWith("已静音「示例甲」，后续消息将不再进入收件箱。", "ok");
    expect(getInbox().items[0].done_by).toBe("read");
  });

  it("静音失败只恢复它覆盖到的条目：请求中途重新拉到的新条目还在", async () => {
    const sender = { tag: "sender", value: "u1", name: "示例甲" };
    const a = item("lark:f9:1", { mutes: [sender] });
    const b = item("lark:f8:1", { mutes: [sender] });
    const fresh = item("lark:f7:1", {});
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: [a, b] }));
    await reloadInbox();
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    const p = muteItem(a, sender);
    // An inbox event reloads while the POST is in flight: the hub already moved b, and a new item came in.
    fetcher.mockResolvedValueOnce(ok({ items: [{ ...a, done_at: at(0), done_by: "read" }, { ...b, done_at: at(0), done_by: "read" }, fresh] }));
    await reloadInbox();
    finish(fail(503, "assistant_offline"));
    await p;
    const list = getInbox().items;
    expect(ids(list)).toEqual([a.id, b.id, fresh.id]);
    expect(list[0].done_at).toBeUndefined();
    expect(list[2].done_at).toBeUndefined();
  });

  // A list pulled before a mark lands must not put the item back open (every inbox push and hello reloads).
  const held = () => {
    let finish: (v: unknown) => void = () => {};
    fetcher.mockReturnValueOnce(new Promise((r) => (finish = r)));
    return (v: unknown) => finish(v);
  };
  const byId = (id: string) => getInbox().items.find((x) => x.id === id)!;

  it("done survives a reload that left before the mark, then takes the hub's copy", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const finishPost = held();
    const p = setDone(dm, true);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
    finishGet(ok({ items: [dm, doc, mail] })); // still open on the hub when it was listed
    await reload;
    expect(byId(dm.id).done_at).toBeTruthy();
    expect(byId(dm.id).done_by).toBe("user");
    const hubCopy = { ...dm, done_at: at(0), done_by: "user", version: "v9" };
    finishPost(ok(hubCopy));
    expect(await p).toBe(true);
    expect(byId(dm.id)).toEqual(hubCopy);
    // Settled: the next list is the hub's again.
    fetcher.mockResolvedValueOnce(ok({ items: [dm, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeUndefined();
  });

  it("done survives a reload that left before the mark and lands after the hub answered", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const hubCopy = { ...dm, done_at: at(0), done_by: "user", version: "v9" };
    fetcher.mockResolvedValueOnce(ok(hubCopy));
    expect(await setDone(dm, true)).toBe(true);
    finishGet(ok({ items: [dm, doc, mail] })); // listed before the hub took the mark
    await reload;
    expect(byId(dm.id).done_at).toBe(hubCopy.done_at);
    expect(byId(dm.id).done_by).toBe("user");
    // A list asked for after the answer is the hub's again.
    fetcher.mockResolvedValueOnce(ok({ items: [dm, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeUndefined();
  });

  // #2201 (reported on iOS): A then B marked done; A's answer comes after B's mark, and the reload A's push brings has
  // the list from before the hub had B. B must stay done until its own answer, not come back for a moment.
  it("two done in a row: the reload after the first answer, listed before the second, keeps the second done", async () => {
    const finishA = held();
    const a = setDone(dm, true);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const finishB = held();
    const b = setDone(doc, true);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
    finishA(ok({ ...dm, done_at: at(0), done_by: "user" }));
    expect(await a).toBe(true);
    // the push for A: the hub lists A done and B still open
    fetcher.mockResolvedValueOnce(ok({ items: [{ ...dm, done_at: at(0), done_by: "user" }, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeTruthy();
    expect(byId(doc.id).done_at, "B came back while its request was out").toBeTruthy();
    finishB(ok({ ...doc, done_at: at(0), done_by: "user" }));
    expect(await b).toBe(true);
    fetcher.mockResolvedValueOnce(ok({ items: [{ ...dm, done_at: at(0), done_by: "user" }, { ...doc, done_at: at(0), done_by: "user" }, mail] }));
    await reloadInbox();
    expect([dm, doc, mail].map((x) => Boolean(byId(x.id).done_at))).toEqual([true, true, false]);
  });

  it("a failed done is not laid over a reload that left before it", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    fetcher.mockResolvedValueOnce(fail(500, "boom"));
    expect(await setDone(dm, true)).toBe(false);
    finishGet(ok({ items: [dm, doc, mail] }));
    await reload;
    expect(byId(dm.id).done_at).toBeUndefined();
  });

  it("Clean up all: a reload that left before it keeps the filed items, not the ones the hub left", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const filed = { ...dm, done_at: at(0), done_by: "dismissed", version: "v9" };
    fetcher.mockResolvedValueOnce(ok({ changed: [filed], unchanged: [], skipped: [{ id: doc.id, reason: "gone" }] }));
    await setAllDone([dm, doc], "dismiss");
    finishGet(ok({ items: [dm, doc, mail] }));
    await reload;
    expect([byId(dm.id).done_by, byId(doc.id).done_by]).toEqual(["dismissed", undefined]);
  });

  it("a failed done after a reload keeps the newer copy and only reopens it", async () => {
    const finishPost = held();
    const p = setDone(dm, true);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const newer = { ...dm, preview: "a newer message", count: 2 };
    fetcher.mockResolvedValueOnce(ok({ items: [newer, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeTruthy();
    expect(byId(dm.id).preview).toBe("a newer message");
    finishPost(fail(500, "boom"));
    expect(await p).toBe(false);
    expect(byId(dm.id)).toEqual({ ...newer, done_at: undefined, done_by: undefined });
  });

  it("a newer mark of the same item wins over an older answer", async () => {
    const finishDone = held();
    const first = setDone(dm, true);
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const finishOpen = held();
    const second = setDone(dm, false); // Move back before the first answer
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
    finishDone(ok({ ...dm, done_at: at(0), done_by: "user" }));
    await first;
    expect(byId(dm.id).done_at).toBeNull();
    fetcher.mockResolvedValueOnce(ok({ items: [{ ...dm, done_at: at(0), done_by: "user" }, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeNull();
    finishOpen(ok({ ...dm, done_at: null, done_by: null }));
    await second;
    expect(byId(dm.id).done_at).toBeNull();
  });

  it("Clean up all survives a reload that left before it; a failure after one keeps the newer copies", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const finishPost = held();
    const p = setAllDone([dm, doc], "dismiss");
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
    finishGet(ok({ items: [dm, doc, mail] }));
    await reload;
    expect([byId(dm.id).done_by, byId(doc.id).done_by, byId(mail.id).done_by]).toEqual(["dismissed", "dismissed", undefined]);
    // The hub filed dm and left doc (a new message since the list).
    const filed = { ...dm, done_at: at(0), done_by: "dismissed", version: "v9" };
    finishPost(ok({ changed: [filed], unchanged: [], skipped: [{ id: doc.id, reason: "changed" }] }));
    const newerDoc = { ...doc, preview: "a newer comment" };
    fetcher.mockResolvedValueOnce(ok({ items: [filed, newerDoc, mail] })); // the reload for doc's new message
    await p;
    await vi.waitFor(() => expect(byId(doc.id).preview).toBe("a newer comment"));
    expect(byId(dm.id)).toEqual(filed);
    expect(byId(doc.id).done_at).toBeUndefined();

    // A failure after a reload brought a newer mail: it keeps the new fields and only reopens.
    const finishFail = held();
    const q = setAllDone([mail], "dismiss");
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(5));
    const newerMail = { ...mail, preview: "a newer mail" };
    fetcher.mockResolvedValueOnce(ok({ items: [filed, newerDoc, newerMail] }));
    await reloadInbox();
    expect(byId(mail.id).done_by).toBe("dismissed");
    finishFail(fail(502, "boom"));
    await q;
    expect(byId(mail.id)).toEqual({ ...newerMail, done_at: undefined, done_by: undefined });
  });

  it("a sent reply survives a reload that left before the send and lands after the hub answered", async () => {
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const replied = { ...dm, done_at: at(0), done_by: "replied", version: "v9" };
    fetcher.mockResolvedValueOnce(ok(replied));
    expect(await sendReply(dm, "on it")).toBe(true);
    finishGet(ok({ items: [dm, doc, mail] })); // listed while dm was still open on the hub
    await reload;
    expect(byId(dm.id).done_by).toBe("replied");
    // A list asked for after the answer is the hub's again.
    fetcher.mockResolvedValueOnce(ok({ items: [dm, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_at).toBeUndefined();
  });

  it("a failed reply after a reload keeps the newer copy and only reopens it", async () => {
    const finishPost = held();
    const p = sendReply(dm, "on it");
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    const newer = { ...dm, preview: "a newer message", version: "v2" };
    fetcher.mockResolvedValueOnce(ok({ items: [newer, doc, mail] }));
    await reloadInbox();
    expect(byId(dm.id).done_by).toBe("replied");
    finishPost(fail(502, "lark: send timed out"));
    expect(await p).toBe(false);
    expect(byId(dm.id)).toEqual({ ...newer, done_at: undefined, done_by: undefined });
    expect(unsentReplies.get(dm.id)).toBe("on it");
  });

  it("a reply sent for an item the list does not have yet is not brought in open by an older list", async () => {
    const fresh = item("lark:f6:1", {});
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    fetcher.mockResolvedValueOnce(ok({ ...fresh, done_at: at(0), done_by: "replied" }));
    expect(await sendReply(fresh, "on it")).toBe(true);
    finishGet(ok({ items: [dm, doc, mail, fresh] }));
    await reload;
    expect(byId(fresh.id).done_by).toBe("replied");
  });

  it("a mute survives a reload that left before it and lands after the hub took it", async () => {
    const sender = { tag: "sender", value: "u1", name: "示例甲" };
    const a = item("lark:f9:1", { mutes: [sender] });
    const b = item("lark:f8:1", { mutes: [sender] });
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: [a, b] }));
    await reloadInbox();
    const finishGet = held();
    const reload = reloadInbox();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    fetcher.mockResolvedValueOnce(ok({ mute: { id: "m1", source: "lark", ...sender }, settled: 2 }));
    await muteItem(a, sender);
    finishGet(ok({ items: [a, b] })); // listed before the hub filed them
    await reload;
    expect([byId(a.id).done_by, byId(b.id).done_by]).toEqual(["read", "read"]);
    expect(byId(b.id).reason).toBe("已静音：示例甲");
  });

  it("a failed mute after a reload keeps the newer copies and only reopens them", async () => {
    const sender = { tag: "sender", value: "u1", name: "示例甲" };
    const a = item("lark:f9:1", { mutes: [sender] });
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: [a] }));
    await reloadInbox();
    const finishPost = held();
    const p = muteItem(a, sender);
    const newer = { ...a, preview: "a newer message", version: "v2" };
    fetcher.mockResolvedValueOnce(ok({ items: [newer] }));
    await reloadInbox();
    finishPost(fail(503, "assistant_offline"));
    await p;
    expect(byId(a.id)).toEqual({ ...newer, done_at: undefined, done_by: undefined, reason: undefined });
  });

  it("已静音：同一秒里带小数的按时间排，不按字符串", async () => {
    fetcher.mockResolvedValueOnce(ok({ mutes: [
      { id: "s0", source: "mail", tag: "sender", value: "a", name: "a", created_at: "2026-11-05T01:02:05Z" },
      { id: "s123", source: "mail", tag: "sender", value: "c", name: "c", created_at: "2026-11-05T01:02:05.123Z" },
      { id: "s1", source: "mail", tag: "sender", value: "b", name: "b", created_at: "2026-11-05T01:02:05.1Z" },
      { id: "none", source: "mail", tag: "sender", value: "d", name: "d" },
    ] }));
    expect(ids(await listInboxMutes())).toEqual(["s123", "s1", "s0", "none"]);
  });

  it("已静音：新的在前；取消静音按 id 删", async () => {
    fetcher.mockResolvedValueOnce(ok({ mutes: [
      { id: "old", source: "github", source_name: "GitHub", tag: "repo", value: "o/r", name: "o/r", created_at: at(60) },
      { id: "new", source: "mail", tag: "sender", value: "a@example.com", name: "a@example.com", created_at: at(1) },
    ] }));
    const list = await listInboxMutes();
    expect(ids(list)).toEqual(["new", "old"]);
    expect(muteLine(list[1])).toBe("GitHub · 仓库");
    expect(muteLine(list[0])).toBe("mail · 发件人");
    fetcher.mockResolvedValueOnce(ok({}));
    await unmuteInbox({ id: "a/b" });
    const [url, init] = fetcher.mock.calls[2];
    expect(url).toBe("/api/v1/inbox/mutes/a%2Fb");
    expect(init.method).toBe("DELETE");
  });

  it("一段全部看过（done）：一次请求带版本；有新消息的留着；撤销移回；失败全部恢复", async () => {
    const versioned = [{ ...dm, version: "v1" }, { ...doc, version: "v2" }, { ...mail, version: "v3" }];
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: versioned }));
    await reloadInbox();
    const [a, b] = getInbox().items;
    // The hub files a; b took a new message since the list.
    fetcher.mockResolvedValueOnce(ok({ changed: [{ ...a, done_at: at(0), done_by: "user" }], unchanged: [], skipped: [{ id: b.id, reason: "changed" }] }))
      .mockResolvedValueOnce(ok({ items: versioned }));
    await setAllDone([a, b, a], true);
    const [url, init] = fetcher.mock.calls[1];
    expect(url).toBe("/api/v1/inbox/bulk");
    expect(JSON.parse(init.body)).toEqual({ action: "done", items: [{ id: a.id, version: "v1" }, { id: b.id, version: "v2" }] });
    expect(fetcher).toHaveBeenCalledTimes(3); // the list again, for b's new message
    const [message, tone, action] = vi.mocked(toast).mock.lastCall!;
    expect([message, tone]).toEqual(["已将 1 项标为已处理；另有 1 项收到新消息，已保留在收件箱中", "ok"]);
    expect(action?.label).toBe("撤销");

    // "Undo" sends back only what was filed.
    vi.mocked(toast).mockClear();
    fetcher.mockReset().mockResolvedValueOnce(ok({ changed: [a], unchanged: [], skipped: [] }));
    action!.run();
    await vi.waitFor(() => expect(toast).toHaveBeenCalled());
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toEqual({ action: "reopen", items: [{ id: a.id, version: "v1" }] });
    expect(vi.mocked(toast).mock.lastCall).toEqual(["已移回 1 项", "ok", undefined]);

    // Undo reopens what was filed even when the list no longer carries it (only the newest done items, #5549).
    vi.mocked(toast).mockClear();
    fetcher.mockReset().mockResolvedValueOnce(ok({ changed: [{ ...a, done_at: at(0), done_by: "user" }], unchanged: [], skipped: [] }));
    await setAllDone([a], true);
    const undo = vi.mocked(toast).mock.lastCall![2]!;
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: versioned.slice(1) }));
    await reloadInbox();
    expect(getInbox().items.some((x) => x.id === a.id)).toBe(false);
    vi.mocked(toast).mockClear();
    fetcher.mockReset().mockResolvedValueOnce(ok({ changed: [a], unchanged: [], skipped: [] }));
    undo.run();
    await vi.waitFor(() => expect(toast).toHaveBeenCalled());
    expect(JSON.parse(fetcher.mock.calls[0][1].body)).toEqual({ action: "reopen", items: [{ id: a.id, version: "v1" }] });
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: versioned }));
    await reloadInbox();

    // A failure puts every item back.
    fetcher.mockReset().mockResolvedValueOnce(fail(502, "boom"));
    await setAllDone(getInbox().items, true);
    expect(getInbox().items.every((x) => !x.done_at)).toBe(true);
    expect(toast).toHaveBeenLastCalledWith(expect.stringMatching(/^标为已处理失败：.*HTTP 502: boom/), "error");
  });

  it("several managers: each one's items go to it (X-Persona-Manager), in one request each, the answers put together", async () => {
    const stamped = [{ ...dm, version: "v1", manager: "assistant" }, { ...doc, version: "v2", manager: "m-1" }, { ...mail, version: "v3", manager: "m-1" }];
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: stamped }));
    await reloadInbox();
    const [a, b, c] = getInbox().items;
    // each manager answers about its own items alone, unstamped (only the merged list stamps)
    const filed = (x: typeof a) => ({ ...x, manager: undefined, done_at: at(0), done_by: "user" });
    fetcher
      .mockResolvedValueOnce(ok({ changed: [filed(a)], unchanged: [], skipped: [] }))
      .mockResolvedValueOnce(ok({ changed: [filed(b), filed(c)], unchanged: [], skipped: [] }));
    await setAllDone([a, b, c], true, false);
    const sent = fetcher.mock.calls.slice(1, 3).map(([url, init]) => [url, new Headers(init.headers).get("X-Persona-Manager"), JSON.parse(init.body).items.map((x: { id: string }) => x.id)]);
    expect(sent).toEqual([["/api/v1/inbox/bulk", null, [a.id]], ["/api/v1/inbox/bulk", "m-1", [b.id, c.id]]]);
    expect(getInbox().items.every((x) => x.done_by === "user")).toBe(true);
    // they keep their stamps: the group they show in, and where their Undo goes
    expect(getInbox().items.map((x) => x.manager)).toEqual(["assistant", "m-1", "m-1"]);
    expect(vi.mocked(toast).mock.lastCall?.[0]).toBe("已将 3 项标为已处理");
  });

  it("several managers: one that does not answer leaves the others' done, puts its own back and says so", async () => {
    const stamped = [{ ...dm, version: "v1" }, { ...doc, version: "v2", manager: "m-2" }];
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: stamped }));
    await reloadInbox();
    const [a, b] = getInbox().items;
    fetcher
      .mockResolvedValueOnce(ok({ changed: [{ ...a, done_at: at(0), done_by: "user" }], unchanged: [], skipped: [] }))
      .mockResolvedValueOnce(fail(503, "assistant offline"));
    await setAllDone([a, b], true);
    expect(getInbox().items.map((x) => Boolean(x.done_at))).toEqual([true, false]);
    expect(getInbox().items[1].manager).toBe("m-2");
    const [message, tone, action] = vi.mocked(toast).mock.lastCall!;
    expect(message).toMatch(/^已将 1 项标为已处理；另有 1 项未能修改：.*HTTP 503: assistant offline/);
    expect(tone).toBe("error");
    // Undo takes back only what was filed, from its own manager
    fetcher.mockReset().mockResolvedValueOnce(ok({ changed: [a], unchanged: [], skipped: [] }));
    action!.run();
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalled());
    expect(JSON.parse(fetcher.mock.calls[0][1].body).items).toEqual([{ id: a.id, version: "v1" }]);
    expect(new Headers(fetcher.mock.calls[0][1].headers).get("X-Persona-Manager")).toBeNull();
  });

  it("thousands at once (#31188): batches of 1000, one after another; a failed one keeps its items; Undo brings back the rest", async () => {
    const many = Array.from({ length: 2500 }, (_, i) => item(`lark:many:${i}`, { tier: "fyi", version: `v${i}` }));
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: many }));
    await reloadInbox();
    let inFlight = 0;
    // An older hub's answer: 413 over 1000; the second batch fails as if the hub were away.
    fetcher.mockImplementation(async (_url: string, init: RequestInit) => {
      const body = JSON.parse(String(init.body)) as { action: string; items: { id: string }[] };
      if (body.items.length > 1000) return fail(413, "too many items in one request");
      if (inFlight++) throw new Error("batches overlapped");
      await Promise.resolve();
      inFlight--;
      if (body.action === "done" && body.items[0].id === "lark:many:1000") return fail(503, "assistant offline");
      const filed = (id: string) => ({ ...many.find((x) => x.id === id)!, ...(body.action === "done" ? { done_at: at(0), done_by: "user" } : {}) });
      return ok({ changed: body.items.map((x) => filed(x.id)), unchanged: [], skipped: [] });
    });
    await setAllDone(getInbox().items, true);
    const sizes = () => fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body).items.length);
    expect(sizes()).toEqual([1000, 1000, 500]);
    expect(getInbox().items.filter((x) => x.done_at).length).toBe(1500);
    expect(getInbox().items.slice(1000, 2000).every((x) => !x.done_at)).toBe(true);
    const [message, tone, action] = vi.mocked(toast).mock.lastCall!;
    expect([message, tone]).toEqual([expect.stringMatching(/^已将 1500 项标为已处理；另有 1000 项未能修改：.*HTTP 503: assistant offline/), "error"]);

    fetcher.mockClear();
    vi.mocked(toast).mockClear();
    action!.run();
    await vi.waitFor(() => expect(toast).toHaveBeenCalled());
    expect(fetcher.mock.calls.map(([, init]) => [JSON.parse(init.body).action, JSON.parse(init.body).items.length])).toEqual([["reopen", 1000], ["reopen", 500]]);
    expect(vi.mocked(toast).mock.lastCall).toEqual(["已移回 1500 项", "ok", undefined]);
    expect(getInbox().items.every((x) => !x.done_at)).toBe(true);
  });

  it("an answer about one item keeps its manager's stamp", async () => {
    fetcher.mockReset().mockResolvedValueOnce(ok({ items: [{ ...doc, manager: "m-1" }] }));
    await reloadInbox();
    const [x] = getInbox().items;
    fetcher.mockResolvedValueOnce(ok({ ...x, manager: undefined, done_at: at(0), done_by: "user" }));
    await setDone(x, true);
    expect(new Headers(fetcher.mock.calls[1][1].headers).get("X-Persona-Manager")).toBe("m-1");
    expect(getInbox().items[0]).toMatchObject({ manager: "m-1", done_by: "user" });
    // and its next request still names it
    fetcher.mockResolvedValueOnce(ok({ ...x, manager: undefined }));
    await setDone(getInbox().items[0], false);
    expect(new Headers(fetcher.mock.calls[2][1].headers).get("X-Persona-Manager")).toBe("m-1");
  });

  it("全部清理：按忽略记（done_by=dismissed），撤销移回；失败恢复", async () => {
    const [a, b] = getInbox().items;
    fetcher.mockResolvedValueOnce(ok({ action: "dismiss", changed: [{ ...a, done_at: at(0), done_by: "dismissed" }, { ...b, done_at: at(0), done_by: "dismissed" }], unchanged: [], skipped: [], ids: [a.id, b.id] }));
    const p = setAllDone([a, b], "dismiss");
    expect(getInbox().items[0].done_by).toBe("dismissed");
    await p;
    expect(JSON.parse(fetcher.mock.calls[1][1].body).action).toBe("dismiss");
    const [message, , action] = vi.mocked(toast).mock.lastCall!;
    expect(message).toBe("已清理 2 项");
    fetcher.mockResolvedValueOnce(ok({ action: "reopen", changed: [a, b], unchanged: [], skipped: [], ids: [a.id, b.id] }));
    action!.run();
    await vi.waitFor(() => expect(getInbox().items[0].done_by).toBeFalsy());
    expect(JSON.parse(fetcher.mock.calls[2][1].body).action).toBe("reopen");

    fetcher.mockResolvedValueOnce(fail(502, "boom"));
    await setAllDone([a], "dismiss");
    expect(getInbox().items[0].done_at).toBeFalsy();
    expect(toast).toHaveBeenLastCalledWith(expect.stringMatching(/^清理失败：.*HTTP 502: boom/), "error");
  });

  it("老 hub 没有 /inbox/bulk：已处理和全部清理都退回 /inbox/done", async () => {
    const [a] = getInbox().items;
    fetcher.mockResolvedValueOnce(fail(405, "method not allowed")).mockResolvedValueOnce(ok({ changed: [{ ...a, done_at: at(0), done_by: "user" }], unchanged: [], skipped: [] }));
    await setAllDone([a], "done");
    expect(fetcher.mock.calls[2][0]).toBe("/api/v1/inbox/done");
    expect(JSON.parse(fetcher.mock.calls[2][1].body)).toEqual({ done: true, items: [{ id: a.id }] });
    expect(getInbox().items[0].done_by).toBe("user");

    const [, b] = getInbox().items;
    // Clean up all on an old hub: it has no Dismiss, so the items are filed as done there.
    fetcher.mockResolvedValueOnce(fail(404, "not found")).mockResolvedValueOnce(ok({ changed: [{ ...b, done_at: at(0), done_by: "user" }], unchanged: [], skipped: [] }));
    await setAllDone([b], "dismiss");
    expect(fetcher.mock.calls[4][0]).toBe("/api/v1/inbox/done");
    expect(JSON.parse(fetcher.mock.calls[4][1].body)).toEqual({ done: true, items: [{ id: b.id }] });
    expect(getInbox().items[1].done_at).toBeTruthy();
  });

  it("发送：成功标为已处理；失败放回、留下草稿", async () => {
    fetcher.mockResolvedValueOnce(ok({ ...mail, done_at: at(0), done_by: "replied" }));
    expect(await sendReply(mail, "好的")).toBe(true);
    expect(getInbox().items[2].done_by).toBe("replied");
    expect(JSON.parse(fetcher.mock.calls[1][1].body)).toEqual({ text: "好的" });
    expect(toast).toHaveBeenLastCalledWith("已发送并标为已处理", "ok");

    fetcher.mockResolvedValueOnce(fail(502, "lark: send timed out"));
    expect(await sendReply(dm, "能赶上")).toBe(false);
    expect(getInbox().items[0].done_at).toBeUndefined();
    expect(unsentReplies.get(dm.id)).toBe("能赶上");
    expect(getInbox().sending).toEqual([]);
  });

  it("文档的改动随发送一起带上", async () => {
    fetcher.mockResolvedValueOnce(ok(doc));
    await sendReply(doc, "", [{ ref: "t/r1", field: "f1", value: "已完成" }]);
    expect(JSON.parse(fetcher.mock.calls[1][1].body)).toEqual({ text: "", changes: [{ ref: "t/r1", field: "f1", value: "已完成" }] });
  });

  it("改状态：先改本地，换成 hub 重读的那份；失败改回", async () => {
    const row = doc.doc!.rows![0], st = row.status![0];
    const fresh = { ...doc, summary: "重读过", doc: { ...doc.doc!, rows: [{ ...row, status: [{ ...st, value: "已完成" }] }] } };
    fetcher.mockResolvedValueOnce(ok(fresh));
    const p = setDocStatus(doc, row, st, "已完成");
    expect(getInbox().items[1].doc!.rows![0].status![0].value).toBe("已完成");
    expect(getInbox().moving).toEqual([`${doc.id}|t/r1|f1`]);
    await p;
    expect(getInbox().items[1].summary).toBe("重读过");
    expect(getInbox().moving).toEqual([]);

    fetcher.mockResolvedValueOnce(fail(409, "文档刚被改过"));
    await setDocStatus(getInbox().items[1], row, { ...st, value: "已完成" }, "进行中");
    expect(getInbox().items[1].doc!.rows![0].status![0].value).toBe("已完成");
    expect(toast).toHaveBeenLastCalledWith("修改失败：文档刚被改过", "error");
  });

  it("发送飞书原生消息与回复接口正确构造请求", async () => {
    fetcher.mockResolvedValueOnce(ok({ message_id: "m_new_123" }));
    const res = await sendLarkMessage("feed-xyz", "你好", "client-1");
    expect(res).toEqual({ message_id: "m_new_123" });
    expect(fetcher.mock.calls[1][0]).toBe("/api/v1/lark/conversations/feed-xyz/messages");
    expect(JSON.parse(fetcher.mock.calls[1][1].body)).toEqual({ text: "你好", client_id: "client-1" });

    fetcher.mockResolvedValueOnce(ok({ message_id: "m_reply_456" }));
    const rep = await replyLarkMessage("root-msg", "收到", false, "client-2");
    expect(rep).toEqual({ message_id: "m_reply_456" });
    expect(fetcher.mock.calls[2][0]).toBe("/api/v1/lark/messages/root-msg/replies");
    expect(JSON.parse(fetcher.mock.calls[2][1].body)).toEqual({ text: "收到", thread: false, client_id: "client-2" });

    // Another Feishu account's chat names it (docs/extensions/feishu.md "Multiple accounts").
    fetcher.mockResolvedValueOnce(ok({ message_id: "m_other" }));
    await sendLarkMessage("feed-xyz", "你好", "client-3", 2);
    expect(fetcher.mock.calls[3][0]).toBe("/api/v1/lark/conversations/feed-xyz/messages?ol_account=2");
    fetcher.mockResolvedValueOnce(ok({ message_id: "m_other_reply" }));
    await replyLarkMessage("root-msg", "收到", true, "client-4", 2);
    expect(fetcher.mock.calls[4][0]).toBe("/api/v1/lark/messages/root-msg/replies?ol_account=2");

    // @ in a group: who Feishu notifies goes along (the text holds each @name).
    fetcher.mockResolvedValueOnce(ok({ message_id: "m_at" }));
    await sendLarkMessage("feed-xyz", "@Tom 看下", "client-5", undefined, [{ user_id: "u1", name: "Tom" }]);
    expect(JSON.parse(fetcher.mock.calls[5][1].body)).toEqual({ text: "@Tom 看下", client_id: "client-5", mentions: [{ user_id: "u1", name: "Tom" }] });
    fetcher.mockResolvedValueOnce(ok({ message_id: "m_at_reply" }));
    await replyLarkMessage("root-msg", "@所有人 收到", false, "client-6", undefined, [{ user_id: "all", name: "所有人" }]);
    expect(JSON.parse(fetcher.mock.calls[6][1].body).mentions).toEqual([{ user_id: "all", name: "所有人" }]);
  });

  it("nextLarkPosition 能够基于现有消息计算下一个位置", () => {
    expect(nextLarkPosition([])).toBeTruthy();
    expect(nextLarkPosition([{ id: "1", position: "10" }])).toBe("11");
    expect(nextLarkPosition([{ id: "1", position: "10" }, { id: "2", position: "25" }])).toBe("26");
  });
});

describe("等分拣的横幅（#1773）", () => {
  const src = (source: string, name: string, waiting: number, state = "behind") => ({ source, name, state, waiting });
  it("一个来源写出它的名字，几个来源不写；原因是 hub 的", () => {
    expect(triageBanner({ state: "unconfigured", waiting: 3, sources: [src("lark", "飞书", 3, "unconfigured")] })).toEqual({ text: "有 3 条飞书消息等待分拣：尚未配置分拣模型", configure: true });
    expect(triageBanner({ state: "behind", waiting: 12, sources: [src("lark", "飞书", 7), src("mail", "邮件", 5)] })).toEqual({ text: "有 12 条消息等待分拣：新消息较多，正在排队处理", configure: false });
    expect(triageBanner({ state: "error", reason: "模型没有额度", waiting: 2, sources: [src("github", "GitHub", 2, "error")] })?.text).toBe("有 2 条GitHub消息等待分拣：模型没有额度");
    // a source without a name, or one that waits for nothing, is not named
    expect(triageBanner({ state: "timeout", waiting: 4, sources: [src("x", "", 4, "timeout")] })?.text).toBe("有 4 条消息等待分拣：分拣模型响应过慢");
    expect(triageBanner({ state: "paused", waiting: 4, sources: [src("lark", "飞书", 4, "paused"), src("mail", "邮件", 0, "ok")] })?.text).toBe("有 4 条飞书消息等待分拣：分拣模型已暂停");
    expect(triageBanner({ state: "paused", waiting: 1 })?.text).toBe("有 1 条消息等待分拣：分拣模型已暂停");
  });
  it("每个状态有自己的话；不认识的状态又没有原因只说条数", () => {
    for (const [state, words] of Object.entries(TRIAGE_REASONS)) {
      expect(triageBanner({ state, waiting: 1 })).toEqual({ text: `有 1 条消息等待分拣：${words}`, configure: state === "unconfigured" });
    }
    expect(Object.keys(TRIAGE_REASONS)).toEqual(["unconfigured", "paused", "error", "timeout", "behind"]);
    expect(triageBanner({ state: "later", waiting: 2 })).toEqual({ text: "有 2 条消息等待分拣", configure: false });
    expect(triageBanner({ state: "error", reason: "  ", waiting: 2 })?.text).toBe("有 2 条消息等待分拣：分拣模型运行出错");
  });
  it("ok、没有等的、老 hub 都不显示", () => {
    expect(triageBanner(null)).toBeNull();
    expect(triageBanner(undefined)).toBeNull();
    expect(triageBanner({ state: "ok", waiting: 0 })).toBeNull();
    expect(triageBanner({ state: "ok", waiting: 3 })).toBeNull();
    expect(triageBanner({ state: "unconfigured", waiting: 0 })).toBeNull();
    expect(triageBanner({} as InboxTriage)).toBeNull();
  });
  it("去配置打开信息筛选的模型配置", () => {
    expect(TRIAGE_SETTINGS).toBe("/settings?tab=model-config&purpose=inbox.triage");
  });
});

describe("静音的文字", () => {
  it("菜单的字和下面的名字", () => {
    expect(muteTitle({ tag: "repo" })).toBe("静音此仓库");
    expect(muteTitle({ tag: "chat" })).toBe("静音此会话");
    expect(muteTitle({ tag: "sender" })).toBe("静音此发件人");
    expect(muteShortName({ tag: "repo", value: "o/example-repo", name: "o/example-repo" })).toBe("example-repo");
    expect(muteShortName({ tag: "chat", value: "f1", name: "a/b 群" })).toBe("a/b 群");
  });

  it("只覆盖同一来源里还开着、带这一项的", () => {
    const o = { tag: "chat", value: "f1", name: "群" };
    expect(muteCovers("lark", o, item("a", { mutes: [o] }))).toBe(true);
    expect(muteCovers("lark", o, item("b", { mutes: [o], done_at: at(1) }))).toBe(false);
    expect(muteCovers("lark", o, item("c", { mutes: [{ ...o, value: "f2" }] }))).toBe(false);
    expect(muteCovers("github", o, item("d", { mutes: [o] }))).toBe(false);
  });
});

describe("the assistant's own rows (#6430)", () => {
  const row = (patch: Partial<InboxItem> = {}) => item("assistant:s1", { source: "assistant", sender: "Assistant", preview: "Three meetings today", summary: "Three meetings today", connector: { thread: "m/s" }, ...patch });
  it("says the text without a sender prefix, and not twice under the summary", () => {
    expect(fromLine(row())).toBe("Three meetings today");
    expect(repeatsSummary(row())).toBe(true);
    expect(repeatsSummary(row({ preview: "Three meetings today, the review moved to 15:00" }))).toBe(true); // starts with the summary
    expect(repeatsSummary(row({ preview: "Something else" }))).toBe(false);
    expect(repeatsSummary(row({ summary: undefined }))).toBe(false);
    expect(repeatsSummary({ ...row(), source: "github" })).toBe(false); // other sources draw as before
  });
  it("a long summary's preview is its first words with an ellipsis: still said once", () => {
    expect(repeatsSummary(row({ summary: "Three meetings today, the review moved to 15:00", preview: "Three meetings today, the…" }))).toBe(true);
  });
});

describe("an assistant row's Markdown (#9041)", () => {
  const md = "**Briefing · Mon**\nToday: one tutorial.\n\n**Classes**\n- **Tutorial: 10:30–12:20**\n- Short quiz";
  const row = (patch: Partial<InboxItem> = {}) => item("assistant:s3", { source: "assistant", preview: "Briefing · Mon Today: one tutorial. Classes…", summary: "Briefing · Mon Today: one tutorial. Classes Tutorial: 10:30–12:20 Short quiz", body: md, connector: { thread: "m/s" }, ...patch });
  it("draws a hub's body in the detail and its plain lines as they are", () => {
    expect(markdownBody(row())).toBe(md);
    expect(markdownInSummary(row())).toBe(false);
    expect(lineSummary(row())).toBe(row().summary);
    expect(fromLine(row())).toBe(row().preview);
    expect(repeatsSummary(row())).toBe(true);
  });
  it("an older hub's row: its summary is the Markdown, drawn as Markdown in the detail and without marks in a line", () => {
    const raw = "**Briefing · Mon** Today: one tutorial. **Classes** - **Tutorial: 10:30–12:20** - Short quiz, no make-…";
    const old = row({ body: undefined, summary: raw, preview: "**Briefing · Mon** Today: one tutorial. **Classes** - **Tut…" });
    expect(markdownInSummary(old)).toBe(true);
    expect(markdownBody(old)).toBe(raw);
    expect(lineSummary(old)).toBe("Briefing · Mon Today: one tutorial. Classes Tutorial: 10:30–12:20 Short quiz, no make-…");
    expect(withoutMarks(old.preview)).toBe("Briefing · Mon Today: one tutorial. Classes Tut…"); // the row's line under it (InboxList)
    expect(withoutMarks("Classes - **Tutorial** Due*…")).toBe("Classes Tutorial Due…"); // a mark the cut left alone goes too
  });
  it("leaves other rows' summaries alone", () => {
    const lark = item("lark:f1:1", { summary: "10:00 - 11:00 **review** moved" });
    expect(markdownBody(lark)).toBeUndefined();
    expect(lineSummary(lark)).toBe("10:00 - 11:00 **review** moved");
  });
});

describe("interactionAsk for web_publish confirmation cards (D16)", () => {
  it("returns short summary instead of verbose markdown fallback text", () => {
    expect(interactionAsk({
      id: "art_1",
      kind: "question",
      machine_id: "hub",
      session_id: "conv_1",
      tool_name: "web_publish",
      summary: "Review and publish: Release Notes",
      tool_input: { title: "Release Notes" },
      questions: [{
        header: "Publish page",
        question: "**Release Notes**\n\n- Files: 1 (228 B)\n- Network: Standard\n- Default expiry: 7 days",
      }],
    })).toBe("Review and publish: Release Notes");
  });
});
