import assert from "node:assert/strict";
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { describe, it } from "node:test";
import { fileURLToPath } from "node:url";
import { startFakeNode } from "../../runtime-sdk/testing/fake-node.js";
import {
  createTurnLiveTracker,
  estimateChunkTokens,
  turnOutputTokensFromSteps,
} from "../lib/live-tps.js";
import { createAgyRuntime } from "../lib/runtime.js";

const here = dirname(fileURLToPath(import.meta.url));
const fakeAcp = join(here, "fake-acp-stream.mjs");
const SESSION_ID = "11111111-2222-4333-8444-555555555555";

async function waitFor(fn, timeoutMs = 4000) {
  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const val = fn();
    if (val) return val;
    await new Promise((r) => setTimeout(r, 15));
  }
  throw new Error("timed out waiting for condition");
}

describe("live-tps estimator and tracker", () => {
  it("estimates English, CJK, mixed code, and emoji monotonically regardless of chunking", () => {
    const english = "The quick brown fox jumps over the lazy dog.";
    const cjk = "请帮我分析一下这个模块的架构设计，并给出优化建议。";
    const code = "export function add(a, b) { return a + b; }\n";
    const mixed = `${cjk}\n${english} 🚀 ${code}`;

    const engEst = estimateChunkTokens(english);
    const cjkEst = estimateChunkTokens(cjk);
    const codeEst = estimateChunkTokens(code);
    assert.ok(engEst >= 8 && engEst <= 13, `english est=${engEst}`);
    assert.ok(cjkEst >= 17 && cjkEst <= 25, `cjk est=${cjkEst}`);
    assert.ok(codeEst >= 10 && codeEst <= 16, `code est=${codeEst}`);

    // Splitting into tiny 2-code-unit chunks (preserving surrogate pairs) yields identical float sum.
    let splitSum = 0;
    const chars = [...mixed];
    for (let i = 0; i < chars.length; i += 2) {
      splitSum += estimateChunkTokens(chars.slice(i, i + 2).join(""));
    }
    assert.ok(Math.abs(splitSum - estimateChunkTokens(mixed)) < 1e-9);
    assert.equal(estimateChunkTokens(""), 0);
  });

  it("extracts current-turn PLANNER_RESPONSE output_tokens strictly after baseMax", () => {
    const steps = [
      { step_index: 0, type: "USER_INPUT", content: "prev turn" },
      { step_index: 1, type: "PLANNER_RESPONSE", output_tokens: 999 },
      { step_index: 2, type: "USER_INPUT", content: "cur turn" },
      { step_index: 3, type: "PLANNER_RESPONSE", output_tokens: 140 },
      { step_index: 4, type: "GENERIC", output_tokens: 500 },
      { step_index: 5, type: "PLANNER_RESPONSE", usage: { output_tokens: 85 } },
    ];
    assert.equal(turnOutputTokensFromSteps(steps, 1), 225);
    assert.equal(turnOutputTokensFromSteps(steps, 3), 85);
    assert.equal(turnOutputTokensFromSteps(steps, 5), 0);
  });

  it("tracks thinking/generating phases, throttles chunks, pauses on tools, calibrates monotonically, and cleans up", async () => {
    let clock = Date.parse("2026-12-02T07:00:00.000Z");
    const emitted = [];
    const tracker = createTurnLiveTracker({
      startedAtMs: clock,
      throttleMs: 600,
      heartbeatMs: 0,
      now: () => clock,
      isWatching: () => true,
      onEmit: (p) => {
        emitted.push(p);
        return true;
      },
    });

    // Leading thought chunk emits immediately with thinking: true and millisecond ISO timestamp.
    clock += 500;
    tracker.onChunk("thought", "分析一下当前的系统状态和依赖关系");
    assert.equal(emitted.length, 1);
    assert.equal(emitted[0].thinking, true);
    assert.equal(emitted[0].verb, "Thinking");
    assert.equal(emitted[0].at, "2026-12-02T07:00:00.500Z");
    assert.ok(emitted[0].tokens_down > 0);
    const firstTokens = emitted[0].tokens_down;

    // Rapid chunk within throttle window does not immediately emit a second frame.
    clock += 100;
    tracker.onChunk("thought", "继续推理更多细节内容");
    assert.equal(emitted.length, 1);

    // Switching to message phase flushes immediately with thinking omitted and tokens monotonic.
    clock += 500;
    tracker.onChunk("message", "Here is the detailed analysis of the system.");
    assert.equal(emitted.length, 2);
    assert.equal(emitted[1].thinking, undefined);
    assert.equal(emitted[1].verb, "Generating");
    assert.ok(emitted[1].tokens_down > firstTokens);

    // Entering tool phase immediately emits paused: true and stops token accumulation.
    clock += 400;
    tracker.onToolStart("call-1");
    assert.equal(emitted.length, 3);
    assert.equal(emitted[2].paused, true);
    assert.equal(emitted[2].thinking, undefined);
    const beforeCal = emitted[2].tokens_down;

    // Calibration with lower realTotal must NOT decrease tokens_down (monotonicity).
    assert.equal(tracker.calibrate(beforeCal - 5), false);
    assert.equal(emitted.length, 3);

    // Calibration with higher realTotal advances tokens_down and reuses lastEmitAtIso (gap <= 0, no TPS spike).
    clock += 1000;
    const prevAt = emitted[2].at;
    assert.equal(tracker.calibrate(beforeCal + 80), true);
    assert.equal(emitted.length, 4);
    assert.equal(emitted[3].tokens_down, beforeCal + 80);
    assert.equal(emitted[3].at, prevAt);

    // Tool finishes, next chunk unpauses and advances immediately from calibrated total.
    tracker.onToolEnd("call-1");
    clock += 2000;
    tracker.onChunk("message", "Done with the tool check.");
    assert.equal(emitted.length, 5);
    assert.equal(emitted[4].paused, undefined);
    assert.ok(emitted[4].tokens_down > beforeCal + 80);
    assert.equal(emitted[4].at, "2026-12-02T07:00:04.500Z");

    // End immediately emits null once.
    tracker.end();
    tracker.end();
    assert.equal(emitted.length, 6);
    assert.equal(emitted[5], null);
  });

  it("supports late-joining watcher via syncWatch without dropping accumulated tokens", () => {
    let clock = Date.parse("2026-12-02T07:10:00.000Z");
    let watching = false;
    const emitted = [];
    const tracker = createTurnLiveTracker({
      startedAtMs: clock,
      throttleMs: 600,
      heartbeatMs: 0,
      now: () => clock,
      isWatching: () => watching,
      onEmit: (p) => {
        emitted.push(p);
        return true;
      },
    });

    clock += 1000;
    tracker.onChunk("message", "Accumulated tokens before anyone started watching.");
    assert.equal(emitted.length, 0);
    assert.ok(tracker.tokensDown > 0);

    watching = true;
    clock += 1000;
    assert.equal(tracker.syncWatch(), true);
    assert.equal(emitted.length, 1);
    assert.equal(emitted[0].tokens_down, tracker.tokensDown);
    assert.equal(emitted[0].elapsed_s, 2);
    tracker.end();
    assert.equal(emitted.at(-1), null);
  });
});

