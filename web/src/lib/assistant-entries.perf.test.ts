import { describe, expect, it } from "vitest";
import { assistantEntries } from "./assistant-entries";
import { computeConversationSubtaskStatuses } from "./conversation-subtask-status";
import { taskDecisionCards } from "./decision-pager";
import type { DirectionTree } from "./direction-tree";
import { makeSessionLookup, type Todo } from "./todos";
import type { Interaction, Session } from "./types";

const at = "2026-12-22T10:00:00Z";
const agent = (session_id: string, extra = {}) => ({ machine_id: "box", session_id, linked_at: at, ...extra });
const task = (id: string, extra: Partial<Todo> = {}): Todo =>
  ({ id, title: id, origin: "chat", created_at: at, updated_at: at, agents: [agent("worker")], ...extra });
const request = (extra: Partial<Interaction> = {}): Interaction =>
  ({ id: "ask", kind: "question", machine_id: "box", session_id: "worker", created_at: at, ...extra });

describe("the sidebar's rollup", () => {
  function rollup(conversations: number) {
    let reads = 0;
    const todos = Array.from({ length: 60 }, (_, n) => {
      const todo = task(`t${n}`, { origin: `chat-${n % conversations}` }), agents = [agent(`s${n}`)];
      return Object.defineProperty(todo, "agents", { get: () => { reads++; return agents; } });
    });
    const statuses = computeConversationSubtaskStatuses({
      todos, interactions: [request({ session_id: "s0" }), request({ id: "other", session_id: "s1" })], mainId: "main",
      knownConversationIds: new Set(todos.map((todo) => todo.origin!)), now: Date.parse(at),
    });
    return { reads, asking: [...statuses].filter(([, status]) => status.needsYou).map(([id, status]) => [id, status.needsYou]) };
  }

  it("reads the tasks' Agents as often for thirty conversations as for two", () => {
    const few = rollup(2), many = rollup(30);
    expect(few.asking).toEqual([["chat-0", 1], ["chat-1", 1]]);
    expect(many.asking).toEqual(few.asking);
    expect(many.reads).toBe(few.reads);
  });
});

describe("the task a request is shown under", () => {
  const parked = (state: Partial<Todo>) => task("parked", { ...state, supervision: { supervisor: "chat", state: "parked",
    parked: { reason: "", until: at, waiting_on: "external_event", count: 1, evidence: { kind: "external_event", target: "answer", wake: "answer", interaction_id: "ask" } } } });
  const released = [agent("worker", { released_at: at })];
  const tied = (id: string) => [{ machine_id: "box", session_id: "worker", title: "", cwd: "/", status: "idle", state: "idle", todo: { id, title: id } } as Session];

  it.each<[string, string[], Todo[], Session[]?]>([
    ["the first that lists its Agent", ["first"], [task("first"), task("second")]],
    ["not a closed one", ["open"], [task("closed", { done_at: at }), task("open")]],
    ["not one that released the Agent", ["running"], [task("former", { agents: released }), task("running")]],
    ["one that released the Agent but is parked on this request", ["parked"], [parked({ agents: released }), task("running")]],
    ["this conversation's before another's", ["own"], [task("other", { origin: "elsewhere" }), task("own")]],
    ["the one its session is tied to, in another conversation too", [], [task("own"), task("other", { origin: "elsewhere" })], tied("other")],
    ["not a closed one its session is tied to", ["own"], [task("other", { origin: "elsewhere", done_at: at }), task("own")], tied("other")],
  ])("%s", (_rule, titles, todos, sessions = []) => {
    const input = { conversation: "chat", main: "main", mainId: "main", todos, sessions, interactions: [request()], feed: [], plans: {}, lookup: makeSessionLookup(sessions), now: Date.parse(at) };
    expect(taskDecisionCards(input).map((card) => card.taskTitle)).toEqual(titles);
    expect(assistantEntries(input).needsYou.flatMap((item) => (item.kind === "task" ? [item.todo.title] : []))).toEqual(titles);
    const status = computeConversationSubtaskStatuses({ ...input, knownConversationIds: new Set(["chat", "elsewhere"]) }).get("chat");
    expect(status?.items.flatMap((item) => (item.phase === "needs_you" ? [item.title] : [])) ?? []).toEqual(titles);
  });

  it("is not the parked one for its other released Agents", () => {
    const laptop = { machine_id: "laptop" };
    const todos = [parked({ agents: [agent("worker"), agent("worker", { ...laptop, released_at: at })] }), task("running", { agents: [agent("worker", laptop)] })];
    const input = { conversation: "chat", main: "main", todos, interactions: [request(), request({ id: "second", ...laptop })], feed: [], plans: {}, lookup: makeSessionLookup([]), now: Date.parse(at) };
    expect(taskDecisionCards(input).map((card) => [card.taskTitle, card.interaction.id])).toEqual([["parked", "ask"], ["running", "second"]]);
  });

  it("is none when no task lists its Agent: the request stays with the conversation it folds under", () => {
    const sessions = ["chat", "worker"].map((session_id) => ({ machine_id: "box", session_id, title: session_id, cwd: "/", status: "waiting", state: "needs_you" }) as Session);
    const input = { conversation: "chat", conversationMachine: "box", main: "chat", todos: [], sessions, interactions: [request({ folded_under: "chat" })], feed: [], plans: {}, lookup: makeSessionLookup(sessions), now: Date.parse(at) };
    expect(assistantEntries(input).needsYou.flatMap((item) => (item.kind === "agent" && item.asks.length ? [item.key] : []))).toEqual(["agent:box/chat"]);
  });

  it("is not a tree row whose Agent another conversation's task lists, unless that is another manager's", () => {
    const row = { id: "row", title: "row", state: "needs_you", agents: [{ ...agent("worker"), title: "", state: "needs_you" }] };
    const directionTree = { directions: [{ id: "chat", name: "chat", running: false, counts: { working: 0, needs_you: 1, stuck: 0, review: 0 }, tasks: [row] }] } as DirectionTree;
    const asking = (todos: Todo[]) => computeConversationSubtaskStatuses({ directionTree, todos, manager: "assistant", mainId: "main", now: Date.parse(at) }).get("chat")?.needsYou;
    expect(asking([])).toBe(1);
    expect(asking([task("other", { origin: "elsewhere", manager: "assistant" })])).toBe(0);
    expect(asking([task("other", { origin: "elsewhere", manager: "codex" })])).toBe(1);
  });
});
