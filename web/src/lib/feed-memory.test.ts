import { describe, expect, it } from "vitest";
import { capFeedItems, capPlans, feedItemChars, mergePlans, rememberRevision, type FeedItem, type TaskPlan } from "./feed";

const item = (id: string, text = id): FeedItem => ({ id, conversation: "c1", at: "2026-12-06T10:00:00Z", kind: "notice", body: { text } });
const plan = (id: string): TaskPlan => ({ id, conversation: "c1", tasks: [], state: "open" });

describe("feed memory bounds", () => {
  it("keeps the newest cards when the item count is over budget", () => {
    const kept = capFeedItems([item("a"), item("b"), item("c")], 2, Number.POSITIVE_INFINITY);
    expect(kept.map((it) => it.id)).toEqual(["b", "c"]);
  });

  it("evicts old cards by estimated JSON characters and always retains the newest", () => {
    const items = [item("old", "x".repeat(100)), item("new", "y".repeat(100))];
    const kept = capFeedItems(items, 10, feedItemChars(items[0]) + 1);
    expect(kept.map((it) => it.id)).toEqual(["new"]);
  });

  it("never evicts open plans and treats only started or dismissed plans as expendable", () => {
    const plans: Record<string, TaskPlan> = {
      a: plan("a"),
      b: { ...plan("b"), state: "dismissed" },
      c: { ...plan("c"), state: "started" },
    };
    expect(Object.keys(capPlans(plans, 2))).toEqual(["a", "c"]);
    const open = { a: plan("a"), b: plan("b") };
    expect(capPlans(open, 1)).toBe(open);
    const partial = { ...plan("partial"), state: "started" as const, tasks: [{ title: "Deferred", prompt: "p", cwd: "/", machine: "m", permission_deferred: true }] };
    expect(Object.keys(capPlans({ a: plan("a"), dismissed: { ...plan("d"), state: "dismissed" }, partial }, 1))).toEqual(["a", "partial"]);
  });

  it("moves an updated plan to the newest end before evicting", () => {
    let plans = mergePlans({}, { a: { ...plan("a"), state: "dismissed" }, b: { ...plan("b"), state: "dismissed" } });
    plans = mergePlans(plans, { a: { ...plan("a"), state: "dismissed" } });
    plans = mergePlans(plans, { c: { ...plan("c"), state: "dismissed" } }, 2);
    expect(Object.keys(plans)).toEqual(["a", "c"]);
  });

  it("bounds revision maps in least-recently-used order", () => {
    const revisions = new Map<string, number>();
    rememberRevision(revisions, "a", 1, 2);
    rememberRevision(revisions, "b", 2, 2);
    rememberRevision(revisions, "a", 3, 2);
    rememberRevision(revisions, "c", 4, 2);
    expect([...revisions.keys()]).toEqual(["a", "c"]);
  });
});
