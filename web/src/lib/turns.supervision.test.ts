import { describe, expect, it } from "vitest";
import { injectedOf, parseInjected } from "./injected";
import { lineOfItem } from "./chat-search";
import { displayLines } from "./feed";
import { chatLines, mergeItems, segments, stripToolResultTimestampHeaders, withSessionTurnError } from "./turns";
import { splitBackgroundActivity } from "./quiet-activity";
import type { Item } from "./types";

// i18n-ignore: the fixed supervision header and marker are protocol data.
const raw = '📋 督办：你派出去的任务有 2 个要你处理\n<persona-supervision level="triage" />\n这是 Persona 的督办消息\nCheck the fictional release task.';
const user = (seq: number, text = raw, extra: Partial<Item> = {}): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text, ...extra });
const answer = (seq: number, text = "The fictional task was checked."): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text });
const narration = (seq: number): Item => ({ ...answer(seq, "Checking the fictional task."), narration: true });
const call = (seq: number, name: string, tool_input: Record<string, unknown> = {}): Item => ({ id: `t${seq}#0`, seq, role: "assistant", kind: "tool_use", tool_use_id: `call${seq}`, tool_name: name, tool_input });
const result = (seq: number, use: Item, text = "ok", is_error = false): Item => ({ id: `r${seq}#0`, seq, role: "user", kind: "tool_result", tool_use_id: use.tool_use_id, text, is_error });
const fold = (promoted = false): Item => ({ id: "fold:t2#0", seq: 2, role: "assistant", kind: "fold", fold: { items: 4, tools: 2, thoughts: 0, through_seq: 5, supervision_user: promoted } });
const receipt = (visibility: "silent" | "user") => JSON.stringify({ visibility, summary: "Checked the fictional release.", level: visibility === "user" ? "user" : "triage" });

