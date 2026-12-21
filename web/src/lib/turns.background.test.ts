import { describe, expect, it } from "vitest";
import { needsYouBySupervisor, type NeedsYouItem } from "./assistant-entries";
import { foldsBackgroundRounds, relayNeedsAttention } from "./background-fold";
import { chatLines, type ChatLine } from "./turns";
import type { Todo } from "./todos";
import type { Item, Session } from "./types";

// Background rounds in the main conversation (#4314, docs/assistant/assistant.md "Background rounds").

const source = (meta: Record<string, string>) => `<persona-context kind="message-source">${JSON.stringify(meta)}</persona-context>\n`;
const relayed = (seq: number, text = "Check the fictional release notes."): Item => ({
  id: `u${seq}#0`, seq, role: "user", kind: "text", text: source({ kind: "conversation", conversation_id: "side-1", title: "Release desk" }) + text,
});
const scheduled = (seq: number, state: "daily" | "once" = "daily"): Item => ({
  id: `u${seq}#0`, seq, role: "user", kind: "text", text: "Fictional scheduled prompt: read every inbox and summarize it.",
  injected: { kind: "followup", state, title: "Morning brief", line: "Scheduled task “Morning brief” started", detail: "Read every inbox and summarize it." },
  source: { kind: state === "daily" ? "patrol" : "followup", title: "Morning brief" },
});
const mine = (seq: number, text = "A real request", extra: Partial<Item> = {}): Item => ({ id: `m${seq}#0`, seq, role: "user", kind: "text", text, client_msg_id: `c${seq}`, ...extra });
const answer = (seq: number, text = "Done."): Item => ({ id: `a${seq}#0`, seq, role: "assistant", kind: "text", text });
const narration = (seq: number): Item => ({ ...answer(seq, "Checking."), narration: true });
const call = (seq: number, name: string, tool_input: Record<string, unknown> = {}): Item => ({ id: `t${seq}#0`, seq, role: "assistant", kind: "tool_use", tool_use_id: `call${seq}`, tool_name: name, tool_input });
const result = (seq: number, use: Item, text = "ok", is_error = false): Item => ({ id: `r${seq}#0`, seq, role: "user", kind: "tool_result", tool_use_id: use.tool_use_id, text, is_error });

const on = { background: true };
const kinds = (lines: ChatLine[]) => lines.map((l) => l.kind);
const users = (lines: ChatLine[]) => lines.flatMap((l) => l.kind === "segment" ? [l.seg.user] : l.kind === "supervision" ? l.lines.flatMap((c) => c.kind === "segment" ? [c.seg.user] : []) : []);

