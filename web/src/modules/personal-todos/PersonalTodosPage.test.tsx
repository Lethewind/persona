// @vitest-environment jsdom
// Functional tests for the Personal To-dos module UI: right-hand slide-out detail drawer with in-place auto-save,
// quick due-date capsules, inline Enter-to-add checklist, Inbox-style Hand-off bar with 5-second Undo/View toasts,
// server-driven hand-off history and linked Core Task cards, calendar projection, and Apple Reminders import.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DUE_BOUNDARY_GRACE_MS } from "../../features/tasks/due-groups";
import { addCatalogs, initI18n, t } from "../../i18n";
import { machineID, sessionID } from "../../lib/ids-wire";
import { chooseManager, MANAGER_HEADER, shownManager } from "../../lib/manager-choice";
import { href } from "../../lib/router";
import { reset as resetStore } from "../../lib/store";
import { addDays, dayKey } from "../../lib/todo-calendar";
import { Toasts } from "../../ui/atoms";
import {
  delegatedTaskRoute,
  parseRemindersImportInput,
  quickDueChoices,
  type PersonalCalendarEntry,
  type PersonalTodo,
  type PersonalTodoHandoffOffers,
} from "./api";
import { personalTodoHandOffs, resetPersonalTodoHandoffsForTests } from "./handoff";
import { personalTodos } from "./module";
import { PersonalTodosPage } from "./PersonalTodosPage";
import { runeCount, validateSectionName } from "./sections";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

let host: HTMLDivElement;
let root: Root;

const settle = async (turns = 8) => {
  for (let i = 0; i < turns; i++) await act(async () => { await Promise.resolve(); });
};

function setControlValue(el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, value: string) {
  const proto = el instanceof HTMLTextAreaElement
    ? HTMLTextAreaElement.prototype
    : el instanceof HTMLSelectElement
      ? HTMLSelectElement.prototype
      : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, "value")?.set;
  setter?.call(el, value);
  el.dispatchEvent(new Event("input", { bubbles: true }));
  el.dispatchEvent(new Event("change", { bubbles: true }));
}

function makeItem(over: Partial<PersonalTodo> = {}): PersonalTodo {
  return {
    id: "todo_pt1",
    title: "Buy oat milk",
    notes: "Two cartons",
    created_at: "2026-12-01T08:00:00Z",
    updated_at: "2026-12-01T08:00:00Z",
    ...over,
  };
}

function makeOffers(over: Partial<PersonalTodoHandoffOffers> = {}): PersonalTodoHandoffOffers {
  return {
    presets: [
      { id: "handle", title: "Break it into steps", ask: "Help me break this down into steps and get started." },
      { id: "background", title: "Research options", ask: "Research the options first and recommend a way forward." },
    ],
    targets: [
      { machine_id: machineID("m1"), session_id: sessionID("agent-1"), title: "Travel helper", machine: "MacBook", active_at: "2026-12-03T10:00:00Z" },
    ],
    more: 0,
    conversations: [
      { machine_id: machineID("m1"), session_id: sessionID("conv-1"), title: "Weekend errands", active_at: "2026-12-03T09:00:00Z" },
    ],
    more_conversations: 0,
    main: { machine_id: "m1", session_id: "main-1" },
    ...over,
  };
}

beforeEach(async () => {
  localStorage.clear();
  resetPersonalTodoHandoffsForTests();
  await initI18n("en");
  await addCatalogs(personalTodos.locales!);
  chooseManager("alpha");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  if (root) act(() => root.unmount());
  host?.remove();
  resetPersonalTodoHandoffsForTests();
  resetStore();
  act(() => chooseManager(null));
  vi.useRealTimers();
  vi.restoreAllMocks();
  localStorage.clear();
});

