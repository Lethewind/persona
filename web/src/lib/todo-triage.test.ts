// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import type { Interaction, Session } from "./types";
import { acceptedAtRest, makeSessionLookup, shownStatus, todoRank, todoStatus, todoStatusLabel, type Todo } from "./todos";
import { stateName } from "./state-labels";
import { decisionDismissed, type Supervision } from "./supervision";
import { checkCount, checklist, reviewBadge } from "./supervision-more";
import { countsAsOpen, finishedAt, FOLDED_SECTIONS, lastActivity, ownerNeeds, relatedKeys, sectionStartsFolded, SHELVE_AFTER_MS, supersededFailedStarts, supersededFailedStartTargets, todoBucket, TRIAGE_SECTIONS, triage, triageTodos, waitingForMerge, workIdentityKeys } from "./todo-triage";
import { seenCanFile } from "./todo-details";
import { resetRestoredCache, restoreTodo } from "./todo-restore";

const NOW = Date.parse("2026-11-10T12:00:00Z");
const hoursAgo = (h: number) => new Date(NOW - h * 3600_000).toISOString();

const session = (sid: string, state: Session["state"], updatedHoursAgo = 1, patch: Partial<Session> = {}): Session =>
  ({ machine_id: "m", session_id: sid, state, status: state === "working" ? "working" : "idle", updated_at: hoursAgo(updatedHoursAgo), ...patch }) as Session;

const agent = (sid: string) => ({ machine_id: "m", session_id: sid, linked_at: hoursAgo(200) });

const todo = (id: string, patch: Partial<Todo> = {}): Todo => ({
  id,
  title: id,
  created_at: hoursAgo(300),
  updated_at: hoursAgo(1),
  done_at: null,
  agents: [],
  origin: "conv",
  ...patch,
});

/** An accepted task the hub reopened when its agent was sent more work: eight criteria, the review judged five. */
const acceptedReopened = (): Supervision => {
  const when = ["c1", "c2", "c3", "c4", "c5", "c6", "c7", "c8"];
  return {
    supervisor: "conv",
    done_when: when,
    state: "accepted",
    round: 1,
    reviews: [{ at: hoursAgo(5), verdict: "accepted", checks: when.slice(0, 5).map((criterion) => ({ criterion, met: true })) }],
  };
};

