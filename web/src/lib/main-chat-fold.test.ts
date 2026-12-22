import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { chatLines, mergeItems, projectChatLines, withoutFolded } from "./turns";
import { splitBackgroundActivity } from "./quiet-activity";
import { backgroundFoldCategory, foldsMainChatBackground } from "./main-chat-fold";
import { hasOwnerRequestContext } from "./message-source";
import type { FeedItem } from "./feed";
import type { Todo } from "./todos";
import type { Item, MessageSource } from "./types";

// The hub's own ask-later texts, read at test time as views/chat/supervision-prompt.test.ts reads its goldens: an
// import would make the image's web stage need the server's test data (scripts/test/test_docker_context.py).
const hubGolden = (name: string) =>
  readFileSync(new URL(`../../../server/internal/assistant/testdata/prompts/${name}.golden`, import.meta.url), "utf8");
const cardAnswer = hubGolden("ask_later.answered");
const partialCardAnswer = hubGolden("ask_later.answered_in_part");
const closedCard = hubGolden("ask_later.closed");
const expiredCard = hubGolden("ask_later.expired");
const expiredAfterUserSpoke = hubGolden("ask_later.expired_after_user_wrote");

// Full-caliber background folding in the main conversation (lib/main-chat-fold.ts, #7711). Every fixture is fictional:
// synthetic provenance, synthetic words, no real machine or person's name.

const at = (seconds: number) => new Date(Date.parse("2026-11-01T10:00:00Z") + seconds * 1000).toISOString();
const doneTodo = (id: string): Todo => ({ id, title: id, created_at: at(0), updated_at: at(0), done_at: at(1) });
let id = 0;
const item = (seq: number, role: Item["role"], kind: Item["kind"], extra: Partial<Item> = {}): Item => ({
  id: `x${++id}#0`, seq, ts: at(seq), role, kind, ...extra,
});
const answer = (seq: number, text = "The fictional checks are complete.") => item(seq, "assistant", "text", { text });
const call = (seq: number, name: string, tool_input: Record<string, unknown> = {}) =>
  item(seq, "assistant", "tool_use", { tool_name: `mcp__persona__${name}`, tool_use_id: `call${seq}`, tool_input });
const result = (seq: number, use: Item, text = "{}", is_error = false) =>
  item(seq, "user", "tool_result", { tool_use_id: use.tool_use_id, text, is_error });
/** A relay's canonical envelope, exactly as server/internal/prompts/assistant/relay.md renders it. */
const relayEnvelope = (extraBlocks = "") =>
  `<persona-context kind="context" title="来自对话「Release desk」" url="">\n` +
  "这条消息不是用户本人发的，是 Persona 的另一段对话（side-1）用 conversation_send 发来的，第 1 跳（最多 3 跳）。\n" +
  "按里面说的做。要把结果告诉那段对话就用 conversation_send 发回 side-1；只是确认收到就不要回，免得两段对话来回发。\n" +
  "</persona-context>\n" + extraBlocks;

const relayed = (seq: number, text = "Check the fictional release notes.", ownerQuote = false): Item => {
  const quote = ownerQuote
    ? `<persona-context kind="owner-request" message_id="m-1">\nBelow are the owner's own words (November 1, 10:00).\nThis is their fictional request.\n</persona-context>\n`
    : "";
  return item(seq, "user", "text", {
    text: relayEnvelope(quote) + text,
    source: { kind: "conversation", conversation_id: "side-1", title: "Release desk" },
  });
};

const scheduled = (seq: number, kind: "patrol" | "followup" | "scheduled_task", push?: string): Item =>
  item(seq, "user", "text", {
    text: "Fictional scheduled prompt: read every inbox and summarize it.",
    ...(kind === "scheduled_task"
      ? { source: { kind, title: "codex heartbeat" } }
      : {
          injected: { kind: "followup", state: kind === "patrol" ? "daily" : "once", title: "Morning brief", line: "Scheduled task “Morning brief” started", detail: "Read every inbox and summarize it." },
          source: { kind, title: "Morning brief", ...(push ? { push } : {}) },
        }),
  });

const extensionEvent = (seq: number, state: "info" | "warning" | "critical"): Item =>
  item(seq, "user", "text", {
    text: "This is an event reported by an extension, not a message from the user.\nAn extension reported something.",
    injected: { kind: "extension_event", state, title: "fictional-ext", line: "fictional-ext reported something" },
  });

const taskNotice = (seq: number, state: "done" | "needs" | "failed" | "interrupted"): Item =>
  item(seq, "user", "text", {
    text: `🔔 任务「Fictional task」做完了\n这是 Persona 的任务通知\nA fictional task finished.`, // i18n-ignore: the hub's injected notice
    injected: { kind: "task_notice", state, title: "Fictional task", line: "Fictional task finished" },
  });

const supervision = (seq: number, level: "triage" | "user" = "triage"): Item =>
  item(seq, "user", "text", {
    text: `📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level="${level}" />\n这是 Persona 的督办消息\nCheck the fictional task.`, // i18n-ignore: fixed protocol input
    source: { kind: "supervision" },
  });

const mine = (seq: number, text = "A real request") => item(seq, "user", "text", { text, client_msg_id: `c${seq}` });
const next = (seq: number) => mine(seq, "A separate real request");
const quietReceipt = (seq: number) => {
  const use = call(seq, "schedule_run_quiet", { summary: "nothing new" });
  return [use, result(seq + 1, use, '{"quiet":true,"summary":"nothing new"}')] as const;
};

const on = { background: true, main: true, pushGrading: true } as const;
const off = { background: true, main: true, pushGrading: false } as const;
/** The default full fold for the main chat (push grading on); routine relays are folded by default. */
const routine = { ...on } as const;
const kinds = (lines: ReturnType<typeof chatLines>) => lines.map((l) => l.kind);
const category = (lines: ReturnType<typeof chatLines>) => {
  const first = lines[0];
  return first.kind === "supervision" ? first.foldCategory : undefined;
};

const roundOf = (items: Item[], source?: MessageSource) => {
  const results = new Map(items.filter((i) => i.kind === "tool_result" && i.tool_use_id).map((i) => [i.tool_use_id!, i]));
  return backgroundFoldCategory({ items, source, results });
};

const cardNotice = { kind: "notice", title: "Persona" };
const cardInput = (text: string, extra: Partial<Item> = {}) => item(1, "user", "text", { text, source: cardNotice, ...extra });

describe("owner card answer rounds", () => {
  const retryPreludes = [
    "The previous turn left this card unhandled. Take action in this turn. Check whether the user's choice was already carried out before proceeding, and tell the user the result.",
    "上一个回合没有处理这张卡片。请在本回合处理。先核对用户选定的操作是否已执行，再继续处理并告诉用户结果。", // i18n-ignore: transcript marker
    "前のターンでこのカードが処理されませんでした。このターンで対応してください。ユーザーが選んだ操作が実行済みか確認してから対応し、結果をユーザーに伝えてください。", // i18n-ignore: transcript marker
  ];

  it("recovers the server's historical card receipt with and without stored source context", () => {
    const metadata = `<persona-context kind="message-source">\n${JSON.stringify(cardNotice)}\n</persona-context>\n\n`;
    for (const text of [cardAnswer, partialCardAnswer, metadata + cardAnswer, ...retryPreludes.map((line) => `${line}\n\n${cardAnswer}`)]) {
      expect(roundOf([cardInput(text), answer(2)], cardNotice)).toBeUndefined();
    }
    expect(roundOf([cardInput(cardAnswer, { client_msg_id: `segment-once:relay-${"a".repeat(24)}-retry` }), answer(2)], cardNotice)).toBeUndefined();
  });

  it("requires the real receipt and rejects user text and system-only endings", () => {
    for (const text of [closedCard, expiredCard, expiredAfterUserSpoke, `> ${cardAnswer}`, `Quoted words\n\n${cardAnswer}`,
      `${cardAnswer}\nThis was pasted afterwards.`, cardAnswer.replace(" → ", ": "),
      `<persona-context kind="message-source">{"author":"user"}</persona-context>\n${cardAnswer}`]) {
      expect(roundOf([cardInput(text), answer(2)], cardNotice)).toBe("notice");
    }
    expect(roundOf([cardInput(cardAnswer, { client_msg_id: "user-message" })], cardNotice)).toBe("notice");
    const relayId = `relay-${"a".repeat(24)}`;
    const receipt = `<persona-context kind="message-source">{"kind":"notice","relay_id":"${relayId}"}</persona-context>\n${cardAnswer}`;
    expect(roundOf([cardInput(receipt, { client_msg_id: `segment-once:${relayId}` })], cardNotice)).toBeUndefined();
    expect(roundOf([cardInput(receipt, { client_msg_id: `segment-once:${relayId}-retry` })], cardNotice)).toBe("notice");
    expect(roundOf([cardInput(cardAnswer, { from: "side-chat" })], cardNotice)).toBe("notice");
    expect(roundOf([cardInput(cardAnswer)], { kind: "notice", title: "Other task" })).toBe("notice");
    expect(kinds(chatLines([mine(1, cardAnswer), answer(2)], on))).toEqual(["segment"]);
  });

  it.each([on, off])("shows the card and ongoing reply inline with push grading $pushGrading", (opts) => {
    for (const input of [cardInput(cardAnswer), cardInput("Owner replied", { source: { ...cardNotice, owner_subscribed: true } })]) {
      const working = chatLines([input, answer(2, "I have started.")], { ...opts, live: true });
      expect(working).toMatchObject([{ kind: "segment", live: true, seg: { answer: { text: "I have started." } } }]);
      const finish = call(2, "supervision_finish", { visibility: "silent" });
      const lines = chatLines([input, finish, result(3, finish, '{"visibility":"silent"}'), answer(4), supervision(5), answer(6)], opts);
      expect(lines[0]).toMatchObject({ kind: "segment", seg: { user: { source: cardNotice }, answer: { text: "The fictional checks are complete." } } });
      if (opts.pushGrading) expect(lines[1]).toMatchObject({ kind: "supervision", foldCategory: "supervision" });
    }
  });
});

describe("foldsMainChatBackground", () => {
  it("needs the main conversation and both switches on", () => {
    expect(foldsMainChatBackground({ isMain: true, foldBackground: true, pushGrading: true })).toBe(true);
    for (const s of [
      { isMain: false, foldBackground: true, pushGrading: true },
      { isMain: true, foldBackground: false, pushGrading: true },
      { isMain: true, foldBackground: true, pushGrading: false },
      { isMain: true, foldBackground: true },
      {},
    ]) expect(foldsMainChatBackground(s)).toBe(false);
  });
});

describe("hasOwnerRequestContext", () => {
  it("reads the canonical block only right after the relay envelope", () => {
    const quote = `<persona-context kind="owner-request" message_id="m-1">\nwords\n</persona-context>\n`;
    expect(hasOwnerRequestContext(relayEnvelope(quote) + "do it")).toBe(true);
    // A quote first, or one detached from the envelope by other text, is not the hub's own render.
    expect(hasOwnerRequestContext(quote + relayEnvelope("") + "do it")).toBe(false);
    // An ordinary paste of the block in plain words never qualifies.
    expect(hasOwnerRequestContext(`<persona-context kind="owner-request" message_id="m-1">\nmade up\n</persona-context>\ndo it`)).toBe(false);
    expect(hasOwnerRequestContext("just some words")).toBe(false);
    expect(hasOwnerRequestContext("")).toBe(false);
    // The attribute order is the template's own ("kind" then "message_id").
    expect(hasOwnerRequestContext(relayEnvelope(`<persona-context message_id="m-1" kind="owner-request">\nwords\n</persona-context>\n`))).toBe(false);
  });
});