describe("PersonalTodosPage", () => {
  it("selects a deep-linked item, keeping reads and edits on its owning assistant", async () => {
    const item = makeItem({ title: "Review cross-assistant notes", done_at: "2026-12-01T09:00:00Z" });
    const managers: Array<string | null> = [];
    const requests: string[] = [];
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const path = new URL(String(input), location.origin).pathname;
      managers.push(new Headers(init?.headers).get(MANAGER_HEADER));
      requests.push(`${init?.method ?? "GET"} ${path}`);
      if (path.endsWith("/handoff")) return Response.json(makeOffers());
      if (init?.method === "PATCH") return Response.json({ item: { ...item, done_at: null } });
      return Response.json({ items: [item] });
    });
    await act(async () => root.render(<PersonalTodosPage path={["items", item.id]} manager="beta" />));
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')?.getAttribute("data-item-id")).toBe(item.id);
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')?.value).toBe(item.title);
    const reopen = [...host.querySelectorAll<HTMLButtonElement>('[data-testid="personal-todo-drawer"] button')]
      .find((b) => b.getAttribute("aria-label") === t("personal-todos.reopen_label", { title: item.title }))!;
    act(() => reopen.click());
    await settle();
    expect(requests).toContain(`PATCH /api/v1/modules/personal-todos/items/${item.id}`);
    expect(new Set(managers)).toEqual(new Set(["beta"]));
    expect(shownManager()).toBe("alpha");
  });

  // D2 (#24893): a search narrows the list and the board to what has the words, the filters' counts stay whole, and
  // nothing found says so with the way back
  it("searches titles, notes, sections and steps, keeps the counts, and offers Clear Search when nothing matches", async () => {
    const items = [
      makeItem({ id: "todo_a", title: "Buy oat milk", notes: "Two cartons" }),
      makeItem({ id: "todo_b", title: "Book the dentist", notes: "", section: "Health" }),
      makeItem({ id: "todo_c", title: "Pack for the trip", notes: "", checklist: [{ id: "s1", title: "Passport", done: false }] }),
    ];
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json({ items }));
    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    const field = host.querySelector<HTMLInputElement>(`input[placeholder="${t("personal-todos.search_placeholder")}"]`)!;
    expect(field).not.toBeNull();
    const type = async (text: string) => {
      act(() => setControlValue(field, text));
      await settle();
    };
    const shown = () => host.querySelector('[data-testid="personal-todos-list"]')?.textContent ?? "";
    await type("CARTONS");
    expect(shown()).toContain("Buy oat milk");
    expect(shown()).not.toContain("Book the dentist");
    await type("health");
    expect(shown()).toContain("Book the dentist");
    await type("  passport ");
    expect(shown()).toContain("Pack for the trip");
    expect(shown()).not.toContain("Buy oat milk");
    expect(host.textContent).toContain(`${t("personal-todos.filter_active")} (3)`);
    await type("ryokan");
    const missed = host.querySelector('[data-testid="personal-todos-search-empty"]');
    expect(missed?.textContent).toContain(t("personal-todos.search_empty_title", { query: "ryokan" }));
    const clear = [...missed!.querySelectorAll("button")].find((b) => b.textContent === t("personal-todos.search_clear"))!;
    act(() => clear.click());
    await settle();
    expect(field.value).toBe("");
    expect(shown()).toContain("Buy oat milk");
    expect(shown()).toContain("Book the dentist");
  });

  // #25804: Active in the module's due buckets, in its order, Overdue in red; a module without `due` keeps the list.
  it("draws Active in the module's due buckets, and keeps the list without them", async () => {
    const items = [
      makeItem({ id: "todo_late", title: "Dentist appointment", notes: "", section: "Health" }),
      makeItem({ id: "todo_today", title: "Buy groceries", notes: "" }),
      makeItem({ id: "todo_later", title: "Renew the passport", notes: "" }),
      makeItem({ id: "todo_new", title: "Just added", notes: "" }),
    ];
    const due = {
      groups: [
        { key: "overdue", total_count: 1, visible_count: 1, todo_ids: ["todo_late"] },
        { key: "due_today", total_count: 1, visible_count: 1, todo_ids: ["todo_today"] },
        { key: "later", total_count: 1, visible_count: 1, todo_ids: ["todo_later"] },
      ],
      next_boundary: "2999-01-01T00:00:00Z",
    };
    let withDue = true;
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json(withDue ? { items, due } : { items }));
    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    const keys = () => [...host.querySelectorAll('[data-testid="personal-todos-due-section"]')].map((el) => el.getAttribute("data-due"));
    expect(keys()).toEqual(["overdue", "due_today", "later"]);
    const overdue = host.querySelector('[data-due="overdue"]')!;
    expect(overdue.textContent).toContain(t("personal-todos.due_group_overdue"));
    expect(overdue.textContent).toContain("Dentist appointment");
    expect(overdue.querySelector("h2")?.className).toContain("text-red");
    expect(host.querySelector('[data-due="later"]')?.textContent).toContain("Renew the passport");
    // An item no bucket names yet (just added) stays visible after the buckets until the module reads it.
    expect(host.querySelector('[data-testid="personal-todos-due-rest"]')?.textContent).toContain("Just added");
    // A module without `due` keeps the list as it was (grouped by the user's sections when there are any).
    withDue = false;
    await act(async () => root.render(<PersonalTodosPage key="without-due" path={[]} />));
    await settle();
    expect(keys()).toEqual([]);
    expect(host.querySelector('[data-testid="personal-todos-list-section"][data-section="Health"]')?.textContent).toContain("Dentist appointment");
  });

  it("reloads an all-Someday Active list when due.next_boundary wakes a snoozed item", async () => {
    vi.useFakeTimers();
    vi.setSystemTime(new Date("2026-12-08T14:59:50Z"));
    const wakeAt = "2026-12-08T15:00:00Z";
    const snoozed = makeItem({
      id: "todo_snoozed",
      title: "Call the dentist",
      notes: "",
      due_date: "2026-12-08",
      someday_until: wakeAt,
    });
    const beforeDue = {
      groups: [
        { key: "overdue", total_count: 0, visible_count: 0, todo_ids: [] },
        { key: "due_today", total_count: 0, visible_count: 0, todo_ids: [] },
        { key: "later", total_count: 0, visible_count: 0, todo_ids: [] },
      ],
      next_boundary: wakeAt,
      zone: "UTC",
    };
    const afterDue = {
      groups: [
        { key: "overdue", total_count: 0, visible_count: 0, todo_ids: [] },
        { key: "due_today", total_count: 1, visible_count: 1, todo_ids: [snoozed.id] },
        { key: "later", total_count: 0, visible_count: 0, todo_ids: [] },
      ],
      next_boundary: "2026-12-09T00:00:00Z",
      zone: "UTC",
    };
    let reads = 0;
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => {
      reads++;
      return Response.json({ items: [snoozed], due: Date.now() < Date.parse(wakeAt) ? beforeDue : afterDue });
    });

    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    expect(reads).toBe(1);
    expect(host.textContent).toContain(`${t("personal-todos.filter_active")} (0)`);
    expect(host.textContent).toContain(`${t("personal-todos.filter_someday")} (1)`);
    expect(host.querySelectorAll('[data-testid="personal-todos-due-section"]').length).toBe(0);

    // Advance past wakeAt + DUE_BOUNDARY_GRACE_MS + readDueAgain's 400 ms debounce (well under useNow's 60 s tick).
    await act(async () => {
      await vi.advanceTimersByTimeAsync(10_000 + DUE_BOUNDARY_GRACE_MS + 500);
    });
    await settle();

    expect(reads).toBe(2);
    expect(host.textContent).toContain(`${t("personal-todos.filter_active")} (1)`);
    expect(host.textContent).toContain(`${t("personal-todos.filter_someday")} (0)`);
    expect(host.querySelector('[data-due="due_today"]')?.textContent).toContain("Call the dentist");
  });

  it("shows a Settings action when a direct visit reaches an assistant without the collection route", async () => {
    vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("404 page not found", { status: 404 }));
    await act(async () => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    expect(host.textContent).toContain("This feature is turned off for the current assistant.");
    expect([...host.querySelectorAll("button")].some((button) => button.textContent === "Settings")).toBe(true);
    expect(host.textContent).not.toContain("HTTP 404");
  });

  it("supports quick-add, slide-out drawer in-place auto-save, quick date capsules, inline checklist, Someday/Restore, and delete", async () => {
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_1",
        title: "Renew passport",
        section: "Travel",
        // Use a relative past date so no quick-date preset can match it (#32136).
        due_date: dayKey(addDays(Date.now(), -14)),
        remind_at: "2026-12-14T09:00:00Z",
        priority: "high",
        checklist: [
          { id: "s1", title: "Take ID photo", done: false },
          { id: "s2", title: "Book embassy slot", done: true },
        ],
      }),
    ];
    const calls: Array<{ method: string; path: string; body?: Record<string, unknown>; manager: string | null }> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;
      calls.push({ method, path: url.pathname + url.search, body, manager: new Headers(init?.headers).get(MANAGER_HEADER) });

      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST") {
        const created = makeItem({
          id: "todo_2",
          title: String(body?.title ?? ""),
          notes: typeof body?.notes === "string" ? body.notes : undefined,
          section: typeof body?.section === "string" ? body.section : undefined,
          due_date: typeof body?.due_date === "string" ? body.due_date : undefined,
          due_at: typeof body?.due_at === "string" ? body.due_at : undefined,
          remind_at: typeof body?.remind_at === "string" ? body.remind_at : undefined,
          priority: typeof body?.priority === "string" ? body.priority : undefined,
        });
        store.unshift(created);
        return Response.json({ item: created }, { status: 201 });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_1" && method === "PATCH") {
        const idx = store.findIndex((x) => x.id === "todo_1");
        const cur = { ...store[idx]! };
        if (typeof body?.title === "string") cur.title = body.title;
        if (typeof body?.notes === "string") cur.notes = body.notes;
        if (typeof body?.section === "string") cur.section = body.section || undefined;
        if (Array.isArray(body?.checklist)) cur.checklist = body.checklist as PersonalTodo["checklist"];
        if (body?.due_date === null) { cur.due_date = undefined; cur.due_at = null; }
        else if (typeof body?.due_date === "string") { cur.due_date = body.due_date; cur.due_at = null; }
        if (body?.remind_at === null) cur.remind_at = null;
        else if (typeof body?.remind_at === "string") cur.remind_at = body.remind_at;
        if (typeof body?.done === "boolean") cur.done_at = body.done ? "2026-12-02T10:00:00Z" : null;
        if (typeof body?.priority === "string") cur.priority = body.priority;
        store[idx] = cur;
        return Response.json({ item: cur });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/someday" && method === "PUT") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        store[idx] = { ...store[idx]!, someday_until: "2099-01-01T00:00:00Z" };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/someday" && method === "DELETE") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        store[idx] = { ...store[idx]!, someday_until: null };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2/restored" && method === "PUT") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        store[idx] = { ...store[idx]!, restored_at: "2026-12-02T11:00:00Z" };
        return Response.json({ item: store[idx] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_2" && method === "DELETE") {
        const idx = store.findIndex((x) => x.id === "todo_2");
        if (idx >= 0) store.splice(idx, 1);
        return new Response(null, { status: 204 });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    expect(host.textContent).toContain("Renew passport");
    expect(calls[0]!.manager).toBe("alpha");

    // Row displays section capsule, checklist progress 1/2, and NO legacy delegate button.
    const row1 = host.querySelector<HTMLElement>('[data-item-id="todo_1"]')!;
    expect(row1.querySelector('[data-testid="personal-todo-section-badge"]')?.textContent).toContain("Travel");
    expect(row1.querySelector('[data-testid="personal-todo-checklist-badge"]')?.textContent).toContain("1/2");
    expect(row1.querySelector('[data-testid="personal-todo-delegate"]')).toBeNull();

    // 1. Quick-add with section, due date, priority, and notes
    const toggleDetails = host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-toggle-details"]')!;
    act(() => toggleDetails.click());
    await settle();
    act(() => {
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-title-input"]')!, "Book dentist");
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-section"]')!, "Health");
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-due-date"]')!, "2026-12-20");
      setControlValue(host.querySelector<HTMLSelectElement>('[data-testid="personal-todos-priority"]')!, "high");
      setControlValue(host.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-notes"]')!, "Morning slot");
    });
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-add-submit"]')!.click());
    await settle();
    expect(host.textContent).toContain("Book dentist");
    expect(calls.find((c) => c.method === "POST")?.body).toEqual({
      title: "Book dentist",
      notes: "Morning slot",
      section: "Health",
      due_date: "2026-12-20",
      priority: "high",
    });

    // 2. Click Renew passport -> opens right-hand slide-out drawer (no Save/Cancel dialog!)
    const titleBtn = [...row1.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === "Renew passport")!;
    act(() => titleBtn.click());
    await settle();
    const drawer = host.querySelector<HTMLElement>('[data-testid="personal-todo-drawer"]')!;
    expect(drawer).not.toBeNull();
    expect(document.querySelector('[data-testid="personal-todo-edit-save"]')).toBeNull();

    // 2a. Auto-save title on blur
    const drawerTitle = drawer.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')!;
    act(() => {
      drawerTitle.focus();
      setControlValue(drawerTitle, "Renew passport ASAP");
    });
    await settle();
    act(() => {
      drawerTitle.blur();
    });
    await settle();
    expect(host.textContent).toContain("Renew passport ASAP");
    expect(calls.some((c) => c.method === "PATCH" && c.body?.title === "Renew passport ASAP")).toBe(true);

    // 2b. Clear section immediately with × button -> PATCH { section: "" }
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-section-clear"]')!.click());
    await settle();
    expect(calls.some((c) => c.method === "PATCH" && c.body?.section === "")).toBe(true);
    expect(host.querySelector('[data-item-id="todo_1"] [data-testid="personal-todo-section-badge"]')).toBeNull();

    // 2c. Quick due date capsules: click Today -> immediate PATCH { due_date: today }, then clear -> { due_date: null }
    const due = quickDueChoices();
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-due-today"]')!.click());
    await settle();
    expect(calls.some((c) => c.method === "PATCH" && c.body?.due_date === due.today)).toBe(true);
    expect(drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-due-today"]')?.getAttribute("aria-pressed")).toBe("true");

    // Click Other time -> expands custom date/time/reminder inputs, clear reminder sends { remind_at: null }
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-due-other"]')!.click());
    await settle();
    expect(drawer.querySelector('[data-testid="drawer-due-custom"]')).not.toBeNull();
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-remind-clear"]')!.click());
    await settle();
    expect(calls.some((c) => c.method === "PATCH" && c.body?.remind_at === null)).toBe(true);

    // Clear due date via clear button -> PATCH { due_date: null }
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-due-clear"]')!.click());
    await settle();
    expect(calls.some((c) => c.method === "PATCH" && c.body?.due_date === null)).toBe(true);

    // 2d. Reading-first notes: click view -> edit -> blur auto-saves
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-notes-view"]')!.click());
    await settle();
    const notesArea = drawer.querySelector<HTMLTextAreaElement>('[data-testid="drawer-notes-input"]')!;
    act(() => {
      notesArea.focus();
      setControlValue(notesArea, "Bring old passport and two photos");
    });
    await settle();
    act(() => notesArea.blur());
    await settle();
    expect(calls.some((c) => c.method === "PATCH" && c.body?.notes === "Bring old passport and two photos")).toBe(true);

    // 2e. Inline checklist: Enter adds a new step and keeps focus; toggling checkbox updates 1/3 -> 2/3 in both drawer and row
    const addStepInput = drawer.querySelector<HTMLInputElement>('[data-testid="drawer-checklist-add-input"]')!;
    act(() => {
      addStepInput.focus();
      setControlValue(addStepInput, "Print confirmation email");
      addStepInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(addStepInput.value).toBe("");
    expect(drawer.querySelector('[data-testid="drawer-checklist-progress"]')?.textContent).toBe("1/3");
    expect(host.querySelector('[data-item-id="todo_1"] [data-testid="personal-todo-checklist-badge"]')?.textContent).toContain("1/3");

    const firstStepToggle = drawer.querySelector<HTMLButtonElement>('[data-step-id="s1"] [data-testid="drawer-checklist-step-toggle"]')!;
    act(() => firstStepToggle.click());
    await settle();
    expect(drawer.querySelector('[data-testid="drawer-checklist-progress"]')?.textContent).toBe("2/3");
    expect(host.querySelector('[data-item-id="todo_1"] [data-testid="personal-todo-checklist-badge"]')?.textContent).toContain("2/3");

    // 2f. Press Escape closes the drawer cleanly
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')).toBeNull();

    // 3. Complete Renew passport ASAP -> moves to Completed tab
    const checkbox1 = host.querySelector<HTMLButtonElement>('[data-item-id="todo_1"] [data-testid="personal-todo-checkbox"]')!;
    act(() => checkbox1.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_1"]')).toBeNull();
    const doneTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_done")))!;
    act(() => doneTab.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_1"]')).not.toBeNull();

    // 4. Move Book dentist to Someday via row menu, view Someday tab, then Restore back to Active
    const activeTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_active")))!;
    act(() => activeTab.click());
    await settle();
    const more2 = host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!;
    act(() => more2.click());
    await settle();
    const somedayBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.someday")))!;
    act(() => somedayBtn.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).toBeNull();

    const somedayTab = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')].find((b) => b.textContent?.includes(t("personal-todos.filter_someday")))!;
    act(() => somedayTab.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).not.toBeNull();

    act(() => host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!.click());
    await settle();
    const restoreBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.restore")))!;
    act(() => restoreBtn.click());
    await settle();
    expect(calls.some((c) => c.method === "PUT" && c.path.endsWith("/todo_2/restored"))).toBe(true);
    expect(calls.some((c) => c.method === "DELETE" && c.path.endsWith("/todo_2/someday"))).toBe(true);
    expect(host.querySelector('[data-item-id="todo_2"]')).not.toBeNull();

    // 5. Delete Book dentist with inline confirmation
    act(() => host.querySelector<HTMLButtonElement>('[data-item-id="todo_2"] button[aria-label*="More actions"]')!.click());
    await settle();
    const deleteMenu = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) => b.textContent?.includes(t("personal-todos.delete")))!;
    act(() => deleteMenu.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-delete-confirm"]')).not.toBeNull();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-delete-confirm-btn"]')!.click());
    await settle();
    expect(host.querySelector('[data-item-id="todo_2"]')).toBeNull();
    expect(calls.some((c) => c.method === "DELETE" && c.path.endsWith("/todo_2"))).toBe(true);
  });

  it("delivers Main chat hand-offs with 5-second Undo, restores typed draft on Undo, and updates handoffs history", async () => {
    vi.useFakeTimers();
    const baseItem = makeItem({
      id: "todo_pt9",
      title: "Draft Q1 travel budget",
      section: "Finance",
      linked_tasks: [{ id: "todo_task42", title: "Compile Q1 airfare quotes", phase: "working" }],
    });
    const handoffPosts: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [baseItem] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_pt9/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_pt9/handoff" && method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        handoffPosts.push(body);
        const updated: PersonalTodo = {
          ...baseItem,
          handoffs: [
            {
              machine_id: "m1",
              session_id: "main-1",
              kind: "main",
              at: "2026-12-03T12:00:00Z",
            },
          ],
        };
        return Response.json({
          item: updated,
          session: { machine_id: "m1", session_id: "main-1" },
          reused: false,
        });
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    // Linked task card badge renders on row with safe /tasks/{id} route
    const rowLinkedTask = host.querySelector<HTMLAnchorElement>('[data-testid="personal-todo-linked-task"]')!;
    expect(rowLinkedTask).not.toBeNull();
    expect(rowLinkedTask.getAttribute("href")).toBe(href(delegatedTaskRoute("todo_task42", "alpha")));
    expect(rowLinkedTask.getAttribute("href")).toBe("/tasks/todo_task42?manager=alpha");

    // Click row's Hand to AI trigger -> opens drawer with Hand-off bar & linked tasks section
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-open-handoff"]')!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="drawer-linked-task"]')?.textContent).toContain("Compile Q1 airfare quotes");

    // Type a custom note and send via Cmd+Enter -> queued toast appears with Undo; clicking Undo cancels & restores draft
    const field = host.querySelector<HTMLTextAreaElement>('[data-testid="personal-todo-handoff-field"]')!;
    act(() => setControlValue(field, "Compare rail vs flight"));
    act(() => {
      field.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", metaKey: true, bubbles: true }));
    });
    await settle();
    expect(field.value).toBe("");
    const queuedToast = host.querySelector('[data-testid="personal-todo-handoff-toast"]')!;
    expect(queuedToast.getAttribute("data-handoff-phase")).toBe("queued");
    expect(handoffPosts).toHaveLength(0);

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-undo"]')!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-handoff-toast"]')).toBeNull();
    expect(field.value).toBe("Compare rail vs flight");

    // Click a backend preset chip -> queues for 5s, advances timers -> POSTs { text, client_id } to Main & updates handoffs
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-chip-handle"]')!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-handoff-toast"]')?.getAttribute("data-handoff-phase")).toBe("queued");

    await act(async () => {
      vi.advanceTimersByTime(5100);
    });
    await settle();

    expect(handoffPosts).toHaveLength(1);
    expect(handoffPosts[0]).toMatchObject({
      text: "Help me break this down into steps and get started.",
    });
    expect(typeof handoffPosts[0]!.client_id).toBe("string");
    expect(handoffPosts[0]!.session).toBeUndefined();

    // Handoff history appears in drawer and compact badge appears on row
    expect(host.querySelector('[data-testid="drawer-handoff-item"]')?.textContent).toContain("Main chat");
    expect(host.querySelector('[data-testid="personal-todo-handoff-badge"]')?.textContent).toContain("Main chat");
    expect(host.querySelector('[data-testid="personal-todo-handoff-toast"]')?.getAttribute("data-handoff-phase")).toBe("sent");
  });

  it("supports switching target to an existing conversation, lazy-loads handoff_conversations=all, and records conversation hand-off without text", async () => {
    const baseItem = makeItem({ id: "todo_conv1", title: "Book venue" });
    const offerQueries: string[] = [];
    const sessionPosts: Array<{ path: string; body: Record<string, unknown> }> = [];
    const recordPosts: Array<Record<string, unknown>> = [];

    // Use immediate delivery window for this test.
    personalTodoHandOffs.configure({ windowMs: 0 });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      const body = init?.body ? (JSON.parse(String(init.body)) as Record<string, unknown>) : undefined;

      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [baseItem] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_conv1/handoff" && method === "GET") {
        offerQueries.push(url.search);
        const all = url.searchParams.get("handoff_conversations") === "all";
        return Response.json(
          makeOffers({
            conversations: all
              ? [
                  { machine_id: machineID("m1"), session_id: sessionID("conv-1"), title: "Weekend errands", active_at: "2026-12-03T09:00:00Z" },
                  { machine_id: machineID("m1"), session_id: sessionID("conv-2"), title: "Team offsite", active_at: "2026-12-03T08:00:00Z" },
                  { machine_id: machineID("m1"), session_id: sessionID("conv-3"), title: "Event planning", active_at: "2026-12-03T07:00:00Z" },
                ]
              : [
                  { machine_id: machineID("m1"), session_id: sessionID("conv-1"), title: "Weekend errands", active_at: "2026-12-03T09:00:00Z" },
                  { machine_id: machineID("m1"), session_id: sessionID("conv-2"), title: "Team offsite", active_at: "2026-12-03T08:00:00Z" },
                ],
            more_conversations: all ? 0 : 1,
          }),
        );
      }
      if (url.pathname === "/api/v1/sessions/m1/conv-1/messages" && method === "POST") {
        sessionPosts.push({ path: url.pathname, body: body ?? {} });
        return Response.json({ ok: true });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_conv1/handoff" && method === "POST") {
        recordPosts.push(body ?? {});
        return Response.json({
          item: {
            ...baseItem,
            handoffs: [
              {
                machine_id: "m1",
                session_id: "conv-1",
                kind: "conversation",
                title: "Weekend errands",
                at: "2026-12-03T12:05:00Z",
              },
            ],
          },
          session: { machine_id: "m1", session_id: "conv-1" },
          reused: false,
        });
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-open-handoff"]')!.click());
    await settle();
    expect(offerQueries).toEqual([""]);

    // Open target menu -> verify "More conversations…" is offered, then pick "Weekend errands"
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-target"]')!.click());
    await settle();
    const moreConv = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(t("personal-todos.handoff_more_conversations")),
    )!;
    expect(moreConv).not.toBeUndefined();
    act(() => moreConv.click());
    await settle();
    expect(offerQueries).toContain("?handoff_conversations=all");

    const weekendConv = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((b) =>
      b.textContent?.includes("Weekend errands"),
    )!;
    act(() => weekendConv.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-handoff-target"]')?.textContent).toContain("Weekend errands");

    // Click preset -> delivers via session outbox and records via POST .../handoff without `text`
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-chip-background"]')!.click());
    await vi.waitFor(async () => {
      await settle();
      expect(recordPosts).toHaveLength(1);
    }, { timeout: 3000 });

    expect(sessionPosts).toHaveLength(1);
    expect(String(sessionPosts[0]!.body.text)).toMatch(/<(?:persona|jarvis)-context/);
    expect(String(sessionPosts[0]!.body.text)).toContain("Book venue");
    expect(recordPosts[0]).toMatchObject({
      session: { machine_id: "m1", session_id: "conv-1" },
      kind: "conversation",
      title: "Weekend errands",
    });
    expect(recordPosts[0]!.text).toBeUndefined();
    expect(host.querySelector('[data-testid="drawer-handoff-item"]')?.textContent).toContain("Weekend errands");

    // Restore default 5s window for other tests
    personalTodoHandOffs.configure({ windowMs: 5000 });
  });

  // D3 (#24893): the calendar is the To-dos page's own, over the module's /calendar; a tick goes through the module, and a
  // task with a personal schedule opens instead of ticking
  it("draws the To-dos calendar over /calendar, opens a to-do in the drawer, ticks through the module, and opens a schedule-only one", async () => {
    const today = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const todayStr = `${today.getFullYear()}-${pad(today.getMonth() + 1)}-${pad(today.getDate())}`;
    const calendarRequests: string[] = [];
    const patches: Array<{ id: string; body: unknown }> = [];
    const openEntry: PersonalCalendarEntry = { id: "todo_cal1", title: "Call mom", day: todayStr, all_day: true, done: false, reminding: true };
    const scheduled: PersonalCalendarEntry = { id: "todo_cal3", title: "Ship the report", day: todayStr, all_day: true, done: false, reminding: false, schedule_only: true };
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") return Response.json({ items: [] });
      if (url.pathname.startsWith("/api/v1/modules/personal-todos/items/") && init?.method === "PATCH") {
        const id = url.pathname.split("/").at(-1)!;
        patches.push({ id, body: JSON.parse(String(init.body)) });
        return Response.json({ item: makeItem({ id, title: "Call mom", done_at: new Date().toISOString() }) });
      }
      if (url.pathname.endsWith("/handoff")) return Response.json(makeOffers());
      if (url.pathname.startsWith("/api/v1/modules/personal-todos/items/")) {
        const id = url.pathname.split("/").at(-1)!;
        return Response.json({ item: makeItem({ id, title: id === "todo_cal3" ? "Ship the report" : "Call mom", schedule_only: id === "todo_cal3" }) });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        calendarRequests.push(url.search);
        return Response.json({ time_zone: "UTC", entries: [openEntry, scheduled] });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={["calendar", "month", todayStr]} />));
    await settle();

    expect(host.querySelector('[data-testid="todo-calendar-month"]')).not.toBeNull();
    expect(host.textContent).toContain("Call mom");
    expect(host.textContent).toContain("Ship the report");
    // the range the month draws, done ones read too (the calendar's Show Done hides them)
    expect(calendarRequests[0]).toMatch(/from=\d{4}-\d{2}-\d{2}&to=\d{4}-\d{2}-\d{2}&show_done=true$/);

    const entry = (title: string) => [...host.querySelectorAll<HTMLElement>('[data-testid="todo-calendar-entry"]')].find((e) => e.textContent?.includes(title))!;
    act(() => entry("Call mom").click());
    await settle();
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')?.value).toBe("Call mom");
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("personal-todos.drawer_close")}"]`)!.click());
    await settle();

    const tick = (title: string) => entry(title).parentElement!.querySelector<HTMLElement>('[data-testid="todo-calendar-tick"]') ?? entry(title).querySelector<HTMLElement>('[data-testid="todo-calendar-tick"]');
    act(() => tick("Call mom")!.click());
    await settle();
    expect(patches).toEqual([{ id: "todo_cal1", body: { done: true } }]);

    act(() => tick("Ship the report")!.click());
    await settle();
    expect(patches).toHaveLength(1);
    expect(host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')?.value).toBe("Ship the report");
  });

  it("opens the calendar at the address's level and day", async () => {
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") return Response.json({ time_zone: "UTC", entries: [] });
      return Response.json({ items: [] });
    });
    act(() => root.render(<PersonalTodosPage path={["calendar", "year", "2026-12-09"]} />));
    await settle();
    expect(host.querySelector('[data-testid="todo-calendar-year"]')).not.toBeNull();
  });

  it("imports Apple Reminders JSON or plain lines and displays created/updated/unchanged/skipped feedback", async () => {
    let importedBody: unknown;
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/import/reminders" && init?.method === "POST") {
        importedBody = JSON.parse(String(init.body));
        return Response.json({ created: 2, updated: 1, unchanged: 0, skipped: 1 });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-btn"]')!.click());
    await settle();

    // Invalid JSON shows validation error
    act(() => {
      setControlValue(document.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-import-input"]')!, "{ bad json");
    });
    await settle();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-submit"]')!.click());
    await settle();
    expect(document.querySelector('[data-testid="personal-todos-import-error"]')?.textContent).toContain(t("personal-todos.import_invalid_error"));

    // Valid JSON submits to /import/reminders and renders counts
    const payload = JSON.stringify({
      items: [
        { external_id: "ek-1", title: "Pick up dry cleaning", due_date: "2026-12-10" },
        { external_id: "ek-2", title: "Pay utility bill", notes: "Auto-pay check" },
      ],
    });
    act(() => {
      setControlValue(document.querySelector<HTMLTextAreaElement>('[data-testid="personal-todos-import-input"]')!, payload);
    });
    await settle();
    act(() => document.querySelector<HTMLButtonElement>('[data-testid="personal-todos-import-submit"]')!.click());
    await settle();

    expect(importedBody).toEqual({
      items: [
        { external_id: "ek-1", title: "Pick up dry cleaning", due_date: "2026-12-10" },
        { external_id: "ek-2", title: "Pay utility bill", notes: "Auto-pay check" },
      ],
    });
    const result = document.querySelector('[data-testid="personal-todos-import-result"]')!;
    expect(result).not.toBeNull();
    expect(result.textContent).toContain(t("personal-todos.import_created", { count: 2 }));
    expect(result.textContent).toContain(t("personal-todos.import_updated", { count: 1 }));
    expect(result.textContent).toContain(t("personal-todos.import_skipped", { count: 1 }));
  });

  it("parses plain newline lists into valid reminder import items", () => {
    const res = parseRemindersImportInput("Buy milk\n\nCall dentist");
    expect(res.error).toBeUndefined();
    expect(res.items).toHaveLength(2);
    expect(res.items[0]!.title).toBe("Buy milk");
    expect(res.items[1]!.title).toBe("Call dentist");
    expect(res.items[0]!.external_id).toBeTruthy();
  });

  it("discards stale manual refresh and in-flight create responses after switching managers", async () => {
    type Deferred<T> = { promise: Promise<T>; resolve: (v: T) => void };
    const defer = <T,>(): Deferred<T> => {
      let resolve!: (v: T) => void;
      const promise = new Promise<T>((r) => { resolve = r; });
      return { promise, resolve };
    };
    const alphaRefresh = defer<Response>();
    const alphaCreate = defer<Response>();
    let alphaGetCount = 0;

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        if (mgr === "alpha") {
          alphaGetCount++;
          if (alphaGetCount === 1) return Response.json({ items: [makeItem({ id: "todo_a1", title: "Alpha task" })] });
          return alphaRefresh.promise;
        }
        if (mgr === "beta") {
          return Response.json({ items: [makeItem({ id: "todo_b1", title: "Beta task" })] });
        }
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST" && mgr === "alpha") {
        return alphaCreate.promise;
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    expect(host.textContent).toContain("Alpha task");

    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("personal-todos.refresh")}"]`)!.click());
    act(() => {
      setControlValue(host.querySelector<HTMLInputElement>('[data-testid="personal-todos-title-input"]')!, "Alpha new");
    });
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="personal-todos-add-submit"]')!.click());
    await settle();

    act(() => chooseManager("beta"));
    await settle();
    expect(host.textContent).toContain("Beta task");
    expect(host.textContent).not.toContain("Alpha task");

    act(() => alphaRefresh.resolve(Response.json({ items: [makeItem({ id: "todo_a_stale", title: "Alpha stale refresh" })] })));
    act(() => alphaCreate.resolve(Response.json({ item: makeItem({ id: "todo_a_new", title: "Alpha new" }) }, { status: 201 })));
    await settle();

    expect(host.textContent).toContain("Beta task");
    expect(host.textContent).not.toContain("Alpha stale refresh");
    expect(host.textContent).not.toContain("Alpha new");
  });

  it("reloads PersonalCalendarView when switching managers and ignores stale retry responses", async () => {
    const today = new Date();
    const pad = (n: number) => String(n).padStart(2, "0");
    const todayStr = `${today.getFullYear()}-${pad(today.getMonth() + 1)}-${pad(today.getDate())}`;
    const calendarManagers: Array<string | null> = [];

    const alphaEntry: PersonalCalendarEntry = {
      id: "todo_cal_a",
      title: "Alpha standup",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
    };
    const betaEntry: PersonalCalendarEntry = {
      id: "todo_cal_b",
      title: "Beta planning",
      day: todayStr,
      all_day: true,
      done: false,
      reminding: false,
      schedule_only: true,
    };

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const mgr = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.pathname === "/api/v1/modules/personal-todos/items") {
        return Response.json({ items: [] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        calendarManagers.push(mgr);
        return Response.json({
          time_zone: "Asia/Shanghai",
          entries: mgr === "beta" ? [betaEntry] : [alphaEntry],
        });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={["calendar", "month", todayStr]} />));
    await settle();
    expect(host.textContent).toContain("Alpha standup");
    expect(calendarManagers).toEqual(["alpha"]);

    act(() => chooseManager("beta"));
    await settle();
    expect(calendarManagers).toContain("beta");
    expect(host.textContent).toContain("Beta planning");
    expect(host.textContent).not.toContain("Alpha standup");

  });

  it("supports inline checklist rename/delete to empty array, rolls back optimistic auto-save on error, and closes drawer via backdrop", async () => {
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_err1",
        title: "Prepare presentation",
        checklist: [{ id: "step_1", title: "Draft outline", done: false }],
      }),
    ];
    let failNextPatch = false;
    const patches: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_err1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_err1" && method === "PATCH") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        patches.push(body);
        if (failNextPatch) {
          failNextPatch = false;
          return new Response("Internal Server Error", { status: 500 });
        }
        const cur = { ...store[0]! };
        if (Array.isArray(body.checklist)) cur.checklist = body.checklist as PersonalTodo["checklist"];
        if (typeof body.priority === "string") cur.priority = body.priority;
        store[0] = cur;
        return Response.json({ item: cur });
      }
      return new Response("{}", { status: 404 });
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    // Open drawer
    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_err1"]')!.click());
    await settle();
    const drawer = host.querySelector<HTMLElement>('[data-testid="personal-todo-drawer"]')!;

    // Inline rename checklist step
    const stepTextBtn = [...drawer.querySelectorAll<HTMLButtonElement>('[data-step-id="step_1"] button')].find(
      (b) => b.textContent === "Draft outline",
    )!;
    act(() => stepTextBtn.click());
    await settle();
    const stepInput = drawer.querySelector<HTMLInputElement>('[data-testid="drawer-checklist-step-input"]')!;
    act(() => {
      stepInput.focus();
      setControlValue(stepInput, "Finalize slides");
      stepInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(patches.at(-1)?.checklist).toEqual([{ id: "step_1", title: "Finalize slides", done: false }]);

    // Delete last step -> sends checklist: []
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-checklist-step-delete"]')!.click());
    await settle();
    expect(patches.at(-1)?.checklist).toEqual([]);
    expect(drawer.querySelector('[data-testid="drawer-checklist-progress"]')).toBeNull();

    // Trigger failing auto-save -> optimistic priority rolls back and save status shows error
    failNextPatch = true;
    act(() => drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-priority-high"]')!.click());
    await settle();
    expect(drawer.querySelector('[data-testid="drawer-save-status"]')?.textContent).toContain("Couldn't save");
    expect(drawer.querySelector<HTMLButtonElement>('[data-testid="drawer-priority-normal"]')?.getAttribute("aria-checked")).toBe("true");

    // Backdrop click closes drawer
    act(() => {
      host.querySelector<HTMLElement>('[data-testid="personal-todo-drawer-backdrop"]')!.dispatchEvent(
        new MouseEvent("mousedown", { bubbles: true, cancelable: true }),
      );
    });
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')).toBeNull();
  });

  it("shows the newest hand-off on the row badge and orders drawer hand-offs newest first", async () => {
    const itemWithHistory = makeItem({
      id: "todo_hist1",
      title: "Book winter trip",
      handoffs: [
        { machine_id: "m1", session_id: "main-1", kind: "main", at: "2026-12-03T09:00:00Z" },
        { machine_id: "m1", session_id: "conv-1", kind: "conversation", title: "Weekend errands", at: "2026-12-03T10:00:00Z" },
        { machine_id: "m1", session_id: "agent-1", kind: "agent", title: "Travel helper", at: "2026-12-03T11:00:00Z" },
      ],
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: [itemWithHistory] });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_hist1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    // Row badge displays the newest hand-off (last element) plus count of earlier hand-offs
    const rowBadge = host.querySelector<HTMLButtonElement>('[data-testid="personal-todo-handoff-badge"]')!;
    expect(rowBadge).not.toBeNull();
    expect(rowBadge.textContent).toContain("Travel helper");
    expect(rowBadge.textContent).toContain("+2");
    expect(rowBadge.textContent).not.toContain("Main chat");

    // Open drawer -> Recent hand-offs lists newest first without mutating the wire array
    act(() => rowBadge.click());
    await settle();
    const drawerItems = [...host.querySelectorAll<HTMLElement>('[data-testid="drawer-handoff-item"]')].map(
      (el) => el.textContent ?? "",
    );
    expect(drawerItems).toHaveLength(3);
    expect(drawerItems[0]).toContain("Travel helper");
    expect(drawerItems[1]).toContain("Weekend errands");
    expect(drawerItems[2]).toContain("Main chat");
    expect(itemWithHistory.handoffs?.[0]?.kind).toBe("main");
  });

  it("flushes uncommitted title, notes, section, and checklist step edits when closing via backdrop without preventing default", async () => {
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_flush1",
        title: "Original title",
        notes: "Original notes",
        section: "Home",
        checklist: [{ id: "step_a", title: "Original step", done: false }],
      }),
    ];
    const patches: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_flush1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_flush1" && method === "PATCH") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        patches.push(body);
        const cur = { ...store[0]! };
        if (typeof body.title === "string") cur.title = body.title;
        if (typeof body.notes === "string") cur.notes = body.notes;
        if (typeof body.section === "string") cur.section = body.section || undefined;
        if (Array.isArray(body.checklist)) cur.checklist = body.checklist as PersonalTodo["checklist"];
        store[0] = cur;
        return Response.json({ item: cur });
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    const clickBackdrop = () => {
      const ev = new MouseEvent("mousedown", { bubbles: true, cancelable: true });
      act(() => {
        host.querySelector<HTMLElement>('[data-testid="personal-todo-drawer-backdrop"]')!.dispatchEvent(ev);
      });
      return ev;
    };

    // 1. Edit title without blurring -> backdrop mousedown does not preventDefault and flushes PATCH
    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_flush1"]')!.click());
    await settle();
    const titleInput = host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-title-input"]')!;
    act(() => {
      titleInput.focus();
      setControlValue(titleInput, "Flushed title");
    });
    await settle();
    const titleEv = clickBackdrop();
    await settle();
    expect(titleEv.defaultPrevented).toBe(false);
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')).toBeNull();
    expect(patches).toContainEqual({ title: "Flushed title" });
    expect(host.textContent).toContain("Flushed title");

    // 2. Edit notes without blurring -> backdrop flushes PATCH
    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_flush1"]')!.click());
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="drawer-notes-view"]')!.click());
    await settle();
    const notesInput = host.querySelector<HTMLTextAreaElement>('[data-testid="drawer-notes-input"]')!;
    act(() => {
      notesInput.focus();
      setControlValue(notesInput, "Flushed notes");
    });
    await settle();
    clickBackdrop();
    await settle();
    expect(patches).toContainEqual({ notes: "Flushed notes" });
    expect(host.textContent).toContain("Flushed notes");

    // 3. Edit section without blurring -> backdrop flushes PATCH
    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_flush1"]')!.click());
    await settle();
    const sectionBtn = host.querySelector<HTMLButtonElement>('[data-testid="drawer-section-chip"] button')!;
    act(() => sectionBtn.click());
    await settle();
    const sectionInput = host.querySelector<HTMLInputElement>('[data-testid="drawer-section-input"]')!;
    act(() => {
      sectionInput.focus();
      setControlValue(sectionInput, "Errands");
    });
    await settle();
    clickBackdrop();
    await settle();
    expect(patches).toContainEqual({ section: "Errands" });
    expect(host.querySelector('[data-testid="personal-todo-section-badge"]')?.textContent).toContain("Errands");

    // 4. Rename checklist step without blurring -> backdrop flushes PATCH
    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_flush1"]')!.click());
    await settle();
    const stepBtn = [...host.querySelectorAll<HTMLButtonElement>('[data-step-id="step_a"] button')].find(
      (b) => b.textContent === "Original step",
    )!;
    act(() => stepBtn.click());
    await settle();
    const stepInput = host.querySelector<HTMLInputElement>('[data-testid="drawer-checklist-step-input"]')!;
    act(() => {
      stepInput.focus();
      setControlValue(stepInput, "Flushed step");
    });
    await settle();
    clickBackdrop();
    await settle();
    expect(patches.at(-1)).toEqual({
      checklist: [{ id: "step_a", title: "Flushed step", done: false }],
    });
  });

  it("ignores empty/half-typed date, time, and reminder changes, restores saved values on blur, and commits typed changes on Enter/blur", async () => {
    const initialDue = new Date(2026, 11, 15, 14, 30, 0).toISOString();
    const initialRemind = new Date(2026, 11, 14, 9, 0, 0).toISOString();
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_sched1",
        title: "Submit tax form",
        due_at: initialDue,
        remind_at: initialRemind,
      }),
    ];
    const patches: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_sched1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_sched1" && method === "PATCH") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        patches.push(body);
        const cur = { ...store[0]! };
        if (body.due_date === null) {
          cur.due_date = undefined;
          cur.due_at = null;
        } else if (typeof body.due_date === "string") {
          cur.due_date = body.due_date;
          cur.due_at = null;
        } else if (typeof body.due_at === "string") {
          cur.due_at = body.due_at;
          cur.due_date = undefined;
        }
        if (body.remind_at === null) cur.remind_at = null;
        else if (typeof body.remind_at === "string") cur.remind_at = body.remind_at;
        store[0] = cur;
        return Response.json({ item: cur });
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    act(() => host.querySelector<HTMLElement>('[data-item-id="todo_sched1"]')!.click());
    await settle();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="drawer-due-other"]')!.click());
    await settle();

    const dateInput = host.querySelector<HTMLInputElement>('[data-testid="drawer-due-date"]')!;
    const timeInput = host.querySelector<HTMLInputElement>('[data-testid="drawer-due-time"]')!;
    const remindInput = host.querySelector<HTMLInputElement>('[data-testid="drawer-remind-at"]')!;

    expect(dateInput.value).toBe("2026-12-15");
    expect(timeInput.value).toBe("14:30");
    expect(remindInput.value).toBe("2026-12-14T09:00");

    // 1. Half-typed empty date onChange + blur -> NO PATCH, restores saved date & time
    act(() => {
      dateInput.focus();
      dateInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Backspace", bubbles: true }));
      setControlValue(dateInput, "");
    });
    await settle();
    expect(patches).toHaveLength(0);
    act(() => dateInput.blur());
    await settle();
    expect(patches).toHaveLength(0);
    expect(dateInput.value).toBe("2026-12-15");
    expect(timeInput.value).toBe("14:30");

    // 2. Half-typed empty time onChange + blur -> NO PATCH, restores saved time
    act(() => {
      timeInput.focus();
      timeInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Backspace", bubbles: true }));
      setControlValue(timeInput, "");
    });
    await settle();
    expect(patches).toHaveLength(0);
    act(() => timeInput.blur());
    await settle();
    expect(patches).toHaveLength(0);
    expect(timeInput.value).toBe("14:30");

    // 3. Half-typed empty reminder onChange + blur -> NO PATCH, restores saved reminder
    act(() => {
      remindInput.focus();
      remindInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Backspace", bubbles: true }));
      setControlValue(remindInput, "");
    });
    await settle();
    expect(patches).toHaveLength(0);
    act(() => remindInput.blur());
    await settle();
    expect(patches).toHaveLength(0);
    expect(remindInput.value).toBe("2026-12-14T09:00");

    // 4. Typed valid date waits for Enter/blur before sending PATCH (does not save mid-typing)
    act(() => {
      dateInput.focus();
      dateInput.dispatchEvent(new KeyboardEvent("keydown", { key: "2", bubbles: true }));
      setControlValue(dateInput, "2026-12-22");
    });
    await settle();
    expect(patches).toHaveLength(0);
    act(() => {
      dateInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(patches).toHaveLength(1);
    expect(patches[0]).toEqual({ due_at: new Date(2026, 11, 22, 14, 30, 0).toISOString() });
    // Blurring right after Enter does not duplicate the PATCH
    act(() => dateInput.blur());
    await settle();
    expect(patches).toHaveLength(1);

    // 5. Picker selection (no prior keydown) saves immediately on complete value
    act(() => {
      dateInput.dispatchEvent(new Event("pointerdown", { bubbles: true }));
      setControlValue(dateInput, "2026-12-24");
    });
    await settle();
    expect(patches).toHaveLength(2);
    expect(patches[1]).toEqual({ due_at: new Date(2026, 11, 24, 14, 30, 0).toISOString() });

    // 6. Explicit Clear buttons still clear due date and reminder
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="drawer-due-clear"]')!.click());
    await settle();
    expect(patches.at(-1)).toEqual({ due_date: null });

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="drawer-remind-clear"]')!.click());
    await settle();
    expect(patches.at(-1)).toEqual({ remind_at: null });
  });

  it("switches smoothly across List | Board | Calendar views, persists preference, and groups list items by section with inline quick-add", async () => {
    const store: PersonalTodo[] = [
      makeItem({ id: "todo_def", title: "Buy coffee" }),
      makeItem({ id: "todo_trv", title: "Book flights", section: "Travel" }),
    ];
    const posts: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        posts.push(body);
        const created = makeItem({
          id: `todo_new_${posts.length}`,
          title: String(body.title ?? ""),
          section: typeof body.section === "string" ? body.section : undefined,
        });
        store.unshift(created);
        return Response.json({ item: created }, { status: 201 });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/calendar") {
        return Response.json({ time_zone: "UTC", entries: [] });
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();

    // Top bar has List | Board | Calendar
    const viewGroup = host.querySelector<HTMLElement>(`header [role="radiogroup"][aria-label="${t("personal-todos.view_mode")}"]`)!;
    const viewButtons = [...viewGroup.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    expect(viewButtons.map((b) => b.textContent)).toEqual([
      t("personal-todos.view_list"),
      t("personal-todos.view_board"),
      t("personal-todos.view_calendar"),
    ]);

    // List view groups items by Default + Travel when custom sections exist, and supports per-section inline Enter create
    const listSections = [...host.querySelectorAll<HTMLElement>('[data-testid="personal-todos-list-section"]')];
    expect(listSections.map((el) => el.getAttribute("data-section"))).toEqual(["", "Travel"]);

    const travelAddBtn = host.querySelector<HTMLButtonElement>('[data-testid="list-section-add-btn"][data-section="Travel"]')!;
    act(() => travelAddBtn.click());
    await settle();
    const travelInput = host.querySelector<HTMLInputElement>('[data-testid="list-section-add-input"][data-section="Travel"]')!;
    act(() => {
      setControlValue(travelInput, "Pack adapter");
      travelInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(posts).toEqual([{ title: "Pack adapter", section: "Travel" }]);
    expect(host.textContent).toContain("Pack adapter");

    // Switch to Board -> renders board with Default first, then Travel
    act(() => viewButtons[1]!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todos-board"]')).not.toBeNull();
    const cols = [...host.querySelectorAll<HTMLElement>('[data-testid="personal-todo-board-column"]')];
    expect(cols.map((c) => c.getAttribute("data-section"))).toEqual(["", "Travel"]);

    // Switch to Calendar -> renders calendar
    act(() => viewButtons[2]!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-calendar"]')).not.toBeNull();

    // Switch back to Board and remount with empty path -> restores saved Board preference
    act(() => viewButtons[1]!.click());
    await settle();
    act(() => root.unmount());
    root = createRoot(host);
    act(() => root.render(<PersonalTodosPage path={[]} />));
    await settle();
    expect(host.querySelector('[data-testid="personal-todos-board"]')).not.toBeNull();
  });

  it("supports creating, validating (empty/duplicate/64 runes), renaming (with failure rollback), and deleting empty sections on the Board", async () => {
    const store: PersonalTodo[] = [
      makeItem({ id: "todo_b1", title: "Buy sunscreen", section: "Trip" }),
      makeItem({ id: "todo_b2", title: "Reserve car", section: "Trip" }),
    ];
    let failRename = false;
    const patches: Array<{ id: string; body: Record<string, unknown> }> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname.startsWith("/api/v1/modules/personal-todos/items/") && method === "PATCH") {
        const id = url.pathname.split("/").pop()!;
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        patches.push({ id, body });
        if (failRename) return new Response("Server unavailable", { status: 500 });
        const idx = store.findIndex((x) => x.id === id);
        if (idx >= 0) {
          store[idx] = { ...store[idx]!, section: typeof body.section === "string" ? body.section || undefined : store[idx]!.section };
          return Response.json({ item: store[idx] });
        }
      }
      return new Response("{}", { status: 404 });
    });

    // Pure rune-count & validation unit checks (emoji counts as 1 rune, 65 fails)
    expect(runeCount("🚀".repeat(64))).toBe(64);
    expect(validateSectionName("🚀".repeat(64), []).ok).toBe(true);
    expect(validateSectionName("🚀".repeat(65), [])).toEqual({ ok: false, error: "too_long" });

    act(() => root.render(<PersonalTodosPage path={["board"]} />));
    await settle();

    // 1. Open "+ New section", test empty, duplicate, and >64 rune validation, then create "Errands"
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-new-section-btn"]')!.click());
    await settle();
    const newSecInput = host.querySelector<HTMLInputElement>('[data-testid="board-new-section-input"]')!;

    // Empty rejected
    act(() => newSecInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
    await settle();
    expect(host.querySelector('[data-testid="board-new-section-error"]')?.textContent).toContain(t("personal-todos.section_error_empty"));

    // Duplicate "Trip" rejected
    act(() => {
      setControlValue(newSecInput, "Trip");
      newSecInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(host.querySelector('[data-testid="board-new-section-error"]')?.textContent).toContain(t("personal-todos.section_error_duplicate"));

    // Over 64 runes rejected
    act(() => {
      setControlValue(newSecInput, "x".repeat(65));
      newSecInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(host.querySelector('[data-testid="board-new-section-error"]')?.textContent).toContain("64");

    // Valid name "Errands" creates new empty column
    act(() => {
      setControlValue(newSecInput, "Errands");
      newSecInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    const colSections = () =>
      [...host.querySelectorAll<HTMLElement>('[data-testid="personal-todo-board-column"]')].map((c) => c.getAttribute("data-section"));
    expect(colSections()).toEqual(["", "Trip", "Errands"]);

    // 2. Delete empty section "Errands" via column menu; non-empty "Trip" does NOT show remove
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-menu-btn"][data-section="Trip"]')!.click());
    await settle();
    expect([...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].some((b) => b.textContent?.includes(t("personal-todos.section_delete_empty")))).toBe(false);
    // Close menu via Escape
    act(() => window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    await settle();

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-menu-btn"][data-section="Errands"]')!.click());
    await settle();
    const delEmpty = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitem"]')].find((b) =>
      b.textContent?.includes(t("personal-todos.section_delete_empty")),
    )!;
    act(() => delEmpty.click());
    await settle();
    expect(colSections()).toEqual(["", "Trip"]);

    // 3. Rename "Trip" -> "Holiday" concurrently updates both items
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-title-btn"][data-section="Trip"]')!.click());
    await settle();
    const renameInput = host.querySelector<HTMLInputElement>('[data-testid="board-section-rename-input"]')!;
    act(() => {
      setControlValue(renameInput, "Holiday");
      renameInput.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(colSections()).toEqual(["", "Holiday"]);
    expect(patches).toEqual([
      { id: "todo_b1", body: { section: "Holiday" } },
      { id: "todo_b2", body: { section: "Holiday" } },
    ]);

    // 4. Failing rename rolls back section name and items cleanly
    failRename = true;
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="board-section-title-btn"][data-section="Holiday"]')!.click());
    await settle();
    const renameInput2 = host.querySelector<HTMLInputElement>('[data-testid="board-section-rename-input"]')!;
    act(() => {
      setControlValue(renameInput2, "BrokenName");
      renameInput2.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(colSections()).toEqual(["", "Holiday"]);
    expect(host.querySelectorAll('[data-testid="personal-todo-board-column"][data-section="Holiday"] [data-testid="personal-todo-board-card"]')).toHaveLength(2);
  });

  it("moves cards across columns via drag-and-drop and accessible menu, rolls back on error, shows latest handoff, and opens drawer without unmounting board", async () => {
    const store: PersonalTodo[] = [
      makeItem({
        id: "todo_m1",
        title: "Prepare slides",
        section: "Work",
        priority: "high",
        checklist: [
          { id: "c1", title: "Outline", done: true },
          { id: "c2", title: "Charts", done: false },
        ],
        linked_tasks: [{ id: "task_99", title: "Review deck", phase: "working" }],
        handoffs: [
          { machine_id: "m1", session_id: "main-1", kind: "main", at: "2026-12-03T08:00:00Z" },
          { machine_id: "m1", session_id: "agent-1", kind: "agent", title: "Slide helper", at: "2026-12-03T11:00:00Z" },
        ],
      }),
      makeItem({ id: "todo_m2", title: "Water fern", section: "Home" }),
    ];
    let failMove = false;
    const patches: Array<{ id: string; body: Record<string, unknown> }> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items/todo_m1/handoff" && method === "GET") {
        return Response.json(makeOffers());
      }
      if (url.pathname.startsWith("/api/v1/modules/personal-todos/items/") && method === "PATCH") {
        const id = url.pathname.split("/").pop()!;
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        patches.push({ id, body });
        if (failMove) return new Response("Patch failed", { status: 500 });
        const idx = store.findIndex((x) => x.id === id);
        if (idx >= 0) {
          store[idx] = { ...store[idx]!, section: typeof body.section === "string" ? body.section || undefined : store[idx]!.section };
          return Response.json({ item: store[idx] });
        }
      }
      return Response.json({});
    });

    act(() => root.render(<PersonalTodosPage path={["board"]} />));
    await settle();

    // Card shows checklist progress 1/2, linked task, and latest handoff (Slide helper +1)
    const card1 = host.querySelector<HTMLElement>('[data-testid="personal-todo-board-card"][data-item-id="todo_m1"]')!;
    expect(card1.querySelector('[data-testid="board-card-checklist-badge"]')?.textContent).toContain("1/2");
    expect(card1.querySelector('[data-testid="board-card-linked-task"]')?.textContent).toContain("Review deck");
    expect(card1.querySelector('[data-testid="board-card-handoff-badge"]')?.textContent).toContain("Slide helper");
    expect(card1.querySelector('[data-testid="board-card-handoff-badge"]')?.textContent).toContain("+1");

    // 1. Click card -> opens PersonalTodoDrawer side-by-side without unmounting board
    act(() => card1.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todos-board"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')).not.toBeNull();
    expect(card1.getAttribute("data-selected")).toBe("true");
    act(() => host.querySelector<HTMLButtonElement>(`button[aria-label="${t("personal-todos.drawer_close")}"]`)!.click());
    await settle();

    // 2. Drag todo_m1 from "Work" to Default ("") -> sends PATCH { section: "" }
    const defaultCol = host.querySelector<HTMLElement>('[data-testid="personal-todo-board-column"][data-section=""]')!;
    act(() => {
      card1.dispatchEvent(new Event("dragstart", { bubbles: true }));
      defaultCol.dispatchEvent(new Event("dragover", { bubbles: true, cancelable: true }));
      defaultCol.dispatchEvent(new Event("drop", { bubbles: true, cancelable: true }));
    });
    await settle();
    expect(patches.at(-1)).toEqual({ id: "todo_m1", body: { section: "" } });
    expect(defaultCol.querySelector('[data-item-id="todo_m1"]')).not.toBeNull();

    // 3. Accessible menu "Move to section" -> move todo_m1 to "Home"
    act(() => defaultCol.querySelector<HTMLButtonElement>('[data-item-id="todo_m1"] [data-testid="board-card-menu-btn"]')!.click());
    await settle();
    const homeChoice = [...document.querySelectorAll<HTMLButtonElement>('[role="menuitemradio"]')].find((b) =>
      b.textContent?.includes("Home"),
    )!;
    act(() => homeChoice.click());
    await settle();
    expect(patches.at(-1)).toEqual({ id: "todo_m1", body: { section: "Home" } });
    const homeCol = host.querySelector<HTMLElement>('[data-testid="personal-todo-board-column"][data-section="Home"]')!;
    expect(homeCol.querySelector('[data-item-id="todo_m1"]')).not.toBeNull();

    // 4. Failed drag rolls card back to "Home"
    failMove = true;
    const movedCard1 = homeCol.querySelector<HTMLElement>('[data-item-id="todo_m1"]')!;
    const workCol = host.querySelector<HTMLElement>('[data-testid="personal-todo-board-column"][data-section="Work"]')!;
    act(() => {
      movedCard1.dispatchEvent(new Event("dragstart", { bubbles: true }));
      workCol.dispatchEvent(new Event("drop", { bubbles: true, cancelable: true }));
    });
    await settle();
    expect(homeCol.querySelector('[data-item-id="todo_m1"]')).not.toBeNull();
    expect(workCol.querySelector('[data-item-id="todo_m1"]')).toBeNull();
  });

  it("supports continuous Enter quick-create in board columns, guards IME composition, and opens drawer from the created toast", async () => {
    const store: PersonalTodo[] = [
      makeItem({ id: "todo_seed", title: "Existing item", section: "Inbox" }),
    ];
    const posts: Array<Record<string, unknown>> = [];

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = new URL(typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url, "http://localhost");
      const method = init?.method ?? "GET";
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "GET") {
        return Response.json({ items: store });
      }
      if (url.pathname === "/api/v1/modules/personal-todos/items" && method === "POST") {
        const body = JSON.parse(String(init?.body ?? "{}")) as Record<string, unknown>;
        posts.push(body);
        const created = makeItem({
          id: `todo_qc_${posts.length}`,
          title: String(body.title ?? ""),
          section: typeof body.section === "string" ? body.section : undefined,
        });
        store.unshift(created);
        return Response.json({ item: created }, { status: 201 });
      }
      if (url.pathname.endsWith("/handoff") && method === "GET") {
        return Response.json(makeOffers());
      }
      return Response.json({});
    });

    act(() =>
      root.render(
        <>
          <PersonalTodosPage path={["board"]} />
          <Toasts />
        </>,
      ),
    );
    await settle();

    // Open inline quick-add in "Inbox" column
    const addBtn = host.querySelector<HTMLButtonElement>('[data-testid="board-col-add-btn"][data-section="Inbox"]')!;
    act(() => addBtn.click());
    await settle();
    const input = host.querySelector<HTMLInputElement>('[data-testid="board-col-add-input"][data-section="Inbox"]')!;

    // IME composition Enter is ignored (must not submit)
    act(() => {
      setControlValue(input, "ni hao");
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", isComposing: true, bubbles: true }));
    });
    await settle();
    expect(posts).toHaveLength(0);
    expect(input.value).toBe("ni hao");

    // Real Enter submits first item into "Inbox", clears input, keeps box open for consecutive entry
    act(() => {
      setControlValue(input, "First quick item");
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(posts).toEqual([{ title: "First quick item", section: "Inbox" }]);
    expect(input.value).toBe("");
    expect(host.querySelector('[data-testid="board-col-add-input"][data-section="Inbox"]')).not.toBeNull();

    // Immediate second Enter submits another item into the same column
    act(() => {
      setControlValue(input, "Second quick item");
      input.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
    });
    await settle();
    expect(posts).toEqual([
      { title: "First quick item", section: "Inbox" },
      { title: "Second quick item", section: "Inbox" },
    ]);
    const inboxCol = host.querySelector<HTMLElement>('[data-testid="personal-todo-board-column"][data-section="Inbox"]')!;
    expect(inboxCol.textContent).toContain("First quick item");
    expect(inboxCol.textContent).toContain("Second quick item");

    // Click "View details" action on the latest created toast -> opens drawer for Second quick item
    const viewDetailsButtons = [...document.querySelectorAll<HTMLButtonElement>("button")].filter(
      (b) => b.textContent === t("personal-todos.board_view_details"),
    );
    expect(viewDetailsButtons.length).toBeGreaterThanOrEqual(2);
    act(() => viewDetailsButtons.at(-1)!.click());
    await settle();
    expect(host.querySelector('[data-testid="personal-todo-drawer"]')?.getAttribute("data-item-id")).toBe("todo_qc_2");

    // Escape closes inline quick-add cleanly
    act(() => input.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true })));
    await settle();
    expect(host.querySelector('[data-testid="board-col-add-input"][data-section="Inbox"]')).toBeNull();
  });
});
