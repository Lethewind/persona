import { describe, expect, it } from "vitest";
import { chatLines } from "./turns";
import { splitBackgroundActivity } from "./quiet-activity";
import type { FeedItem } from "./feed";
import type { Todo } from "./todos";
import type { Item } from "./types";

// i18n-ignore: fixed synthetic supervision protocol input.
const raw = '📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\nCheck the fictional task.';
const at = (seconds: number) => new Date(Date.parse("2026-11-01T10:00:00Z") + seconds * 1000).toISOString();
const item = (seq: number, role: Item["role"], kind: Item["kind"], extra: Partial<Item> = {}): Item => ({ id: `i${seq}#0`, seq, ts: at(seq), role, kind, ...extra });
const input = item(1, "user", "text", { text: raw });
const finish = item(2, "assistant", "tool_use", { tool_name: "mcp__persona__supervision_finish", tool_use_id: "finish", tool_input: { visibility: "silent" } });
const receipt = item(3, "user", "tool_result", { tool_use_id: "finish", text: '{"visibility":"silent","level":"triage"}' });
const answer = item(4, "assistant", "text", { text: "The fictional checks are complete." });
const next = item(8, "user", "text", { text: "A separate real request" });
const feed = (id: string, kind: FeedItem["kind"], seconds: number): FeedItem => ({ id, kind, conversation: "main", at: at(seconds) });
const doneTodo = (id: string): Todo => ({ id, title: id, created_at: at(0), updated_at: at(0), done_at: at(1) });
const settled = (...ids: string[]) => ({ todos: ids.map(doneTodo) });
const dispatchedTask = (id: string, seconds: number, todoId = id): FeedItem => ({ ...feed(id, "task", seconds), ref: todoId });
const ordered = (items: Item[]) => items.map((entry, index) => ({ ...entry, id: `i${index + 1}#0`, seq: index + 1, ts: at(index + 1) }));
const reviewRound = (verdict: string, receiptText: string, userCheck = false) => ordered([
  input,
  item(0, "assistant", "tool_use", { tool_name: "mcp__persona__task_review", tool_use_id: "review", tool_input: { verdict, ...(userCheck ? { user_check: true } : {}) } }),
  item(0, "user", "tool_result", { tool_use_id: "review", text: receiptText }),
  finish, receipt, answer, next,
]);