describe("triage (docs/assistant/todo-status-sop.md, decision table)", () => {
  const lookup = makeSessionLookup([
    session("ask", "needs_you"),
    session("run", "working"),
    session("unseen", "unread"),
    session("background", "idle", 1, { background_working: true, background_tasks_count: 1 }),
    session("idle", "idle", 2),
    session("old", "idle", 100),
  ]);
  const at = (td: Todo) => triage(td, lookup, NOW);

  it("an agent asking is Waiting on you, whatever else holds", () => {
    expect(at(todo("t", { agents: [agent("ask"), agent("run")] }))).toMatchObject({ section: "waiting", rule: "agent_asks" });
  });

  it("a decision for the owner is Waiting on you", () => {
    expect(at(todo("t", { agents: [agent("idle")], supervision: { supervisor: "c", state: "needs_user" } })).rule).toBe("owner_decides");
    expect(at(todo("t", { ask: { outcome: "decide", verdict: "v", asked_at: hoursAgo(1) } })).section).toBe("waiting");
  });

  it("a parked task's exact pending interaction is Waiting on you until that card resolves", () => {
    const ix = { id: "ix-owner", machine_id: "m", session_id: "worker", kind: "question", created_at: hoursAgo(1) } as Interaction;
    const td = todo("linked", {
      agents: [{ ...agent("worker"), released_at: hoursAgo(0) }],
      supervision: {
        supervisor: "conv", state: "parked",
        parked: { reason: "Owner permission", waiting_on: "external_event", until: hoursAgo(-4), count: 1,
          evidence: { kind: "external_event", target: "Read-only permission", wake: "The owner answers", interaction_id: ix.id } },
      },
    });
    const authoritative = { ...td, view: { phase: "needs_you", section: "needs_you", reason: "agent_asks", rank: 0,
      asks: [{ id: "run:worker", kind: "question", home: "run", interaction: ix.id }] } } as Todo;
    expect(triage(authoritative, makeSessionLookup([session("worker", "idle")]), NOW)).toMatchObject({ section: "waiting", rule: "agent_asks" });
    expect(triage(authoritative, makeSessionLookup([session("worker", "idle")], [ix]), NOW)).toMatchObject({ section: "waiting", rule: "agent_asks" });
    // A stale owner-ask view must not survive the current pending list saying the card resolved.
    expect(triage(authoritative, makeSessionLookup([session("worker", "idle")], []), NOW)).toMatchObject({ section: "parked", rule: "parked" });
    expect(triage(td, makeSessionLookup([session("worker", "idle")]), NOW)).toMatchObject({ section: "parked", rule: "parked" });
  });

  it.each([false, true])("keeps a stopped parked task unfinished (seen: %s)", (seen) => {
    const td = todo("parked", {
      agents: [agent("unseen")],
      seen_at: seen ? hoursAgo(0) : undefined,
      supervision: {
        supervisor: "conv",
        state: "parked",
        parked: { reason: "Waiting for another team", waiting_on: "someone_else", until: hoursAgo(-12), count: 1 },
      },
    });
    expect(at(td)).toMatchObject({ section: "parked", rule: "parked" });
    expect(todoBucket(td, lookup, NOW)).toBe("open");
    const result = triageTodos([td], lookup, NOW);
    expect(result.todoCounts.parked).toBe(1);
    expect(result.open).toBe(1);
    expect(result.shelved).toBe(0);
    expect(result.finished).toBe(0);
    expect(result.sections.done).toEqual([]);
  });

  it("an expired park stays open for review rather than filing a seen turn as done", () => {
    const td = todo("expired", {
      agents: [agent("unseen")], seen_at: hoursAgo(0),
      supervision: { supervisor: "conv", state: "parked", parked: { reason: "Check again", waiting_on: "date", until: hoursAgo(1), count: 1 } },
    });
    expect(at(td)).toMatchObject({ section: "parked", rule: "parked" });
    expect(todoBucket(td, lookup, NOW)).toBe("open");
  });

  it("real activity or an explicit close takes precedence over a parked review", () => {
    const supervision: Supervision = {
      supervisor: "conv", state: "parked",
      parked: { reason: "Waiting for another team", waiting_on: "someone_else", until: hoursAgo(-12), count: 1 },
    };
    expect(at(todo("running", { supervision, agents: [agent("run")] })).section).toBe("working");
    expect(at(todo("asking", { supervision, agents: [agent("ask")] })).section).toBe("waiting");
    expect(at(todo("closed", { supervision, done_at: hoursAgo(30) })).section).toBe("done");
    expect(at(todo("old", { supervision, updated_at: hoursAgo(100), seen_at: hoursAgo(0) })).section).toBe("parked");
  });

  it("keeps a timed recheck with another agent still working in Working", () => {
    const td = todo("recheck", {
      agents: [agent("unseen"), agent("run")],
      supervision: {
        supervisor: "conv", state: "parked",
        parked: { reason: "Check background work", waiting_on: "date", until: hoursAgo(-1), count: 1 },
      },
    });
    expect(at(td)).toMatchObject({ section: "working", rule: "agent_running" });
  });

  it("keeps background work in Working without releasing a quiet date wait", () => {
    const supervision: Supervision = {
      supervisor: "conv", state: "parked",
      parked: { reason: "Check background work", waiting_on: "date", until: hoursAgo(-1), count: 1 },
    };
    expect(at(todo("background", { supervision, agents: [agent("background")] }))).toMatchObject({ section: "working", rule: "agent_running" });
    expect(at(todo("quiet", { supervision, agents: [agent("idle")] }))).toMatchObject({ section: "parked", rule: "parked" });
    const pr_url = "https://example.com/pull/7";
    const pr_status = { url: pr_url, state: "open" as const, draft: false, review: "pending" as const, checks: "pending" as const, conflicts: false, checked_at: new Date(NOW).toISOString() };
    expect(at(todo("background-pr", { supervision, agents: [agent("background")], pr_url, pr_status }))).toMatchObject({ section: "working", rule: "agent_running" });
  });

  it("does not count a failed agent binding as active work", () => {
    const failed = { ...agent("run"), start_error: "The process did not start" };
    const td = todo("failed-binding", {
      agents: [failed],
      supervision: {
        supervisor: "conv", state: "parked",
        parked: { reason: "Check background work", waiting_on: "date", until: hoursAgo(-1), count: 1 },
      },
    });
    expect(at(td)).toMatchObject({ section: "parked", rule: "parked" });
  });

  it("a deployed to-do's Please verify, or a done conclusion, is Just finished: the supervisor accepts it, not the owner", () => {
    const idle = { agents: [agent("idle")] };
    expect(at(todo("t", { ...idle, ask: { verdict: "done, deployed: verify below", asked_at: hoursAgo(1) } }))).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    expect(at(todo("t", { ...idle, ask: { outcome: "done", verdict: "done", asked_at: hoursAgo(1) } })).section).toBe("just_done");
  });

  it("an agent running is Working, even on an old to-do", () => {
    expect(at(todo("t", { updated_at: hoursAgo(400), agents: [agent("run")] }))).toMatchObject({ section: "working", rule: "agent_running" });
  });

  it("a closed to-do is immediately Done", () => {
    expect(at(todo("t", { done_at: hoursAgo(3) })).section).toBe("done");
    expect(at(todo("t", { done_at: hoursAgo(30), updated_at: hoursAgo(30) })).section).toBe("done");
  });

  it("keeps an ordinarily closed to-do Done while its linked session has background work", () => {
    const td = todo("closed-background", { done_at: hoursAgo(3), agents: [agent("background")] });
    expect(at(td)).toMatchObject({ section: "done", rule: "closed" });
  });

  it("an accepted task reopened by more work is finished, not Follow up", () => {
    const td = todo("t", { agents: [agent("idle")], reopened_at: hoursAgo(4), supervision: acceptedReopened() });
    expect(at(td)).toMatchObject({ section: "done", rule: "accepted" });
    expect(todoStatusLabel(td, todoStatus(td, lookup))).toBe("已验收");
    expect(reviewBadge(td)?.tone).toBe("green");
  });

  it.each(["decide", "cannot"] as const)("an accepted task with a %s ask still waits for the owner", (outcome) => {
    const td = todo("t", { agents: [agent("idle")], supervision: acceptedReopened(),
      ask: { outcome, verdict: "Choose the rollout", asked_at: hoursAgo(1) } });
    const status = todoStatus(td, lookup);
    expect(at(td)).toMatchObject({ section: "waiting", rule: "owner_decides" });
    expect(acceptedAtRest(td, status)).toBe(false);
    expect(shownStatus(td, status)).toBe("needs_you");
    expect(todoStatusLabel(td, status)).toBe(stateName("needs_you"));
    expect(todoRank(td, status)).toBe(0);
  });

  it.each(["decide", "cannot"] as const)("an accepted task with a dismissed %s ask reads accepted again", (outcome) => {
    const supervision = acceptedReopened();
    const reviewAt = supervision.reviews?.at(-1)?.at;
    expect(reviewAt).toBeDefined();
    const td = todo("t", { agents: [agent("idle")], supervision,
      ask: { outcome, verdict: "Choose the rollout", asked_at: hoursAgo(1) },
      decision_review: { review_at: reviewAt!, dismissal_id: "dismiss-current-round" } });
    const status = todoStatus(td, lookup);
    expect(decisionDismissed(td)).toBe(true);
    expect(at(td)).toMatchObject({ section: "done", rule: "accepted" });
    expect(acceptedAtRest(td, status)).toBe(true);
    expect(shownStatus(td, status)).toBe("done");
    expect(todoStatusLabel(td, status)).toBe("已验收");
    expect(todoRank(td, status)).toBe(8);
  });
  it("an accepted concern stays open in its status words and tone too", () => {
    const td = todo("concern", { kind: "concern", supervision: acceptedReopened() });
    const status = todoStatus(td, lookup);
    expect(at(td)).toMatchObject({ section: "other", rule: "rest" });
    expect(status).toBe("not_started");
    expect(shownStatus(td, status)).toBe("not_started");
    expect(todoStatusLabel(td, status)).toBe("跟进中");
  });

  it("an accepted task whose agent runs again is Working", () => {
    expect(at(todo("t", { agents: [agent("run")], supervision: acceptedReopened() })).section).toBe("working");
  });

  it("keeps accepted and deployed tasks settled when only the new active signals are present", () => {
    expect(at(todo("accepted-background", { agents: [agent("background")], supervision: acceptedReopened() }))).toMatchObject({ section: "done", rule: "accepted" });
    const deployed = todo("deployed-background", { agents: [agent("background")], delivery: { state: "live", at: hoursAgo(2) } });
    expect(at(deployed)).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    expect(todoBucket(deployed, lookup, NOW)).toBe("open");
  });

  it("a live delivery stays awaiting review until accepted", () => {
    const recent = todo("t", { delivery: { state: "live", at: hoursAgo(2) } });
    expect(at(recent)).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    expect(todoBucket(recent, lookup, NOW)).toBe("open");
    const old = todo("t", { updated_at: hoursAgo(300), delivery: { state: "live", at: hoursAgo(300) } });
    expect(at(old)).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    expect(todoBucket(old, lookup, NOW)).toBe("open");
  });

  it("a finished turn nobody saw is Just finished", () => {
    expect(at(todo("t", { agents: [agent("unseen")] }))).toMatchObject({ section: "just_done", rule: "finished_unseen" });
  });

  it("seen files ordinary finished turns, never acceptance of an unaccepted delivery", () => {
    // Explicit closure and acceptance are finished immediately, regardless of their Seen receipt (#5732).
    expect(at(todo("t", { done_at: hoursAgo(3), seen_at: hoursAgo(2) }))).toMatchObject({ section: "done", rule: "closed" });
    expect(at(todo("t", { done_at: hoursAgo(3), seen_at: hoursAgo(3) }))).toMatchObject({ section: "done", rule: "closed" });
    expect(at(todo("t", { done_at: hoursAgo(3), seen_at: hoursAgo(4) }))).toMatchObject({ section: "done", rule: "closed" });
    expect(at(todo("t", { agents: [agent("idle")], supervision: acceptedReopened(), seen_at: hoursAgo(4) }))).toMatchObject({ section: "done", rule: "accepted" });
    expect(at(todo("t", { delivery: { state: "live", at: hoursAgo(2) }, seen_at: hoursAgo(1) }))).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    // a failed start superseded by its row's finished work, too
    expect(triage(todo("f", { start_error: "x", done_at: hoursAgo(2), seen_at: hoursAgo(1) }), lookup, NOW, 0, true)).toMatchObject({ section: "done", rule: "superseded" });
    // a supervised finished turn still needs acceptance after being seen
    expect(at(todo("t", { agents: [agent("unseen")], seen_at: hoursAgo(0.5), supervision: { supervisor: "main" } }))).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    expect(seenCanFile(todo("t", { agents: [agent("unseen")] }))).toBe(true);
    expect(seenCanFile(todo("t", { agents: [agent("unseen")], supervision: { supervisor: "main" } }))).toBe(false);
    expect(seenCanFile(todo("t", { delivery: { state: "live", at: hoursAgo(2) } }))).toBe(false);
    // a mark that does not parse is no mark
    expect(at(todo("t", { agents: [agent("unseen")], seen_at: "not a time" })).section).toBe("just_done");
  });

  it.each([
    ["allows a live concern", todo("concern", { kind: "concern", delivery: { state: "live", at: hoursAgo(2) } }), true],
    ["still rejects an ordinary live delivery", todo("ordinary", { delivery: { state: "live", at: hoursAgo(2) } }), false],
    ["still rejects pending review", todo("review", { kind: "concern", delivery: { state: "live", at: hoursAgo(2) }, supervision: { supervisor: "", state: "pending_review" } }), false],
    ["still rejects supervision", todo("supervised", { kind: "concern", delivery: { state: "live", at: hoursAgo(2) }, supervision: { supervisor: "main" } }), false],
  ])("%s", (_name, row, want) => {
    expect(seenCanFile(row)).toBe(want);
  });

  it("a finished turn seen since it last moved waits in Check and close, unless its PR is open", () => {
    // the unseen session last moved an hour ago
    expect(at(todo("t", { agents: [agent("unseen")], seen_at: hoursAgo(0.5) }))).toMatchObject({ section: "check", rule: "seen" });
    expect(at(todo("t", { agents: [agent("unseen")], seen_at: hoursAgo(2) }))).toMatchObject({ section: "just_done", rule: "finished_unseen" });
    const url = "https://example.com/pull/1";
    expect(at(todo("t", { agents: [agent("unseen")], seen_at: hoursAgo(0.5), pr_url: url, stage: "review", pr_status: { url, state: "open", draft: false, review: "pending", checks: "none", conflicts: false, checked_at: new Date(NOW).toISOString() } }))).toMatchObject({ section: "parked", rule: "pr_open" });
    // seen, nobody closed it: still open work, and every count reads it the same way (#19378)
    const seen = todo("t", { agents: [agent("unseen")], seen_at: hoursAgo(0.5) });
    expect(todoBucket(seen, lookup, NOW)).toBe("open");
    expect(countsAsOpen(seen, at(seen))).toBe(true);
    expect(todoBucket(todo("t", { agents: [agent("unseen")] }), lookup, NOW)).toBe("open");
    // 48 hours without a move: shelved, as any task
    expect(triage(seen, lookup, NOW + SHELVE_AFTER_MS)).toMatchObject({ section: "shelved", rule: "stale" });
    expect(todoBucket(seen, lookup, NOW + SHELVE_AFTER_MS)).toBe("shelved");
  });

  it("legacy PR hints do not claim waiting for merge without fresh PR facts", () => {
    const old = { updated_at: hoursAgo(300), agents: [agent("old")] };
    expect(at(todo("t", { ...old, delivery: { state: "pr" } })).section).toBe("shelved");
    expect(at(todo("t", { ...old, pr_url: "https://example.com/pull/1" })).section).toBe("shelved");
    expect(at(todo("t", { ...old, pr_url: "https://example.com/pull/1", delivery: { state: "merged" } })).section).toBe("shelved");
  });

  it("fresh open PR facts take precedence over stage hints, not over task acceptance", () => {
    const fresh = { updated_at: hoursAgo(1), agents: [agent("old")] };
    const url = "https://example.com/pull/1";
    const pr_status = { url, state: "open" as const, draft: false, review: "approved" as const, checks: "success" as const, conflicts: false, checked_at: new Date(NOW).toISOString() };
    for (const stage of ["merge", "deploy", "verify"]) {
      expect(at(todo("t", { ...fresh, pr_url: url, pr_status, stage })).rule).toBe("pr_open");
    }
    // An unaccepted live delivery remains awaiting review whatever its PR facts say.
    expect(at(todo("t", { ...fresh, pr_url: url, pr_status, delivery: { state: "live", at: hoursAgo(1) } })).rule).toBe("finished_unseen");
    for (const state of ["merged", "closed"] as const) {
      expect(at(todo("t", { ...fresh, pr_url: url, pr_status: { ...pr_status, state } })).rule).not.toBe("pr_open");
    }
  });

  it("puts a fresh matching open non-draft PR in its own open bucket ahead of parked hints", () => {
    const facts = { url: "https://example.com/pull/7", state: "open" as const, draft: false, review: "required" as const, checks: "pending" as const, conflicts: false, checked_at: new Date(NOW - 60_000).toISOString() };
    const td = todo("waiting-pr", { pr_url: `${facts.url}/`, pr_status: facts, delivery: { state: "pr" }, supervision: { supervisor: "c", state: "parked", parked: { reason: "Wait", waiting_on: "someone_else", until: hoursAgo(-4), count: 1 } } });
    expect(waitingForMerge(td, lookup, NOW)).toBe(true);
    expect(triage(td, lookup, NOW)).toMatchObject({ section: "parked", rule: "pr_open" });
    expect(triageTodos([td], lookup, NOW)).toMatchObject({ open: 1, todoCounts: { parked: 1 } });
  });

  it("does not infer waiting for merge from stale, unknown, mismatched, draft, merged or closed facts", () => {
    const facts = { url: "https://example.com/pull/7", state: "open" as const, draft: false, review: "approved" as const, checks: "success" as const, conflicts: false, checked_at: new Date(NOW - 16 * 60_000).toISOString() };
    expect(triage(todo("legacy", { pr_url: facts.url, delivery: { state: "pr" } }), lookup, NOW).section).not.toBe("parked");
    expect(waitingForMerge(todo("stale", { pr_url: facts.url, pr_status: facts }), lookup, NOW)).toBe(false);
    expect(waitingForMerge(todo("mismatch", { pr_url: facts.url, pr_status: { ...facts, url: "https://example.com/pull/8", checked_at: new Date(NOW).toISOString() } }), lookup, NOW)).toBe(false);
    for (const patch of [{ draft: true }, { state: "merged" as const }, { state: "closed" as const }]) {
      const td = todo("terminal", { pr_url: facts.url, delivery: { state: "pr" }, pr_status: { ...facts, checked_at: new Date(NOW).toISOString(), ...patch } });
      expect(waitingForMerge(td, lookup, NOW)).toBe(false);
      expect(triage(td, lookup, NOW).section).not.toBe("parked");
    }
  });

  it("keeps genuine owner decisions and active agents ahead of a fresh PR", () => {
    const pr_status = { url: "https://example.com/pull/7", state: "open" as const, draft: false, review: "required" as const, checks: "none" as const, conflicts: false, checked_at: new Date(NOW).toISOString() };
    expect(triage(todo("decision", { pr_url: pr_status.url, pr_status, supervision: { supervisor: "c", state: "needs_user" } }), lookup, NOW).section).toBe("waiting");
    expect(triage(todo("active", { pr_url: pr_status.url, pr_status, agents: [agent("run")] }), lookup, NOW).section).toBe("working");
  });

  it("says when a finished to-do finished: the moment its rule reads, else its last move (#10922)", () => {
    const when = (td: Todo, superseded = false) => finishedAt(td, triage(td, lookup, NOW, 0, superseded));
    // closed: its close, however late it moved after (an agent's session, a seen mark is no move)
    expect(when(todo("t", { done_at: hoursAgo(3), updated_at: hoursAgo(1), seen_at: hoursAgo(0.5) }))).toBe(Date.parse(hoursAgo(3)));
    // accepted: its accepting review; deployed: its deploy, else its last move
    expect(when(todo("t", { agents: [agent("idle")], supervision: acceptedReopened() }))).toBe(Date.parse(hoursAgo(5)));
    expect(when(todo("t", { delivery: { state: "live", at: hoursAgo(2) } }))).toBe(Date.parse(hoursAgo(2)));
    expect(when(todo("t", { delivery: { state: "live" }, updated_at: hoursAgo(6) }))).toBe(Date.parse(hoursAgo(6)));
    // a finished turn the owner saw (Done, rule 9a): its last move, here its Agent's
    expect(when(todo("t", { agents: [agent("unseen")], updated_at: hoursAgo(3), seen_at: hoursAgo(0.5) }))).toBe(Date.parse(hoursAgo(1)));
    // a failed start a related to-do finished: its close
    expect(when(todo("f", { start_error: "x", done_at: hoursAgo(2) }), true)).toBe(Date.parse(hoursAgo(2)));
  });

  it("a task with no move for 48 hours is Shelved; a newer move of its agent keeps it", () => {
    expect(at(todo("t", { updated_at: hoursAgo(100), agents: [agent("old")] }))).toMatchObject({ section: "shelved", rule: "stale" });
    expect(at(todo("t", { updated_at: hoursAgo(100), agents: [agent("idle")] })).section).toBe("other");
  });

  it("the user's own to-do without agents never shelves itself, nor one due ahead", () => {
    expect(at(todo("t", { updated_at: hoursAgo(100), origin: undefined })).section).toBe("other");
    expect(at(todo("t", { updated_at: hoursAgo(100), agents: [agent("old")], due_date: "2026-12-01" })).section).toBe("other");
  });

  it("a restore counts as a move", () => {
    const td = todo("t", { updated_at: hoursAgo(100), agents: [agent("old")] });
    expect(triage(td, lookup, NOW, NOW - 3600_000).section).toBe("other");
    expect(triage(td, lookup, NOW, NOW - SHELVE_AFTER_MS - 1).section).toBe("shelved");
  });

  it("last activity takes the latest of the to-do, its supervision and its agents", () => {
    const td = todo("t", { updated_at: hoursAgo(50), agents: [agent("idle")], supervision: { supervisor: "c", progress: { kind: "progress", text: "x", at: hoursAgo(1) } } });
    expect(lastActivity(td, lookup)).toBe(NOW - 3600_000);
  });
});

