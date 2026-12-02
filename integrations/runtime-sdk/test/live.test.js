import assert from "node:assert/strict";
import { describe, it } from "node:test";
import { createRuntime } from "../index.js";
import { startFakeNode } from "../testing/fake-node.js";

async function waitFor(fn, timeoutMs = 2000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const val = fn();
    if (val) return val;
    await new Promise((r) => setTimeout(r, 10));
  }
  throw new Error("timed out waiting for condition");
}

describe("runtime-sdk session.live", () => {
  it("gates live pushes on session_live feature and watch state, and clears with null", async (t) => {
    const node = await startFakeNode(t, {
      features: ["prefer_running", "session_live"],
    });
    const rt = createRuntime(
      {
        listSessions: () => [{ session_id: "s1", status: "working" }],
        items: () => ({ items: [], to_seq: 0 }),
      },
      { runtime: "toy", socketPath: node.path, refreshMs: 0, pushDelayMs: 10 },
    );
    t.after(() => rt.stop());
    rt.start();
    await node.ready;

    // Unwatched session does not send.
    assert.equal(rt.live("s1", { tokens_down: 10, at: "2026-12-02T07:00:01.000Z" }), false);
    assert.equal(node.all("session.live").length, 0);

    // Watched session sends live and null clear.
    await node.peer.call("session.watch", { session_id: "s1", since_seq: 0 });
    assert.equal(rt.live("s1", { tokens_down: 42, thinking: true, at: "2026-12-02T07:00:02.100Z" }), true);
    const first = await waitFor(() => node.last("session.live"));
    assert.equal(first.session_id, "s1");
    assert.equal(first.live.tokens_down, 42);

    assert.equal(rt.live("s1", null), true);
    assert.equal(rt.live("s1", null), false); // duplicate null suppressed
    await waitFor(() => node.all("session.live").length === 2);
    assert.equal(node.last("session.live").live, null);
  });

  it("no-ops cleanly when node does not advertise session_live", async (t) => {
    const node = await startFakeNode(t, { features: ["prefer_running"] });
    const rt = createRuntime(
      {
        listSessions: () => [{ session_id: "s1", status: "working" }],
        items: () => ({ items: [], to_seq: 0 }),
      },
      { runtime: "toy", socketPath: node.path, refreshMs: 0, pushDelayMs: 10 },
    );
    t.after(() => rt.stop());
    rt.start();
    await node.ready;
    await node.peer.call("session.watch", { session_id: "s1", since_seq: 0 });
    assert.equal(rt.live("s1", { tokens_down: 10, at: "2026-12-02T07:00:01.000Z" }), false);
    assert.equal(node.all("session.live").length, 0);
  });
});