describe("Antigravity companion end-to-end session.live (agy & agy2)", () => {
  for (const variant of [
    { runtime: "agy", prefix: "agy-", launcher: "agy" },
    { runtime: "agy2", prefix: "agy2-", launcher: "agy2" },
  ]) {
    it(`streams session.live, pauses during tools, calibrates from transcript, and clears on turn end (${variant.runtime})`, async (t) => {
      const dir = mkdtempSync(join(tmpdir(), `agy-live-${variant.runtime}-`));
      const agyDir = join(dir, "agy");
      const brainDir = join(agyDir, "brain", SESSION_ID);
      const logDir = join(brainDir, ".system_generated", "logs");
      mkdirSync(logDir, { recursive: true });
      const transcriptPath = join(logDir, "transcript.jsonl");
      writeFileSync(transcriptPath, "");
      const updatesFile = join(dir, "updates.jsonl");
      writeFileSync(updatesFile, "");
      writeFileSync(join(dir, "calls.jsonl"), "");
      const binary = join(dir, "agy-fake");
      writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${fakeAcp}' '${dir}' "$@"\n`);
      chmodSync(binary, 0o700);

      const node = await startFakeNode(t);
      const rt = createAgyRuntime({
        socketPath: node.path,
        agyDir,
        home: dir,
        agyBin: binary,
        log: () => {},
        runtime: variant.runtime,
        prefix: variant.prefix,
        launcher: variant.launcher,
        liveThrottleMs: 30,
        liveHeartbeatMs: 0,
        exportPollMs: 40,
        watchPollMs: 40,
        refreshMs: 0,
        pushDelayMs: 10,
      });
      t.after(async () => {
        await rt.stop();
        rmSync(dir, { recursive: true, force: true });
      });

      rt.start();
      await node.ready;

      const pid = `${variant.prefix}${SESSION_ID}`;
      await node.peer.call("session.start", {
        cwd: dir,
        launcher: variant.launcher,
        prompt: "Explain the architecture",
      });
      await node.peer.call("session.watch", { session_id: pid, since_seq: 0 });

      const pushUpdate = (obj) => {
        writeFileSync(updatesFile, `${JSON.stringify(obj)}\n`, { flag: "a" });
      };

      pushUpdate({
        sessionUpdate: "agent_thought_chunk",
        content: { type: "text", text: "先分析代码结构与运行链路" },
      });
      await waitFor(() =>
        node.all("session.live").find((e) => e.session_id === pid && e.live?.thinking === true),
      );

      pushUpdate({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "The architecture has three clean layers across node, runtime, and web." },
      });
      const msgEvt = await waitFor(() =>
        node
          .all("session.live")
          .find((e) => e.session_id === pid && e.live && !e.live.thinking && e.live.tokens_down > 0),
      );
      assert.match(msgEvt.live.at, /\.\d{3}Z$/);

      // Write real step output_tokens into local transcript.jsonl and trigger tool_call to pause + calibrate.
      writeFileSync(
        transcriptPath,
        `${JSON.stringify({
          step_index: 1,
          type: "PLANNER_RESPONSE",
          status: "DONE",
          output_tokens: msgEvt.live.tokens_down + 120,
        })}\n`,
      );
      pushUpdate({
        sessionUpdate: "tool_call",
        toolCallId: "tc-1",
        title: "read_file",
        status: "in_progress",
      });
      const calEvt = await waitFor(() =>
        node
          .all("session.live")
          .find(
            (e) =>
              e.session_id === pid &&
              e.live?.paused === true &&
              e.live?.tokens_down === msgEvt.live.tokens_down + 120,
          ),
      );
      assert.equal(calEvt.live.paused, true);

      pushUpdate({
        sessionUpdate: "tool_call_update",
        toolCallId: "tc-1",
        status: "completed",
      });
      pushUpdate({
        sessionUpdate: "agent_message_chunk",
        content: { type: "text", text: "Finished reading and verified every requirement." },
      });
      const resumedEvt = await waitFor(() =>
        node
          .all("session.live")
          .find(
            (e) =>
              e.session_id === pid &&
              e.live &&
              !e.live.paused &&
              e.live.tokens_down > calEvt.live.tokens_down,
          ),
      );
      assert.ok(resumedEvt.live.tokens_down > calEvt.live.tokens_down);

      // End turn -> companion immediately sends live: null.
      pushUpdate({ end: true });
      await waitFor(() =>
        node.all("session.live").find((e) => e.session_id === pid && e.live === null),
      );

      // Monotonicity check across all non-null live pushes for this session.
      const nonNull = node
        .all("session.live")
        .filter((e) => e.session_id === pid && e.live !== null);
      for (let i = 1; i < nonNull.length; i++) {
        assert.ok(
          (nonNull[i].live.tokens_down ?? 0) >= (nonNull[i - 1].live.tokens_down ?? 0),
          `tokens_down regressed: ${nonNull[i - 1].live.tokens_down} -> ${nonNull[i].live.tokens_down}`,
        );
      }
    });
  }
});