describe("backgroundFoldCategory", () => {
  it.each([undefined, "", "   "])("keeps a follow-up without a real title visible in leader Focused view: %j", (title) => {
    const input = item(1, "user", "text", {
      text: "Continue the existing request.",
      injected: { kind: "followup", state: "once", ...(title === undefined ? {} : { title }), line: "Follow-up" },
      source: { kind: "followup", ...(title === undefined ? {} : { title }) },
    });
    expect(backgroundFoldCategory({ items: [input, answer(2)], source: input.source }, { leaderFocused: true })).toBeUndefined();
    expect(kinds(chatLines([input, answer(2)], { background: true, main: false }))).toEqual(["segment"]);
  });

  it.each(["limit_continue", "limit_fallback", "wake"])("keeps an own-work %s follow-up visible in leader Focused view", (state) => {
    const input = item(1, "user", "text", {
      text: "Continue the existing request.",
      injected: { kind: "followup", state, title: "Existing request", line: "Continue existing work" },
      source: { kind: "followup", title: "Existing request" },
    });
    expect(backgroundFoldCategory({ items: [input, answer(2)], source: input.source }, { leaderFocused: true })).toBeUndefined();
    expect(kinds(chatLines([input, answer(2)], { background: true, main: false }))).toEqual(["segment"]);
  });

  it("still folds a titled scheduled follow-up that does not continue own work", () => {
    const input = scheduled(1, "followup");
    expect(backgroundFoldCategory({ items: [input, answer(2)], source: input.source }, { leaderFocused: true })).toBe("patrol");
  });

  it.each(["patrol", "followup"] as const)("keeps an owner-subscribed %s round visible", (kind) => {
    expect(roundOf([scheduled(1, kind, "asked"), answer(2)], { kind, push: "asked" })).toBe("patrol");
    expect(roundOf([scheduled(1, kind, "asked"), answer(2)], { kind, push: "asked", owner_subscribed: true })).toBeUndefined();
    // Explicit subscription also outranks a quiet-run receipt.
    const [use, receipt] = quietReceipt(2);
    expect(roundOf([scheduled(1, kind), use, receipt, answer(4)], { kind, owner_subscribed: true })).toBeUndefined();
  });

  it("keeps an owner-quoted relay visible without relying on the legacy text marker", () => {
    expect(roundOf([relayed(1), answer(2)], { kind: "conversation" })).toBe("conversation");
    expect(roundOf([relayed(1), answer(2)], { kind: "conversation", owner_quoted: true })).toBeUndefined();
  });

  it("preserves legacy heuristics when both owner booleans are false or absent", () => {
    for (const flags of [{}, { owner_subscribed: false, owner_quoted: false }]) {
      expect(roundOf([relayed(1), answer(2)], { kind: "conversation", ...flags })).toBe("conversation");
      // Historical records still use the canonical text fallback when the field is missing or false.
      expect(roundOf([relayed(1, "Check the release.", true), answer(2)], { kind: "conversation", ...flags })).toBeUndefined();
      expect(roundOf([scheduled(1, "patrol", "asked"), answer(2)], { kind: "patrol", push: "asked", ...flags })).toBe("patrol");
      // Plan A (#36137): routine patrols without owner_subscribed fold by default, matching server fold_background.go.
      expect(roundOf([scheduled(1, "patrol"), answer(2)], { kind: "patrol", ...flags })).toBe("patrol");
      expect(roundOf([scheduled(1, "scheduled_task"), answer(2)], { kind: "scheduled_task", ...flags })).toBe("scheduled_task");
      const [use, receipt] = quietReceipt(2);
      expect(roundOf([scheduled(1, "patrol"), use, receipt, answer(4)], { kind: "patrol", ...flags })).toBe("patrol");
    }
  });

  it("folds an unpromoted supervision round, running or done", () => {
    expect(roundOf([supervision(1), answer(2)], { kind: "supervision" })).toBe("supervision");
    const lines = chatLines([supervision(1), answer(2)], on);
    expect(category(lines)).toBe("supervision");
  });

  it("folds a relay's progress news but keeps one carrying the owner's quoted request", () => {
    expect(roundOf([relayed(1), answer(2)], { kind: "conversation" })).toBe("conversation");
    expect(roundOf([relayed(1, "Check the release.", true), answer(2)], { kind: "conversation" })).toBeUndefined();
  });

  it("folds patrol and titled follow-up rounds by default unless owner-subscribed or untitled/continuing own work (#36137)", () => {
    expect(roundOf([scheduled(1, "patrol", "asked"), answer(2)], { kind: "patrol", title: "Morning brief", push: "asked" })).toBe("patrol");
    expect(roundOf([scheduled(1, "followup", "asked"), answer(2)], { kind: "followup", title: "Morning brief", push: "asked" })).toBe("patrol");
    expect(roundOf([scheduled(1, "patrol"), answer(2)], { kind: "patrol", title: "Morning brief" })).toBe("patrol");
    expect(roundOf([scheduled(1, "followup"), answer(2)], { kind: "followup", title: "Morning brief" })).toBe("patrol");
    // An untitled follow-up without an injected marker may be the owner's own reminder: fail closed.
    const untitled = item(1, "user", "text", { text: "Remind me", source: { kind: "followup" } });
    expect(roundOf([untitled, answer(2)], untitled.source)).toBeUndefined();
    const [use, receipt] = quietReceipt(2);
    expect(roundOf([scheduled(1, "patrol"), use, receipt, answer(4)], { kind: "patrol", title: "Morning brief" })).toBe("patrol");
  });

  it("uses the inner tool and arguments for full background folding", () => {
    const patrol = scheduled(1, "patrol");
    const quiet = call(2, "persona_tool_call", { name: "schedule_run_quiet", arguments: { summary: "Nothing new." } });
    expect(category(chatLines([patrol, quiet, result(3, quiet, '{"quiet":true}'), answer(4)], on))).toBe("patrol");

    const relay = relayed(1);
    const notify = call(2, "persona_call", { name: "notify_user", arguments: { push_level: "P1" } });
    expect(category(chatLines([relay, notify, result(3, notify)], on))).toBe("conversation");
    const quoted = { ...notify, tool_input: { name: "notify_user", arguments: { push_level: "P1", owner_quote: "Check this." } } };
    expect(kinds(chatLines([relay, quoted, result(3, quoted)], on))).toEqual(["segment"]);
  });

  it("aligns task_review boundaries with server Plan A (#36137): autonomous accepted folds, owner-facing & incomplete fail visible", () => {
    // Ordinary autonomous accepted closeout (without background:true receipt) folds into background activity.
    const accepted = call(2, "task_review", { verdict: "accepted", note: "All checks passed." });
    expect(roundOf([relayed(1), accepted, result(3, accepted, "{}"), answer(4)], { kind: "conversation" })).toBe("conversation");
    expect(kinds(chatLines([relayed(1), accepted, result(3, accepted, "{}"), answer(4)], on))).toEqual(["supervision"]);

    // user_check:true, needs_user, escalated parked/rework, and truncated/incomplete inputs stay fail-visible.
    const checked = call(2, "task_review", { verdict: "accepted", user_check: true });
    expect(roundOf([relayed(1), checked, result(3, checked, "{}"), answer(4)], { kind: "conversation" })).toBeUndefined();
    expect(kinds(chatLines([relayed(1), checked, result(3, checked, "{}"), answer(4)], on))).toEqual(["segment"]);

    const needsUser = call(2, "task_review", { verdict: "needs_user" });
    expect(roundOf([relayed(1), needsUser, result(3, needsUser, '{"background":true}'), answer(4)], { kind: "conversation" })).toBeUndefined();

    const escalatedRework = call(2, "task_review", { verdict: "rework" });
    expect(roundOf([relayed(1), escalatedRework, result(3, escalatedRework, "waits for the user"), answer(4)], { kind: "conversation" })).toBeUndefined();
    const internalRework = call(2, "task_review", { verdict: "rework" });
    expect(roundOf([relayed(1), internalRework, result(3, internalRework, '{"background":true}'), answer(4)], { kind: "conversation" })).toBe("conversation");

    const incomplete = { ...call(2, "task_review", {}), stored: { complete: false } };
    expect(roundOf([relayed(1), incomplete, result(3, incomplete, "{}", true), answer(4)], { kind: "conversation" })).toBeUndefined();
  });

  it("fails visible when an accepted/parked/rework task_review lacks a complete paired result (#36137)", () => {
    const source = { kind: "conversation" as const };
    // An accepted call with no paired tool_result (partial load window / receipt not persisted) is an unpaired call.
    const acceptedNoResult = call(2, "task_review", { verdict: "accepted", note: "done" });
    expect(roundOf([relayed(1), acceptedNoResult, answer(4)], source)).toBeUndefined();
    const noResultSplit = splitBackgroundActivity(chatLines([relayed(1), acceptedNoResult, answer(4)], on), []);
    expect(noResultSplit.activity).toHaveLength(0);
    expect(noResultSplit.timeline.length).toBeGreaterThan(0);

    // A paired but truncated receipt (stored.complete=false or full_size) is incomplete and must stay visible.
    const acceptedCut = call(2, "task_review", { verdict: "accepted" });
    const cutResult = { ...result(3, acceptedCut, '{"ok":true'), stored: { complete: false } };
    expect(roundOf([relayed(1), acceptedCut, cutResult, answer(4)], source)).toBeUndefined();
    const acceptedFull = call(2, "task_review", { verdict: "accepted" });
    const fullResult = { ...result(3, acceptedFull, "{}"), full_size: 123456 };
    expect(roundOf([relayed(1), acceptedFull, fullResult, answer(4)], source)).toBeUndefined();

    // A truncated error receipt also fails closed (the generic error skip must not hide it).
    const acceptedCutError = call(2, "task_review", { verdict: "accepted" });
    const cutError = { ...result(3, acceptedCutError, "boom", true), stored: { complete: false } };
    expect(roundOf([relayed(1), acceptedCutError, cutError, answer(4)], source)).toBeUndefined();

    // Complete, non-error receipts fold under Plan A: an empty object and plain-text receipts are valid.
    for (const receipt of ["{}", "Accepted autonomously.", '{"ok":true,"verdict":"accepted"}']) {
      const accepted = call(2, "task_review", { verdict: "accepted", note: "All checks passed." });
      expect(roundOf([relayed(1), accepted, result(3, accepted, receipt), answer(4)], source)).toBe("conversation");
    }

    // parked/rework without a result hit the same unpaired boundary; a complete non-escalating receipt still folds.
    const parkedNoResult = call(2, "task_review", { verdict: "parked" });
    expect(roundOf([relayed(1), parkedNoResult, answer(4)], source)).toBeUndefined();
    const reworkNoResult = call(2, "task_review", { verdict: "rework" });
    expect(roundOf([relayed(1), reworkNoResult, answer(4)], source)).toBeUndefined();
    const parkedSettled = call(2, "task_review", { verdict: "parked" });
    expect(roundOf([relayed(1), parkedSettled, result(3, parkedSettled, '{"background":true}'), answer(4)], source)).toBe("conversation");

    // Strict detach also fails closed on a missing result for an accepted verdict.
    const strictAccepted = call(2, "task_review", { verdict: "accepted" });
    expect(backgroundFoldCategory({ items: [relayed(1), strictAccepted, answer(4)], source }, { strictDetach: true })).toBeUndefined();
  });

  it("keeps an unsourced main-triage task_review visible through the legacy activity path when unpaired/truncated (#36137 rework)", () => {
    // No `source` on the supervision injection => triage=true in turns.ts. roundSignal alone removes foldCategory but
    // the legacy else branch could still tag the round activity:true and strip it via splitBackgroundActivity.
    const triage = item(1, "user", "text", {
      text: "📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level=\"triage\" />\n这是 Persona 的督办消息\nCheck the fictional task.", // i18n-ignore: fixed protocol input
    });
    const noResult = call(2, "task_review", { verdict: "accepted" });
    const cutResultUse = call(2, "task_review", { verdict: "accepted" });
    const cutResult = { ...result(3, cutResultUse, '{"ok":true'), stored: { complete: false } };
    const fullSizeUse = call(2, "task_review", { verdict: "accepted" });
    const fullSizeResult = { ...result(3, fullSizeUse, "{}"), full_size: 999 };
    const cutErrorUse = call(2, "task_review", { verdict: "accepted" });
    const cutError = { ...result(3, cutErrorUse, "boom", true), stored: { complete: false } };
    const cutUse = { ...call(2, "task_review", { verdict: "accepted" }), stored: { complete: false } };

    const cases: [string, Item[]][] = [
      ["missing result", [triage, noResult]],
      ["truncated result", [triage, cutResultUse, cutResult]],
      ["full_size result", [triage, fullSizeUse, fullSizeResult]],
      ["truncated error result", [triage, cutErrorUse, cutError]],
      ["truncated use", [triage, cutUse, result(3, cutUse, "{}")]],
    ];
    for (const [name, items] of cases) {
      const split = splitBackgroundActivity(chatLines(items, on), []);
      expect(split.activity, name).toEqual([]);
      expect(split.timeline.length, name).toBeGreaterThan(0);
    }

    // A complete autonomous acceptance is still folded in the same unsourced triage round.
    const complete = call(2, "task_review", { verdict: "accepted" });
    const folded = splitBackgroundActivity(chatLines([triage, complete, result(3, complete, "{}")], on), []);
    expect(folded.activity).toHaveLength(1);
  });

  it("keeps a zz_persona_clipped task_review on the main triage timeline when its receipt is complete (#36137 rework)", () => {
    // clip_bound.go keeps stored.complete/full_size empty for a clipped argument, so the incomplete guards miss it.
    // roundSignal returns owner for the clip; supervisionDisposition must return user at its !input check too.
    const triage = item(1, "user", "text", {
      text: "📋 督办：你派出去的任务有 1 个要你处理\n<persona-supervision level=\"triage\" />\n这是 Persona 的督办消息\nCheck the fictional task.", // i18n-ignore: fixed protocol input
    });
    const clipped = call(2, "task_review", {
      verdict: "accepted",
      zz_persona_clipped: { note: "Omitted large review payload" },
    });
    const split = splitBackgroundActivity(chatLines([triage, clipped, result(3, clipped, "{}")], on), []);
    expect(split.activity).toEqual([]);
    expect(split.timeline.length).toBeGreaterThan(0);
  });

  it.each(["notice", "conversation", "patrol", "followup", "extension"])(
    "compacts a promoted %s input unless the owner asked to see that source",
    (kind) => {
      const source = { kind, title: "Release desk" };
      const input = item(1, "user", "text", { text: "Fictional model-facing details.", source });
      const review = call(2, "task_review", { verdict: "needs_user" });
      const reply = answer(4);
      const [promoted] = chatLines([input, review, result(3, review), reply], on);
      expect(promoted).toMatchObject({ kind: "segment", seg: { user: { promotedRelay: true }, answer: reply } });

      const [ownerVisible] = chatLines([{ ...input, source: { ...source, owner_subscribed: true } }, review, result(3, review), reply], on);
      expect(ownerVisible.kind === "segment" && ownerVisible.seg.user?.promotedRelay).toBeUndefined();
    },
  );

  it("folds an external scheduled task, the extension's info events, and done task notices", () => {
    expect(roundOf([scheduled(1, "scheduled_task"), answer(2)], { kind: "scheduled_task", title: "codex heartbeat" })).toBe("scheduled_task");
    expect(roundOf([extensionEvent(1, "info"), answer(2)])).toBe("extension");
    expect(roundOf([extensionEvent(1, "warning"), answer(2)])).toBeUndefined();
    expect(roundOf([extensionEvent(1, "critical"), answer(2)])).toBeUndefined();
    expect(roundOf([taskNotice(1, "done"), answer(2)])).toBe("notice");
    for (const state of ["needs", "failed", "interrupted"] as const) {
      const input = { ...taskNotice(1, state), source: cardNotice };
      expect(roundOf([input, answer(2)], cardNotice)).toBeUndefined();
      expect(kinds(chatLines([input], on))).toEqual(["segment"]);
    }
  });

  it("keeps any round with an active owner signal visible (fail-visible) and auto-collapses settled approval/plan rounds", () => {
    const ask = call(2, "ask_user", { question: "Which one?" });
    // Waiting ask_user (no receipt yet, or active tool_use_id / interaction_id) stays fail-visible.
    expect(roundOf([relayed(1), ask], { kind: "conversation" })).toBeUndefined();
    const askReceipt = result(3, ask, '{"interaction_id":"ix-open-1"}');
    expect(backgroundFoldCategory({
      items: [relayed(1), ask, askReceipt],
      source: { kind: "conversation" },
      results: new Map([[ask.tool_use_id!, askReceipt]]),
      active: { activeInteractionIds: new Set(["ix-open-1"]) },
    })).toBeUndefined();
    expect(backgroundFoldCategory({
      items: [relayed(1), ask, askReceipt],
      source: { kind: "conversation" },
      results: new Map([[ask.tool_use_id!, askReceipt]]),
      active: { activeToolUseIds: new Set([ask.tool_use_id!]) },
    })).toBeUndefined();
    // Once the ask_user card settles (receipt arrived and not in active pending sets), it auto-collapses as settled_approval.
    expect(roundOf([relayed(1), ask, result(3, ask, '{"interaction_id":"ix-done-1"}')], { kind: "conversation" })).toBe("settled_approval");

    // Open task_plan stays fail-visible; once started/dismissed (not in activePlanIds), it auto-collapses as settled_approval.
    const plan = call(2, "task_plan", { tasks: [{ title: "Deploy" }] });
    const planReceipt = result(3, plan, '{"plan_id":"plan-open-1"}');
    expect(roundOf([relayed(1), plan], { kind: "conversation" })).toBeUndefined();
    expect(backgroundFoldCategory({
      items: [relayed(1), plan, planReceipt],
      source: { kind: "conversation" },
      results: new Map([[plan.tool_use_id!, planReceipt]]),
      active: { activePlanIds: new Set(["plan-open-1"]) },
    })).toBeUndefined();
    expect(roundOf([relayed(1), plan, planReceipt], { kind: "conversation" })).toBe("settled_approval");

    // urgent_call, needs_user review, user supervision_finish, refusal, interrupt, and terminal API errors stay fail-visible.
    expect(roundOf([relayed(1), call(2, "urgent_call", { title: "Disk full" })], { kind: "conversation" })).toBeUndefined();
    const review = call(2, "task_review", { verdict: "needs_user" });
    expect(roundOf([relayed(1), review, result(3, review, '{"background":true}')], { kind: "conversation" })).toBeUndefined();
    const silentFinish = call(2, "supervision_finish", { visibility: "silent" });
    const userFinish = result(3, silentFinish, '{"visibility":"user"}');
    expect(roundOf([supervision(1), silentFinish, userFinish, answer(4)], { kind: "supervision" })).toBeUndefined();
    // The model_refusal, interruption and terminal API error notices all keep the round on the main screen.
    const refusal = item(2, "system", "notice", { text: "refused", model_refusal: { kind: "refusal", reason: "safety" } as never });
    expect(roundOf([relayed(1), refusal], { kind: "conversation" })).toBeUndefined();
    const interrupted = item(2, "system", "notice", { text: "Interrupted" }); // i18n-ignore: transcript marker
    expect(roundOf([relayed(1), interrupted], { kind: "conversation" })).toBeUndefined();
    const apiError = item(2, "system", "notice", { text: "API Error: 503 Service Unavailable" });
    expect(roundOf([relayed(1), apiError], { kind: "conversation" })).toBeUndefined();
    // A retrying banner is not terminal: the round may still fold.
    const retrying = item(2, "system", "notice", { text: "API Error: 503 Service Unavailable（正在重试）" }); // i18n-ignore: transcript
    expect(roundOf([relayed(1), retrying], { kind: "conversation" })).toBe("conversation");
  });

  it("tells an internal ask_escalate climb from one that hands a card to the owner", () => {
    const climb = call(2, "ask_escalate", { todo_id: "t1", reason: "needs a rung up" });
    expect(roundOf([relayed(1), climb, result(3, climb, '{"background":true,"message":"2 card(s) went one level up"}')], { kind: "conversation" })).toBe("conversation");
    const owner = call(2, "ask_escalate", { todo_id: "t1", reason: "only the owner can decide", why_owner: "only_owner_knows" });
    expect(roundOf([relayed(1), owner, result(3, owner, "The user is asked now: 1 card(s) went to them.")], { kind: "conversation" })).toBeUndefined();
    // With no receipt yet the escalation is treated as the owner's.
    expect(roundOf([relayed(1), owner], { kind: "conversation" })).toBeUndefined();
  });

  it("keeps a notify_user round visible unless it is an explicit P1 without the owner's words", () => {
    const plain = call(2, "notify_user", { title: "PR merged", body: "Done" });
    expect(roundOf([relayed(1), plain, result(3, plain, "{}")], { kind: "conversation" })).toBeUndefined();
    const p1 = call(2, "notify_user", { title: "Status", body: "Progress news", push_level: "P1" });
    expect(roundOf([relayed(1), p1, result(3, p1, "{}")], { kind: "conversation" })).toBe("conversation");
    const quoted = call(2, "notify_user", { title: "Staging ready", body: "It is up", push_level: "P1", owner_quote: "tell me when staging is ready" });
    expect(roundOf([relayed(1), quoted, result(3, quoted, "{}")], { kind: "conversation" })).toBeUndefined();
  });

  it("reads item.supervision_user and the client-only supervisionUser as promotions", () => {
    const wire = { ...relayed(1), supervision_user: true };
    expect(roundOf([wire, answer(2)], { kind: "conversation" })).toBeUndefined();
    const camel = { ...relayed(1), supervisionUser: true };
    expect(roundOf([camel, answer(2)], { kind: "conversation" })).toBeUndefined();
    const folded = { ...relayed(1), fold: { items: 2, tools: 1, thoughts: 0, through_seq: 4, supervision_user: true } };
    expect(roundOf([folded, answer(2)], { kind: "conversation" })).toBeUndefined();
  });
});