describe("supervision rounds", () => {
  it("shows a completed answer even when no visibility tool succeeds", () => {
    const notify = call(2, "mcp__persona__notify_user");
    const reply = answer(4, "The fictional release is ready for review.");
    for (const work of [[], [notify, result(3, notify, "unavailable", true)], [fold()]]) {
      const items = [user(1), ...work, reply];
      const [live] = chatLines(items, { live: true });
      expect(live.kind).toBe("supervision");
      const [shown] = chatLines(items);
      expect(shown.kind === "segment" && shown.seg.answer).toEqual(reply);
    }
  });

  it("keeps commentary, generated heartbeat acknowledgements and work without a final reply quiet", () => {
    const use = call(3, "Read");
    for (const work of [[narration(2)], [{ ...answer(2), codex_heartbeat_quiet: true }],
      [answer(2, "Checking the fictional release."), use, result(4, use)], [answer(2, " \n ")]]) {
      expect(chatLines([user(1), ...work])[0].kind).toBe("supervision");
    }
  });

  it("keeps a silent reply quiet after a partial replay around its retained receipt", () => {
    const use = call(4, "supervision_finish", { visibility: "user" });
    const f = fold();
    const inputs = [user(1), { ...f, fold: { ...f.fold!, through_seq: 3 } }, use, result(5, use, receipt("silent")), answer(6)];
    // A history request can replace a folded work range with only its first raw step.
    for (const items of [inputs, mergeItems(inputs, [call(2, "Read")])]) {
      expect(chatLines(items)[0].kind).toBe("supervision");
    }
    const failed = inputs.map((i) => i.id === "r5#0" ? { ...i, is_error: true } : i);
    expect(chatLines(failed)[0].kind).toBe("segment");
  });

  it("retains feed placement and day separators around the quiet round's original input", () => {
    const lines = chatLines([user(1, raw, { ts: "2026-11-01T10:00:00Z" }), narration(2), user(3, "Next real request", { ts: "2026-11-01T11:00:00Z" })]);
    const feed = { id: "fictional-feed", conversation: "fictional-chat", kind: "notice" as const, at: "2026-11-01T09:00:00Z", body: { text: "Fictional prior notice" } };
    const shown = displayLines(lines, [feed]);
    expect(shown.map((l) => l.kind)).toEqual(["day", "feed", "chat", "chat"]);
    expect(shown[2].kind === "chat" && shown[2].line.kind).toBe("supervision");
    const withoutFeed = displayLines(lines, []);
    expect(withoutFeed.map((l) => l.kind)).toEqual(["day", "chat", "chat"]);
  });
  it("recognizes the fixed markers, new levels and legacy triage without hiding real users", () => {
    expect(parseInjected(raw)).toMatchObject({ state: "supervise", level: "triage" });
    expect(parseInjected(raw.replace('level="triage"', 'level="user"'))).toMatchObject({ level: "user" });
    expect(parseInjected(raw.replace('<persona-supervision level="triage" />\n', ""))).toMatchObject({ level: "triage" });
    expect(parseInjected(raw.split("\n")[0])).toBeNull();
    expect(parseInjected('A real request\n<persona-supervision level="user" />')).toBeNull();
    expect(injectedOf(user(1, raw, { client_msg_id: "fictional-message" }))).toBeNull();
    expect(injectedOf(user(1, raw, { from: "fictional-agent" }))).toBeNull();
    expect(chatLines([user(1)])[0].kind).toBe("supervision");
    expect(chatLines([user(1, raw, { injected: { kind: "system", state: "supervise", line: "Check tasks" } })])[0].kind).toBe("supervision");
    expect(chatLines([user(1, raw, { injected: { kind: "system", state: "supervise", level: "user", line: "Check tasks" } })])[0].kind).toBe("segment");
    expect(chatLines([user(1, raw.replace('level="triage"', 'level="user"'))])[0].kind).toBe("segment");
  });

  it("folds a hub-marked logical supervision relay between ordinary messages", () => {
    const digest = user(2, raw, {
      client_msg_id: "segment-once:relay-000000000000000000000001",
      source: { kind: "supervision" },
      injected: { kind: "system", state: "supervise", level: "triage", line: "Supervision" },
    });
    const finish = call(3, "mcp__persona__supervision_finish", { visibility: "silent" });
    const lines = chatLines([
      user(1, "Earlier owner request"),
      digest,
      finish,
      result(4, finish, receipt("silent")),
      answer(5),
      user(6, raw, { client_msg_id: "example-owner-input" }),
    ]);
    expect(lines.map((line) => line.kind)).toEqual(["segment", "supervision", "segment"]);
    expect(lines[1].kind === "supervision" && lineOfItem(lines[1].lines, [], digest.id)).toBeDefined();
  });

  it("preserves every original input block and its images before display parsing", () => {
    const original = `<persona-context kind="context">Fictional snapshot</persona-context>\n${raw}`;
    const image: Item = { id: "u1#1", seq: 1, role: "user", kind: "image", image: { mime: "image/png", lazy: true } };
    const more = user(1, "Extra fictional details", { id: "u1#2" });
    const [seg] = segments([user(1, original), image, more, answer(2)]);
    expect(seg.user?.rawInput?.map((i) => i.id)).toEqual(["u1#0", "u1#1", "u1#2"]);
    expect(seg.user?.rawInput?.[0].text).toBe(original);
    expect(seg.user?.images).toEqual([image]);
    const lines = chatLines([user(1, original), image, more, answer(2)]);
    expect(lineOfItem(lines, [], more.id)).toBe(lines[0].id);
    expect(lineOfItem(lines, [], image.id)).toBe(lines[0].id);
  });

  it("separates queued supervision from prior work and later real messages, including their images", () => {
    const use = call(2, "Read");
    const later = user(6, "A new real request", { queued: true, client_msg_id: "fictional-next" });
    const image: Item = { id: "u6#1", seq: 6, role: "user", kind: "image", image: { mime: "image/png", lazy: true } };
    const lines = chatLines([user(1, "First real request"), use, user(3, raw, { queued: true }), narration(4), later, image, answer(7)]);
    expect(lines.map((l) => l.kind)).toEqual(["segment", "supervision", "segment"]);
    const last = lines[2];
    expect(last.kind === "segment" && last.seg.user?.text).toBe(later.text);
    expect(last.kind === "segment" && last.seg.user?.images).toEqual([image]);
    const quiet = lines[1];
    expect(quiet.kind === "supervision" && lineOfItem(quiet.lines, [], later.id)).toBeUndefined();
  });

  it("answers the owner when queued supervision lands in the owner's still-unanswered turn", () => {
    const owner = user(1, "Summarize the fictional report", { client_msg_id: "fictional-owner" });
    const read = call(2, "Read");
    const digest = user(4, raw, { queued: true, source: { kind: "supervision" } });
    const work = call(6, "Read");
    const reply = answer(8, "The fictional report has three sections.");
    const items = [owner, read, result(3, read), digest, narration(5), work, result(7, work), reply];
    const finish = call(6, "mcp__persona__supervision_finish", { visibility: "silent" });
    const silent = [owner, read, result(3, read), digest, finish, result(7, finish, receipt("silent")), reply];
    const relay = user(4, "Check the fictional release notes.", { queued: true, source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" } });
    const relayed = [owner, read, result(3, read), relay, reply];
    const cases: [Item[], Parameters<typeof chatLines>[1]][] = [[items, {}], [items, { background: true, main: true }], [silent, { background: true, main: true }],
      [relayed, { background: true, main: true }]];
    for (const [feed, opts] of cases) {
      const lines = chatLines(feed, opts);
      expect(lines.map((l) => l.kind)).toEqual(["segment", "segment"]);
      expect(lines[0].kind === "segment" && lines[0].seg.emptyResponse).toBeFalsy();
      expect(lines[1].kind === "segment" && lines[1].seg.answer).toEqual(reply);
    }
    // While it runs, and when it ends without a reply, the owner's message is not "No response returned"; the trace stays quiet.
    for (const [feed, live] of [[items.slice(0, 7), true], [items.slice(0, 5), false]] as const) {
      const lines = chatLines(feed, { background: true, main: true, live });
      expect(lines.map((l) => l.kind)).toEqual(["segment", "supervision"]);
      expect(lines[0].kind === "segment" && lines[0].seg.emptyResponse).toBeFalsy();
      expect(lines[1]).toMatchObject({ activity: true, live });
    }
    // After the owner already had an answer, the queued round keeps the usual rules.
    const answered = chatLines([owner, answer(2, "The summary is below."), digest, reply], { background: true, main: true });
    expect(answered[1]).toMatchObject({ kind: "supervision", activity: true });
  });

  it("keeps recap-split continuation segments in one round and promotes all of them together", () => {
    const recap: Item = { id: "recap#0", seq: 3, role: "system", kind: "recap", text: "Fictional continuation recap" };
    const use = call(4, "supervision_finish");
    const items = [user(1), answer(2, "Fictional interim reply"), recap, use, result(5, use, receipt("silent")), answer(6), user(7, "A new real request", { queued: true })];
    const lines = chatLines(items);
    expect(lines.map((l) => l.kind)).toEqual(["supervision", "segment"]);
    expect(lines[0].kind === "supervision" && lines[0].lines.map((l) => l.kind)).toEqual(["segment", "recaps", "segment"]);
    expect(chatLines(items.map((i) => i.seq === 5 ? result(5, use, receipt("user")) : i)).map((l) => l.kind)).toEqual(["segment", "recaps", "segment", "segment"]);
    const [live] = chatLines(items.slice(0, 3), { live: true });
    expect(live.kind).toBe("supervision");
    expect(live.kind === "supervision" && live.live).toBe(true);
    expect(live.kind === "supervision" && live.lines.at(-1)?.id).toBe("live");
  });

  it("keeps interruption and the last reply inside the complete quiet trace", () => {
    const stop: Item = { id: "n3#0", seq: 3, role: "system", kind: "notice", text: "已中断" }; // i18n-ignore: transcript interrupt marker
    const [line] = chatLines([user(1), answer(2), stop]);
    expect(line.kind).toBe("supervision");
    expect(line.kind === "supervision" && line.lines.map((l) => l.kind)).toEqual(["segment", "notice"]);
  });

  it.each(["notify_user", "ask_user", "mcp__persona__notify_user", "mcp__persona__ask_user"])("promotes successful %s but never an error", (name) => {
    const use = call(2, name);
    expect(chatLines([user(1), use, result(3, use)])[0].kind).toBe("segment");
    expect(chatLines([user(1), use, result(3, use, receipt("user"), true)])[0].kind).toBe("supervision");
  });

  it("shows pending ask_user work but not an unfinished notify_user or supervision_finish", () => {
    for (const name of ["ask_user", "mcp__persona__ask_user"]) {
      expect(chatLines([user(1), call(2, name)], { live: true })[0].kind).toBe("segment");
    }
    for (const name of ["notify_user", "supervision_finish"]) {
      const [line] = chatLines([user(1), call(2, name, { visibility: "user" })], { live: true });
      expect(line.kind).toBe("supervision");
      expect((line.kind === "supervision" || line.kind === "segment") && line.live).toBe(true);
    }
  });

  it.each(["persona_tool_call", "mcp_persona_0c671287_persona_call"])(
    "keeps supervision visibility for calls dispatched by %s",
    (wrapper) => {
      const wrapped = (name: string, args: Record<string, unknown> = {}) => call(2, wrapper, { name, arguments: args });
      const ask = wrapped("ask_user");
      expect(chatLines([user(1), ask], { live: true })[0].kind).toBe("segment");

      const escalate = wrapped("ask_escalate");
      expect(chatLines([user(1), escalate, result(3, escalate, '{"background":true}')])[0].kind).toBe("supervision");
      expect(chatLines([user(1), escalate, result(3, escalate, '{}')])[0].kind).toBe("segment");

      const review = wrapped("mcp__persona__task_review", { verdict: "accepted", user_check: true });
      expect(chatLines([user(1), review, result(3, review, '{"background":true}')])[0].kind).toBe("segment");

      const finish = wrapped("supervision_finish", { visibility: "silent" });
      expect(chatLines([user(1), finish, result(3, finish, receipt("silent")), answer(4)], { main: true })[0])
        .toMatchObject({ kind: "supervision", activity: true });
      expect(chatLines([user(1), finish, result(3, finish, receipt("user"))])[0].kind).toBe("segment");
      const [waiting] = chatLines([user(1, "Check the release."), finish]);
      expect(waiting.kind === "segment" && waiting.seg.emptyResponse).toBeUndefined();
    },
  );

  it.each([
    ["persona_call", { name: "ask_user", arguments: ["invalid"] }],
    ["persona_tool_call", { name: "ask_user", arguments: "invalid" }],
    ["persona_tool_call", { name: 42 }],
    ["persona_tool_call", { name: "mcp__example__ask_user" }],
    ["mcp__example__persona_call", { name: "ask_user" }],
  ] as const)("leaves an invalid or unrelated %s call in the supervision trace", (wrapper, input) => {
    expect(chatLines([user(1), call(2, wrapper, input)], { live: true })[0].kind).toBe("supervision");
  });

  it("uses the successful finish receipt, not its requested visibility or an error", () => {
    const use = call(2, "mcp__persona__supervision_finish", { visibility: "user", summary: "Requested user visibility" });
    for (const text of [receipt("silent"), "not JSON", "null", '{"level":"user"}', '[{"visibility":"user"}]']) {
      expect(chatLines([user(1), use, result(3, use, text)])[0].kind).toBe("supervision");
    }
    expect(chatLines([user(1), use, result(3, use, receipt("user"))])[0].kind).toBe("segment");
    expect(chatLines([user(1), use, result(3, use, receipt("user"), true)])[0].kind).toBe("supervision");
    const unrelated = call(2, "mcp__fictional__notify_user");
    expect(chatLines([user(1), unrelated, result(3, unrelated, receipt("user"))])[0].kind).toBe("supervision");
  });

  it("handles Antigravity RFC3339 Created At / Completed At wrapped supervision_finish receipts without stripping plain Created At text", () => {
    const headers =
      "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n" +
      "Created At: 2026-11-23T16:10:40+08:00\nCompleted At: 2026-11-23T16:10:44+08:00\n";
    expect(stripToolResultTimestampHeaders(headers + receipt("silent"))).toBe(receipt("silent"));
    expect(stripToolResultTimestampHeaders("Created At: 2026-11-23T09:10:40Z\r\nCompleted At: 2026-11-23T09:10:44Z\r\nOutput:\r\n" + receipt("silent"))).toBe(receipt("silent"));
    expect(stripToolResultTimestampHeaders("Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello")).toBe("Created At: 2026-11-23\nCompleted At: 2026-11-23\nHello");
    expect(stripToolResultTimestampHeaders("Created At: 2026-11-23T16:10:40+08:00\nTitle: Notes")).toBe("Created At: 2026-11-23T16:10:40+08:00\nTitle: Notes");

    const finish = call(2, "mcp_persona_supervision_finish", { visibility: "silent" });
    const silentLines = chatLines([user(1), finish, result(3, finish, headers + receipt("silent")), answer(4, "OK")], { main: true });
    expect(silentLines[0]).toMatchObject({ kind: "supervision", activity: true });

    const userLines = chatLines([user(1), finish, result(3, finish, headers + receipt("user")), answer(4, "Needs decision.")], { main: true });
    expect(userLines[0].kind).toBe("segment");

    const malformed = "Created At: yesterday\n" + receipt("user");
    expect(stripToolResultTimestampHeaders(malformed)).toBe(malformed);
    const malformedLines = chatLines([user(1), finish, result(3, finish, malformed), answer(4)], { main: true });
    expect(malformedLines[0]).toMatchObject({ kind: "supervision", activity: true });
  });

  it.each(["accepted", "needs_user", "rework", "cancelled"])("keeps successful task_review %s consistent with fold promotion", (verdict) => {
    const use = call(2, "mcp__persona__task_review", { verdict });
    // Plan A (#36137) mirrors server taskReviewIsOwnerFacing: only needs_user stays owner-visible; a complete
    // autonomous accepted closeout (no user_check) folds like rework/cancelled without an escalation receipt.
    expect(chatLines([user(1), use, result(3, use)])[0].kind).toBe(verdict === "needs_user" ? "segment" : "supervision");
    expect(chatLines([user(1), use, result(3, use, "error", true)])[0].kind).toBe("supervision");
  });

  it("keeps an accepted task_review with user_check visible while a bare autonomous acceptance folds", () => {
    const ownerUse = call(2, "mcp__persona__task_review", { verdict: "accepted", user_check: true });
    expect(chatLines([user(1), ownerUse, result(3, ownerUse, '{"background":true}')])[0].kind).toBe("segment");
    const autonomousUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    expect(chatLines([user(1), autonomousUse, result(3, autonomousUse, "{}")])[0].kind).toBe("supervision");
  });

  it("keeps an unpaired/truncated task_review on the main triage timeline instead of the legacy activity fold (#36137 rework)", () => {
    // `user(1)` is the unsourced supervision injection, so triage = opts.main && !round.source is true. roundSignal
    // returning "owner" only removes foldCategory; the old disposition undefined path still tagged the round
    // activity:true and splitBackgroundActivity stripped it. supervisionDisposition must return "user" first.
    const fullFold = { background: true, main: true, pushGrading: true } as const;
    const noResultUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    const cutResultUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    const cutResult = { ...result(3, cutResultUse, '{"ok":true'), stored: { complete: false } };
    const fullSizeUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    const fullSizeResult = { ...result(3, fullSizeUse, "{}"), full_size: 123456 };
    const cutErrorUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    const cutError = { ...result(3, cutErrorUse, "boom", true), stored: { complete: false } };
    const cutUse = { ...call(2, "mcp__persona__task_review", { verdict: "accepted" }), stored: { complete: false } };

    const cases: { name: string; items: Item[] }[] = [
      { name: "missing result", items: [user(1), noResultUse] },
      { name: "truncated result stored.complete=false", items: [user(1), cutResultUse, cutResult] },
      { name: "full_size result", items: [user(1), fullSizeUse, fullSizeResult] },
      { name: "truncated error result", items: [user(1), cutErrorUse, cutError] },
      { name: "truncated use", items: [user(1), cutUse, result(3, cutUse, "{}")] },
    ];
    for (const testCase of cases) {
      const lines = chatLines(testCase.items, fullFold);
      const split = splitBackgroundActivity(lines, []);
      expect(split.activity, testCase.name).toEqual([]);
      expect(split.timeline.length, testCase.name).toBeGreaterThan(0);
      expect(lines.some((l) => l.kind === "supervision" && (l.activity === true || l.foldCategory !== undefined)), testCase.name).toBe(false);
    }

    // Control: a complete non-error autonomous acceptance still folds under Plan A in the same triage round.
    const completeUse = call(2, "mcp__persona__task_review", { verdict: "accepted" });
    const completeSplit = splitBackgroundActivity(chatLines([user(1), completeUse, result(3, completeUse, "{}")], fullFold), []);
    expect(completeSplit.activity).toHaveLength(1);
  });

  it("keeps a zz_persona_clipped task_review input visible in main triage even with a complete receipt (#36137 rework)", () => {
    // clip_bound.go marks oversized arguments with zz_persona_clipped while leaving stored.complete and full_size
    // empty, so the incomplete-tool guard does not fire. roundSignal already treats the input as owner-facing;
    // supervisionDisposition must align at its `if (!input)` check.
    const fullFold = { background: true, main: true, pushGrading: true } as const;
    const clippedUse = call(2, "mcp__persona__task_review", {
      verdict: "accepted",
      zz_persona_clipped: { note: "Omitted large review payload" },
    });
    const lines = chatLines([user(1), clippedUse, result(3, clippedUse, "{}")], fullFold);
    const split = splitBackgroundActivity(lines, []);
    expect(split.activity).toEqual([]);
    expect(split.timeline.length).toBeGreaterThan(0);
    expect(lines.some((l) => l.kind === "supervision" && (l.activity === true || l.foldCategory !== undefined))).toBe(false);
  });

  it("associates a late result with its call rather than the next real user's turn", () => {
    const use = call(2, "notify_user");
    const lines = chatLines([user(1), use, user(3, "Next real request", { queued: true }), result(4, use), answer(5)]);
    expect(lines.map((l) => l.kind)).toEqual(["segment", "segment"]);
    expect(lines[0].kind === "segment" && lines[0].seg.steps[0].kind === "tool" && lines[0].seg.steps[0].result?.id).toBe("r4#0");
  });

  it("rebuilds visibility after reverse-order paged merges and keeps stable line ids", () => {
    const use = call(2, "supervision_finish");
    let page = mergeItems([], [result(3, use, receipt("user")), answer(4), user(5, "Next real request", { queued: true })]);
    expect(chatLines(page).map((l) => l.kind)).toEqual(["segment", "segment"]); // no anchor means no invented triage
    page = mergeItems(page, [user(1), use, result(3, use, receipt("user"))]);
    expect(chatLines(page).map((l) => l.kind)).toEqual(["segment", "segment"]);
    expect(chatLines(page)[0].id).toBe("seg:u1#0");
  });

  it("retains authoritative folded promotion through partial overlap, replacement and later silent finishes", () => {
    let page = mergeItems([], [user(1), fold(true), answer(6)]);
    expect(chatLines(page)[0].kind).toBe("segment");
    const read = call(2, "Read");
    page = mergeItems(page, [read]);
    expect(page.some((i) => i.kind === "fold")).toBe(false);
    expect(chatLines(page)[0].kind).toBe("segment");
    const silent = call(4, "supervision_finish", { visibility: "silent" });
    page = mergeItems(page, [read, result(3, read), silent, result(5, silent, receipt("silent"))]);
    expect(chatLines(page)[0].kind).toBe("segment");
    expect(chatLines(mergeItems([], [user(1), fold()]))[0].kind).toBe("supervision");
    expect(chatLines(page).map((l) => l.id)).toEqual(["seg:u1#0"]);
  });

  it("folds trailing generation errors after silent supervision_finish instead of rendering an API error card", () => {
    const fullFold = { background: true, main: true, pushGrading: true } as const;
    const silent = call(2, "mcp__persona__supervision_finish", { visibility: "silent", summary: "All clear." });
    const genErr: Item = {
      id: "e4#0", seq: 4, role: "assistant", kind: "text", ts: "2026-12-21T11:20:09Z",
      text: "API Error: response encountered a generation error", is_error: true,
    };
    const items = [user(1), silent, result(3, silent, receipt("silent")), genErr];
    const lines = chatLines(items, fullFold);
    expect(lines.some((l) => l.kind === "apiError")).toBe(false);
    expect(lines.length).toBe(1);
    expect(lines[0].kind).toBe("supervision");

    const withErr = withSessionTurnError(lines, {
      turn_error: "response encountered a generation error",
      turn_error_kind: "transient",
    });
    expect(withErr.some((l) => l.kind === "apiError")).toBe(false);
  });

  it("preserves generation errors when supervision_finish was promoted to visibility=user", () => {
    const fullFold = { background: true, main: true, pushGrading: true } as const;
    const promoted = call(2, "mcp__persona__supervision_finish", { visibility: "silent", summary: "Visible." });
    const genErr: Item = {
      id: "e4#0", seq: 4, role: "assistant", kind: "text", ts: "2026-12-21T11:20:09Z",
      text: "API Error: response encountered a generation error", is_error: true,
    };
    const items = [user(1), promoted, result(3, promoted, receipt("user")), genErr];
    const lines = chatLines(items, fullFold);
    expect(lines.some((l) => l.kind === "apiError")).toBe(true);
  });
});
