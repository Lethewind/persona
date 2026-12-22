import { afterEach, describe, expect, it, vi } from "vitest";
import { ApiError } from "./api";
import {
  checkpointForPrompt, checkpointInSession, checkpointsUnreadable, checkpointsVersion, clearCheckpointSession, requestCheckpoints, setCheckpointItems,
  subscribeCheckpoints, watchCheckpointSession,
} from "./rewind-checkpoints";
import type { Item } from "./types";

const user = (id: string, text: string): Item => ({ id, seq: 0, role: "user", kind: "text", text });
const reply = (id: string): Item => ({ id, seq: 0, role: "assistant", kind: "text", text: "ok" });
const points = [
  { turn: 1, ref: "refs/persona/checkpoints/s/1", hash: "a", created_at: "", changed: 2 },
  { turn: 2, ref: "refs/persona/checkpoints/s/2", hash: "b", created_at: "", changed: 0 },
];

describe("checkpoint for a prompt", () => {
  const items = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0"), user("c#0", "third"), reply("c1#0")];

  it("maps the state before the Nth prompt to turn N", () => {
    expect(checkpointForPrompt(items, "b#0", points)).toEqual(points[0]);
    expect(checkpointForPrompt(items, "c#0", points)).toEqual(points[1]);
  });

  it("has no checkpoint before the first prompt, or for a turn the node did not capture", () => {
    expect(checkpointForPrompt(items, "a#0", points)).toBeNull();
    expect(checkpointForPrompt(items, "c#0", points.slice(0, 1))).toBeNull();
  });

  it("counts one transcript entry once, even across its blocks", () => {
    const image: Item = { id: "b#1", seq: 0, role: "user", kind: "image", image: { mime: "image/png" } };
    const got = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), image, reply("b1#0"), user("c#0", "third")];
    expect(checkpointForPrompt(got, "c#0", points)).toEqual(points[1]);
  });
});

describe("checkpoints read on request (#36533)", () => {
  const first = [user("a#0", "first"), reply("a1#0"), user("b#0", "second"), reply("b1#0")];
  const later = [...first, user("c#0", "third"), reply("c1#0")];
  const settle = () => new Promise((resolve) => setTimeout(resolve, 0));
  const key = "m/on-request";
  afterEach(() => clearCheckpointSession(key));

  it("reads nothing until asked, then once, and again only after a new prompt", async () => {
    const load = vi.fn(async () => points);
    watchCheckpointSession(key, first, load);
    expect(load).not.toHaveBeenCalled();
    expect(checkpointInSession(key, "b#0")).toBeNull();

    requestCheckpoints(key);
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);
    expect(checkpointInSession(key, "b#0")).toEqual({ turn: 1, changed: 2 });

    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);

    setCheckpointItems(key, later);
    expect(checkpointInSession(key, "c#0")).toEqual({ turn: 2, changed: 0 });
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("does not repeat a failed read before the next prompt", async () => {
    const load = vi.fn(async (): Promise<typeof points> => { throw new Error("502"); });
    watchCheckpointSession(key, first, load);
    requestCheckpoints(key);
    await settle();
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(1);
    expect(checkpointInSession(key, "b#0")).toBeNull();
    setCheckpointItems(key, later);
    requestCheckpoints(key);
    await settle();
    expect(load).toHaveBeenCalledTimes(2);
  });

  it("tells listeners when the read lands, and drops a read the chat no longer waits for", async () => {
    let resolve: (value: typeof points) => void = () => {};
    let signal: AbortSignal | undefined;
    const load = vi.fn((s: AbortSignal) => { signal = s; return new Promise<typeof points>((r) => { resolve = r; }); });
    const heard = vi.fn();
    const stop = subscribeCheckpoints(heard);
    watchCheckpointSession(key, first, load);
    heard.mockClear();
    const before = checkpointsVersion();
    requestCheckpoints(key);
    resolve(points);
    await settle();
    expect(heard).toHaveBeenCalledTimes(1);
    expect(checkpointsVersion()).toBeGreaterThan(before);

    setCheckpointItems(key, later);
    requestCheckpoints(key);
    clearCheckpointSession(key);
    expect(signal?.aborted).toBe(true);
    resolve(points);
    await settle();
    expect(checkpointInSession(key, "c#0")).toBeNull();
    stop();
  });

  it("remembers when Git could not read the checkpoints, and forgets it once a read succeeds", async () => {
    let fail: unknown = new ApiError(409, "could not read the checkpoints", { code: "checkpoints_unreadable" });
    const load = vi.fn(async () => { if (fail) throw fail; return points; });
    watchCheckpointSession(key, first, load);
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(true);
    fail = undefined;
    setCheckpointItems(key, later);
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(false);
  });

  it("does not call another failure unreadable", async () => {
    watchCheckpointSession(key, first, async () => { throw new ApiError(502, "bad gateway", {}); });
    requestCheckpoints(key);
    await settle();
    expect(checkpointsUnreadable(key)).toBe(false);
  });

  it("reads nothing for a chat that was never registered (the Labs switch off)", () => {
    expect(() => requestCheckpoints("m/never")).not.toThrow();
    expect(checkpointInSession("m/never", "b#0")).toBeNull();
  });
});