describe("chatLines full-caliber folding", () => {
  const cases: [string, () => Item[]][] = [
    ["supervision", () => [supervision(1), answer(2)]],
    ["conversation", () => [relayed(1), answer(2)]],
    ["patrol", () => [scheduled(1, "patrol", "asked"), answer(2)]],
    ["scheduled_task", () => [scheduled(1, "scheduled_task"), answer(2)]],
    ["extension", () => [extensionEvent(1, "info"), answer(2)]],
    ["notice", () => [taskNotice(1, "done"), answer(2)]],
  ];

  it("folds every category when pushGrading is on, and the drawer keeps one line each", () => {
    for (const [name, build] of cases) {
      const lines = chatLines([...build(), next(9)], routine);
      expect(kinds(lines), name).toEqual(["supervision", "segment"]);
      expect(category(lines), name).toBe(name === "patrol" ? "patrol" : name === "notice" ? "notice" : name);
      const feed: FeedItem[] = [{ id: "f", kind: "task", conversation: "main", at: at(1.5), ref: "todo-done" }];
      const split = splitBackgroundActivity(lines, feed, undefined, { todos: [doneTodo("todo-done")] });
      expect(split.activity, name).toHaveLength(1);
      expect(split.activity[0].feed, name).toEqual(feed);
      expect(split.timeline.map((l) => l.kind), name).toEqual(["segment"]);
    }
  });

  it("keeps true owner flags visible through chatLines with pushGrading on or off", () => {
    const rounds: (() => Item)[] = [
      () => ({ ...scheduled(1, "patrol", "asked"), source: { kind: "patrol", title: "Morning brief", push: "asked", owner_subscribed: true } }),
      () => ({ ...scheduled(1, "followup", "asked"), source: { kind: "followup", title: "Morning brief", push: "asked", owner_subscribed: true } }),
      () => ({ ...relayed(1), source: { kind: "conversation", conversation_id: "side-1", owner_quoted: true } }),
    ];
    for (const opts of [on, off]) for (const build of rounds) {
      const lines = chatLines([build(), answer(2), next(9)], opts);
      expect(kinds(lines)).toEqual(["segment", "segment"]);
    }
  });

  it("with pushGrading off keeps the older main rules: the new full-caliber categories stay visible, while routine relays are folded by default", () => {
    // The older main rules never fold a scheduled task, an extension event or a done task notice when push grading is off.
    for (const name of ["patrol", "scheduled_task", "extension", "notice"]) {
      const build = cases.find(([n]) => n === name)![1];
      const lines = chatLines([...build(), next(9)], off);
      expect(lines.some((l) => l.kind === "supervision"), `${name} stays visible`).toBe(false);
    }
    // A sourced supervision round folds on the older path; a routine conversation relay now folds too (the retired
    // fold_routine_relay_replies opt-in is merged into the default background fold).
    expect(kinds(chatLines([supervision(1), answer(2), next(9)], off))).toEqual(["supervision", "segment"]);
    expect(kinds(chatLines([relayed(1), answer(2), next(9)], off))).toEqual(["supervision", "segment"]);
  });

  it("with main_background_folded off folds nothing", () => {
    const folded = chatLines([relayed(1), answer(2), next(9)], { background: false, main: true, pushGrading: true });
    expect(kinds(folded)).toEqual(["segment", "segment"]);
  });

  it("folds an unmarked patrol under Plan A while keeping owner-subscribed patrols and notify_user rounds visible", () => {
    const routinePatrol = chatLines([scheduled(1, "patrol"), answer(2), next(9)], on);
    expect(kinds(routinePatrol)).toEqual(["supervision", "segment"]);
    const subscribed = chatLines([
      { ...scheduled(1, "patrol"), source: { kind: "patrol", title: "Morning brief", owner_subscribed: true } },
      answer(2),
      next(9),
    ], on);
    expect(kinds(subscribed).includes("supervision")).toBe(false);
    const notify = call(2, "notify_user", { title: "Done", body: "The release is out" });
    const notifyLines = chatLines([relayed(1), notify, result(3, notify, "{}"), answer(4), next(9)], on);
    expect(kinds(notifyLines).includes("supervision")).toBe(false);
  });

  it("aligns notify_user through chatLines: plain and quoted P1 stay, an explicit P1 without the owner's words folds", () => {
    const round = (input: Record<string, unknown>) => {
      const notify = call(2, "notify_user", input);
      return chatLines([relayed(1), notify, result(3, notify, "{}"), answer(4), next(9)], on);
    };
    // A plain notice rings the owner: the round stays on the main screen through chatLines.
    expect(kinds(round({ title: "Done", body: "The release is out" })).includes("supervision")).toBe(false);
    // An explicit P1 that still carries the owner's own quoted words rings the owner too.
    expect(kinds(round({ title: "Staging", body: "It is up", push_level: "P1", owner_quote: "tell me when staging is ready" })).includes("supervision")).toBe(false);
    // An explicit P1 without the owner's words is background news: the round folds (the branch is live, not dead).
    const lines = round({ title: "Status", body: "Progress news", push_level: "P1" });
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
    expect(category(lines)).toBe("conversation");
  });

  it("never folds the round holding the reply the session needs attended (latestReplyNeedsAttention)", () => {
    // A relayed round whose answer is the latest text, with the session blocked or errored but no pending card.
    const items = [relayed(1), answer(2), next(9)];
    const folded = chatLines(items, routine);
    expect(kinds(folded)).toEqual(["supervision", "segment"]);
    const kept = chatLines(items, { ...routine, latestReplyNeedsAttention: true });
    expect(kinds(kept)).toEqual(["segment", "segment"]);
    expect(kept.some((l) => l.kind === "supervision" && l.foldCategory !== undefined)).toBe(false);
    // Without full folding the same flag still guards the older relay path.
    expect(kinds(chatLines([relayed(1), answer(2), next(9)], { ...off, latestReplyNeedsAttention: true }))).toEqual(["segment", "segment"]);
  });

  it("leaves an unknown provenance kind (a meeting, a side conversation) on its own visible round", () => {
    const meeting = item(1, "user", "text", { text: "Fictional meeting notes", source: { kind: "meeting", title: "Weekly" } });
    const lines = chatLines([meeting, answer(2)], on);
    expect(lines.some((l) => l.kind === "supervision" && l.foldCategory !== undefined)).toBe(false);
  });
});

