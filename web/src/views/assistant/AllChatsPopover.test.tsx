// @vitest-environment jsdom
// The panel of every Persona chat beside the sidebar (Persona chats › All Persona chats): it grows out from beside the
// row that opens it, takes the keys on its first open, and closes on Escape through the shared stack with the focus
// back on that row. Where exits do not play (no Web Animations, reduced motion), it goes at once.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { initI18n, t } from "../../i18n";
import { buildTaskChatFallback } from "../../lib/conversation-origins";
import { DEFAULT_ROW_DISPLAY, resetSidebarRowDisplay, setSidebarRowDisplayOption } from "../../lib/sidebar-display";
import { getState } from "../../lib/store";
import type { Session } from "../../lib/types";
import { DEFAULT_SIDEBAR_CONVERSATIONS } from "../sidebar-placements";
import { SidebarConversationsPlacementContext } from "../shell/navigation/SidebarRows";
import { AllChatsPopover } from "../shell/navigation/AllChatsPopover";
import { POPOVER_POINTER_LEAVE_MS } from "./usePopoverPointerLeave";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let side: HTMLDivElement;
let row: HTMLButtonElement;
const assistantBefore = getState().assistant;

beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  // jsdom lays nothing out: a sidebar 260 px wide, its "All Persona chats" row at 300–332
  side = document.createElement("div");
  side.setAttribute("data-sidebar-root", "");
  row = document.createElement("button");
  side.appendChild(row);
  document.body.appendChild(side);
  side.getBoundingClientRect = () => DOMRect.fromRect({ x: 0, y: 0, width: 260, height: 800 });
  row.getBoundingClientRect = () => DOMRect.fromRect({ x: 8, y: 300, width: 244, height: 32 });
});

afterEach(async () => {
  act(() => root.unmount());
  getState().assistant = assistantBefore;
  resetSidebarRowDisplay();
  host.remove();
  side.remove();
  await initI18n("zh-Hans");
});

const panel = () => document.querySelector<HTMLElement>("[data-all-chats]");
const options = (within = panel()) => [...within!.querySelectorAll('[role="option"]')];
const input = () => panel()!.querySelector("input")!;

