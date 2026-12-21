// @vitest-environment jsdom
// In-page tabs (docs/design/DESIGN_SYSTEM.md 3.5, #24539): one keyboard stop, Arrow / Home / End move and show at once
// (a disabled tab skipped), each tab names its panel and the panel its tab, counts through CountBadge.
import { act, useId, useState } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { nextEnabled, TabPanel, Tabs, type TabItem } from "./Tabs";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

type Id = "overview" | "decisions" | "conflicts" | "tidy";
const ITEMS: TabItem<Id>[] = [
  { id: "overview", label: "Overview", icon: "grid" },
  { id: "decisions", label: "Decisions", count: 2, countTone: "needs" },
  { id: "conflicts", label: "Conflicts", count: 0, disabled: true },
  { id: "tidy", label: "Bulk tidy" },
];

function Page({ items = ITEMS, start = "overview" as Id, onChange }: { items?: TabItem<Id>[]; start?: Id; onChange?: (id: Id) => void }) {
  const [tab, setTab] = useState<Id>(start);
  const base = useId();
  return (
    <>
      <Tabs items={items} value={tab} onChange={(id) => { onChange?.(id); setTab(id); }} label="Workspace views" idBase={base} end={<button type="button">Refresh</button>} />
      <TabPanel idBase={base} id={tab}>{`panel ${tab}`}</TabPanel>
    </>
  );
}

const tabs = () => [...host.querySelectorAll<HTMLButtonElement>('[role="tab"]')];
const selected = () => tabs().find((b) => b.getAttribute("aria-selected") === "true")!;
const key = (el: HTMLElement, k: string) => act(() => { el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true })); });

describe("Tabs", () => {
  it("is a named tablist whose chosen tab is the one keyboard stop and names its panel", () => {
    act(() => root.render(<Page />));
    const list = host.querySelector('[role="tablist"]')!;
    expect(list.getAttribute("aria-label")).toBe("Workspace views");
    expect(tabs().map((b) => b.textContent)).toEqual(["Overview", "Decisions2", "Conflicts", "Bulk tidy"]);
    expect(tabs().map((b) => b.tabIndex)).toEqual([0, -1, -1, -1]);
    const panel = host.querySelector('[role="tabpanel"]')!;
    expect(selected().getAttribute("aria-controls")).toBe(panel.id);
    expect(panel.getAttribute("aria-labelledby")).toBe(selected().id);
    expect(panel.textContent).toBe("panel overview");
    // the page's controls sit in the row, outside the tablist
    expect(list.textContent).not.toContain("Refresh");
    expect(host.querySelector("[data-tabs]")!.textContent).toContain("Refresh");
  });

  it("moves with Arrow keys, Home and End, showing that panel at once and skipping a disabled tab", () => {
    const changed = vi.fn();
    act(() => root.render(<Page onChange={changed} />));
    selected().focus();
    key(selected(), "ArrowRight");
    expect(selected().textContent).toContain("Decisions");
    expect(document.activeElement).toBe(selected());
    expect(host.querySelector('[role="tabpanel"]')!.textContent).toBe("panel decisions");
    key(selected(), "ArrowRight"); // Conflicts is disabled: on to Bulk tidy
    expect(selected().textContent).toBe("Bulk tidy");
    key(selected(), "ArrowRight"); // wraps
    expect(selected().textContent).toBe("Overview");
    key(selected(), "ArrowLeft");
    expect(selected().textContent).toBe("Bulk tidy");
    key(selected(), "Home");
    expect(selected().textContent).toBe("Overview");
    key(selected(), "End");
    expect(selected().textContent).toBe("Bulk tidy");
    expect(changed.mock.calls.map(([id]) => id)).toEqual(["decisions", "tidy", "overview", "tidy", "overview", "tidy"]);
    expect(tabs().filter((b) => b.tabIndex === 0)).toEqual([selected()]);
  });

  it("chooses on click, and a click on the chosen tab changes nothing", () => {
    const changed = vi.fn();
    act(() => root.render(<Page onChange={changed} />));
    act(() => tabs()[0]!.click());
    expect(changed).not.toHaveBeenCalled();
    act(() => tabs()[3]!.click());
    expect(changed).toHaveBeenCalledWith("tidy");
    expect(selected().textContent).toBe("Bulk tidy");
  });

  it("draws a count with CountBadge, nothing at zero", () => {
    act(() => root.render(<Page />));
    const badges = [...host.querySelectorAll("[data-count-badge]")];
    expect(badges.map((b) => [b.getAttribute("data-count-badge"), b.textContent])).toEqual([["needs", "2"]]);
  });

  it("keeps a keyboard stop when the chosen tab is not in the row", () => {
    act(() => root.render(<Page items={ITEMS.filter((it) => it.id !== "tidy")} start="tidy" />));
    expect(tabs().map((b) => b.tabIndex)).toEqual([0, -1, -1]);
  });

  it("has no close buttons unless the page can close its tabs", () => {
    act(() => root.render(<Page />));
    expect(host.querySelectorAll('button[aria-label="Close tab"]')).toHaveLength(0);
    expect(host.querySelector("[data-tab-closable]")).toBeNull();
    expect(selected().hasAttribute("aria-keyshortcuts")).toBe(false);
  });

  it("puts `after` right after the last tab, outside the tablist, before the row's end (#35847)", () => {
    act(() => root.render(<Tabs items={ITEMS} value="overview" onChange={() => {}} label="Workspace views" after={<button type="button">New tab</button>} end={<button type="button">Refresh</button>} />));
    const list = host.querySelector('[role="tablist"]')!;
    const add = [...host.querySelectorAll("button")].find((b) => b.textContent === "New tab")!;
    expect(list.contains(add)).toBe(false);
    expect(list.nextElementSibling).toBe(add);
    // still one keyboard stop for the tabs, and the control a stop of its own
    expect(tabs().map((b) => b.tabIndex)).toEqual([0, -1, -1, -1]);
    expect(add.tabIndex).toBe(0);
  });
});