describe("background rounds in the main conversation", () => {
  it("folds a supervisor's conversation_send round into one line that keeps its whole transcript", () => {
    const read = call(2, "Read");
    const lines = chatLines([relayed(1), read, result(3, read), narration(4), mine(5), answer(6)], on);
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
    const fold = lines[0];
    expect(fold.kind === "supervision" && fold.source).toMatchObject({ kind: "conversation", title: "Release desk" });
    // opening it shows everything, the supervisor's message included (super rule 2.4)
    expect(fold.kind === "supervision" && fold.lines.flatMap((l) => l.kind === "segment" ? [l.seg.user?.text, l.seg.answer?.text ?? l.seg.steps.length] : [])).toContain("Check the fictional release notes.");
    expect(lines[1].kind === "segment" && lines[1].seg.user?.client_msg_id).toBe("c5");
    // opened, the input is its source block, not the raw model input with its metadata
    expect(users([fold])[0]?.sourceInTrace).toBe(true);
  });

  it("folds a scheduled task's and a follow-up's round and never shows their prompt", () => {
    for (const state of ["daily", "once"] as const) {
      const lines = chatLines([scheduled(1, state), answer(2, " \n ")], on);
      expect(kinds(lines)).toEqual(["supervision"]);
      const [user] = users(lines);
      expect(user?.promptHidden).toBe(true);
      expect(user?.text).toBe("Scheduled task “Morning brief” started");
    }
  });

  it("folds an internal PR notice with its source and keeps the next queued owner message separate", () => {
    const text = 'The delivery PR for the closed task "Release" was merged: https://github.com/example/app/pull/7';
    const notice: Item = { id: "notice#0", seq: 1, role: "user", kind: "text", text: source({ kind: "notice" }) + text };
    const next = mine(3, "Review the change log", { queued: true });
    const lines = chatLines([notice, { ...answer(2, "No response requested."), kind: "thinking" }, next, answer(4)], on);
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
    expect(lines[0]).toMatchObject({ source: { kind: "notice" } });
    expect(users(lines)).toMatchObject([
      { text, source: { kind: "notice" }, contexts: [], sourceInTrace: true },
      { text: next.text, client_msg_id: next.client_msg_id },
    ]);
    expect(users(chatLines([notice], { main: true }))[0]).toMatchObject({ text, source: { kind: "notice" } });
  });

  it("preserves an actionable notice's user-facing reply", () => {
    const notice: Item = { id: "notice#0", seq: 1, role: "user", kind: "text", text: "The delivery PR has a merge conflict.", source: { kind: "notice" } };
    const tell = call(2, "notify_user");
    expect(kinds(chatLines([notice, tell, result(3, tell)], on))).toEqual(["segment"]);
  });

  it("folds scheduled runs under the default fold but keeps their final reply replayable", () => {
    for (const input of [scheduled(1, "daily"), scheduled(1, "once")]) {
      const reply = answer(2, "The new release is ready.");
      const [line] = chatLines([input, reply], on);
      // Phase 3B converges main and direction conversations onto one default fold: the scheduled round collapses into
      // the background group, while its substantive reply stays inside the group and is reachable when expanded.
      expect(line.kind).toBe("supervision");
      expect(line.kind === "supervision" && line.foldCategory).toBe("patrol");
      expect(line.kind === "supervision" && line.lines.flatMap((child) => child.kind === "segment" ? [child.seg.answer] : [])).toContainEqual(reply);
      expect(users([line])[0]?.promptHidden).toBe(true);
    }
  });

  it("folds a nonempty routine relay reply by default; background off keeps it visible", () => {
    const reply = answer(2, "The delegated check finished.");
    const items = [relayed(1), reply];
    const [line] = chatLines(items, { background: true });
    expect(line.kind).toBe("supervision");
    expect(kinds(chatLines(items, { background: false }))).toEqual(["segment"]);
    const direct = answer(4, "Here is your requested result.");
    const withPendingRelay = chatLines([...items, mine(3), direct, relayed(5)], { background: true });
    expect(withPendingRelay.some((l) => l.kind === "segment" && l.seg.answer === direct)).toBe(true);
  });

  it("also folds a routine relay on the older main path (push grading off), since relay folding is now default", () => {
    const reply = answer(2, "The delegated check finished.");
    // Main + background + pushGrading off: the full-caliber category set stays off, but a routine conversation
    // relay is still a quiet background round and collapses via the long-standing relay path.
    expect(kinds(chatLines([relayed(1), reply], { background: true, main: true, pushGrading: false }))).toEqual(["supervision"]);
  });

  it("keeps the latest failed or blocked reply visible without opening older routine replies", () => {
    const completed = [relayed(1), answer(2, "First result"), relayed(3), answer(4, "Second result")];
    const lines = chatLines([...completed, relayed(5)], { ...on, latestReplyNeedsAttention: true });
    expect(kinds(lines)).toEqual(["supervision", "segment", "supervision"]);
    expect(lines[1].kind === "segment" && lines[1].seg.answer?.id).toBe(completed[3].id);
  });

  it.each([{ awaits_reply: true }, { turn_error_kind: "model_refusal" }, { status: "blocked" }, { status: "interrupted" }])(
    "keeps a reported question or failure outside the quiet relay %#", (fields) => {
      const reply = answer(2, "Please choose the next step.");
      const session = { status: "done", ...fields } as Session;
      const lines = chatLines([relayed(1), reply], { ...on, latestReplyNeedsAttention: relayNeedsAttention(session) });
      expect(lines.some((line) => line.kind === "segment" && line.seg.answer?.id === reply.id)).toBe(true);
    },
  );


  it("keeps a host-failed relay on main even with a successful silent receipt", () => {
    const finish = call(2, "mcp__persona__supervision_finish");
    const receipt = result(3, finish, '{"visibility":"silent"}');
    const reply = answer(4, "The host reported a failure after this reply.");
    const items = [relayed(1), finish, receipt, reply];
    const session = { status: "done", failure_reason: "The host stopped the turn on an error." } as Session;
    const visible = chatLines(items, { ...on, main: true, latestReplyNeedsAttention: Boolean(session.failure_reason || relayNeedsAttention(session)) });
    expect(kinds(visible)).toEqual(["segment"]);
    expect(visible[0]).not.toMatchObject({ activity: true });

    // Without an attention signal, the same canonical silent round still belongs in Background activity.
    const ordinary = chatLines(items, { ...on, main: true });
    expect(ordinary[0]).toMatchObject({ kind: "supervision", activity: true });
  });

  it("shows a cut-off API error as its usual error card even with routine folding enabled", () => {
    expect(kinds(chatLines([relayed(1), answer(2, "API Error: 529 overloaded")], on))).toContain("apiError");
  });

  it("keeps a routine main-conversation relay reply folded and replayable", () => {
    const reply = answer(2, "The delegated check finished.");
    const [line] = chatLines([relayed(1), reply], on);
    expect(line.kind).toBe("supervision");
    expect(line.kind === "supervision" && line.lines.flatMap((child) => child.kind === "segment" ? [child.seg.answer] : [])).toContainEqual(reply);
    // Direction conversations use the same default fold after the Phase 3B convergence (no legacy/focused/full mode):
    // the relay collapses too and its reply stays replayable inside the group.
    const [direction] = chatLines([relayed(1), reply], { background: true, main: false });
    expect(direction.kind).toBe("supervision");
    expect(direction.kind === "supervision" && direction.lines.flatMap((child) => child.kind === "segment" ? [child.seg.answer] : [])).toContainEqual(reply);
  });

  it("marks only an explicitly promoted main relay input for full source folding", () => {
    const ask = call(2, "mcp__persona__ask_user", { question: "Send the brief?" });
    const items = [relayed(1), ask, result(3, ask, "Yes"), answer(4)];
    const [promoted] = chatLines(items, { ...on, main: true });
    expect(promoted.kind).toBe("segment");
    expect(users([promoted])[0]?.promotedRelay).toBe(true);
    expect(promoted.kind === "segment" && promoted.seg.answer).toEqual(items[3]);
    expect(promoted.kind === "segment" && promoted.seg.steps.some((step) => step.kind === "tool" && step.use === ask)).toBe(true);

    const [pending] = chatLines([relayed(1), ask], { ...on, main: true, live: true });
    expect(pending.kind).toBe("segment");
    expect(users([pending])[0]?.promotedRelay).toBe(true);

    // Ordinary visible replies, main switch-off rounds, quiet rounds, and owner input keep their existing rules.
    const [ordinary] = chatLines([relayed(1), answer(2)], { background: true, main: true });
    expect(users([ordinary])[0]?.promotedRelay).toBeUndefined();
    // Direction conversations render automated inputs as compact strips by default (the former Focused treatment is now
    // the unified default). That is the compactAutomated strip marker, distinct from the main inline-promotion path.
    const [leader] = chatLines(items, { background: true, main: false });
    expect(users([leader])[0]?.compactAutomated).toBe(true);
    const [off] = chatLines(items, { main: true });
    expect(users([off])[0]?.promotedRelay).toBeUndefined();
    const [quiet] = chatLines([relayed(1)], { ...on, main: true });
    expect(quiet.kind).toBe("supervision");
    expect(users([quiet])[0]?.promotedRelay).toBeUndefined();
    const [own] = chatLines([mine(1), answer(2)], { ...on, main: true });
    expect(users([own])[0]?.promotedRelay).toBeUndefined();
  });

  it("keeps an active ask_user round shown and collapses a settled one, with its prompt hidden", () => {
    const ask = call(2, "mcp__persona__ask_user", { question: "Send the brief?" });
    // A settled ask_user (the owner already answered) collapses into the settled-approval background group by default;
    // the scheduled prompt stays hidden and the full exchange remains replayable inside the group.
    const lines = chatLines([scheduled(1), ask, result(3, ask, "Yes"), answer(4)], on);
    expect(kinds(lines)).toEqual(["supervision"]);
    expect(lines[0].kind === "supervision" && lines[0].foldCategory).toBe("settled_approval");
    expect(users(lines)[0]?.promptHidden).toBe(true);
    const tell = call(2, "notify_user");
    expect(kinds(chatLines([relayed(1), tell, result(3, tell), answer(4)], on))).toEqual(["segment"]);
    // a pending ask_user while it runs stays visible too
    expect(kinds(chatLines([relayed(1), ask], { ...on, live: true }))).toEqual(["segment"]);
    // a failed ask_user does not promote the round
    expect(kinds(chatLines([relayed(1), ask, result(3, ask, "error", true)], on))).toEqual(["supervision"]);
  });

  it("folds autonomous accepted task_review closeouts while keeping owner-facing verdicts visible (#36137)", () => {
    const autonomousAccepted = call(2, "task_review", { verdict: "accepted" });
    expect(kinds(chatLines([relayed(1), autonomousAccepted, result(3, autonomousAccepted), answer(4)], on))).toEqual(["supervision"]);
    const userCheck = call(2, "task_review", { verdict: "accepted", user_check: true });
    expect(kinds(chatLines([relayed(1), userCheck, result(3, userCheck), answer(4)], on))).toEqual(["segment"]);
    const needsUser = call(2, "task_review", { verdict: "needs_user" });
    expect(kinds(chatLines([relayed(1), needsUser, result(3, needsUser), answer(4)], on))).toEqual(["segment"]);
    const escalated = call(2, "task_review", { verdict: "parked" });
    expect(kinds(chatLines([relayed(1), escalated, result(3, escalated, "The owner was asked whether to postpone it."), answer(4)], on))).toEqual(["segment"]);
  });

  it("changes nothing with the switch off or outside the main conversation", () => {
    const items = [relayed(1), answer(2), scheduled(3), answer(4), mine(5), answer(6)];
    const off = chatLines(items);
    expect(kinds(off)).toEqual(["segment", "segment", "segment"]);
    expect(users(off).some((u) => u?.promptHidden)).toBe(false);
    expect(chatLines(items, { background: false })).toEqual(off);
  });

  it("keeps Persona continuing the user's own work shown: a usage-limit continuation, a wake-up, an untitled follow-up", () => {
    const question = mine(1, "Summarize the fictional report");
    const continued = (seq: number, injected?: Item["injected"]): Item => ({ id: `u${seq}#0`, seq, role: "user", kind: "text", text: "Continue where you stopped.", injected, source: { kind: "followup", ...(injected?.title ? { title: injected.title } : {}) } });
    for (const input of [
      continued(3, { kind: "followup", state: "limit_continue", line: "The usage limit reset; Persona continues" }),
      continued(3, { kind: "followup", state: "wake", title: "the fictional build", line: "Woken for the fictional build" }),
      continued(3),
    ]) {
      const lines = chatLines([question, answer(2, "Starting."), input, answer(4, "The final summary.")], on);
      expect(kinds(lines)).not.toContain("supervision");
    }
  });

  it("keeps a queued real message out of a background round", () => {
    const lines = chatLines([scheduled(1), narration(2), mine(3, "Also check the calendar", { queued: true }), answer(4)], on);
    expect(kinds(lines)).toEqual(["supervision", "segment"]);
  });

  it("keeps user rounds shown and quiet supervision folded", () => {
    expect(kinds(chatLines([mine(1), answer(2)], on))).toEqual(["segment"]);
    const supervise: Item = { id: "s1#0", seq: 1, role: "user", kind: "text", text: "x", injected: { kind: "system", state: "supervise", level: "triage", line: "Check tasks" } };
    const [fold] = chatLines([supervise], on);
    expect(fold.kind === "supervision" && fold.source).toBeUndefined();
  });

  it("a leader conversation folds the same rounds the main chat does (#6595)", () => {
    // the gate the chat view uses: a leader id with the switch on enables the same background option
    const info = { machine_id: "m1", main: "main", leaders: ["lead-1"], main_background_folded: true };
    expect(foldsBackgroundRounds("lead-1", info)).toBe(true);
    expect(foldsBackgroundRounds("side-2", info)).toBe(false);
    // with that option the leader's patrol / relayed rounds fold, the owner's exchange stays open
    const items = [relayed(1), narration(2), scheduled(3), narration(4), mine(5), answer(6)];
    expect(kinds(chatLines(items, { background: foldsBackgroundRounds("lead-1", info) }))).toEqual(["supervision", "supervision", "segment"]);
    // a non-leader side chat keeps every round
    expect(kinds(chatLines(items, { background: foldsBackgroundRounds("side-2", info) }))).toEqual(["segment", "segment", "segment"]);
  });
});

