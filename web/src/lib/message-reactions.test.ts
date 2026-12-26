// @vitest-environment jsdom
import { act, createElement } from "react";
import { createRoot } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, expect, it, vi } from "vitest";
import { ApiError, api } from "./api";
import { ReactionCache, useReactionCanWrite, useReactions } from "./message-reactions";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const events = vi.hoisted(() => new Map<string, (event: Record<string, unknown>) => void>());
vi.mock("./api", async original => ({ ...await original<typeof import("./api")>(), api: vi.fn(), credentialOwner: () => "test" }));
vi.mock("./store", () => ({
  onHubEvent: (event: string, cb: (event: Record<string, unknown>) => void) => {
    events.set(event, cb);
    return () => events.delete(event);
  },
}));

const request = vi.mocked(api);
const row = { item_id: "m1", key: "get", actor: "owner", revision: 4 };
const page = { history: "h", revision: 4, can_write: true, items: [row] };
const receipt = { history: "h", base_revision: 4, revision: 5, changed: true, replayed: false, item: { ...row, key: "yes", revision: 5 } };
let cache: ReactionCache;
const failed = vi.fn();
beforeEach(() => {
  request.mockReset();
  failed.mockReset();
  cache = new ReactionCache("host", "chat", "h");
});

it("restarts after a stale cursor and never publishes the discarded page", async () => {
  request.mockResolvedValueOnce({ ...page, next_cursor: "c" })
    .mockRejectedValueOnce(new ApiError(409, "stale_snapshot", {}))
    .mockResolvedValueOnce({ ...page, revision: 6, items: [], next_cursor: "d" })
    .mockResolvedValueOnce({ ...page, revision: 6, items: [{ ...row, actor: "assistant" }] });
  await cache.refresh();
  expect(request.mock.calls.map(([, opts]) => opts?.query?.cursor)).toEqual([undefined, "c", undefined, "d"]);
  expect(cache.completeSnapshotRevision).toBe(6);
  expect(cache.view("m1", "")).toMatchObject({ owner: undefined, assistant: "get" });
});

it("keeps the full watermark unchanged across a newer window and a non-adjacent write", async () => {
  request.mockResolvedValueOnce(page).mockResolvedValueOnce({ ...page, revision: 9 })
    .mockResolvedValueOnce({ ...receipt, base_revision: 9, revision: 10 }).mockRejectedValueOnce(new Error("offline"));
  await cache.refresh();
  await cache.window(["m1"]);
  expect(cache.completeSnapshotRevision).toBe(4);
  await cache.choose("m1", "", "yes", failed);
  expect(cache.completeSnapshotRevision).toBe(4);
});

it.each([
  { changed: false }, { replayed: true }, { base_revision: 2 }, { revision: 7 },
])("does not treat a partial receipt as a complete snapshot %o", async overrides => {
  request.mockResolvedValueOnce(page).mockResolvedValueOnce({ ...receipt, ...overrides }).mockRejectedValueOnce(new Error("offline"));
  await cache.refresh();
  await cache.choose("m1", "", "yes", failed);
  expect(cache.completeSnapshotRevision).toBe(4);
});

it("coalesces taps into the last desired state, sends one mutation at a time and deletes by key and revision", async () => {
  let resolve!: (value: typeof receipt) => void;
  request.mockResolvedValueOnce({ ...page, items: [{ ...row, source_fingerprint: "proof" }] })
    .mockReturnValueOnce(new Promise(r => { resolve = r; }))
    .mockResolvedValueOnce({ ...receipt, base_revision: 5, revision: 6, item: undefined });
  await cache.refresh();
  const done = cache.choose("m1", "proof", "yes", failed);
  cache.choose("m1", "proof", "no", failed);
  expect(cache.view("m1", "proof")).toMatchObject({ owner: "no", pending: true });
  cache.choose("m1", "proof", "no", failed);
  expect(request).toHaveBeenCalledTimes(2);
  resolve(receipt);
  await done;
  expect(request.mock.calls[2][1]).toMatchObject({ method: "DELETE",
    json: { item_id: "m1", source_fingerprint: "proof", history: "h", key: "yes", expected_item_revision: 5 } });
  expect(cache.completeSnapshotRevision).toBe(6);
  expect(cache.view("m1", "proof")).toMatchObject({ owner: undefined, pending: false });
});

it("reuses the operation ID after lost acknowledgement and reconciles a conflict without overwriting", async () => {
  request.mockResolvedValueOnce(page).mockRejectedValueOnce(new Error("lost"))
    .mockRejectedValueOnce(new ApiError(409, "conflict", {}))
    .mockResolvedValueOnce({ ...page, revision: 7, items: [{ ...row, key: "ok" }] }).mockRejectedValueOnce(new Error("offline"));
  await cache.refresh();
  await cache.choose("m1", "", "yes", failed);
  expect(request.mock.calls[1][1]?.json).toEqual(request.mock.calls[2][1]?.json);
  expect(request.mock.calls[1][1]?.json).toMatchObject({ op_id: expect.any(String), expected_item_revision: 4 });
  expect(cache.view("m1", "").owner).toBe("ok");
  expect(failed).toHaveBeenCalledOnce();
});

