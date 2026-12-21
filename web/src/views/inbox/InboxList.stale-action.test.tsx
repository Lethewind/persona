// @vitest-environment jsdom
// Needs you's "Mark {days}d+ as done" (explicit, scoped exception to group-clear.ts's "no batch action on Needs you"
// rule, asked for by the user: a batch there usually misses something, but one bounded to items nobody has touched in
// a week carries that risk only for items that were already stale, not for anything live). Scope: open Needs you
// items whose `updated_at` is at least STALE_ACTION_DAYS old (lib/inbox-more.ts isStaleAction); always asks first, however
// few qualify, unlike Clean up all's BULK_CONFIRM_AT; the button stays visible but disabled with none stale.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const calls = vi.hoisted(() => ({ done: [] as { done: boolean; items: { id: string; version?: string }[] }[], items: [] as unknown[], toast: [] as unknown[][] }));
vi.mock("../../lib/api", async (orig) => {
  const m = await orig<typeof import("../../lib/api")>();
  return {
    ...m,
    api: (path: string, init?: { method?: string; json?: { action?: string; items?: { id: string; version?: string }[] } }) => {
      if (path.startsWith("/inbox?")) return Promise.resolve({ items: calls.items });
      if (path.startsWith("/inbox/done/days?")) return Promise.reject(new m.ApiError(404, "not found", { error: "not found" }));
      if (path.startsWith("/inbox/done?")) return Promise.resolve({ items: [] });
      if (path === "/mail/accounts") return Promise.resolve({ accounts: [{ id: "acc1", email: "me@example.com" }] });
      // the section's "Mark {days}d+ as done": the bulk request's done, and its Undo's reopen
      if (path === "/inbox/bulk" && init?.method === "POST") {
        const body = { done: init.json?.action === "done", items: init.json?.items ?? [] };
        calls.done.push(body);
        const ids = new Set(body.items.map((x) => x.id));
        const at = body.done ? new Date().toISOString() : null;
        return Promise.resolve({ changed: (calls.items as { id: string }[]).filter((x) => ids.has(x.id)).map((x) => ({ ...x, done_at: at, done_by: body.done ? "user" : null })), unchanged: [], skipped: [] });
      }
      return Promise.resolve({});
    },
  };
});
vi.mock("../../lib/store", async (orig) => {
  const m = await orig<typeof import("../../lib/store")>();
  return { ...m, useStore: <T,>(sel: (s: ReturnType<typeof m.getState>) => T) => m.useStore((s) => sel({ ...s, loaded: true })) };
});
vi.mock("../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../ui/atoms")>()),
  toast: (...a: unknown[]) => void calls.toast.push(a),
}));

import { reloadInbox, resetInboxForTests, type InboxItem } from "../../lib/inbox";
import { resetMailForTests } from "../../lib/mail";
import { Inbox } from "./Inbox";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const ago = (hours: number) => new Date(Date.now() - hours * 3_600_000).toISOString();
const item = (id: string, patch: Partial<InboxItem> = {}): InboxItem => ({
  id, source: "lark", kind: "dm", account: "feishu", account_name: "Lark", title: `chat ${id}`, preview: "", count: 1, updated_at: ago(1), tier: "action", version: `v-${id}`, ...patch,
});

let host: HTMLDivElement;
let root: Root;
const flush = async () => {
  for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); });
};
const button = (text: string) => [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === text);
const click = async (el: Element | null | undefined) => {
  expect(el).toBeTruthy();
  await act(async () => (el as HTMLElement).click());
  await flush();
};
const dialogButton = (text: string) => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent?.trim() === text);
const rows = () => [...host.querySelectorAll<HTMLElement>("[data-item]")].map((el) => el.dataset.item);