// Tabs the user opens and closes (the side panel's side questions, #25791)
function Closable({ start = ["a", "b", "c"], first = "b", onClose }: { start?: string[]; first?: string; onClose?: (id: string) => void }) {
  const [open, setOpen] = useState(start);
  const [tab, setTab] = useState(first);
  const base = useId();
  const close = (id: string) => {
    onClose?.(id);
    const rest = open.filter((x) => x !== id);
    setOpen(rest);
    if (id === tab) setTab(rest.at(-1) ?? "");
  };
  return (
    <>
      <Tabs items={open.map((id) => ({ id, label: `Question ${id}` }))} value={tab} onChange={setTab} label="Side questions" idBase={base} onClose={close} closeLabel="Close tab" />
      {tab && <TabPanel idBase={base} id={tab}>{`panel ${tab}`}</TabPanel>}
    </>
  );
}
const closeButtons = () => [...host.querySelectorAll<HTMLButtonElement>('button[aria-label="Close tab"]')];

describe("Tabs that can be closed", () => {
  it("puts a close button after each tab, outside it, and keeps one keyboard stop", () => {
    act(() => root.render(<Closable />));
    expect(tabs().map((b) => b.textContent)).toEqual(["Question a", "Question b", "Question c"]);
    expect(closeButtons()).toHaveLength(3);
    expect(closeButtons().every((b) => b.tabIndex === -1 && !b.closest('[role="tab"]'))).toBe(true);
    expect(tabs().map((b) => b.tabIndex)).toEqual([-1, 0, -1]);
    expect(selected().getAttribute("aria-keyshortcuts")).toBe("Delete");
    // a long title is cut; the whole of it is the tab's hover text
    expect(selected().title).toBe("Question b");
  });

  it("closes a tab from its button without choosing it", () => {
    const closed = vi.fn();
    act(() => root.render(<Closable onClose={closed} />));
    act(() => closeButtons()[0]!.click());
    expect(closed).toHaveBeenCalledWith("a");
    expect(tabs().map((b) => b.textContent)).toEqual(["Question b", "Question c"]);
    expect(selected().textContent).toBe("Question b");
  });

  it("closes the focused tab with Delete and hands the focus to the tab chosen next", () => {
    const closed = vi.fn();
    act(() => root.render(<Closable onClose={closed} />));
    selected().focus();
    key(selected(), "Delete");
    expect(closed).toHaveBeenCalledWith("b");
    expect(tabs().map((b) => b.textContent)).toEqual(["Question a", "Question c"]);
    expect(selected().textContent).toBe("Question c");
    expect(document.activeElement).toBe(selected());
    expect(host.querySelector('[role="tabpanel"]')!.textContent).toBe("panel c");
    // Arrow keys still move along the row
    key(selected(), "ArrowLeft");
    expect(selected().textContent).toBe("Question a");
    expect(document.activeElement).toBe(selected());
  });
});

describe("a row of fixed tabs and one that closes", () => {
  // the side panel's workspace (#30419): Files, Terminal, Screen stay; the temporary tab has a ×
  it("puts a close button only on the tabs that can close, and Delete closes only those", () => {
    const closed = vi.fn();
    const items: TabItem<string>[] = [
      { id: "files", label: "Files", closable: false },
      { id: "terminal", label: "Terminal", closable: false },
      { id: "temp", label: "notes.md" },
    ];
    act(() => root.render(<Tabs items={items} value="files" onChange={() => {}} label="Workspace" onClose={closed} closeLabel="Close tab" />));
    expect(closeButtons()).toHaveLength(1);
    expect(closeButtons()[0]!.closest("[data-tab-closable]")!.textContent).toBe("notes.md");
    expect(selected().hasAttribute("aria-keyshortcuts")).toBe(false);
    expect(selected().querySelector("span[aria-hidden]")).not.toBeNull();
    key(selected(), "Delete");
    expect(closed).not.toHaveBeenCalled();
    act(() => closeButtons()[0]!.click());
    expect(closed).toHaveBeenCalledWith("temp");
  });
});

describe("nextEnabled", () => {
  it("skips disabled tabs both ways and finds the first and last enabled", () => {
    const off = [true, false, true, false, true];
    expect(nextEnabled(1, "ArrowRight", off)).toBe(3);
    expect(nextEnabled(3, "ArrowRight", off)).toBe(1);
    expect(nextEnabled(1, "ArrowLeft", off)).toBe(3);
    expect(nextEnabled(3, "Home", off)).toBe(1);
    expect(nextEnabled(1, "End", off)).toBe(3);
    expect(nextEnabled(1, "Enter", off)).toBeUndefined();
    expect(nextEnabled(0, "ArrowRight", [true, true])).toBeUndefined();
  });
});