it("rejects a mismatched fingerprint, a history change and a read-only response", async () => {
  request.mockResolvedValueOnce({ ...page, items: [{ ...row, source_fingerprint: "other" }] })
    .mockResolvedValueOnce({ ...page, history: "new" }).mockResolvedValueOnce({ ...page, can_write: false });
  for (let attempt = 0; attempt < 3; attempt++) {
    await cache.refresh();
    expect(cache.view("m1", "proof").canWrite).toBe(false);
    await cache.choose("m1", "proof", "yes", failed);
  }
  expect(request).toHaveBeenCalledTimes(3);
});

it("shares reads, filters unrelated broadcasts, and reloads on reconnect", async () => {
  request.mockResolvedValue(page);
  const unwatch = cache.watch("m1", vi.fn());
  const second = cache.watch("m2", vi.fn());
  await vi.waitFor(() => expect(cache.completeSnapshotRevision).toBe(4));
  const event = events.get("assistant_message_reactions")!;
  event({ machine_id: "host", session_id: "other", revision: 8 });
  expect(request).toHaveBeenCalledTimes(1);
  event({ machine_id: "host", session_id: "chat", revision: 8 });
  events.get("hello")!({});
  await vi.waitFor(() => expect(request).toHaveBeenCalledTimes(3));
  unwatch();
  second();
  expect(events.size).toBe(0);
});

it("retains a queued choice when the live snapshot overtakes the first write", async () => {
  let resolve!: (value: typeof receipt) => void;
  request.mockResolvedValueOnce(page)
    .mockReturnValueOnce(new Promise(r => { resolve = r; }))
    .mockResolvedValueOnce({ ...page, revision: 6, items: [receipt.item] })
    .mockResolvedValueOnce({ ...page, revision: 6, items: [receipt.item] })
    .mockResolvedValueOnce({ ...receipt, base_revision: 6, revision: 7, item: { ...row, key: "no", revision: 7 } });
  await cache.refresh();
  const done = cache.choose("m1", "", "yes", failed);
  cache.choose("m1", "", "no", failed);
  await cache.refresh();
  resolve(receipt);
  await done;
  expect(cache.view("m1", "")).toMatchObject({ owner: "no", pending: false });
  expect(request.mock.lastCall?.[1]).toMatchObject({ json: { key: "no", expected_item_revision: 5 } });
  expect(failed).not.toHaveBeenCalled();
});

it("useReactionCanWrite skips requests when disabled, shares ReactionCache with useReactions, and unsubscribes on unmount", async () => {
  events.clear();
  const host = document.createElement("div");
  document.body.append(host);
  const root = createRoot(host);
  let canWriteVal = false;
  let reactionsCanWrite = false;

  function DisabledProbe() {
    canWriteVal = useReactionCanWrite({ mid: "host-disabled", sid: "chat-disabled", item: "m1", fingerprint: "fp" }, "h", undefined, false);
    return null;
  }

  try {
    act(() => root.render(createElement(DisabledProbe)));
    expect(canWriteVal).toBe(false);
    expect(request).not.toHaveBeenCalled();
    expect(events.size).toBe(0);

    request
      .mockResolvedValueOnce({ history: "h-shared", revision: 2, can_write: true, items: [] })
      .mockResolvedValueOnce({ history: "h-shared", revision: 3, can_write: false, items: [] });

    function SharedProbe() {
      const { view } = useReactions("host-shared", "chat-shared", "h-shared", undefined, "m1", "fp");
      reactionsCanWrite = view.canWrite;
      canWriteVal = useReactionCanWrite({ mid: "host-shared", sid: "chat-shared", item: "m1", fingerprint: "fp" }, "h-shared", undefined, true);
      return null;
    }

    act(() => root.render(createElement(SharedProbe)));
    await vi.waitFor(() => {
      expect(canWriteVal).toBe(true);
      expect(reactionsCanWrite).toBe(true);
    });
    // Both hooks share a single ReactionCache and issue only one initial GET.
    expect(request).toHaveBeenCalledTimes(1);
    expect(events.has("assistant_message_reactions")).toBe(true);

    // Broadcast update flips can_write to false across both hooks.
    act(() => {
      events.get("assistant_message_reactions")!({ machine_id: "host-shared", session_id: "chat-shared", revision: 3 });
    });
    await vi.waitFor(() => {
      expect(canWriteVal).toBe(false);
      expect(reactionsCanWrite).toBe(false);
    });

    act(() => root.unmount());
    expect(events.size).toBe(0);
  } finally {
    host.remove();
  }
});

it("renders both hooks on the server without subscribing or reading", () => {
  events.clear();
  const source = { mid: "host-ssr", sid: "chat-ssr", item: "m1", fingerprint: "fp" };
  function Probe() {
    const { view } = useReactions(source.mid, source.sid, "h", undefined, source.item, source.fingerprint);
    const enabled = useReactionCanWrite(source, "h", undefined, true);
    const disabled = useReactionCanWrite(source, "h", undefined, false);
    return createElement("i", null, [view.canWrite, enabled, disabled].join());
  }
  expect(renderToStaticMarkup(createElement(Probe))).toBe("<i>false,false,false</i>");
  expect(request).not.toHaveBeenCalled();
  expect(events.size).toBe(0);
});
