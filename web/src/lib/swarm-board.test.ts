// @vitest-environment node
import { describe, expect, it } from "vitest";
import { ApiError } from "./api";
import {
  filterSwarmMessages,
  formatSwarmMessageTime,
  isLongSwarmGoal,
  isLongSwarmMessage,
  isSwarmCandidateSession,
  isSwarmUnavailableError,
  mergeSwarmMessages,
  normalizeSwarmState,
  resolveMemberSessionTarget,
  summarizeSwarmBoard,
  swarmBoardPath,
  threadMemberNames,
  type SwarmMessage,
} from "./swarm-board";

describe("swarm-board helpers", () => {
  it("builds Coding Agent and Persona Assistant swarm board paths with query params", () => {
    expect(swarmBoardPath({ mid: "dev/1", sid: "agy2-abc" })).toBe("/sessions/dev%2F1/agy2-abc/swarm");
    expect(swarmBoardPath({ mid: "dev", sid: "agy2-abc" }, { summary: true })).toBe("/sessions/dev/agy2-abc/swarm?summary=1");
    expect(swarmBoardPath({ mid: "dev", sid: "agy2-abc" }, { sinceSeq: 12, limit: 50 })).toBe(
      "/sessions/dev/agy2-abc/swarm?since_seq=12&limit=50",
    );
    expect(swarmBoardPath({ mid: "dev", sid: "conv-1", assistant: true }, { summary: true })).toBe(
      "/assistant/conversations/conv-1/swarm?summary=1&machine_id=dev",
    );
    expect(swarmBoardPath({ mid: "", sid: "conv-1", assistant: true }, { limit: 0 })).toBe(
      "/assistant/conversations/conv-1/swarm?limit=0",
    );
  });

  it("identifies multi-account AGY runtimes and assistant sessions as swarm candidates", () => {
    expect(isSwarmCandidateSession({ agent: "agy" })).toBe(true);
    expect(isSwarmCandidateSession({ agent: "agy2" })).toBe(true);
    expect(isSwarmCandidateSession({ agent: "custom", source_kind: "runtime" })).toBe(true);
    expect(isSwarmCandidateSession({ agent: "claude", launcher: "antigravity-work" })).toBe(true);
    expect(isSwarmCandidateSession({ assistant: true, agent: "claude" })).toBe(true);
    expect(isSwarmCandidateSession({ agent: "claude" })).toBe(false);
    expect(isSwarmCandidateSession({ agent: "codex" })).toBe(false);
    expect(isSwarmCandidateSession(undefined)).toBe(false);
  });

  it("merges incremental messages deduplicated by seq and sorted ascending", () => {
    const existing: SwarmMessage[] = [
      { seq: 2, agent: "w1", text: "old-2" },
      { seq: 1, agent: "coordinator", text: "brief" },
    ];
    const incoming: SwarmMessage[] = [
      { seq: 4, agent: "w2", text: "msg-4" },
      { seq: 2, agent: "w1", text: "updated-2" },
      { seq: 3, agent: "w1", text: "msg-3" },
    ];
    const merged = mergeSwarmMessages(existing, incoming);
    expect(merged.map((m) => [m.seq, m.text])).toEqual([
      [1, "brief"],
      [2, "updated-2"],
      [3, "msg-3"],
      [4, "msg-4"],
    ]);
  });

  it("computes worker counts and active flag strictly from workers (not coordinator)", () => {
    // Mirrors the real finished swarm sample where coordinator stays waiting while all 5 workers are stopped.
    const ended = summarizeSwarmBoard({
      active: false,
      members: [
        { name: "coordinator", role: "coordinator", state: "waiting" },
        { name: "w1", role: "worker", state: "stopped", killed: true },
        { name: "w2", role: "worker", state: "stopped", killed: true },
      ],
    });
    expect(ended).toEqual({
      workerCount: 2,
      workingCount: 0,
      waitingCount: 0,
      stoppedCount: 2,
      memberCount: 3,
      active: false,
    });

    const active = summarizeSwarmBoard({
      active: false,
      members: [
        { name: "coordinator", role: "coordinator", state: "waiting" },
        { name: "w1", role: "worker", state: "working" },
        { name: "w2", role: "worker", state: "waiting" },
      ],
    });
    expect(active).toEqual({
      workerCount: 2,
      workingCount: 1,
      waitingCount: 1,
      stoppedCount: 0,
      memberCount: 3,
      active: true,
    });
    expect(normalizeSwarmState("weird")).toBe("unknown");
  });

  it("filters messages by member, thread tasks/workers, and new-only baseline", () => {
    const msgs: SwarmMessage[] = [
      { seq: 1, agent: "coordinator", text: "brief" },
      { seq: 2, agent: "worker-a", text: "step 1" },
      { seq: 3, agent: "worker-b", text: "step 2" },
      { seq: 4, agent: "worker-a", text: "done" },
    ];
    expect(filterSwarmMessages(msgs, { member: "worker-a" }).map((m) => m.seq)).toEqual([2, 4]);
    expect(filterSwarmMessages(msgs, { thread: { id: "t1", tasks: ["worker-b"] } }).map((m) => m.seq)).toEqual([3]);
    expect(threadMemberNames({ workers: ["worker-a", "worker-a", ""] })).toEqual(["worker-a"]);
    expect(filterSwarmMessages(msgs, { newOnly: true, baselineSeq: 2 }).map((m) => m.seq)).toEqual([3, 4]);
    expect(filterSwarmMessages(msgs, { member: "worker-a", newOnly: true, baselineSeq: 2 }).map((m) => m.seq)).toEqual([4]);
  });

  it("detects long messages by character count or newline count", () => {
    expect(isLongSwarmMessage("short message")).toBe(false);
    expect(isLongSwarmMessage("x".repeat(561))).toBe(true);
    expect(isLongSwarmMessage(Array.from({ length: 13 }, (_, i) => `line ${i}`).join("\n"))).toBe(true);
  });

  it("detects long goal lines and formats timestamps for same-day vs cross-day", () => {
    expect(isLongSwarmGoal("Short goal line.")).toBe(false);
    expect(isLongSwarmGoal("x".repeat(141))).toBe(true);
    expect(isLongSwarmGoal("Line one\nLine two")).toBe(true);

    const ref = new Date(2026, 11, 17, 12, 0, 0); // 2026-12-17 local
    expect(formatSwarmMessageTime("2026-12-17 01:53:16", ref)).toBe("01:53:16");
    expect(formatSwarmMessageTime("2026-12-16 23:45:10", ref)).toBe("12-16 23:45");
    expect(formatSwarmMessageTime("unparsed-time", ref)).toBe("unparsed-time");
    expect(formatSwarmMessageTime("", ref)).toBe("");
  });

  it("resolves openable child session target with machine fallback", () => {
    expect(resolveMemberSessionTarget({ session_id: "agy2-w1", machine_id: "node-b" }, { machine_id: "node-a" }, "dev")).toEqual({
      mid: "node-b",
      sid: "agy2-w1",
    });
    expect(resolveMemberSessionTarget({ session_id: "agy2-w1" }, { machine_id: "node-a" }, "dev")).toEqual({
      mid: "node-a",
      sid: "agy2-w1",
    });
    expect(resolveMemberSessionTarget({ session_id: "agy2-w1" }, null, "dev")).toEqual({
      mid: "dev",
      sid: "agy2-w1",
    });
    expect(resolveMemberSessionTarget({}, { machine_id: "node-a" }, "dev")).toBeNull();
  });

  it("classifies 404/405/410/501 as silent-degrade unavailable errors", () => {
    for (const status of [404, 405, 410, 501]) {
      expect(isSwarmUnavailableError(new ApiError(status, "nope", {}))).toBe(true);
    }
    expect(isSwarmUnavailableError(new ApiError(503, "offline", {}))).toBe(false);
    expect(isSwarmUnavailableError(new Error("network"))).toBe(false);
  });
});