describe("accepted criteria (#3156)", () => {
  it("criteria added after a standing acceptance are unchecked, not open, and not counted", () => {
    const sup = acceptedReopened();
    expect(checklist(sup).map((c) => c.mark)).toEqual(["met", "met", "met", "met", "met", "unchecked", "unchecked", "unchecked"]);
    expect(checkCount(sup)).toBe("5/5");
  });

  it("before any acceptance they stay open and count", () => {
    const sup = { ...acceptedReopened(), state: "rework" as const, reviews: [{ at: hoursAgo(5), verdict: "rework" as const, checks: [{ criterion: "c1", met: true }] }] };
    expect(checklist(sup).filter((c) => c.mark === "open")).toHaveLength(7);
    expect(checkCount(sup)).toBe("1/8");
  });
});

describe("triageTodos", () => {
  const lookup = makeSessionLookup([session("run", "working"), session("old", "idle", 100), session("old2", "idle", 120)]);

  it("merges the same issue, PR, title or plan into one row, led by its most urgent member", () => {
    const prStatus = { url: "https://example.com/pull/9", state: "open" as const, draft: false, review: "pending" as const, checks: "none" as const, conflicts: false, checked_at: new Date(NOW).toISOString() };
    const list = [
      todo("fix", { title: "Fix #412 lost pushes", agents: [agent("run")] }),
      todo("test", { title: "#412 lost pushes: regression test", updated_at: hoursAgo(100), agents: [agent("old")] }),
      todo("pr-a", { title: "A", pr_url: "https://example.com/pull/9", pr_status: prStatus, agents: [agent("old2")], updated_at: hoursAgo(120) }),
      todo("pr-b", { title: "B", pr_url: "https://example.com/pull/9/", pr_status: { ...prStatus, url: "https://example.com/pull/9/" }, agents: [agent("old2")], updated_at: hoursAgo(121) }),
      todo("lone", { title: "Something else", updated_at: hoursAgo(1) }),
    ];
    const r = triageTodos(list, lookup, NOW);
    expect(r.sections.working.map((g) => [g.lead.id, g.members.map((m) => m.id)])).toEqual([["fix", ["fix", "test"]]]);
    expect(r.sections.parked.map((g) => g.members.map((m) => m.id))).toEqual([["pr-a", "pr-b"]]);
    expect(r.sections.other.map((g) => g.lead.id)).toEqual(["lone"]);
  });

  it("lists the unfinished sections open above Just finished, Shelved and Done folded with Done last (#5707)", () => {
    expect(TRIAGE_SECTIONS).toEqual(["waiting", "working", "parked", "other", "just_done", "check", "shelved", "done", "cancelled"]);
    expect([...FOLDED_SECTIONS]).toEqual(["shelved", "done", "cancelled"]);
    expect(sectionStartsFolded("done", [{ last: NOW - 3600_000, lead: {} }], NOW)).toBe(false);
    expect(sectionStartsFolded("done", [{ last: NOW - 25 * 3600_000, lead: {} }], NOW)).toBe(true);
    expect(sectionStartsFolded("done", [{ last: NOW - 3600_000, lead: { done_by: "review" } }], NOW)).toBe(true);
    expect(sectionStartsFolded("done", [{ last: NOW - 3600_000, lead: { done_by: "review", supervision: { supervisor: "conv", state: "accepted" } } }], NOW)).toBe(false);
    expect(sectionStartsFolded("cancelled", [{ last: NOW - 3600_000, lead: { done_by: "cancelled" } }], NOW)).toBe(false);
    expect(sectionStartsFolded("cancelled", [{ last: NOW - 25 * 3600_000, lead: { done_by: "cancelled" } }], NOW)).toBe(true);
    expect(sectionStartsFolded("shelved", [{ last: NOW - 3600_000, lead: {} }], NOW)).toBe(true);
  });

  it("keeps a fresh legacy cancellation visible while old and plain review history stay folded", () => {
    const legacyCancelled = { done_at: hoursAgo(1), done_by: "review" as const, cancelled_at: hoursAgo(1) };
    expect(sectionStartsFolded("cancelled", [{ last: NOW - 3600_000, lead: legacyCancelled }], NOW)).toBe(false);
    expect(sectionStartsFolded("cancelled", [{ last: NOW - 25 * 3600_000, lead: { ...legacyCancelled, done_at: hoursAgo(25), cancelled_at: hoursAgo(25) } }], NOW)).toBe(true);
    expect(sectionStartsFolded("done", [{ last: NOW - 3600_000, lead: { done_at: hoursAgo(1), done_by: "review" } }], NOW)).toBe(true);
  });

  it("unfinished to-dos lead a row and come before Just finished; seen ones wait in Check and close", () => {
    const look = makeSessionLookup([session("unseen", "unread"), session("unseen2", "unread"), session("idle", "idle", 2)]);
    const list = [
      todo("fix", { title: "Fix #512 crash on launch", agents: [agent("unseen")] }),
      todo("test", { title: "#512 crash: add a regression test", updated_at: hoursAgo(2), agents: [agent("idle")] }),
      todo("notes", { title: "Write the release notes", updated_at: hoursAgo(3), done_at: hoursAgo(3), seen_at: hoursAgo(2.5) }),
      todo("speed", { title: "Speed up the web page", agents: [agent("unseen2")], seen_at: hoursAgo(0.5) }),
      todo("logs", { title: "Rotate the logs", updated_at: hoursAgo(3), done_at: hoursAgo(3) }),
    ];
    const r = triageTodos(list, look, NOW);
    expect(r.sections.other.map((g) => g.members.map((m) => m.id))).toEqual([["test", "fix"]]);
    expect(r.sections.just_done).toHaveLength(0);
    expect(r.sections.check.map((g) => g.lead.id)).toEqual(["speed"]);
    expect(r.sections.done.map((g) => g.lead.id)).toEqual(["logs", "notes"]);
    expect([r.open, r.shelved, r.finished]).toEqual([3, 0, 2]);
  });

  it("counts cancelled separately from open and finished", () => {
    const cancelled = todo("cancelled", { cancelled_at: hoursAgo(1) });
    const alone = triageTodos([cancelled], lookup, NOW);
    expect([alone.open, alone.cancelled, alone.finished]).toEqual([0, 1, 0]);
    const controls = triageTodos([cancelled, todo("open"), todo("done", { done_at: hoursAgo(2) })], lookup, NOW);
    expect([controls.open, controls.cancelled, controls.finished]).toEqual([1, 1, 1]);
  });

  it("never merges a closed to-do into an open one's row", () => {
    const r = triageTodos([todo("a", { title: "Same title" }), todo("b", { title: "Same title", done_at: hoursAgo(1) })], lookup, NOW);
    expect(r.sections.other).toHaveLength(1);
    expect(r.sections.just_done).toHaveLength(0);
    expect(r.sections.done).toHaveLength(1);
  });

  it("counts a failed start waiting on the owner as open, though the hub set done_at", () => {
    const r = triageTodos([todo("f", { start_error: "no launcher", done_at: hoursAgo(1) })], lookup, NOW);
    expect(r.sections.waiting.map((g) => g.lead.id)).toEqual(["f"]);
    expect(r.open).toBe(1);
  });

  it("moves a failed start out of Waiting on you once its row's work really finished (#3713)", () => {
    const failed = todo("f", { title: "Deploy the panel", plan_id: "p", start_error: "no launcher", done_at: hoursAgo(1) });
    const done = todo("d", { title: "Verify the panel", plan_id: "p", done_at: hoursAgo(2), done_by: "review" });
    const other = todo("g", { title: "Rotate keys", start_error: "no launcher", done_at: hoursAgo(3) });
    const twin = todo("h", { title: "Rotate keys", start_error: "no launcher", done_at: hoursAgo(4) });
    const list = [failed, done, other, twin];
    // another failed start is not finished work: those two still wait on the owner
    expect([...supersededFailedStarts(list)]).toEqual(["f"]);
    const r = triageTodos(list, lookup, NOW);
    expect(r.sections.just_done).toHaveLength(0);
    expect(r.sections.done.map((g) => g.members.map((m) => m.id))).toEqual([["d", "f"]]);
    expect(r.sections.waiting.map((g) => g.members.map((m) => m.id))).toEqual([["g", "h"]]);
    expect(r.open).toBe(2);
    expect(r.sections.done[0].triage.get("f")?.rule).toBe("superseded");
    // every count of open work reads it the same way (Progress, #3331)
    expect(todoBucket(failed, lookup, NOW, 0, true)).toBe("closed");
    expect(todoBucket(failed, lookup, NOW)).toBe("open");
    // like the work it went with: completed history, never awaiting review (#5732)
    expect(triage(failed, lookup, NOW + 30 * 3600_000, 0, true).section).toBe("done");
  });

  it("lists quiet tasks on the page, leaves them out for the sidebar", () => {
    const list = [todo("q", { quiet: true })];
    expect(triageTodos(list, lookup, NOW).open).toBe(1);
    expect(triageTodos(list, lookup, NOW, new Map(), { quiet: false }).open).toBe(0);
  });

  it("counts shelved and finished apart from open, and leaves quiet tasks out", () => {
    const r = triageTodos(
      [
        todo("run", { agents: [agent("run")] }),
        todo("stale", { updated_at: hoursAgo(100), agents: [agent("old")] }),
        todo("closed", { done_at: hoursAgo(2) }),
        todo("accepted", { supervision: acceptedReopened(), agents: [agent("old")] }),
        todo("quiet", { quiet: true }),
      ],
      lookup,
      NOW,
      new Map(),
      { quiet: false },
    );
    expect([r.open, r.shelved, r.finished]).toEqual([1, 1, 2]);
  });

  it("keeps TriageGroup.key stable when live activity swaps which member leads (#12417)", () => {
    const base = [
      todo("task-3", { title: "Fix #412 login timeout (step 3)", plan_id: "plan-412", updated_at: hoursAgo(3), agents: [agent("s3")] }),
      todo("task-5", { title: "Fix #412 login timeout (step 5)", plan_id: "plan-412", updated_at: hoursAgo(4), agents: [agent("s5")] }),
      todo("task-1", { title: "Fix #412 login timeout (step 1)", plan_id: "plan-412", updated_at: hoursAgo(5), agents: [agent("s1")] }),
    ];
    const look1 = makeSessionLookup([
      session("s3", "working", 1),
      session("s5", "working", 2),
      session("s1", "working", 3),
    ]);
    const r1 = triageTodos(base, look1, NOW);
    expect(r1.sections.working).toHaveLength(1);
    expect(r1.sections.working[0].lead.id).toBe("task-3");
    expect(r1.sections.working[0].key).toBe("task-1");

    // task-5 gets a newer activity tick and becomes lead
    const look2 = makeSessionLookup([
      session("s3", "working", 1),
      session("s5", "working", 0.5),
      session("s1", "working", 3),
    ]);
    const r2 = triageTodos(base, look2, NOW);
    expect(r2.sections.working[0].lead.id).toBe("task-5");
    expect(r2.sections.working[0].key).toBe("task-1");

    // task-1 gets the newest activity tick and becomes lead
    const look3 = makeSessionLookup([
      session("s3", "working", 1),
      session("s5", "working", 0.5),
      session("s1", "working", 0.1),
    ]);
    const r3 = triageTodos(base, look3, NOW);
    expect(r3.sections.working[0].lead.id).toBe("task-1");
    expect(r3.sections.working[0].key).toBe("task-1");
  });

  it("related keys ignore case, spaces, punctuation and a PR link's trailing slash", () => {
    expect(relatedKeys(todo("a", { title: "Fix: the  Widget!", pr_url: "https://Example.com/pull/3/" }))).toEqual(["pr:https://example.com/pull/3", "title:fixthewidget"]);
  });
});