describe("quiet-activity with full-caliber rounds", () => {
  it("moves each folded round's task/routed/answered feed into background activity", () => {
    const items = [relayed(1), answer(2), scheduled(8, "scheduled_task"), answer(9), next(15)];
    const lines = chatLines(items, routine);
    const feed: FeedItem[] = [
      { id: "before", kind: "task", conversation: "main", at: at(0) },
      { id: "relay-task", kind: "task", conversation: "main", at: at(1.5), ref: "todo-relay" },
      { id: "relay-routed", kind: "routed", conversation: "main", at: at(1.6) },
      { id: "sched-answered", kind: "answered", conversation: "main", at: at(8.5) },
      { id: "plan", kind: "plan", conversation: "main", at: at(1.5) },
      { id: "after", kind: "task", conversation: "main", at: at(16) },
    ];
    const split = splitBackgroundActivity(lines, feed, undefined, { todos: [doneTodo("todo-relay")] });
    expect(split.activity).toHaveLength(2);
    expect(split.activity.flatMap((entry) => entry.feed.map((f) => f.id))).toEqual(["relay-task", "relay-routed", "sched-answered"]);
    expect(split.timelineFeed.map((f) => f.id)).toEqual(["before", "plan", "after"]);
    expect(split.activity.map((entry) => entry.line.foldCategory)).toEqual(["conversation", "scheduled_task"]);
  });
});

describe("a finished relay round's substantive reply with push grading on", () => {
  const delivery = "The fictional release is out: build 42 passed every check and the notes are published.";

  it("folds a finished substantive relay round into the conversation group by default, keeping the reply replayable", () => {
    const relayAnswers = (lines: ReturnType<typeof chatLines>) =>
      lines.flatMap((l) => l.kind === "supervision" ? l.lines.flatMap((c) => c.kind === "segment" ? [c.seg.answer] : []) : []);
    const lines = chatLines([relayed(1), answer(2, delivery), next(9)], on);
    // Phase 3B merged the old fold_routine_relay_replies opt-in into the default fold: the relay round collapses into
    // a conversation background group, while the owner's separate real request stays its own visible segment.
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
    expect(lines[0]).toMatchObject({ kind: "supervision", foldCategory: "conversation" });
    expect(relayAnswers(lines)).toContainEqual(expect.objectContaining({ text: delivery }));
    // The same with tool work before the reply folds as one group too.
    const look = call(2, "todo_get", { id: "t-1" });
    const worked = chatLines([relayed(1), look, result(3, look, "{}"), answer(4, delivery), next(9)], on);
    expect(kinds(worked)).toEqual(["supervision", "segment"]);
    expect(relayAnswers(worked)).toContainEqual(expect.objectContaining({ text: delivery }));
  });

  it("folds routine relay replies under the default full fold without a separate opt-in", () => {
    const lines = chatLines([relayed(1), answer(2, delivery), next(9)], routine);
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
    expect(category(lines)).toBe("conversation");
  });

  it("keeps running live tail round visible while folding settled narration, tool-only, or empty routine relay work", () => {
    // Running live tail round stays fail-visible until it finishes.
    expect(kinds(chatLines([relayed(1), answer(2, "Working on it.")], { ...on, live: true }))).toEqual(["segment"]);
    const look = call(2, "todo_get", { id: "t-1" });
    expect(category(chatLines([relayed(1), look, result(3, look, "{}"), next(9)], on))).toBe("conversation");
    const narration = item(2, "assistant", "text", { text: "Checking the task first.", narration: true });
    expect(category(chatLines([relayed(1), narration, look, result(3, look, "{}"), next(9)], on))).toBe("conversation");
    expect(category(chatLines([relayed(1), next(9)], on))).toBe("conversation");
  });

  it("collapses a settled ask_user background round through chatLines while keeping an active one visible", () => {
    const ask = call(2, "ask_user", { question: "Approve deploy?" });
    const receipt = result(3, ask, '{"interaction_id":"ix-99"}');
    const items = [supervision(1), ask, receipt, answer(4, "Deploy approved and completed."), next(9)];
    // Active interaction: stays open (fail-visible).
    const activeLines = chatLines(items, { ...on, activePending: { activeInteractionIds: new Set(["ix-99"]) } });
    expect(kinds(activeLines)).toEqual(["segment", "segment"]);
    // Settled interaction: collapses as settled_approval into the background fold summary.
    const settledLines = chatLines(items, on);
    expect(kinds(settledLines)).toEqual(["supervision", "segment"]);
    expect(category(settledLines)).toBe("settled_approval");
  });

  it("keeps a round that settled silent or graded itself background news folded", () => {
    const finish = call(2, "supervision_finish", { visibility: "silent" });
    expect(category(chatLines([relayed(1), finish, result(3, finish, '{"visibility":"silent"}'), answer(4, delivery), next(9)], on))).toBe("conversation");
    const news = call(2, "notify_user", { title: "Status", body: "Progress news", push_level: "P1" });
    expect(category(chatLines([relayed(1), news, result(3, news, "{}"), answer(4, delivery), next(9)], on))).toBe("conversation");
    // A failed P1 notice graded nothing: the round still folds under the unified default, but the failed call and the
    // reply remain inside the group so the failure is recoverable on expand rather than dropped.
    const failed = chatLines([relayed(1), news, result(3, news, "boom", true), answer(4, delivery), next(9)], on);
    expect(kinds(failed)).toEqual(["supervision", "segment"]);
    const folded = failed[0];
    expect(folded.kind === "supervision" && JSON.stringify(folded.lines)).toContain("boom");
    expect(folded.kind === "supervision" && folded.lines.flatMap((l) => l.kind === "segment" ? [l.seg.answer?.text] : [])).toContain(delivery);
  });

  it("changes no other category: supervision, asked patrol, scheduled task, extension info and done notices still fold", () => {
    for (const build of [
      () => [supervision(1), answer(2, delivery)],
      () => [scheduled(1, "patrol", "asked"), answer(2, delivery)],
      () => [scheduled(1, "scheduled_task"), answer(2, delivery)],
      () => [extensionEvent(1, "info"), answer(2, delivery)],
      () => [taskNotice(1, "done"), answer(2, delivery)],
    ]) expect(kinds(chatLines([...build(), next(9)], on))).toEqual(["supervision", "segment"]);
  });
});

