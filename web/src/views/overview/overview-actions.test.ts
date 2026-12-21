import { describe, expect, it } from "vitest";
import { countsCardID, countsRowKey } from "../../lib/counts-wire";
import { listedAgents } from "../../lib/sessions";
import { readPendingWorkSessions } from "../pending-work-source";
import type { Interaction, Session } from "../../lib/types";
import { missingWaits, overviewActions, overviewSource, terminalKeys } from "./overview-actions";

const waiting: Session = { machine_id: "studio", session_id: "s3", title: "Print preview", cwd: "", status: "blocked", state: "needs_you" };
const card: Interaction = { id: "ix-a", machine_id: "studio", session_id: "s3", kind: "permission" };
const mutes = { sessions: [], spaces: [] };
const now = Date.now();

describe("Overview owner actions", () => {
  it("keeps a counted off-page parent when only its folded child has a terminal wait", async () => {
    const child = { ...waiting, machine_id: "box", session_id: "child", is_subagent: true,
      folded_under_machine_id: "studio", folded_under: "s3" };
    const parent = { ...waiting, state: "idle" as const, children: { total: 1, needs_you: 1 } };
    const read = async (path: string) => {
      const q = new URL(path, "https://example.com").searchParams;
      const roots = q.get("roots") === "1";
      if (roots) expect(q.get("cross_machine_hierarchy")).toBe("1");
      expect(q.get("scope")).toBe("work");
      expect(q.get("state")).toBe("needs_you");
      return { sessions: roots ? [parent] : [child], remove: [], revision: "v1", total: 1, has_more: false };
    };
    const batch = await readPendingWorkSessions(undefined, new AbortController().signal, read,
      ["sessions_hierarchy", "sessions_cross_machine_hierarchy"]);
    const source = overviewSource({ several: false, id: "default", manager: null, has: () => true }, [], false,
      { n: 1, keys: [{ id: countsRowKey("agent:studio/s3") }] });
    const result = source.project([], [], {}, mutes, now, { ...batch, loaded: true, error: false, retry: () => {} });
    expect(result.dialogs.map((s) => s.session_id)).toEqual(["s3"]);
    expect(result.count).toBe(1);
    expect(result.sessions).toEqual([]);
    expect(result.actionSessions).toContain(child);
  });

  it("carries off-page pending-work rows for privacy and routing without changing the visible agent page", () => {
    const offPageHealth: Session = {
      ...waiting,
      session_id: "health-off-page",
      title: "Violet health notes",
      space: "health",
      cwd: "/sample/.persona/health",
    };
    const isolatedCard: Interaction = {
      ...card,
      id: "health-card",
      session_id: offPageHealth.session_id,
      session_title: "Violet health question",
      questions: [{ question: "Violet private question" }],
    };
    const source = overviewSource({ several: false, id: "default", manager: null, has: () => true }, [], false);
    const projected = source.project(
      [], [isolatedCard], {}, mutes, now,
      { sessions: [offPageHealth], loaded: true, error: false, retry: () => {} },
    );

    expect(projected.cards).toEqual([isolatedCard]);
    expect(projected.actionSessions).toContain(offPageHealth);
    const direct = overviewActions([], [isolatedCard], [], {}, mutes, now, undefined, [offPageHealth]);
    expect(direct.actionSessions).toContain(offPageHealth);
  });

  it("keeps only uncarded agent keys from a complete mixed index and pages only for missing waits", () => {
    const keys = [
      { id: countsRowKey("agent:studio/s3") },
      { id: countsRowKey("card:ix-a"), cards: [countsCardID("ix-a")] },
      { id: countsRowKey("agent:studio/s4"), cards: [countsCardID("ix-b")] },
    ];
    const terminals = terminalKeys({ n: 3, keys });
    expect(terminals).toEqual(new Set(["studio/s3"]));
    expect(missingWaits([waiting], terminals)).toBe(false);
    expect(missingWaits([], terminals)).toBe(true);
    expect(missingWaits([], terminalKeys({ n: 0 }))).toBe(false);
    expect(terminalKeys({ n: 4, keys, more: 1 })).toBeUndefined();
    expect(terminalKeys({ n: 1, keys: [{ id: countsRowKey("unknown") }] })).toBeUndefined();
    const rows = [waiting, { ...waiting, session_id: "s4" }];
    expect(overviewActions([], [{ ...card, session_id: "" }], rows, {}, mutes, now, terminals).count).toBe(2);
  });

  it("removes held, queued and answered cards without turning a stale row into a terminal prompt", () => {
    for (const ix of [
      { ...card, delegating: true }, { ...card, kind: "question" as const, delegating: true },
      { ...card, answer_delivery: "queued" as const }, { ...card, answer_delivery: "unconfirmed" as const },
      { ...card, kind: "question" as const, question_source_unavailable: true },
    ]) {
      expect(overviewActions([], [ix], [waiting], {}, mutes, now).count).toBe(0);
    }
    const answered = { "ix-a": { ix: card, at: now, resolution: {} } };
    expect(overviewActions([], [], [waiting], answered, mutes, now).count).toBe(0);
    const stale = listedAgents([{ ...waiting, pending_interactions: 1 }], [card]);
    expect(overviewActions([], [], stale, {}, mutes, now).count).toBe(0);
    expect(overviewActions([], [], listedAgents([waiting]), {}, mutes, now).dialogs).toHaveLength(1);
  });

  it("checks the source directory before a folded card can occupy its parent's independent wait", () => {
    const child = { ...waiting, session_id: "child", folded_under: waiting.session_id, space_name: "Crafts" };
    const ask = { ...card, session_id: child.session_id, folded_under: child.folded_under };
    const hidden = { ...child, hidden_by_directory: true };
    const rows = overviewActions([], [ask], [waiting, hidden], {}, mutes, now);
    expect(rows.cards).toEqual([]);
    expect(rows.dialogs).toEqual([waiting]);
    const answered = { [ask.id]: { ix: ask, at: now, resolution: {} } };
    expect(overviewActions([], [], [waiting, hidden], answered, mutes, now).dialogs).toEqual([waiting]);
    const parent = { ...waiting, hidden_by_directory: true };
    expect(overviewActions([], [ask, ask], [parent, child], {}, mutes, now).cards).toEqual([ask]);
    expect(overviewActions([], [ask], [parent, child], {}, { sessions: [], spaces: ["studio/Crafts"] }, now).count).toBe(0);
    expect(overviewActions([], [ask], [waiting, { ...hidden, manager: "other" }], {}, mutes, now).cards).toEqual([ask]);
  });

  it("respects a muted home or space and keeps a quiet task's owner card once", () => {
    const child = { ...card, session_id: "child", folded_under: "s3" };
    const home = { ...waiting, space_name: "Crafts" };
    const muted = { spaces: ["studio/Crafts"], sessions: [] };
    expect(overviewActions([], [child], [home], {}, muted, now).count).toBe(0);
    expect(overviewActions([], [], [home], {}, muted, now).count).toBe(0);
    expect(overviewActions([], [child, child], [{ ...home, quiet: true }], {}, mutes, now).count).toBe(1);
    expect(overviewActions([], [], [{ ...home, quiet: true }], {}, mutes, now).count).toBe(0);
  });
});