function search(value: string) {
  const field = input();
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(field, value);
    field.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

function draw(
  open: boolean,
  onClose = vi.fn(),
  chats: Session[] = [],
  extra: Partial<React.ComponentProps<typeof AllChatsPopover>> = {},
) {
  act(() => root.render(<AllChatsPopover open={open} onClose={onClose} anchor={open ? row : null} chats={chats} activeKey="" routeOf={() => ({ name: "history" })} {...extra} />));
  return onClose;
}

/** A conversation as the hub lists it, with only what a row reads. The times are set apart on purpose: the panel lists
 *  them newest first, and equal times would leave the rows in whatever order the clock happened to give them. */
function chat(id: string, title: string, extra: Partial<Session> = {}): Session {
  return { machine_id: "m1", session_id: id, title, assistant: true, updated_at: "2026-12-01T10:00:00Z", ...extra } as Session;
}

describe("All Persona chats beside the sidebar", () => {
  it("grows out from beside its row, on a curve that does not overshoot", () => {
    draw(true);
    // 560 px tall in jsdom's 768: its top is 200, so the row's middle (316) is 116 px down its left edge
    expect(panel()?.style.transformOrigin).toMatch(/^0(px)? 116px$/);
    expect(panel()?.style.animation).toContain("pop-in");
    expect(panel()?.style.animation).toContain("--ease-out-strong");
  });

  it("takes the keys on its first open", () => {
    draw(true);
    expect(document.activeElement).toBe(panel()?.querySelector("input"));
  });

  it("closes on Escape through the shared stack and hands the focus back to its row", () => {
    const onClose = draw(true);
    act(() => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(document.activeElement).toBe(row);
  });

  it("carries each row's state and what opened it, as the sidebar row beside it does (#25035)", () => {
    draw(true, vi.fn(), [
      chat("a", "群里的需求", { origin: "lark_agent", updated_at: "2026-12-01T10:03:00Z" }),
      chat("b", "晨间简报", { origin: "task", state: "unread", updated_at: "2026-12-01T10:02:00Z" }),
      chat("c", "给物业的报修邮件", { origin: "user", updated_at: "2026-12-01T10:01:00Z" }),
    ]);
    const rows = panel()!.querySelectorAll<HTMLElement>('[role="option"]');
    expect(rows).toHaveLength(3);
    // a state mark on every row, the grey dot where nothing is happening
    expect([...rows].map((r) => r.querySelector(".status-mark")?.getAttribute("data-state"))).toEqual(["idle", "unread", "idle"]);
    // the origin mark on the ones Persona opened by itself, none on the user's own
    expect([...rows].map((r) => r.querySelector("[data-origin-mark]")?.getAttribute("data-origin-mark"))).toEqual(["lark_agent", "task", undefined]);
  });

  it("falls back to scheduled tasks and background supervisor when a hub sends no origin (#25038)", () => {
    const taskChats = buildTaskChatFallback(
      [
        { id: "t1", title: "Morning Briefing", run_session_id: "task-own" },
        { id: "t2", title: "Continued", session_id: "user-continued", last_session_id: "user-continued" },
      ],
      [{ ref_id: "t1", session_id: "task-run" }],
      "main",
    );
    draw(
      true,
      vi.fn(),
      [
        chat("bg", "Background supervisor", { updated_at: "2026-12-01T10:05:00Z" }),
        chat("task-own", "Morning Briefing", { updated_at: "2026-12-01T10:04:00Z" }),
        chat("task-run", "Earlier run", { updated_at: "2026-12-01T10:03:00Z" }),
        chat("user-continued", "Continued user chat", { updated_at: "2026-12-01T10:02:00Z" }),
        chat("explicit-user", "Morning Briefing", { origin: "user", updated_at: "2026-12-01T10:01:00Z" }),
      ],
      { background: "bg", taskChats, originFilters: true },
    );

    const marks = () => options().map((r) => r.querySelector("[data-origin-mark]")?.getAttribute("data-origin-mark"));
    expect(marks()).toEqual(["task", "task", "task", undefined, undefined]);

    // The Scheduled filter chip keeps the fallback-identified scheduled chats and background supervisor together.
    const scheduledChip = [...panel()!.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("assistant-conversations.origin_task"))!;
    act(() => scheduledChip.click());
    expect(options()).toHaveLength(3);
    expect(marks()).toEqual(["task", "task", "task"]);
  });

  it("separates server directions and pinned chats ahead of date groups without duplicating chats", () => {
    getState().assistant = {
      machine_id: "m1",
      leaders: ["a", "b"],
      pinned_conversations: [
        { conversation_id: "c", machine_id: "m1" },
        { conversation_id: "a", machine_id: "m1" },
      ],
    } as NonNullable<ReturnType<typeof getState>["assistant"]>;
    draw(true, vi.fn(), [
      chat("new", "Release notes", { updated_at: "2026-12-08T10:00:00Z" }),
      chat("b", "Build updates", { updated_at: "2026-12-07T10:00:00Z" }),
      chat("a", "Release checklist"),
      chat("c", "Reading list"),
    ]);
    const groups = panel()!.querySelectorAll<HTMLElement>('[role="group"]');
    expect(groups[0].getAttribute("aria-label")).toBe(t("sidebar.directions"));
    expect(options(groups[0]).map((row) => row.textContent)).toEqual([
      expect.stringContaining("Release checklist"), expect.stringContaining("Build updates"),
    ]);
    expect(groups[1].getAttribute("aria-label")).toBe(t("sidebar.pinned_section"));
    expect(options(groups[1]).map((row) => row.textContent)).toEqual([
      expect.stringContaining("Reading list"),
    ]);
    expect(options()).toHaveLength(4);
    expect(options().at(-1)?.textContent).toContain("Release notes");

    search("RELEASE");
    expect(options()).toHaveLength(2);
    expect(options()[0].textContent).toContain("Release checklist");
    expect(options()[1].textContent).toContain("Release notes");
    search("notes");
    expect(panel()!.querySelector('[role="group"]')?.getAttribute("aria-label")).not.toBe(t("sidebar.directions"));
    expect(panel()!.querySelector('[role="group"]')?.getAttribute("aria-label")).not.toBe(t("sidebar.pinned_section"));
  });

  it("unifies Pinned + date groups and offers a Directions-only filter chip in orthogonal mode (#32533)", async () => {
    await initI18n("en");
    getState().assistant = {
      machine_id: "m1",
      leaders: ["dir-pinned", "dir-unpinned"],
      pinned_conversations: [
        { conversation_id: "dir-pinned", machine_id: "m1" },
        { conversation_id: "pin-plain", machine_id: "m1" },
      ],
      conversation_pins_supported: true,
      conversation_pins_orthogonal: true,
    } as NonNullable<ReturnType<typeof getState>["assistant"]>;
    draw(true, vi.fn(), [
      chat("dir-pinned", "Release Rollout", { updated_at: "2026-12-07T10:00:00Z" }),
      chat("dir-unpinned", "Quarterly Ops", { updated_at: "2026-12-08T10:00:00Z" }),
      chat("pin-plain", "Reading List", { updated_at: "2026-12-06T10:00:00Z" }),
      chat("plain-recent", "Quick Note", { updated_at: "2026-12-09T10:00:00Z" }),
    ]);

    // No standalone Directions group in orthogonal mode; first group is Pinned containing both dir-pinned and pin-plain.
    const groups = [...panel()!.querySelectorAll<HTMLElement>('[role="listbox"] [role="group"]')];
    expect(groups.map((g) => g.getAttribute("aria-label"))).not.toContain(t("sidebar.directions"));
    expect(groups[0].getAttribute("aria-label")).toBe(t("sidebar.pinned_section"));
    expect(options(groups[0]).map((row) => row.textContent)).toEqual([
      expect.stringContaining("Release Rollout"),
      expect.stringContaining("Reading List"),
    ]);
    // Direction indicator is hidden by default (#33332) until explicitly enabled.
    expect(panel()!.querySelectorAll("[data-direction-indicator]")).toHaveLength(0);

    // Explicitly opting into directionBadge shows the indicator on both pinned and unpinned directions.
    act(() => setSidebarRowDisplayOption("directionBadge", true));
    expect(panel()!.querySelectorAll('[data-direction-indicator][data-ui-placement="core/navigation.conversation-row-direction-badge"]')).toHaveLength(2);
    act(() => resetSidebarRowDisplay());
    expect(panel()!.querySelectorAll("[data-direction-indicator]")).toHaveLength(0);

    // Placement context projection also controls visibility directly when provided.
    act(() => root.render(
      <SidebarConversationsPlacementContext.Provider
        value={{ ...DEFAULT_SIDEBAR_CONVERSATIONS, rowDisplay: { ...DEFAULT_ROW_DISPLAY, directionBadge: true } }}
      >
        <AllChatsPopover
          open
          onClose={vi.fn()}
          anchor={row}
          chats={[
            chat("dir-pinned", "Release Rollout", { updated_at: "2026-12-07T10:00:00Z" }),
            chat("dir-unpinned", "Quarterly Ops", { updated_at: "2026-12-08T10:00:00Z" }),
            chat("pin-plain", "Reading List", { updated_at: "2026-12-06T10:00:00Z" }),
            chat("plain-recent", "Quick Note", { updated_at: "2026-12-09T10:00:00Z" }),
          ]}
          activeKey=""
          routeOf={() => ({ name: "history" })}
        />
      </SidebarConversationsPlacementContext.Provider>,
    ));
    // Re-enable local display option only if read-only fallback is active (without Hub snapshot in this unit test).
    act(() => setSidebarRowDisplayOption("directionBadge", true));
    expect(panel()!.querySelectorAll('[data-direction-indicator][data-ui-placement="core/navigation.conversation-row-direction-badge"]')).toHaveLength(2);
    act(() => resetSidebarRowDisplay());

    // Toggle Directions-only filter chip: keeps only pinned + unpinned directions.
    const filterChip = panel()!.querySelector<HTMLElement>("[data-all-chats-directions-filter]")!.closest("button")!;
    expect(filterChip).not.toBeNull();
    act(() => { filterChip.click(); });
    expect(options().map((row) => row.textContent)).toEqual([
      expect.stringContaining("Release Rollout"),
      expect.stringContaining("Quarterly Ops"),
    ]);

    // Toggle off restores all 4 chats.
    act(() => { filterChip.click(); });
    expect(options()).toHaveLength(4);
  });

  it.each([
    ["en", "Search titles or last messages", "Clear search", "Directions", "Pinned"],
    ["zh-Hans", "搜索标题或最新消息", "清除搜索", "方向", "置顶"],
    ["ja", "タイトルや最後のメッセージを検索", "検索をクリア", "方向", "ピン留め"],
  ])("localizes the %s search, directions, and pinned groups and keeps focus when clearing", async (lang, placeholder, clear, directions, pinned) => {
    await initI18n(lang);
    getState().assistant = {
      machine_id: "m1",
      leaders: ["d"],
      pinned_conversations: [{ conversation_id: "a", machine_id: "m1" }],
    } as NonNullable<ReturnType<typeof getState>["assistant"]>;
    const onClose = draw(true, vi.fn(), [
      chat("d", "Roadmap"),
      chat("a", "Planning", { last_text: "Draft schedule" }),
      chat("b", "Reviews"),
    ]);
    expect(input().placeholder).toBe(placeholder);
    const clearButton = () => panel()!.querySelector<HTMLButtonElement>(`button[aria-label="${clear}"]`);
    expect(clearButton()).toBeNull();
    const initialGroups = [...panel()!.querySelectorAll<HTMLElement>('[role="group"]')].map((g) => g.getAttribute("aria-label"));
    expect(initialGroups.slice(0, 2)).toEqual([directions, pinned]);
    search("DRAFT");
    expect(options()).toHaveLength(1);
    expect(panel()!.querySelector('[role="group"]')?.getAttribute("aria-label")).toBe(pinned);
    search("no match");
    expect(panel()?.textContent).toContain(t("sidebar.no_match"));
    expect(panel()!.querySelector('[role="group"]')).toBeNull();
    clearButton()!.focus();
    act(() => clearButton()!.click());
    expect(input().value).toBe("");
    expect(document.activeElement).toBe(input());
    expect(clearButton()).toBeNull();
    expect(options()).toHaveLength(3);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("lists the main chat first without a heading, lit while it is open, and leads to it (#36695)", () => {
    const main = chat("main", "Persona", { last_text: "Dinner is booked", updated_at: "2026-11-01T10:00:00Z" });
    const onClose = draw(true, vi.fn(), [chat("a", "Project notes")], { main, activeKey: "persona" });
    const titles = () => options().map((r) => r.querySelector(".truncate")?.textContent);
    expect(titles()).toEqual([t("sidebar.main_chat"), "Project notes"]);
    const first = options()[0] as HTMLAnchorElement;
    expect(first.getAttribute("aria-current")).toBe("page");
    // ⌘-click opens the main chat, not the Start page `/` opens in a new tab
    expect(first.getAttribute("href")).toBe("/persona");
    expect(first.closest('[role="group"]')?.getAttribute("aria-label")).toBe(t("sidebar.main_chat"));
    expect(first.closest('[role="group"]')?.children).toHaveLength(1);

    // found by its name and its last message, gone when neither matches
    search(t("sidebar.main_chat"));
    expect(titles()).toEqual([t("sidebar.main_chat")]);
    search("dinner");
    expect(titles()).toEqual([t("sidebar.main_chat")]);
    search("project");
    expect(titles()).toEqual(["Project notes"]);

    search("");
    history.replaceState(null, "", "/history");
    act(() => { input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true, cancelable: true })); });
    expect(location.pathname).toBe("/");
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("filters the main chat by origin as the full page does (#36695)", () => {
    draw(true, vi.fn(), [chat("a", "Morning briefing", { origin: "task" })], { main: chat("main", "Persona", { origin: "user" }), originFilters: true });
    const press = (label: string) => act(() => [...panel()!.querySelectorAll("button")].find((b) => b.textContent?.trim() === label)!.click());
    press(t("assistant-conversations.origin_task"));
    expect(options()).toHaveLength(1);
    expect(options()[0]!.textContent).toContain("Morning briefing");
  });

  it("leaves the main chat out of Directions only (#36695)", () => {
    getState().assistant = { main: "main", leaders: ["lead"], conversation_pins_supported: true, conversation_pins_orthogonal: true } as never;
    draw(true, vi.fn(), [chat("lead", "Garden"), chat("a", "Project notes")], { main: chat("main", "Persona") });
    expect(options()).toHaveLength(3);
    act(() => panel()!.querySelector<HTMLElement>("[data-all-chats-directions-filter]")!.closest("button")!.click());
    expect(options()).toHaveLength(1);
    expect(options()[0]!.textContent).toContain("Garden");
  });

  it("goes at once where exits do not play", () => {
    draw(true);
    draw(false);
    expect(panel()).toBeNull();
  });

  it("goes back toward its row where exits play, out of reach while it goes, then leaves the page", async () => {
    // jsdom has no Element.animate: one that finishes when the test says so (as overlay-exit.test.tsx does)
    let finish!: () => void;
    const animate = vi.fn((keyframes: Keyframe[], options: KeyframeAnimationOptions) => {
      void keyframes;
      void options;
      return { finished: new Promise<void>((res) => (finish = res)), cancel() {} } as unknown as Animation;
    });
    (Element.prototype as { animate?: unknown }).animate = animate;
    vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
    try {
      draw(true);
      draw(false);
      expect(panel()).not.toBeNull();
      expect(panel()?.hasAttribute("inert")).toBe(true);
      expect(panel()?.style.animation).toBe("");
      expect(animate).toHaveBeenCalledTimes(1);
      expect(animate.mock.calls[0][1]).toMatchObject({ duration: 140 });
      expect(animate.mock.calls[0][0].at(-1)).toMatchObject({ opacity: 0 });
      await act(async () => {
        finish();
        await Promise.resolve();
      });
      expect(panel()).toBeNull();
    } finally {
      delete (Element.prototype as { animate?: unknown }).animate;
      vi.unstubAllGlobals();
    }
  });

  describe("closeOnPointerLeave", () => {
    const pointer = (el: EventTarget, type: string, pointerType = "mouse", relatedTarget: EventTarget | null = null) =>
      act(() => {
        el.dispatchEvent(new PointerEvent(type, { pointerType, bubbles: type === "pointermove", relatedTarget }));
      });

    beforeEach(() => {
      vi.useFakeTimers();
    });

    afterEach(() => {
      vi.useRealTimers();
    });

    it("stays open on mouse leave by default (classic sidebar behavior)", () => {
      const onClose = draw(true);
      pointer(row, "pointerleave", "mouse");
      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();
    });

    it("auto-closes after debounce when mouse leaves anchor without entering panel even though search is auto-focused", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true });
      expect(document.activeElement).toBe(input());

      pointer(row, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS - 10); });
      expect(onClose).not.toHaveBeenCalled();

      act(() => { vi.advanceTimersByTime(20); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it("bridges the gap from anchor to panel, stays open during internal filter clicks, and closes after leaving panel", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning"), chat("b", "Scheduled", { origin: "task" })], {
        closeOnPointerLeave: true,
        originFilters: true,
      });

      pointer(row, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(Math.floor(POPOVER_POINTER_LEAVE_MS / 2)); });
      pointer(panel()!, "pointerenter", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      const chips = [...panel()!.querySelectorAll<HTMLButtonElement>('[role="group"] button')];
      expect(chips.length).toBeGreaterThan(1);
      act(() => { chips[1].click(); });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS - 10); });
      expect(onClose).not.toHaveBeenCalled();
      act(() => { vi.advanceTimersByTime(20); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it("keeps open when leaving panel back into anchor within the debounce window", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true });
      pointer(panel()!, "pointerenter", "mouse");
      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(50); });
      pointer(row, "pointerenter", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();
    });

    it("guards against accidental close while search query is non-empty and restores close-on-leave once cleared", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning"), chat("b", "Reviews")], { closeOnPointerLeave: true });

      // Start leaving, then begin typing before debounce fires: timer must cancel.
      pointer(row, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(50); });
      search("Plan");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      // Leaving panel while query is non-empty must not close.
      pointer(panel()!, "pointerleave", "mouse");
      pointer(document.body, "pointermove", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      // Clearing search via the clear button keeps open while inside, then restores auto-close on leave.
      pointer(panel()!, "pointerenter", "mouse");
      const clearBtn = panel()!.querySelector<HTMLButtonElement>(`button[aria-label="${t("assistant-history.clear_search")}"]`)!;
      act(() => { clearBtn.click(); });
      expect(input().value).toBe("");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it("does not close during active IME composition", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true });
      act(() => { input().dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });
      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      act(() => { input().dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });
      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it.each(["touch", "pen"])("ignores %s pointer events", (pointerType) => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true });
      pointer(row, "pointerleave", pointerType);
      pointer(panel()!, "pointerleave", pointerType);
      pointer(document.body, "pointermove", pointerType);
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();
    });

    it("does not close on stray outside pointermove when openedByKeyboard is true until pointer enters and leaves", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true, openedByKeyboard: true });
      pointer(document.body, "pointermove", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();

      pointer(panel()!, "pointerenter", "mouse");
      pointer(panel()!, "pointerleave", "mouse");
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it("closes when mouse already left before lazy mount unless pointer enters panel in time", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true, initialPointerOutside: true });
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS - 10); });
      expect(onClose).not.toHaveBeenCalled();
      act(() => { vi.advanceTimersByTime(20); });
      expect(onClose).toHaveBeenCalledTimes(1);
    });

    it("cancels pending close timer on unmount without leaking", () => {
      const onClose = draw(true, vi.fn(), [chat("a", "Planning")], { closeOnPointerLeave: true });
      pointer(row, "pointerleave", "mouse");
      act(() => root.unmount());
      root = createRoot(host);
      act(() => { vi.advanceTimersByTime(POPOVER_POINTER_LEAVE_MS + 100); });
      expect(onClose).not.toHaveBeenCalled();
    });
  });
});