describe("Background activity projection", () => {
  const lines = chatLines([input, finish, receipt, answer, next], { main: true });
  const quiet = lines[0];

  it("marks main triage and uses the next input as its exclusive boundary", () => {
    expect(quiet).toMatchObject({ kind: "supervision", activity: true, start: at(1), until: at(8) });
    expect(chatLines([input, finish, receipt, answer])[0]).not.toMatchObject({ activity: true });
  });

  it("keeps live, silently completed, rejected and tool-only triage in the same drawer", () => {
    const taskCard = dispatchedTask("task", 2);
    const settlement = settled("task");
    const throughFinish = [input, finish, receipt, answer];
    for (const [items, live] of [
      [[input, finish], true],
      [throughFinish, true],
      [throughFinish, false],
      [[input, finish, { ...receipt, is_error: true, text: "Silent finish rejected." }, answer], false],
      [[input, item(2, "assistant", "tool_use", { tool_name: "Read" })], false],
    ] as const) {
      const split = splitBackgroundActivity(chatLines([...items], { main: true, live }), [taskCard], undefined, settlement);
      expect(split.timeline).toEqual([]);
      expect(split.timelineFeed).toEqual([]);
      expect(split.activity).toHaveLength(1);
      expect(split.activity[0].line).toMatchObject({ id: "seg:i1#0", live });
      expect(split.activity[0].feed).toEqual([taskCard]);
    }
  });

  it("keeps real queued input, its images and its reply visible after failed triage", () => {
    const queued = { ...next, queued: true, client_msg_id: "real-request" };
    const image = item(8, "user", "image", { id: "i8#1", image: { mime: "image/png", lazy: true } });
    const realReply = item(9, "assistant", "text", { text: "The requested result." });
    const ownerCard = feed("owner-card", "task", 8);
    const split = splitBackgroundActivity(chatLines([input, finish, { ...receipt, is_error: true }, answer, queued, image, realReply], { main: true }), [ownerCard]);
    expect(split.timeline).toMatchObject([{ kind: "segment", seg: { user: { text: queued.text, images: [image] }, answer: realReply } }]);
    expect(split.timelineFeed).toEqual([ownerCard]);
    expect(split.activity).toHaveLength(1);
  });

  it("uses a typed supervision source when an older history page lacks the injected heading", () => {
    const sourceInput = { ...input, source: { kind: "supervision" }, text: "Check the fictional task." };
    const split = splitBackgroundActivity(chatLines([sourceInput, answer], { main: true }), []);
    expect(split.timeline).toEqual([]);
    expect(split.activity).toHaveLength(1);
  });

  it("keeps a user-level wake and a pending user question visible", () => {
    const userWake = { ...input, text: raw.replace('level="triage"', 'level="user"') };
    const ask = item(2, "assistant", "tool_use", { tool_name: "mcp__persona__ask_user", tool_use_id: "ask" });
    for (const lines of [
      chatLines([userWake, answer], { main: true, live: true }),
      chatLines([{ ...userWake, source: { kind: "supervision" }, client_msg_id: "segment-once:relay-000000000000000000000001" }, answer], { main: true, live: true }),
      chatLines([input, ask], { main: true, live: true }),
      chatLines([input, ask], { main: true, needsYou: true }),
    ]) {
      const split = splitBackgroundActivity(lines, []);
      expect(split.timeline).toEqual(lines);
      expect(split.activity).toEqual([]);
    }
  });

  it("keeps every promoted action visible on either side of a silent finish", () => {
    const cases: { name: string; label?: string; input: Record<string, unknown>; receipt: string }[] = [
      { name: "ask_user", input: {}, receipt: "{}" },
      { name: "notify_user", input: {}, receipt: "{}" },
      { name: "task_review", label: "task_review user_check", input: { verdict: "accepted", user_check: true }, receipt: "{}" },
      { name: "task_review", label: "task_review needs_user", input: { verdict: "needs_user" }, receipt: "{}" },
      { name: "supervision_finish", input: { visibility: "user" }, receipt: '{"visibility":"user"}' },
    ];
    for (const test of cases) for (const promotionFirst of [true, false]) {
      const use = item(0, "assistant", "tool_use", { tool_name: `mcp__persona__${test.name}`, tool_use_id: "promotion", tool_input: test.input });
      const result = item(0, "user", "tool_result", { tool_use_id: "promotion", text: test.receipt });
      const items = ordered(promotionFirst ? [input, use, result, finish, receipt, answer, next] : [input, finish, receipt, use, result, answer, next]);
      const lines = chatLines(items, { main: true });
      expect(splitBackgroundActivity(lines, []).activity, `${test.label ?? test.name}, promotionFirst=${promotionFirst}`).toEqual([]);
    }
  });

  it("moves an internal accepted conclusion and its full tool trace into Background activity", () => {
    for (const source of ["independent review", "rework", "internal subtask"]) {
      const lines = chatLines(reviewRound("accepted", '{"background":true,"message":"accepted"}'), { main: true });
      const taskCard = dispatchedTask("task", 3);
      const split = splitBackgroundActivity(lines, [taskCard], undefined, settled("task"));
      expect(split.timeline, source).toEqual([lines[lines.length - 1]]);
      expect(split.timelineFeed, source).toEqual([]);
      expect(split.activity, source).toHaveLength(1);
      expect(split.activity[0].feed, source).toEqual([taskCard]);
      const retained: Item[] = [];
      for (const line of split.activity[0].line.lines) {
        if (line.kind !== "segment") continue;
        for (const step of line.seg.steps) {
          if (step.kind !== "tool") continue;
          retained.push(step.use);
          if (step.result) retained.push(step.result);
        }
        if (line.seg.answer) retained.push(line.seg.answer);
      }
      expect(retained.map((entry) => entry.id), source).toEqual(expect.arrayContaining(["i2#0", "i3#0", "i6#0"]));
      expect(retained.find((entry) => entry.id === "i2#0")?.tool_name, source).toBe("mcp__persona__task_review");
      expect(retained.find((entry) => entry.id === "i3#0")?.text, source).toContain('"background":true');
      expect(retained.find((entry) => entry.id === "i6#0")?.text, source).toBe(answer.text);
    }
  });

  it("keeps owner-verified acceptance and needs_user visible while autonomous accepted receipts fold under Plan A", () => {
    const visibleCases = [
      { name: "user_check accepted", verdict: "accepted", receipt: '{"background":true,"message":"accepted"}', userCheck: true },
      { name: "needs_user", verdict: "needs_user", receipt: '{"background":true,"message":"decision card sent"}', userCheck: false },
    ];
    for (const test of visibleCases) {
      const lines = chatLines(reviewRound(test.verdict, test.receipt, test.userCheck), { main: true });
      const taskCard = dispatchedTask("visible", 3, "todo-visible");
      const split = splitBackgroundActivity(lines, [taskCard], undefined, settled("todo-visible"));
      expect(split.timeline, test.name).toEqual(lines);
      expect(split.timelineFeed, test.name).toEqual([taskCard]);
      expect(split.activity, test.name).toEqual([]);
    }

    // Plan A (#36137) mirrors server taskReviewIsOwnerFacing: a complete autonomous accepted closeout folds even when
    // the receipt says background:false, is malformed, carries a non-boolean marker, or is an empty object; only an
    // explicit user_check or needs_user verdict keeps the round owner-visible.
    const foldedCases = [
      { name: "accepted background:false", verdict: "accepted", receipt: '{"background":false,"message":"accepted"}' },
      { name: "accepted malformed receipt", verdict: "accepted", receipt: "not JSON" },
      { name: "accepted non-boolean marker", verdict: "accepted", receipt: '{"background":"true"}' },
      { name: "accepted empty object", verdict: "accepted", receipt: "{}" },
    ];
    for (const test of foldedCases) {
      const lines = chatLines(reviewRound(test.verdict, test.receipt), { main: true });
      const taskCard = dispatchedTask("visible", 3, "todo-visible");
      const split = splitBackgroundActivity(lines, [taskCard], undefined, settled("todo-visible"));
      expect(split.timeline, test.name).toEqual([lines[lines.length - 1]]);
      expect(split.timelineFeed, test.name).toEqual([]);
      expect(split.activity, test.name).toHaveLength(1);
      expect(split.activity[0].feed, test.name).toEqual([taskCard]);
    }
  });

  it("splits the round and only its task/routed/answered feed cards before timeline disclosure", () => {
    const all = [
      feed("before", "task", 0), dispatchedTask("task", 2, "todo-task"), feed("routed", "routed", 3), feed("answered", "answered", 4),
      feed("plan", "plan", 2), feed("message", "message", 3), feed("notice", "notice", 4), feed("brief", "brief", 5),
      feed("review", "review", 5), feed("at-next-input", "task", 8), feed("later", "task", 9),
    ];
    const split = splitBackgroundActivity(lines, all, undefined, settled("todo-task"));
    expect(split.timeline).toEqual([lines[1]]);
    expect(split.activity).toHaveLength(1);
    expect(split.activity[0].line).toBe(quiet);
    expect(split.activity[0].feed.map((item) => item.id)).toEqual(["task", "routed", "answered"]);
    expect(split.timelineFeed.map((item) => item.id)).toEqual(["before", "plan", "message", "notice", "brief", "review", "at-next-input", "later"]);
  });

  it("keeps later feed in the final round's open-ended interval and never associates invalid times", () => {
    const open = chatLines([input, finish, receipt, answer], { main: true });
    const split = splitBackgroundActivity(open, [dispatchedTask("later", 30, "todo-later"), { ...feed("bad", "task", 2), at: "not-a-time" }],
      undefined, settled("todo-later"));
    expect(split.activity[0].feed.map((item) => item.id)).toEqual(["later"]);
    expect(split.timelineFeed.map((item) => item.id)).toEqual(["bad"]);
  });

  it("never moves owner answer relays (relay=answer) into background activity even inside an open-ended round", () => {
    const open = chatLines([input, finish, receipt, answer], { main: true });
    const ownerRelay: FeedItem = {
      id: "owner-answer",
      kind: "routed",
      conversation: "main",
      at: at(3),
      ref: "todo-1",
      body: { relay: "answer", answer: "Approve rollout", text: "The user chose:\nApprove rollout" },
    };
    const personaRouted: FeedItem = {
      id: "persona-routed",
      kind: "routed",
      conversation: "main",
      at: at(4),
      ref: "todo-1",
      body: { from: "assistant", text: "Automated rework note" },
    };
    const split = splitBackgroundActivity(open, [ownerRelay, personaRouted]);
    expect(split.activity[0].feed.map((entry) => entry.id)).toEqual(["persona-routed"]);
    expect(split.timelineFeed.map((entry) => entry.id)).toEqual(["owner-answer"]);
  });

  it("keeps every unproven task card on the main timeline inside a background round's time window", () => {
    const lines = chatLines([input, finish, receipt, answer, next], { main: true });
    const base = { title: "Fictional task", created_at: at(0), updated_at: at(0) };
    const todos = [
      { ...base, id: "t-running", agents: [{ machine_id: "m1", session_id: "s1", linked_at: at(1) }] },
      { ...base, id: "t-needs", view: { section: "needs_you", reason: "ask" } },
      { ...base, id: "t-failed", start_error: "launcher unavailable", done_at: at(4) },
      { ...base, id: "t-queued", view: { reason: "queued" } },
      { ...base, id: "t-working", view: { section: "working" } },
    ] as unknown as Todo[];
    const cards = [
      ...todos.map((todo) => dispatchedTask(`f-${todo.id}`, 3, todo.id)),
      dispatchedTask("f-missing", 3, "t-absent"),
      feed("f-no-ref", "task", 3),
    ];
    const split = splitBackgroundActivity(lines, cards, undefined, { todos });
    expect(split.activity).toHaveLength(1);
    expect(split.activity[0].feed).toEqual([]);
    expect(split.timelineFeed.map((item) => item.id)).toEqual(cards.map((item) => item.id));
  });

  it("moves only confirmed successful Inbox auto-forward receipts into the round", () => {
    const lines = chatLines([input, finish, receipt, answer, next], { main: true });
    const forward = (id: string, status?: string): FeedItem => ({
      ...feed(id, "routed", 3),
      body: {
        from: "assistant",
        text: `Inbox auto-forward (${status ?? ""}): https://example.com/pr/1 from CI (github:${id})`,
        ...(status ? { todo_forward_status: status } : {}),
      },
    });
    const confirmed = ["forwarded", "queued", "resumed"].map((status) => forward(`ok-${status}`, status));
    const unconfirmed = ["failed", "fallback", "uncertain", "delivered", "unknown"].map((status) => forward(`bad-${status}`, status));
    unconfirmed.push(forward("bad-missing-status"));
    const split = splitBackgroundActivity(lines, [...confirmed, ...unconfirmed]);
    expect(split.activity[0].feed.map((item) => item.id)).toEqual(confirmed.map((item) => item.id));
    expect(split.timelineFeed.map((item) => item.id)).toEqual(unconfirmed.map((item) => item.id));
  });

  it("retires Antigravity timestamp-wrapped silent supervision rounds with fallback OK replies into Background activity", () => {
    const headers =
      "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n" +
      "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n";
    const agyFinish = item(2, "assistant", "tool_use", { tool_name: "mcp_persona_supervision_finish", tool_use_id: "finish", tool_input: { visibility: "silent" } });
    const agyReceipt = item(3, "user", "tool_result", { tool_use_id: "finish", text: headers + '{"level":"triage","summary":"Handled silently.","visibility":"silent"}' });
    const fallback = item(4, "assistant", "text", { text: "OK" });
    const projected = chatLines([input, agyFinish, agyReceipt, fallback, next], { main: true });
    const split = splitBackgroundActivity(projected, []);
    expect(split.timeline).toEqual([projected[1]]);
    expect(split.activity).toHaveLength(1);
    expect(split.activity[0].line).toMatchObject({ kind: "supervision", activity: true });
  });
});
