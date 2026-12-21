import { describe, expect, it, vi } from "vitest";
import type { Session } from "../lib/types";
import * as hub from "../lib/api";
import { pendingFor, readPendingWorkSessions, sidebarPending } from "./pending-work-source";

const session = (id: string, state: Session["state"], extra: Partial<Session> = {}): Session => ({
  machine_id: "machine", session_id: id, title: id, cwd: "/work/example", status: "idle", state, ...extra,
});

describe("pending sessions transport", () => {
  it("stops shared pending reads and retries after app_too_old", async () => {
    vi.useFakeTimers();
    vi.stubGlobal("document", Object.assign(new EventTarget(), { visibilityState: "visible" }));
    const read = vi.spyOn(hub, "api").mockImplementation(async () => {
      hub.noteClientCompatRefusal("app_too_old");
      throw new Error("Hub updated");
    });
    const source = pendingFor("old-client");
    const stop = source.subscribe(() => {});
    try {
      await vi.advanceTimersByTimeAsync(6000);
      expect(source.get().error).toBe(true);
      source.get().retry();
      await vi.advanceTimersByTimeAsync(1);
      expect(read).toHaveBeenCalledTimes(1);
    } finally {
      stop();
      read.mockRestore();
      hub.resetClientCompatRefusal();
      vi.unstubAllGlobals();
      vi.useRealTimers();
    }
  });

  it("pages only missing fold homes, scoped to the manager, without replacing the raw pending set", async () => {
    const child = session("child", "needs_you", { manager: "a", folded_under: "parent" });
    const parent = session("parent", "idle", { manager: "a", children: { total: 1, needs_you: 1 } });
    const read = vi.fn(async (path: string) => {
      const q = new URL(path, "https://example.com").searchParams;
      expect(q.get("manager")).toBe("a");
      expect(q.has("cross_machine_hierarchy")).toBe(false);
      const roots = q.get("roots") === "1";
      const more = roots && !q.has("cursor");
      return { sessions: !roots ? [child] : more ? [{ ...parent, manager: "b" }] : [parent],
        remove: [], revision: "1", total: roots ? 2 : 1, has_more: more, next_cursor: more ? "p2" : undefined };
    });
    const signal = new AbortController().signal;
    const result = await readPendingWorkSessions("a", signal, read, ["sessions_hierarchy"]);
    expect(result).toMatchObject({ sessions: [child], homes: [parent] });
    expect(read).toHaveBeenCalledTimes(3);
    read.mockClear();
    await readPendingWorkSessions("a", signal, read, []);
    expect(read).toHaveBeenCalledTimes(1);
  });

  it("selects the manager's complete pending work set instead of the newest general page", async () => {
    const idle = Array.from({ length: 50 }, (_, i) => session(`idle-${i}`, "idle"));
    const recentPending = Array.from({ length: 50 }, (_, i) => session(`pending-${i}`, "needs_you"));
    const older = session("older work", "needs_you", { assistant: true });
    const firstGeneralPage = [...idle, ...recentPending, older].slice(0, 50);
    expect(sidebarPending(firstGeneralPage, [], {})).toEqual([]);

    const read = vi.fn(async (path: string) => {
      const { searchParams: q } = new URL(path, "https://example.com");
      expect(q.get("scope")).toBe("work");
      expect(q.has("agents_only")).toBe(false);
      expect(q.get("state")).toBe("needs_you");
      expect(q.get("manager")).toBe("manager");
      expect(q.get("summary")).toBe("1");
      const matches = [...idle, ...recentPending, older].filter((s) => s.state === q.get("state"));
      const start = Number(q.get("cursor") || 0);
      const limit = Number(q.get("limit"));
      const end = start + limit;
      return { sessions: matches.slice(start, end), has_more: end < matches.length, next_cursor: String(end), revision: "1", total: matches.length, remove: [] };
    });
    const { sessions } = await readPendingWorkSessions("manager", new AbortController().signal, read);
    expect(read).toHaveBeenCalledTimes(2);
    const rows = sidebarPending(sessions, [{ id: "card", machine_id: "machine", session_id: older.session_id, kind: "permission" }], {});
    expect(rows.filter((r) => r.session?.session_id === older.session_id)).toHaveLength(1);
    expect(sidebarPending(sessions, [], {}).find((r) => r.session?.session_id === older.session_id)?.cards).toEqual([]);
  });
});