describe("shared main-chat-background fixture parity (#24004)", () => {
  interface SharedEvidence {
    has_items: boolean;
    source_kind?: string;
    source_title?: string;
    source_push?: string;
    owner_subscribed?: boolean;
    owner_quoted?: boolean;
    owner_request_context?: boolean;
    historical_card_answer?: boolean;
    absorbed_owner_message?: boolean;
    waiting_on_owner?: boolean;
    needs_attention?: boolean;
    supervision_user?: boolean;
    has_ask_user?: boolean;
    has_urgent_call?: boolean;
    has_notify_user?: boolean;
    has_user_facing_task_review?: boolean;
    has_user_facing_ask_escalate?: boolean;
    has_terminal_error_or_refusal?: boolean;
    quiet_scheduled_run?: boolean;
    injected_kind?: string;
    injected_state?: string;
    supervision_level?: "info" | "triage" | "user";
    ask_escalate_receipt?: string;
    task_plan_receipt?: string;
    task_review_verdict?: string;
    task_review_receipt?: string;
    legacy_fold_tool_names?: string[];
    notice_error_text?: string;
    reply_text?: string;
  }
  interface SharedFixtureDoc {
    cases: { name: string; evidence: SharedEvidence; expect: string }[];
  }

  const fixtureDoc = JSON.parse(
    readFileSync(new URL("../../../spec/fixtures/main-chat-background/cases.json", import.meta.url), "utf8"),
  ) as SharedFixtureDoc;

  function toRound(ev: SharedEvidence): { items: Item[]; source?: MessageSource; results: Map<string, Item> } {
    const results = new Map<string, Item>();
    if (!ev.has_items) return { items: [], results };

    const source: MessageSource | undefined = ev.source_kind
      ? {
          kind: ev.source_kind,
          ...(ev.source_title ? { title: ev.source_title } : {}),
          ...(ev.source_push ? { push: ev.source_push } : {}),
          ...(ev.owner_subscribed ? { owner_subscribed: true } : {}),
          ...(ev.owner_quoted ? { owner_quoted: true } : {}),
        }
      : undefined;

    let text = "Fictional routine input.";
    if (ev.owner_request_context) {
      text = relayEnvelope(`<persona-context kind="owner-request" message_id="m-1">\nOwner text\n</persona-context>\n`) + "Handle this.";
    } else if (ev.historical_card_answer) {
      text = cardAnswer;
    }

    const injected = ev.injected_kind || ev.injected_state || ev.supervision_level
      ? {
          kind: ev.injected_kind ?? (ev.supervision_level ? "system" : "followup"),
          state: ev.injected_state ?? (ev.supervision_level ? "supervise" : ""),
          ...(ev.supervision_level ? { level: ev.supervision_level } : {}),
          title: ev.source_title ?? "Routine",
          line: "Routine",
        }
      : undefined;

    const roundItems: Item[] = [
      item(1, "user", "text", {
        text,
        ...(source ? { source } : {}),
        ...(injected ? { injected } : {}),
      }),
    ];

    let seq = 2;
    if (ev.supervision_user) {
      roundItems.push(item(seq++, "assistant", "text", { text: "Needs you", supervisionUser: true }));
    }
    if (ev.has_ask_user) {
      const use = call(seq++, "ask_user", { question: "Approve?" });
      const res = result(seq++, use, "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.has_urgent_call) {
      const use = call(seq++, "urgent_call", { reason: "Urgent" });
      const res = result(seq++, use, "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.has_notify_user) {
      const use = call(seq++, "notify_user", { title: "Alert", body: "Important", push_level: "P1" });
      const res = result(seq++, use, "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.has_user_facing_task_review) {
      const use = call(seq++, "task_review", { verdict: "needs_user" });
      const res = result(seq++, use, "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.has_user_facing_ask_escalate) {
      const use = call(seq++, "ask_escalate", {});
      const res = result(seq++, use, "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.ask_escalate_receipt) {
      const use = call(seq++, "ask_escalate", {});
      const res = result(seq++, use, ev.ask_escalate_receipt);
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.task_plan_receipt) {
      const use = call(seq++, "task_plan", { tasks: [{ title: "Deploy" }] });
      const res = result(seq++, use, ev.task_plan_receipt);
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.task_review_verdict) {
      const use = call(seq++, "task_review", { verdict: ev.task_review_verdict });
      const res = result(seq++, use, ev.task_review_receipt ?? "{}");
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    if (ev.legacy_fold_tool_names?.length) {
      roundItems.push(item(seq++, "assistant", "fold", {
        fold: { items: 2, tools: ev.legacy_fold_tool_names.length, thoughts: 0, tool_names: ev.legacy_fold_tool_names, until: at(seq), through_seq: seq, through_id: `i${seq}` },
      }));
    }
    if (ev.notice_error_text) {
      roundItems.push(item(seq++, "system", "notice", { text: ev.notice_error_text, is_error: true }));
    }
    if (ev.has_terminal_error_or_refusal) {
      roundItems.push(item(seq++, "assistant", "text", { text: "Refused.", model_refusal: { subtype: "safety" } }));
    }
    if (ev.quiet_scheduled_run) {
      const [use, res] = quietReceipt(seq);
      seq += 2;
      roundItems.push(use, res);
      results.set(use.tool_use_id!, res);
    }
    roundItems.push(answer(seq++, ev.reply_text ?? "Completed."));
    return { items: roundItems, source, results };
  }

  it("matches every Go bgdetach fixture case through production projectChatLines + splitBackgroundActivity", () => {
    expect(fixtureDoc.cases.length).toBeGreaterThan(20);
    for (const tc of fixtureDoc.cases) {
      const round = toRound(tc.evidence);
      if (!tc.evidence.has_items) {
        expect(backgroundFoldCategory(round, { strictDetach: true }) ?? "", tc.name).toBe(tc.expect);
        continue;
      }
      const items = tc.evidence.absorbed_owner_message
        ? [mine(0, "Owner request"), { ...round.items[0], queued: true }, ...round.items.slice(1)]
        : round.items;
      const projected = projectChatLines(items, {
        main: true,
        background: true,
        pushGrading: false,
        detachBackground: true,
        needsYou: tc.evidence.waiting_on_owner === true,
        latestReplyNeedsAttention: tc.evidence.needs_attention === true,
      });
      const split = splitBackgroundActivity(projected.lines, []);
      const got = split.activity[0]?.line.foldCategory ?? "";
      expect(got, tc.name).toBe(tc.expect);
      if (tc.expect === "") {
        expect(split.timeline.length, `${tc.name} must remain inline`).toBeGreaterThan(0);
      }
    }
  });

  it("detaches routine rounds off the main timeline even with pushGrading=false and background=false, while failing open on alerts and errors", () => {
    const detachOpts = { main: true, background: false, pushGrading: false, detachBackground: true } as const;
    const notifyP1 = call(4, "notify_user", { title: "Disk notice", body: "90% full", push_level: "P1" });
    const roundItems: Item[] = [
      scheduled(1, "patrol", "asked"),
      answer(2, "Patrol check clean."),
      relayed(3, "Routine sync from side chat."),
      notifyP1,
      result(5, notifyP1, "{}"),
      answer(6, "Sent you a P1 notice."),
      relayed(7, "Quiet relay sync."),
      answer(8, "Routine relay reply."),
      mine(9, "Ship the release checklist"),
      answer(10, "Dispatched to Agent."),
    ];
    const projected = projectChatLines(roundItems, detachOpts);
    expect(projected.inlineBackgroundFold).toBe(false);

    const feed: FeedItem[] = [
      { id: "f-patrol", conversation: "main-1", kind: "routed", at: at(2), body: { from: "assistant", title: "Patrol task" } },
      { id: "f-owner", conversation: "main-1", kind: "task", at: at(10), body: { title: "Release checklist" } },
    ];
    const split = splitBackgroundActivity(projected.lines, feed);
    // Patrol (1-2) and quiet relay (7-8) detach into Background activity; P1 notify_user (3-6) and owner turn (9-10) stay on timeline.
    expect(split.activity.map((a) => a.line.foldCategory)).toEqual(["patrol", "conversation"]);
    expect(split.activity[0].feed.map((f) => f.id)).toEqual(["f-patrol"]);
    expect(split.timelineFeed.map((f) => f.id)).toEqual(["f-owner"]);
    expect(split.timeline.map((l) => l.kind)).toEqual(["segment", "segment"]);
  });

  it("enforces strict fail-open invariants against coalesced owner sends, failed alerts, folded urgent_call, native wakes, absorbed rounds, and terminal errors", () => {
    const detachOpts = { main: true, background: true, pushGrading: false, detachBackground: true } as const;

    // 1. Coalesced owner image carrying client_msg_id on the same entry as a conversation relay stays inline.
    const coalescedImage = projectChatLines([
      { ...relayed(1, "Relay sync"), id: "u1#0" },
      { id: "u1#1", seq: 1, ts: at(1), role: "user", kind: "image", client_msg_id: "owner-img-1", image: { mime: "image/png" } },
      answer(2, "Here is what the screenshot shows."),
    ], detachOpts);
    expect(splitBackgroundActivity(coalescedImage.lines, []).timeline.length).toBeGreaterThan(0);

    // 2. Coalesced owner text on the same entry as a conversation relay stays inline.
    const coalescedText = projectChatLines([
      { ...relayed(1, "Relay sync"), id: "u1#0" },
      { id: "u1#1", seq: 1, ts: at(1), role: "user", kind: "text", text: "Also review this PR", client_msg_id: "owner-txt-1" },
      answer(2, "Reviewed your PR."),
    ], detachOpts);
    expect(splitBackgroundActivity(coalescedText.lines, []).timeline.length).toBeGreaterThan(0);

    // 3. Failed notify_user tool result still stays inline under strictDetach.
    const failedNotifyUse = call(2, "notify_user", { title: "Alert", body: "Disk full" });
    const failedNotify = projectChatLines([
      scheduled(1, "patrol", "asked"),
      failedNotifyUse,
      { ...result(3, failedNotifyUse, "push rejected"), is_error: true },
      answer(4, "Tried to notify you."),
    ], detachOpts);
    expect(splitBackgroundActivity(failedNotify.lines, []).timeline).toHaveLength(1);
    expect(splitBackgroundActivity(failedNotify.lines, []).activity).toHaveLength(0);

    // 4. Folded urgent_call / owner_alert="attempt" stays inline under strictDetach.
    const foldedUrgent = projectChatLines([
      scheduled(1, "patrol", "asked"),
      item(2, "assistant", "fold", { fold: { items: 3, tools: 1, thoughts: 0, through_seq: 4, owner_alert: "attempt" } }),
      answer(5, "Escalated urgently."),
    ], detachOpts);
    expect(splitBackgroundActivity(foldedUrgent.lines, []).timeline).toHaveLength(1);
    expect(splitBackgroundActivity(foldedUrgent.lines, []).activity).toHaveLength(0);

    // 5. Native wake:true continuation after a detached patrol stays inline instead of inheriting the detached round.
    const wakeAfterPatrol = projectChatLines([
      scheduled(1, "patrol", "asked"),
      answer(2, "Patrol clean."),
      item(3, "user", "notice", { wake: true, text: "Background task finished" }),
      answer(4, "Task finished with result."),
    ], detachOpts);
    const wakeSplit = splitBackgroundActivity(wakeAfterPatrol.lines, []);
    expect(wakeSplit.activity).toHaveLength(1);
    expect(wakeSplit.timeline.length).toBeGreaterThanOrEqual(1);
    expect(wakeSplit.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Task finished with result.")).toBe(true);

    // 6. Live absorbed owner round never detaches while streaming.
    const liveAbsorbed = projectChatLines([
      mine(1, "Owner prompt"),
      { ...relayed(2, "Queued relay"), queued: true },
      item(3, "assistant", "thinking", { text: "Working..." }),
    ], { ...detachOpts, live: true });
    expect(splitBackgroundActivity(liveAbsorbed.lines, []).activity).toHaveLength(0);
    expect(splitBackgroundActivity(liveAbsorbed.lines, []).timeline.length).toBeGreaterThan(0);

    // 7. Assistant is_error:true and post-recap API error stay inline.
    const errFlag = projectChatLines([
      scheduled(1, "patrol", "asked"),
      item(2, "assistant", "text", { text: "Request failed due to quota.", is_error: true }),
    ], detachOpts);
    expect(splitBackgroundActivity(errFlag.lines, []).timeline).toHaveLength(1);
    expect(splitBackgroundActivity(errFlag.lines, []).activity).toHaveLength(0);

    const apiErrAfterRecap = projectChatLines([
      scheduled(1, "patrol", "asked"),
      item(2, "assistant", "recap", { text: "Summary so far" }),
      item(3, "assistant", "text", { text: "API Error: 500 internal error" }),
    ], detachOpts);
    expect(splitBackgroundActivity(apiErrAfterRecap.lines, []).timeline.length).toBeGreaterThan(0);
    expect(splitBackgroundActivity(apiErrAfterRecap.lines, []).activity).toHaveLength(0);

    // 8. Tool-only failed latest turn with latestReplyNeedsAttention stays inline.
    const toolOnlyAttention = projectChatLines([
      scheduled(1, "patrol", "asked"),
      call(2, "Bash", { command: "check" }),
    ], { ...detachOpts, latestReplyNeedsAttention: true });
    expect(splitBackgroundActivity(toolOnlyAttention.lines, []).timeline).toHaveLength(1);
    expect(splitBackgroundActivity(toolOnlyAttention.lines, []).activity).toHaveLength(0);

    // 9. Trailing view-feedback or model_switch notice does not defeat waitingOnOwner.
    const waitingWithSwitch = projectChatLines([
      supervision(1),
      answer(2, "Waiting on your choice"),
      item(3, "assistant", "notice", { model_switch: "opus" }),
    ], { ...detachOpts, needsYou: true });
    expect(splitBackgroundActivity(waitingWithSwitch.lines, []).timeline.length).toBeGreaterThanOrEqual(1);
    expect(splitBackgroundActivity(waitingWithSwitch.lines, []).activity).toHaveLength(0);

    const waitingWithViewFeedback = projectChatLines([
      supervision(1),
      answer(2, "Waiting on your choice"),
      item(3, "user", "text", { text: "<persona-view-errors>chart render error</persona-view-errors>" }),
    ], { ...detachOpts, needsYou: true });
    expect(splitBackgroundActivity(waitingWithViewFeedback.lines, []).timeline).toHaveLength(1);
    expect(splitBackgroundActivity(waitingWithViewFeedback.lines, []).activity).toHaveLength(0);

    // 10. With background=false and detachBackground=true, inline fail-open scheduled prompts keep promptHidden=false.
    const unhiddenPrompt = projectChatLines([
      scheduled(1, "patrol"), // unmarked push -> fails open inline
      answer(2, "Reminder output."),
    ], { main: true, background: false, pushGrading: false, detachBackground: true });
    const firstSeg = unhiddenPrompt.lines[0];
    expect(firstSeg.kind).toBe("segment");
    if (firstSeg.kind === "segment") {
      expect(firstSeg.seg.user?.promptHidden).toBeFalsy();
    }

    // 11. Coalesced owner provenance on the same transcript entry (B01) must never disappear.
    for (const [label, pair] of [
      ["asked patrol + owner-subscribed patrol", [
        { ...scheduled(1, "patrol", "asked"), id: "e1#0" },
        { ...scheduled(1, "patrol", "asked"), id: "e1#1", source: { kind: "patrol", title: "Brief", push: "asked", owner_subscribed: true } },
        answer(2, "Subscribed update."),
      ]],
      ["routine relay + owner-quoted relay", [
        { ...relayed(1, "Routine"), id: "e2#0" },
        { ...relayed(1, "Quoted"), id: "e2#1", source: { kind: "conversation", conversation_id: "c2", title: "Lead", owner_quoted: true } },
        answer(2, "Quoted answer."),
      ]],
      ["titled followup + untitled continuation", [
        { ...scheduled(1, "followup", "asked"), id: "e3#0" },
        { ...item(1, "user", "text", { text: "Continue" }), id: "e3#1", source: { kind: "followup", push: "asked" } },
        answer(2, "Continued work."),
      ]],
      ["completed task_notice + failed task_notice", [
        { ...item(1, "user", "text", { text: "Done", injected: { kind: "task_notice", state: "done", title: "A", line: "Done" } }), id: "e4#0" },
        { ...item(1, "user", "text", { text: "Failed", injected: { kind: "task_notice", state: "failed", title: "B", line: "Failed" } }), id: "e4#1" },
        answer(2, "Handled failure."),
      ]],
    ] as [string, Item[]][]) {
      const res = splitBackgroundActivity(projectChatLines(pair, detachOpts).lines, []);
      expect(res.timeline.length, label).toBeGreaterThan(0);
    }

    // 12. Absorbed owner replies after intermediate narration, queued owner messages, and earlier pending tool rounds (B02).
    const narrationAbsorbed = splitBackgroundActivity(projectChatLines([
      mine(1, "Please deploy"),
      item(2, "assistant", "text", { text: "Checking cluster...", narration: true }),
      { ...relayed(3, "Queued sync"), queued: true },
      answer(4, "Deploy complete."),
    ], detachOpts).lines, []);
    expect(narrationAbsorbed.activity).toHaveLength(0);
    expect(narrationAbsorbed.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Deploy complete.")).toBe(true);

    const queuedOwnerAbsorbed = splitBackgroundActivity(projectChatLines([
      mine(1, "First request"),
      answer(2, "First done."),
      { ...mine(3, "Queued owner follow-up"), queued: true },
      { ...relayed(4, "Queued relay"), queued: true },
      answer(5, "Answered your follow-up."),
    ], detachOpts).lines, []);
    expect(queuedOwnerAbsorbed.activity).toHaveLength(0);
    expect(queuedOwnerAbsorbed.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answered your follow-up.")).toBe(true);

    const pendingToolBeforeRelay = splitBackgroundActivity(projectChatLines([
      scheduled(1, "patrol", "asked"),
      call(2, "Bash", { command: "rm -rf /tmp/x" }), // unresolved tool_use waiting on approval
      { ...relayed(3, "Queued relay"), queued: true },
    ], { ...detachOpts, needsYou: true }).lines, []);
    expect(pendingToolBeforeRelay.activity).toHaveLength(0);
    expect(pendingToolBeforeRelay.timeline.length).toBeGreaterThanOrEqual(2);

    // 13. Failed owner-facing review, escalation, and finish receipts veto strict detachment (B03).
    for (const [label, use] of [
      ["failed task_review needs_user", call(2, "task_review", { verdict: "needs_user" })],
      ["failed task_review accepted user_check", call(2, "task_review", { verdict: "accepted", user_check: true })],
      ["failed ask_escalate", call(2, "ask_escalate", { reason: "need owner" })],
      ["failed supervision_finish user", call(2, "supervision_finish", { visibility: "user" })],
    ] as [string, Item][]) {
      const split = splitBackgroundActivity(projectChatLines([
        scheduled(1, "patrol", "asked"),
        use,
        { ...result(3, use, "tool failed"), is_error: true },
        answer(4, "Attempted escalation."),
      ], detachOpts).lines, []);
      expect(split.activity, label).toHaveLength(0);
      expect(split.timeline, label).toHaveLength(1);
    }

    // 14. Default-off behavior stays unchanged (M03).
    const defaultOpts = { main: true, background: true, pushGrading: true, detachBackground: false } as const;
    expect(backgroundFoldCategory({
      items: [item(1, "user", "text", { text: "Sup", source: { kind: "supervision" } })],
      source: undefined,
    })).toBeUndefined();
    const coalescedDefault = projectChatLines([
      { id: "m1#0", seq: 1, ts: at(1), role: "user", kind: "text", text: "Look at this", client_msg_id: "c-owner" },
      { id: "m1#1", seq: 1, ts: at(1), role: "user", kind: "image", image: { mime: "image/png" } },
      answer(2, "Nice picture."),
    ], defaultOpts);
    expect(coalescedDefault.lines).toHaveLength(1);

    // 15. Recognized metadata-bound A2A conversation and segment-once supervision deliveries detach cleanly (M04).
    const a2aMeta = '<persona-context kind="message-source">\n{"kind":"conversation","conversation_id":"peer-1","title":"Peer","relay_id":"persona-a2a-abc123"}\n</persona-context>\nRoutine peer note';
    const a2aSplit = splitBackgroundActivity(projectChatLines([
      item(1, "user", "text", { text: a2aMeta, client_msg_id: "persona-a2a-abc123" }),
      answer(2, "Noted."),
    ], detachOpts).lines, []);
    expect(a2aSplit.activity.map((a) => a.line.foldCategory)).toEqual(["conversation"]);
    expect(a2aSplit.timeline).toHaveLength(0);

    const supMeta = '<persona-context kind="message-source">\n{"kind":"supervision","title":"Watch","relay_id":"relay-0123456789abcdef01234567"}\n</persona-context>\nSupervision tick';
    const supSplit = splitBackgroundActivity(projectChatLines([
      item(1, "user", "text", { text: supMeta, client_msg_id: "segment-once:relay-0123456789abcdef01234567" }),
      answer(2, "All good."),
    ], detachOpts).lines, []);
    expect(supSplit.activity.map((a) => a.line.foldCategory)).toEqual(["supervision"]);
    expect(supSplit.timeline).toHaveLength(0);

    // 16. Owner-first and relay-first coalesced entries preserve owner answers inline without emptyResponse (F04).
    const ownerFirst = splitBackgroundActivity(projectChatLines([
      { ...mine(1, "Owner question"), id: "coalesced#0" },
      { ...relayed(1, "Routine relay"), id: "coalesced#1" },
      answer(2, "Answered owner cleanly."),
    ], detachOpts).lines, []);
    expect(ownerFirst.activity).toHaveLength(0);
    expect(ownerFirst.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answered owner cleanly." && !l.seg.emptyResponse)).toBe(true);

    const relayFirst = splitBackgroundActivity(projectChatLines([
      { ...relayed(1, "Routine relay"), id: "coalesced2#0" },
      { ...mine(1, "Owner follow-up"), id: "coalesced2#1" },
      answer(2, "Answered reversed coalesced entry."),
    ], detachOpts).lines, []);
    expect(relayFirst.activity).toHaveLength(0);
    expect(relayFirst.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answered reversed coalesced entry." && !l.seg.emptyResponse)).toBe(true);

    // 17. Owner prompt -> recap -> orphan narration continuation -> queued relay -> final answer stays inline (F05).
    const recapContinuation = splitBackgroundActivity(projectChatLines([
      mine(1, "Deploy service"),
      item(2, "assistant", "recap", { text: "While you were away" }),
      item(3, "assistant", "text", { text: "Still checking pods...", narration: true }),
      { ...relayed(4, "Background sync"), queued: true },
      answer(5, "Deployment succeeded."),
    ], detachOpts).lines, []);
    expect(recapContinuation.activity).toHaveLength(0);
    expect(recapContinuation.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Deployment succeeded.")).toBe(true);

    // 18. New node fold with explicit owner_alert="none" may detach while legacy fold without it stays inline (F06).
    const verifiedFold = splitBackgroundActivity(projectChatLines([
      relayed(1, "Peer sync"),
      item(2, "assistant", "fold", {
        fold: { items: 2, tools: 1, thoughts: 0, tool_names: ["mcp__persona__ask_escalate"], owner_alert: "none", until: at(2), through_seq: 2, through_id: "i2" },
      }),
      answer(3, "Handled internally."),
    ], detachOpts).lines, []);
    expect(verifiedFold.activity).toHaveLength(1);
    expect(verifiedFold.timeline).toHaveLength(0);

    // 19. Sub-millisecond feed interval membership keeps cards before start inline (F14).
    const nsLines = projectChatLines([
      { ...relayed(1, "Routine"), ts: "2026-12-19T10:00:00.000222Z" },
      { ...answer(2, "Done."), ts: "2026-12-19T10:00:00.000333Z" },
      { ...mine(3, "Next owner msg"), ts: "2026-12-19T10:00:00.000555Z" },
    ], detachOpts).lines;
    const nsFeed: FeedItem[] = [
      { id: "before-subms", conversation: "main", kind: "routed", at: "2026-12-19T10:00:00.000111Z", body: { from: "assistant", summary: "Before start" } },
      { id: "inside-subms", conversation: "main", kind: "routed", at: "2026-12-19T10:00:00.000444Z", body: { from: "assistant", summary: "Inside round" } },
    ];
    const nsSplit = splitBackgroundActivity(nsLines, nsFeed);
    expect(nsSplit.timelineFeed.map((f) => f.id)).toEqual(["before-subms"]);
    expect(nsSplit.activity[0]?.feed.map((f) => f.id)).toEqual(["inside-subms"]);

    // 20. Default-off ownerVisibleBackgroundRound matches parent single-opening-input semantics (F15).
    const mixedDefault = projectChatLines([
      { ...relayed(1, "First relay"), id: "m2#0" },
      { ...item(1, "user", "text", { text: relayEnvelope('<persona-context kind="owner-request" message_id="m-2">\nQuoted\n</persona-context>\n') }), id: "m2#1", source: { kind: "conversation", title: "Lead" } },
      answer(2, "Handled."),
    ], defaultOpts).lines;
    expect(mixedDefault.some((l) => l.kind === "supervision")).toBe(true);

    // 21. Chained queued background inputs preserve an open owner exchange across multiple interruptions (R02).
    const chainedQueued = splitBackgroundActivity(projectChatLines([
      mine(1, "Investigate staging latency"),
      { ...scheduled(2, "patrol", "asked"), queued: true },
      { ...relayed(3, "Second queued relay"), queued: true },
      answer(4, "Latency root cause found."),
    ], detachOpts).lines, []);
    expect(chainedQueued.activity).toHaveLength(0);
    expect(chainedQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Latency root cause found.")).toBe(true);

    const chainedRecap = splitBackgroundActivity(projectChatLines([
      mine(1, "Run full audit"),
      { ...relayed(2, "Queued relay 1"), queued: true },
      item(3, "assistant", "recap", { text: "Progress recap" }),
      item(4, "assistant", "text", { text: "Still verifying...", narration: true }),
      { ...relayed(5, "Queued relay 2"), queued: true },
      answer(6, "Audit complete."),
    ], detachOpts).lines, []);
    expect(chainedRecap.activity).toHaveLength(0);
    expect(chainedRecap.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Audit complete.")).toBe(true);

    // Same-entry [patrol, owner] keeps the owner's own message visible as its own segment (never buried in injected rawInput).
    const patrolThenOwner = splitBackgroundActivity(projectChatLines([
      { ...scheduled(1, "patrol", "asked"), id: "co3#0" },
      { ...mine(1, "Owner urgent note"), id: "co3#1" },
      answer(2, "Addressed your urgent note."),
    ], detachOpts).lines, []);
    expect(patrolThenOwner.activity).toHaveLength(0);
    expect(patrolThenOwner.timeline.some((l) => l.kind === "segment" && l.seg.user?.text === "Owner urgent note")).toBe(true);
    expect(patrolThenOwner.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Addressed your urgent note.")).toBe(true);

    // 22. Partial mergeItems overlap over a legacy ask_escalate fold preserves ownerAlertAttempt so the round stays inline (R05).
    const legacyFoldItem = item(2, "assistant", "fold", {
      id: "fold:legacy-r05",
      fold: { items: 3, tools: 1, thoughts: 0, through_seq: 5, through_id: "i5", tool_names: ["mcp__persona__ask_escalate"] },
    });
    const mergedPartial = mergeItems([relayed(1, "Peer sync"), legacyFoldItem], [item(3, "assistant", "thinking", { text: "Step" }), answer(6, "Done.")]);
    const partialSplit = splitBackgroundActivity(projectChatLines(mergedPartial, detachOpts).lines, []);
    expect(partialSplit.activity).toHaveLength(0);
    expect(partialSplit.timeline).toHaveLength(1);

    // 23. Background activity drawer passes revealDetachedInputs so scheduled prompts remain expandable (R19).
    const drawerLines = chatLines([scheduled(1, "patrol", "asked"), answer(2, "All clear.")], {
      ...detachOpts,
      revealDetachedInputs: true,
    });
    const drawerRound = drawerLines.find((l) => l.kind === "supervision");
    expect(drawerRound?.kind).toBe("supervision");
    if (drawerRound?.kind === "supervision") {
      const segLine = drawerRound.lines.find((l) => l.kind === "segment");
      expect(segLine?.kind).toBe("segment");
      if (segLine?.kind === "segment") {
        expect(segLine.seg.user?.promptHidden).toBeFalsy();
        expect(segLine.seg.user?.revealInput).toBe(true);
      }
    }

    // 24. Non-injected conversation relay + same-entry owner question + queued routine relay keeps owner's answer inline (A02).
    const relayOwnerQueued = splitBackgroundActivity(projectChatLines([
      { ...relayed(1, "Routine peer update"), id: "r05#0" },
      { ...mine(1, "Owner follow-up question"), id: "r05#1" },
      { ...relayed(2, "Queued routine ping"), queued: true },
      answer(3, "Answered owner follow-up."),
    ], detachOpts).lines, []);
    expect(relayOwnerQueued.activity).toHaveLength(0);
    expect(relayOwnerQueued.timeline.some((l) => l.kind === "segment" && l.seg.user?.text === "Owner follow-up question")).toBe(true);
    expect(relayOwnerQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answered owner follow-up.")).toBe(true);

    // 25. Shorter replacement fold (2..6) over an alert-bearing/legacy fold (2..10) preserves inline visibility (A04).
    const wideAlertFold = item(2, "assistant", "fold", {
      id: "fold:2",
      fold: { items: 8, tools: 2, thoughts: 0, through_seq: 10, through_id: "i10", tool_names: ["mcp__persona__ask_escalate"], owner_alert: "attempt" },
    });
    const narrowCleanFold = item(2, "assistant", "fold", {
      id: "fold:2",
      fold: { items: 4, tools: 1, thoughts: 0, through_seq: 6, through_id: "i6", tool_names: ["Read"], owner_alert: "none" },
    });
    const surviving = withoutFolded([relayed(1, "Sync"), wideAlertFold], [narrowCleanFold]);
    const mergedNarrow = mergeItems(surviving, [narrowCleanFold, answer(11, "Done.")]);
    const narrowSplit = splitBackgroundActivity(projectChatLines(mergedNarrow, detachOpts).lines, []);
    expect(narrowSplit.activity).toHaveLength(0);
    expect(narrowSplit.timeline).toHaveLength(1);

    // 26. Unmarked patrol with array-wrapped quiet receipt stays inline under strictDetach (B06).
    const badQuietUse = call(2, "schedule_run_quiet", { summary: "ok" });
    const badQuietSplit = splitBackgroundActivity(projectChatLines([
      scheduled(1, "patrol"),
      badQuietUse,
      result(3, badQuietUse, '[{"quiet":true}]'),
      answer(4, "Done."),
    ], detachOpts).lines, []);
    expect(badQuietSplit.activity).toHaveLength(0);
    expect(badQuietSplit.timeline).toHaveLength(1);

    // 27. Queued routine relays after owner-quoted conversation relay or owner-subscribed patrol keep final answer inline (R03).
    const quotedThenQueued = splitBackgroundActivity(projectChatLines([
      item(1, "user", "text", {
        text: relayEnvelope("Quoted owner check"),
        source: { kind: "conversation", title: "Lead", owner_quoted: true },
      }),
      { ...relayed(2, "Queued routine ping"), queued: true },
      answer(3, "Answer to quoted owner check."),
    ], detachOpts).lines, []);
    expect(quotedThenQueued.activity).toHaveLength(0);
    expect(quotedThenQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answer to quoted owner check.")).toBe(true);

    const subscribedThenQueued = splitBackgroundActivity(projectChatLines([
      item(1, "user", "text", {
        text: "Subscribed patrol prompt",
        source: { kind: "patrol", title: "Alerts", push: "asked", owner_subscribed: true },
      }),
      { ...relayed(2, "Queued routine ping"), queued: true },
      answer(3, "Answer to subscribed patrol."),
    ], detachOpts).lines, []);
    expect(subscribedThenQueued.activity).toHaveLength(0);
    expect(subscribedThenQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answer to subscribed patrol.")).toBe(true);

    // 28. Owner-authored answered and non-assistant routed feed events stay in Main Chat during open-ended detached rounds (R04).
    const openDetached = projectChatLines([
      relayed(1, "Routine ping"),
      answer(2, "All clear."),
    ], detachOpts).lines;
    const ownerFeed: FeedItem[] = [
      { id: "owner-answered", conversation: "main", kind: "answered", at: at(3), body: { title: "Deploy?", choice: "Yes" } },
      { id: "owner-routed", conversation: "main", kind: "routed", at: at(4), body: { text: "Check logs too", machine_id: "m1", session_id: "s1" } },
      { id: "assistant-routed", conversation: "main", kind: "routed", at: at(5), body: { from: "assistant", text: "Auto rework note" } },
    ];
    const ownerFeedSplit = splitBackgroundActivity(openDetached, ownerFeed);
    expect(ownerFeedSplit.timelineFeed.map((f) => f.id)).toEqual(["owner-answered", "owner-routed"]);
    expect(ownerFeedSplit.activity[0]?.feed.map((f) => f.id)).toEqual(["assistant-routed"]);

    // 29. Fold replacement preserves owner-alert evidence across block shortening, 10->6->7, and partial real step -> shorter clean fold (R05).
    const blockAlertFold = item(2, "assistant", "fold", {
      id: "fold:block",
      fold: { items: 5, tools: 1, thoughts: 0, through_seq: 10, through_id: "i10#4", owner_alert: "attempt" },
    });
    const blockShorterFold = item(2, "assistant", "fold", {
      id: "fold:block",
      fold: { items: 2, tools: 1, thoughts: 0, through_seq: 10, through_id: "i10#1", owner_alert: "none" },
    });
    const blockMerged = mergeItems(withoutFolded([relayed(1, "Sync"), blockAlertFold], [blockShorterFold]), [blockShorterFold, answer(11, "Done.")]);
    expect(splitBackgroundActivity(projectChatLines(blockMerged, detachOpts).lines, []).activity).toHaveLength(0);

    // 10 -> 6 -> 7 (including distinct replacement fold ID on step 2):
    const foldStep2 = item(2, "assistant", "fold", {
      id: "fold:2-v2",
      fold: { items: 5, tools: 1, thoughts: 0, through_seq: 7, through_id: "i7", owner_alert: "none" },
    });
    const afterStep1 = mergeItems(withoutFolded([relayed(1, "Sync"), wideAlertFold], [narrowCleanFold]), [narrowCleanFold]);
    const afterStep2 = mergeItems(withoutFolded(afterStep1, [foldStep2]), [foldStep2, answer(11, "Done.")]);
    expect(splitBackgroundActivity(projectChatLines(afterStep2, detachOpts).lines, []).activity).toHaveLength(0);

    // Wide alert fold -> partial real step (seq=3) -> shorter clean fold (2..6):
    const partialRealStep = item(3, "assistant", "thinking", { text: "Inspecting" });
    const afterPartialReal = mergeItems([relayed(1, "Sync"), wideAlertFold], [partialRealStep]);
    const afterShorterClean = mergeItems(withoutFolded(afterPartialReal, [narrowCleanFold]), [narrowCleanFold, answer(11, "Done.")]);
    expect(splitBackgroundActivity(projectChatLines(afterShorterClean, detachOpts).lines, []).activity).toHaveLength(0);

    // 30. Clipped persona_tool_call envelope (zz_persona_clipped) stays inline in strictDetach (R06).
    const clippedCall = item(2, "assistant", "tool_use", {
      tool_use_id: "clip-1",
      tool_name: "mcp__persona__persona_tool_call",
      tool_input: { name: "ask_user", arguments: {}, zz_persona_clipped: { note: "clipped" } },
    });
    const clippedSplit = splitBackgroundActivity(projectChatLines([
      relayed(1, "Sync"),
      clippedCall,
      result(3, clippedCall, "failed", true),
      answer(4, "Done."),
    ], detachOpts).lines, []);
    expect(clippedSplit.activity).toHaveLength(0);
    expect(clippedSplit.timeline).toHaveLength(1);

    // 31. Contradictory quiet receipts (error / ok:false / status:error) never detach unmarked patrols (R15).
    for (const badReceipt of ['{"quiet":true,"error":"failed"}', '{"quiet":true,"ok":false}', '{"quiet":true,"status":"error"}']) {
      const qUse = call(2, "schedule_run_quiet", { summary: "ok" });
      const qSplit = splitBackgroundActivity(projectChatLines([
        scheduled(1, "patrol"),
        qUse,
        result(3, qUse, badReceipt),
        answer(4, "Done."),
      ], detachOpts).lines, []);
      expect(qSplit.activity, badReceipt).toHaveLength(0);
    }

    // 32. Parked task_review converted to owner consent stays fail-visible in both default Plan A fold and strictDetach (#36137).
    const parkedUse = call(2, "task_review", { verdict: "parked" });
    const parkedRes = result(3, parkedUse, "The owner was asked whether to postpone it.");
    const parkedItems = [relayed(1, "Review check"), parkedUse, parkedRes, answer(4, "Done.")];
    const parkedDefaultOff = projectChatLines(parkedItems, defaultOpts).lines;
    expect(parkedDefaultOff.some((l) => l.kind === "supervision")).toBe(false);
    const parkedStrict = splitBackgroundActivity(projectChatLines(parkedItems, detachOpts).lines, []);
    expect(parkedStrict.activity).toHaveLength(0);

    // 33. Reused tool_use_id across rounds cannot let Round 1 borrow Round 2's internal/quiet receipt (R19).
    const escRound1 = item(2, "assistant", "tool_use", { tool_use_id: "shared-id", tool_name: "mcp__persona__ask_escalate", tool_input: {} });
    const escRes1 = item(3, "user", "tool_result", { tool_use_id: "shared-id", text: "failed", is_error: true });
    const escRound2 = item(6, "assistant", "tool_use", { tool_use_id: "shared-id", tool_name: "mcp__persona__ask_escalate", tool_input: {} });
    const escRes2 = item(7, "user", "tool_result", { tool_use_id: "shared-id", text: '{"background":true}' });
    const reusedEsc = splitBackgroundActivity(projectChatLines([
      relayed(1, "Round 1"), escRound1, escRes1, answer(4, "Round 1 answer."),
      relayed(5, "Round 2"), escRound2, escRes2, answer(8, "Round 2 answer."),
    ], detachOpts).lines, []);
    expect(reusedEsc.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Round 1 answer.")).toBe(true);
    expect(reusedEsc.activity).toHaveLength(1);

    // 34. P1-05: Coalesced opening (routine relay + owner-quoted relay) or user-level supervision followed by
    // a queued routine relay keeps the final assistant answer inline in Main Chat.
    const coalescedOwnerPlusQueued = splitBackgroundActivity(projectChatLines([
      { ...relayed(1, "Routine update"), id: "e1#0" },
      { ...relayed(1, "Owner request"), id: "e1#1", source: { kind: "conversation", title: "Lead", owner_quoted: true } },
      { ...relayed(2, "Queued routine relay"), queued: true },
      answer(3, "Answer to the owner's quoted request."),
    ], detachOpts).lines, []);
    expect(coalescedOwnerPlusQueued.activity).toHaveLength(0);
    expect(coalescedOwnerPlusQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Answer to the owner's quoted request.")).toBe(true);

    const userSupPlusQueued = splitBackgroundActivity(projectChatLines([
      item(1, "user", "text", { text: "Important supervision", injected: { kind: "supervision", level: "user", title: "Needs decision", line: "Needs decision" } }),
      { ...relayed(2, "Queued routine relay"), queued: true },
      answer(3, "Follow-up answer to user supervision."),
    ], detachOpts).lines, []);
    expect(userSupPlusQueued.activity).toHaveLength(0);
    expect(userSupPlusQueued.timeline.some((l) => l.kind === "segment" && l.seg.answer?.text === "Follow-up answer to user supervision.")).toBe(true);

    // 35. P1-06 + Carbon P1-1: equal-seq folds without through_id never produce NaN, and partial suffix fold
    // replacement (2..10 -> real item 8 -> clean fold 7..10) preserves both owner_alert and supervision_user.
    const legacyNoThroughA: Item = {
      id: "fold-legacy-eq", seq: 2, ts: at(2), role: "assistant", kind: "fold",
      fold: { items: 4, tools: 2, thoughts: 0, through_seq: 6, supervision_user: true, owner_alert: "attempt" },
    };
    const legacyNoThroughB: Item = {
      id: "fold-legacy-eq", seq: 2, ts: at(2), role: "assistant", kind: "fold",
      fold: { items: 4, tools: 2, thoughts: 0, through_seq: 6, supervision_user: false, owner_alert: "none" },
    };
    const mergedLegacyEq = mergeItems([legacyNoThroughA], [legacyNoThroughB]);
    expect(mergedLegacyEq[0]?.fold?.supervision_user).toBe(true);
    expect(withoutFolded([legacyNoThroughA], [legacyNoThroughB])).toHaveLength(0);

    const wideSpanFold: Item = {
      id: "fold-2-10", seq: 2, ts: at(2), role: "assistant", kind: "fold",
      fold: { items: 8, tools: 4, thoughts: 1, through_seq: 10, supervision_user: true, owner_alert: "attempt" },
    };
    const realStep8: Item = { id: "step-8#0", seq: 8, ts: at(8), role: "assistant", kind: "thinking", text: "checking" };
    const cleanSuffixFold: Item = {
      id: "fold-7-10", seq: 7, ts: at(7), role: "assistant", kind: "fold",
      fold: { items: 4, tools: 1, thoughts: 1, through_seq: 10, supervision_user: false, owner_alert: "none" },
    };
    const afterPartialStep8 = mergeItems([wideSpanFold], [realStep8]);
    const afterSuffix = mergeItems(withoutFolded(afterPartialStep8, [cleanSuffixFold]), [cleanSuffixFold]);
    const preservedStep8 = afterSuffix.find((i) => i.id === "step-8#0");
    expect(preservedStep8?.ownerAlertAttempt).toBe(true);
    expect(preservedStep8?.supervisionUser).toBe(true);

    // 36. P1-07: incomplete durable task_review skeleton (stored.complete=false, no full_size), incomplete dispatcher
    // quiet call, and primitive string tool_input all fail visible without throwing.
    const skeletonReview = item(2, "assistant", "tool_use", {
      tool_use_id: "sk1", tool_name: "mcp__persona__task_review", stored: { complete: false },
    });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Sync"), skeletonReview, result(3, skeletonReview, '{"background":true}'), answer(4, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);
    const primReview = item(2, "assistant", "tool_use", {
      tool_use_id: "pr1", tool_name: "mcp__persona__task_review", tool_input: "primitive-string" as unknown as Record<string, unknown>,
    });
    expect(() => projectChatLines([relayed(1, "Sync"), primReview, result(3, primReview, "{}"), answer(4, "Done.")], detachOpts)).not.toThrow();
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Sync"), primReview, result(3, primReview, "{}"), answer(4, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);
    const incompleteQuietDisp = item(2, "assistant", "tool_use", {
      tool_use_id: "iq1", tool_name: "mcp__persona__persona_call", stored: { complete: false },
      tool_input: { name: "schedule_run_quiet", arguments: { summary: "ok" } },
    });
    expect(splitBackgroundActivity(projectChatLines([scheduled(1, "patrol"), incompleteQuietDisp, result(3, incompleteQuietDisp, '{"quiet":true}'), answer(4, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);

    // 37. P1-09: duplicate parked task_review receipts and overlapping open tool calls reusing tool_use_id stay inline.
    const dupParkedUse = call(2, "task_review", { verdict: "parked" });
    const dupParkedItems = [
      relayed(1, "Review"),
      dupParkedUse,
      item(3, "user", "tool_result", { tool_use_id: dupParkedUse.tool_use_id, text: "The owner was asked whether to postpone it." }),
      item(4, "user", "tool_result", { tool_use_id: dupParkedUse.tool_use_id, text: "The owner was asked whether to postpone it." }),
      answer(5, "Done."),
    ];
    expect(splitBackgroundActivity(projectChatLines(dupParkedItems, detachOpts).lines, []).activity).toHaveLength(0);

    const overlapCall1 = item(2, "assistant", "tool_use", { tool_use_id: "ov1", tool_name: "mcp__persona__ask_escalate", tool_input: {} });
    const overlapCall2 = item(3, "assistant", "tool_use", { tool_use_id: "ov1", tool_name: "Read", tool_input: {} });
    const overlapRes = item(4, "user", "tool_result", { tool_use_id: "ov1", text: '{"background":true}' });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Overlap"), overlapCall1, overlapCall2, overlapRes, answer(5, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);

    // 38. P1-11 + R9-04: unrecovered failed Bash or unrelated successful Bash command stays inline; identical retry detaches.
    const bashFailUse = item(2, "assistant", "tool_use", { tool_use_id: "b1", tool_name: "Bash", tool_input: { command: "deploy" } });
    const bashFailRes = item(3, "user", "tool_result", { tool_use_id: "b1", text: "exit 1", is_error: true });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Run check"), bashFailUse, bashFailRes], detachOpts).lines, []).activity).toHaveLength(0);
    const foldErrItem: Item = {
      id: "fold-err-1", seq: 2, ts: at(2), role: "assistant", kind: "fold",
      fold: { items: 2, tools: 1, thoughts: 0, errors: 1, through_seq: 3, owner_alert: "none" },
    };
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Run check"), foldErrItem], detachOpts).lines, []).activity).toHaveLength(0);
    // R9-04: unrelated Bash("cat logs.txt") does NOT recover failed Bash("deploy").
    const bashOtherUse = item(4, "assistant", "tool_use", { tool_use_id: "b-other", tool_name: "Bash", tool_input: { command: "cat logs.txt" } });
    const bashOtherRes = item(5, "user", "tool_result", { tool_use_id: "b-other", text: "log line" });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Run check"), bashFailUse, bashFailRes, bashOtherUse, bashOtherRes, answer(6, "Failed.")], detachOpts).lines, []).activity).toHaveLength(0);
    // Identical operation retry Bash("deploy") -> clean succeeds and detaches.
    const bashRetryUse = item(4, "assistant", "tool_use", { tool_use_id: "b2", tool_name: "Bash", tool_input: { command: "deploy" } });
    const bashRetryRes = item(5, "user", "tool_result", { tool_use_id: "b2", text: "ok" });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Run check"), bashFailUse, bashFailRes, bashRetryUse, bashRetryRes, answer(6, "Recovered.")], detachOpts).lines, []).activity).toHaveLength(1);

    // 39. P2-11: default-off splitBackgroundActivity preserves exact millisecond boundary parity.
    const subMsDefaultLines = projectChatLines([
      { ...relayed(1, "Routine"), ts: "2026-12-19T10:00:00.000500Z" },
      { ...answer(2, "Done."), ts: "2026-12-19T10:00:01.000000Z" },
    ], defaultOpts).lines;
    const subMsFeed: FeedItem[] = [
      { id: "same-ms-earlier-ns", conversation: "main", kind: "routed", at: "2026-12-19T10:00:00.000100Z", body: { from: "assistant", summary: "Same ms" } },
    ];
    const subMsDefaultSplit = splitBackgroundActivity(subMsDefaultLines, subMsFeed);
    expect(subMsDefaultSplit.activity[0]?.feed.map((f) => f.id)).toEqual(["same-ms-earlier-ns"]);

    // 40. B03: leading queued routine relay without a preceding background round stays inline.
    const leadingQueued = splitBackgroundActivity(projectChatLines([
      { ...relayed(1, "Truncated-page queued relay"), queued: true },
      answer(2, "Owner's final answer."),
    ], detachOpts).lines, []);
    expect(leadingQueued.activity).toHaveLength(0);
    expect(leadingQueued.timeline).toHaveLength(1);

    // 41. B05: split raw task_review(parked) + folded escalated receipt and unpaired parked review stay inline.
    const splitParkedUse = call(2, "task_review", { verdict: "parked" });
    const splitNotice = item(3, "assistant", "notice", { text: "Checkpoint" });
    const splitEscalatedFold: Item = {
      id: "fold-split-parked", seq: 4, ts: at(4), role: "assistant", kind: "fold",
      fold: { items: 3, tools: 1, thoughts: 0, through_seq: 6, owner_alert: "attempt" },
    };
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Sync"), splitParkedUse, splitNotice, splitEscalatedFold, answer(7, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Sync"), splitParkedUse, answer(3, "Done.")], detachOpts).lines, []).activity).toHaveLength(0);

    // 42. B06 + Carbon P2-1: failed Bash + unrelated Read stays inline; fold with unrecovered_error="none" detaches;
    // partial replacement of fold with errors=1 preserves unrecoveredError across merge.
    const unrelatedReadUse = item(4, "assistant", "tool_use", { tool_use_id: "rd-unrel", tool_name: "Read", tool_input: { path: "app.log" } });
    const unrelatedReadRes = item(5, "user", "tool_result", { tool_use_id: "rd-unrel", text: "error details" });
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Deploy"), bashFailUse, bashFailRes, unrelatedReadUse, unrelatedReadRes, answer(6, "Job failed.")], detachOpts).lines, []).activity).toHaveLength(0);
    const recoveredFoldItem: Item = {
      id: "fold-rec-1", seq: 2, ts: at(2), role: "assistant", kind: "fold",
      fold: { items: 4, tools: 2, thoughts: 0, errors: 1, through_seq: 5, owner_alert: "none", unrecovered_error: "none" },
    };
    expect(splitBackgroundActivity(projectChatLines([relayed(1, "Deploy"), recoveredFoldItem, answer(6, "Recovered.")], detachOpts).lines, []).activity).toHaveLength(1);
    const partialErrReplaced = mergeItems([relayed(1, "Deploy"), foldErrItem], [item(2, "assistant", "thinking", { text: "checking" }), answer(4, "Failed.")]);
    expect(splitBackgroundActivity(projectChatLines(partialErrReplaced, detachOpts).lines, []).activity).toHaveLength(0);

    // 43. B07: contradictory second schedule_run_quiet receipt stays inline under strictDetach.
    const q1 = call(2, "schedule_run_quiet", { summary: "ok" });
    const q2 = call(4, "schedule_run_quiet", { summary: "err" });
    expect(splitBackgroundActivity(projectChatLines([
      scheduled(1, "patrol"), q1, result(3, q1, '{"quiet":true}'), q2, result(5, q2, '{"quiet":true,"ok":false}'), answer(6, "Done."),
    ], detachOpts).lines, []).activity).toHaveLength(0);

    // 44. B11: incomplete durable opening input stays inline.
    expect(splitBackgroundActivity(projectChatLines([
      { ...relayed(1, "Truncated quote..."), stored: { complete: false } }, answer(2, "Done."),
    ], detachOpts).lines, []).activity).toHaveLength(0);

    // 45. M08: default-off multipart sourced m#0 + untagged m#1 stays one sourced segment. Under the Phase 3B
    // unified default fold (#35466) the routine relay collapses into one supervision group (the old substantive-reply
    // inline carve-out and fold_routine_relay_replies opt-in retired); the multipart entry remains a single segment
    // inside that group and both parts plus the answer stay replayable.
    const multipartDefault = projectChatLines([
      { ...relayed(1, "Part 1"), id: "mp1#0" },
      { id: "mp1#1", seq: 1, ts: at(1), role: "user", kind: "text", text: "Part 2 continuation" },
      answer(2, "Handled."),
    ], defaultOpts).lines;
    const multipartSupervision = multipartDefault.filter((l) => l.kind === "supervision");
    expect(multipartSupervision).toHaveLength(1);
    expect(multipartSupervision[0].lines.filter((l) => l.kind === "segment")).toHaveLength(1);
    const multipartJson = JSON.stringify(multipartSupervision);
    expect(multipartJson).toContain("Part 1");
    expect(multipartJson).toContain("Part 2 continuation");
    expect(multipartJson).toContain("Handled.");

    // 46. M10 + R9-17: owner starting an unrelated task after a completed detached relay stays in timelineFeed
    // both while open-ended AND after a subsequent owner message closes the relay's `until` interval.
    const ownerTaskAfterRelay = splitBackgroundActivity(openDetached, [
      { id: "owner-started-plan", conversation: "main", kind: "task", ref: "todo-earlier-1", at: at(10), body: { title: "Earlier plan" } },
    ]);
    expect(ownerTaskAfterRelay.timelineFeed.map((f) => f.id)).toEqual(["owner-started-plan"]);
    expect(ownerTaskAfterRelay.activity[0]?.feed).toHaveLength(0);
    const closedAfterOwner = projectChatLines([
      relayed(1, "Background relay"),
      answer(2, "Relay completed."),
      mine(12, "Any blockers?"),
      answer(13, "None."),
    ], detachOpts).lines;
    const ownerTaskClosedSplit = splitBackgroundActivity(closedAfterOwner, [
      { id: "owner-started-plan-closed", conversation: "main", kind: "task", ref: "todo-earlier-2", at: at(10), body: { title: "Earlier plan" } },
    ]);
    expect(ownerTaskClosedSplit.timelineFeed.map((f) => f.id)).toEqual(["owner-started-plan-closed"]);
    expect(ownerTaskClosedSplit.activity[0]?.feed).toHaveLength(0);

    // 47. R9-01: intervening tool_result inside a multipart owner+patrol entry keeps the entire entry inline.
    const multipartWithToolResult = splitBackgroundActivity(projectChatLines([
      { ...mine(10, "Private owner prompt"), id: "u-mix#0" },
      { id: "u-mix#1", seq: 10, ts: at(10), role: "user", kind: "tool_result", tool_use_id: "prev-1", text: "ok" },
      { ...scheduled(10, "patrol", "asked"), id: "u-mix#2" },
      answer(11, "Private owner answer."),
    ], detachOpts).lines, []);
    expect(multipartWithToolResult.activity).toHaveLength(0);
    expect(multipartWithToolResult.timeline.length).toBeGreaterThan(0);

    // 48. R9-03: task_review(verdict="rework") with ladder receipt ("started on the next model candidate" or TopOwner) stays inline.
    const reworkCall = call(2, "task_review", { todo_id: "td-1", verdict: "rework", note: "fix" });
    expect(splitBackgroundActivity(projectChatLines([
      relayed(1, "Review check"), reworkCall, result(3, reworkCall, "Rework round 3 of 3 is started on the next model candidate. When the agent stops again you get a 督办 message to review it again."), answer(4, "Done."),
    ], detachOpts).lines, []).activity).toHaveLength(0);

    // 49. R9-16: ordinary Bash output containing {"state":"open"} does not veto background detachment.
    const bashOpen = item(2, "assistant", "tool_use", { tool_use_id: "b-open", tool_name: "Bash", tool_input: { command: "gh pr view --json state" } });
    const bashOpenRes = item(3, "user", "tool_result", { tool_use_id: "b-open", text: '{"state":"open"}' });
    expect(splitBackgroundActivity(projectChatLines([
      relayed(1, "Routine PR check"), bashOpen, bashOpenRes, answer(4, "PR is open, nothing urgent."),
    ], detachOpts).lines, []).activity).toHaveLength(1);
  });
});