describe("Needs you by supervisor", () => {
  const todo = (id: string, origin?: string): Todo => ({ id, title: id, origin, created_at: "2026-11-10T09:00:00Z", updated_at: "2026-11-10T09:00:00Z" });
  const task = (id: string, origin?: string): NeedsYouItem => ({ kind: "task", key: `task:${id}`, todo: todo(id, origin), status: "needs_you", asks: [], countsOpen: true });
  const plan: NeedsYouItem = { kind: "plan", key: "plan:p1", plan: { id: "p1", conversation: "main", state: "open", created_at: "2026-11-10T09:00:00Z", tasks: [] } as never };

  it("groups rows under the conversation that supervises them, this one first, rows and count unchanged", () => {
    const items = [task("a", "side-1"), task("b", "main"), plan, task("c", "side-2"), task("d", "side-1"), task("e")];
    const groups = needsYouBySupervisor(items, "main");
    expect(groups.map((g) => [g.supervisor, g.items.map((i) => i.key)])).toEqual([
      ["main", ["task:b", "plan:p1", "task:e"]],
      ["side-1", ["task:a", "task:d"]],
      ["side-2", ["task:c"]],
    ]);
    expect(groups.flatMap((g) => g.items).length).toBe(items.length);
  });

  it("is one group when every row is this conversation's", () => {
    const items = [task("a", "main"), plan];
    expect(needsYouBySupervisor(items, "main")).toEqual([{ supervisor: "main", items }]);
    expect(needsYouBySupervisor([], "main")).toEqual([{ supervisor: "main", items: [] }]);
  });
});