beforeEach(async () => {
  calls.done = [];
  calls.toast = [];
  localStorage.clear();
  resetInboxForTests();
  resetMailForTests();
  vi.stubGlobal("CSS", { escape: (v: string) => v });
  Element.prototype.scrollIntoView = vi.fn();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const render = async () => {
  act(() => root.render(<Inbox onToggleSidebar={() => {}} />));
  await flush();
};

const STALE_LABEL = "标记超过 7 天的为已处理";

describe('Needs you\'s "Mark {days}d+ as done" (user-requested, scoped exception to group-clear.ts)', () => {
  it("is disabled, not hidden, when nothing in Needs you is 7+ days stale", async () => {
    calls.items = [item("a1", { updated_at: ago(1) }), item("a2", { updated_at: ago(24 * 2) })];
    await render();
    const btn = button(STALE_LABEL);
    expect(btn).toBeTruthy();
    expect(btn!.disabled).toBe(true);
  });

  it("enables once at least one Needs you item is 7+ days stale", async () => {
    calls.items = [item("a1", { updated_at: ago(1) }), item("a2", { updated_at: ago(24 * 8) })];
    await render();
    expect(button(STALE_LABEL)!.disabled).toBe(false);
  });

  it("asks first, however few qualify, naming the exact count", async () => {
    calls.items = [item("a1", { updated_at: ago(24 * 10) })];
    await render();
    await click(button(STALE_LABEL));
    expect(calls.done).toEqual([]); // not sent until confirmed
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("1");
    await click(dialogButton("标记 1 条为已处理"));
    expect(calls.done).toEqual([{ done: true, items: [{ id: "a1", version: "v-a1" }] }]);
  });

  it("only the stale items go, not the whole Needs you section, and sends action=done not dismiss", async () => {
    calls.items = [
      item("a1", { updated_at: ago(24 * 10) }), // stale
      item("a2", { updated_at: ago(24 * 9) }), // stale
      item("a3", { updated_at: ago(1) }), // fresh: untouched
    ];
    await render();
    await click(button(STALE_LABEL));
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("2");
    await click(dialogButton("标记 2 条为已处理"));
    expect(calls.done.length).toBe(1);
    expect(calls.done[0].done).toBe(true);
    expect(calls.done[0].items.map((x) => x.id).sort()).toEqual(["a1", "a2"]);
    expect(rows()).not.toContain("a1");
    expect(rows()).not.toContain("a2");
    expect(rows()).toContain("a3");
  });

  it("can be cancelled without sending any request", async () => {
    calls.items = [item("a1", { updated_at: ago(24 * 10) })];
    await render();
    await click(button(STALE_LABEL));
    await click(dialogButton("取消"));
    expect(calls.done).toEqual([]);
    expect(rows()).toContain("a1");
  });

  it("drops an item from the confirm (and never sends it) if it turns fresh while the dialog waits", async () => {
    calls.items = [item("a1", { updated_at: ago(24 * 10) }), item("a2", { updated_at: ago(24 * 10) })];
    await render();
    await click(button(STALE_LABEL));
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("2");
    // a1 gets a brand-new message while the user is still looking at the confirm dialog
    calls.items = [item("a1", { updated_at: ago(0) }), item("a2", { updated_at: ago(24 * 10) })];
    await act(async () => { await reloadInbox(); });
    expect(document.querySelector('[role="dialog"]')?.textContent).toContain("1");
    await click(dialogButton("标记 1 条为已处理"));
    expect(calls.done.length).toBe(1);
    expect(calls.done[0].items.map((x) => x.id)).toEqual(["a2"]);
    expect(rows()).toContain("a1"); // never touched
  });

  it("keeps the usual Undo toast after confirming", async () => {
    calls.items = [item("a1", { updated_at: ago(24 * 10) })];
    await render();
    await click(button(STALE_LABEL));
    await click(dialogButton("标记 1 条为已处理"));
    const [, , undo] = calls.toast.at(-1) as [string, string, { label: string; run: () => void }];
    expect(undo.label).toBe("撤销");
    await act(async () => undo.run());
    await flush();
    expect(calls.done.at(-1)).toMatchObject({ done: false });
    expect(calls.done.at(-1)!.items.map((x) => x.id)).toEqual(["a1"]);
  });

  it("FYI and Collapsed keep their own buttons; the stale-items button is Needs you's alone", async () => {
    calls.items = [item("a1", { updated_at: ago(24 * 10) }), item("f1", { tier: "fyi", updated_at: ago(24 * 10) })];
    await render();
    await click(host.querySelector('[data-bar-choice="all"]'));
    expect(button("全部设为已看")).toBeTruthy();
    expect(button(STALE_LABEL)).toBeTruthy();
  });
});