describe("superseded failed starts aligned with server projection (#21809)", () => {
  const lookup = makeSessionLookup([session("run", "working"), session("idle", "idle", 2)]);

  it("extracts workIdentityKeys from pr_url, issue ref, and normalized title (>= 6 code points) while omitting plan_id", () => {
    const td = todo("a", {
      title: "Fix #412 login timeout!",
      pr_url: "https://Example.com/org/repo/pull/99/",
      plan_id: "plan-shared",
    });
    expect(workIdentityKeys(td)).toEqual([
      "pr:https://example.com/org/repo/pull/99",
      "issue:412",
      "title:fix412logintimeout",
    ]);
    expect(relatedKeys(td)).toContain("plan:plan-shared");
    // Short titles (< 6 code points after stripping punctuation/spaces) omit title: key.
    expect(workIdentityKeys(todo("short", { title: "Do it!", plan_id: "p1" }))).toEqual([]);
    expect(workIdentityKeys(todo("six", { title: "Test it!", plan_id: "p1" }))).toEqual(["title:testit"]);
  });

  it.each([
    [
      "matching PR URL",
      todo("failed-pr", { title: "Initial PR run", pr_url: "https://Example.com/org/repo/pull/77/", plan_id: "batch-1", start_error: "machine offline", done_at: hoursAgo(1) }),
      todo("active-pr", { title: "Retry PR run", pr_url: "https://example.com/org/repo/pull/77", agents: [agent("run")] }),
    ],
    [
      "matching issue number",
      todo("failed-issue", { title: "Investigate #412 failure", plan_id: "batch-1", start_error: "machine offline", done_at: hoursAgo(1) }),
      todo("active-issue", { title: "Fix #412 properly", agents: [agent("run")] }),
    ],
    [
      "matching normalized title",
      todo("failed-title", { title: "Migrate billing webhook!", plan_id: "batch-1", start_error: "machine offline", done_at: hoursAgo(1) }),
      todo("active-title", { title: "migrate billing webhook", agents: [agent("run")] }),
    ],
  ])("supersedes a failed start immediately when an active replacement matches by %s", (_kind, failed, active) => {
    const unrelatedFailed = todo("sibling-failed", {
      title: "Unrelated sibling in same batch",
      plan_id: "batch-1",
      start_error: "machine offline",
      done_at: hoursAgo(1),
    });
    const list = [failed, active, unrelatedFailed];

    const targets = supersededFailedStartTargets(list, NOW);
    expect(targets.get(failed.id)).toEqual({ id: active.id, title: active.title });
    expect(targets.has(unrelatedFailed.id)).toBe(false);
    expect([...supersededFailedStarts(list, NOW)]).toEqual([failed.id]);

    const res = triageTodos(list, lookup, NOW);
    expect(res.sections.working.map((g) => g.lead.id)).toEqual([active.id]);
    expect(res.sections.done.map((g) => g.lead.id)).toEqual([failed.id]);
    expect(res.sections.done[0]!.triage.get(failed.id)?.rule).toBe("superseded");
    expect(res.sections.waiting.map((g) => g.lead.id)).toEqual([unrelatedFailed.id]);
    // Open count = active + unrelatedFailed; badge = unrelatedFailed only.
    expect(res.open).toBe(2);
    expect(res.finished).toBe(1);
    const needs = ownerNeeds(list, lookup, NOW);
    expect(needs.has(failed.id)).toBe(false);
    expect(needs.get(unrelatedFailed.id)).toBe("failed_start");
  });

  it("never lets an active sibling in the same plan_id mask an unrelated failed start", () => {
    const activeSibling = todo("sib-ok", { title: "Build frontend bundle", plan_id: "multi-plan", agents: [agent("run")] });
    const failedSibling = todo("sib-fail", { title: "Run database migration", plan_id: "multi-plan", start_error: "launcher missing", done_at: hoursAgo(1) });
    const list = [activeSibling, failedSibling];
    expect(supersededFailedStartTargets(list, NOW).size).toBe(0);
    const res = triageTodos(list, lookup, NOW);
    expect(res.sections.working.map((g) => g.lead.id)).toEqual(["sib-ok"]);
    expect(res.sections.waiting.map((g) => g.lead.id)).toEqual(["sib-fail"]);
    expect(ownerNeeds(list, lookup, NOW).get("sib-fail")).toBe("failed_start");
  });

  it("handles canonical start_failed without done_at without merging superseded and waiting rows", () => {
    const active = todo("active", { title: "Fix #808 parser crash", agents: [agent("run")] });
    const superseded = todo("sup-no-done", { title: "#808 parser crash", plan_id: "batch-2", start_error: "rpc timeout", done_at: null });
    const waiting = todo("wait-no-done", { title: "Unrelated cleanup", plan_id: "batch-2", start_error: "rpc timeout", done_at: null });
    const list = [active, superseded, waiting];
    const res = triageTodos(list, lookup, NOW);
    expect(res.sections.working.map((g) => g.members.map((m) => m.id))).toEqual([["active"]]);
    expect(res.sections.done.map((g) => g.members.map((m) => m.id))).toEqual([["sup-no-done"]]);
    expect(res.sections.waiting.map((g) => g.members.map((m) => m.id))).toEqual([["wait-no-done"]]);
    expect(res.open).toBe(2);
    expect(countsAsOpen(superseded, res.sections.done[0]!.triage.get("sup-no-done")!)).toBe(false);
  });

  it("never lets cancelled to-dos, other failed starts, or open concerns supersede a failed start", () => {
    const failed = todo("f1", { title: "Fix #901 sync bug", start_error: "offline", done_at: hoursAgo(2) });
    const cancelledByDoneBy = todo("c1", { title: "Fix #901 sync bug", done_at: hoursAgo(1), done_by: "cancelled" });
    const cancelledByAt = todo("c2", { title: "Fix #901 sync bug", cancelled_at: hoursAgo(1) });
    const cancelledByView = todo("c3", { title: "Fix #901 sync bug", view: { phase: "done", section: "done", reason: "canceled", rank: 9 } });
    const otherFailed = todo("f2", { title: "Fix #901 sync bug", start_error: "timeout", done_at: hoursAgo(1) });
    const openConcern = todo("concern-open", { title: "Fix #901 sync bug", kind: "concern" });

    expect(supersededFailedStartTargets([failed, cancelledByDoneBy, cancelledByAt, cancelledByView, otherFailed, openConcern], NOW).size).toBe(0);

    // A cancelled failed start is itself never marked superseded.
    const cancelledFailed = todo("f-cancel", { title: "Fix #901 sync bug", start_error: "offline", done_at: hoursAgo(2), done_by: "cancelled" });
    const active = todo("active", { title: "Fix #901 sync bug", agents: [agent("run")] });
    expect(supersededFailedStartTargets([cancelledFailed, active], NOW).size).toBe(0);

    // A closed concern CAN supersede.
    const closedConcern = todo("concern-closed", { title: "Fix #901 sync bug", kind: "concern", done_at: hoursAgo(1) });
    expect(supersededFailedStartTargets([failed, closedConcern], NOW).get("f1")).toEqual({ id: "concern-closed", title: closedConcern.title });
  });

  it("excludes active someday deferrals until their defer window expires", () => {
    const failed = todo("f-someday", { title: "Upgrade build toolchain", start_error: "offline", done_at: hoursAgo(2) });
    const deferred = todo("someday-later", { title: "Upgrade build toolchain", someday_until: new Date(NOW + 3600_000).toISOString() });
    const viewSomeday = todo("someday-view", { title: "Upgrade build toolchain", view: { phase: "someday", section: "someday", reason: "deferred", rank: 6 } });

    expect(supersededFailedStartTargets([failed, deferred], NOW).size).toBe(0);
    expect(supersededFailedStartTargets([failed, viewSomeday], NOW).size).toBe(0);
    // Once now reaches someday_until, the replacement is active and supersedes.
    expect(supersededFailedStartTargets([failed, deferred], NOW + 3600_000).get("f-someday")).toEqual({ id: deferred.id, title: deferred.title });
  });

  it("picks the best covering replacement deterministically (newer updated_at > finished over open > smaller id)", () => {
    const failed = todo("f-tie", { title: "Ship #777 telemetry", start_error: "offline", done_at: hoursAgo(5) });
    const older = todo("a-older", { title: "Ship #777 telemetry", updated_at: hoursAgo(3), done_at: hoursAgo(3) });
    const newerOpen = todo("b-open", { title: "Ship #777 telemetry", updated_at: hoursAgo(1) });
    const newerDone = todo("c-done", { title: "Ship #777 telemetry", updated_at: hoursAgo(1), done_at: hoursAgo(1) });

    // Newer beats older.
    expect(supersededFailedStartTargets([failed, older, newerOpen], NOW).get("f-tie")?.id).toBe("b-open");
    // On equal updated_at, finished beats open.
    expect(supersededFailedStartTargets([failed, newerOpen, newerDone], NOW).get("f-tie")?.id).toBe("c-done");
    // On equal updated_at and same completion state, smaller id wins.
    const twinDone = todo("a-done", { title: "Ship #777 telemetry", updated_at: hoursAgo(1), done_at: hoursAgo(1) });
    expect(supersededFailedStartTargets([failed, newerDone, twinDone], NOW).get("f-tie")?.id).toBe("a-done");
  });
});

describe("restoreTodo", () => {
  beforeEach(() => {
    localStorage.clear();
    resetRestoredCache();
  });

  it("keeps the restore in this browser, dropping ones that would have shelved again", () => {
    restoreTodo("old", NOW - SHELVE_AFTER_MS - 1);
    restoreTodo("new", NOW);
    expect(JSON.parse(localStorage.getItem("persona.todos.restored")!)).toEqual({ new: NOW });
  });
});
