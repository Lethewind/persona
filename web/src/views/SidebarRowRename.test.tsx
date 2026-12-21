// @vitest-environment jsdom
// A double-click on a sidebar row's title renames it in place (#36309), as the chat's top bar does: the title turns
// into a field with the whole title selected, Enter or leaving the field saves through the session's rename call, Esc
// puts it back without one. The first click opened the row as a single click does; the second does not open it again.
// Only rows whose menu offers Rename and that show the title the rename writes, and only with a mouse or trackpad.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
  // a desktop browser: a precise pointer and no touch screen (lib/viewport.ts hasFinePointer)
  window.matchMedia = ((query: string) => ({ matches: query.includes("fine"), media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});
import { initI18n, t } from "../i18n";
import { setToken } from "../lib/api";
import { conversationPage } from "../lib/conversation-page";
import { conversationTitle } from "../lib/conversations";
import { getState, reset, upsertSession, useStore } from "../lib/store";
import type { Route } from "../lib/router";
import type { Session } from "../lib/types";
import { hasFinePointer } from "../lib/viewport";
import { Toasts } from "../ui/atoms";
import type { GoFn } from "./SidebarParts";
import { SessionRow } from "./shell/navigation/SidebarRows";

const chat = (patch: Partial<Session> = {}): Session => ({ machine_id: "hub", session_id: "trip", status: "idle", state: "idle", title: "Trip planning", cwd: "", assistant: true, updated_at: "2026-11-01T09:00:00Z", ...patch });
const agent = (patch: Partial<Session> = {}): Session => ({ machine_id: "mac", session_id: "a1", status: "idle", state: "idle", title: "Build docs", cwd: "/code", capabilities: { rename: true }, ...patch });

let host: HTMLDivElement;
let root: Root;
let fetcher: ReturnType<typeof vi.fn>;
let refuse: boolean;
let go: ReturnType<typeof vi.fn>;
const renames = () => fetcher.mock.calls.filter(([url, init]) => init?.method === "POST" && String(url).endsWith("/rename"));
const flush = async () => { for (let n = 0; n < 6; n++) await act(async () => { await Promise.resolve(); }); };

// a Persona chat's row as the sidebar draws it: the chat as the store has it now, under its title
function ChatRow({ label, onMenu = () => {} }: { label?: string; onMenu?: (() => void) | null }) {
  const s = useStore((st) => st.assistant?.conversations.find((c) => c.session_id === "trip"))!;
  return <SessionRow s={s} k="j:trip" reg={() => () => {}} hover={() => {}} active={false} to={conversationPage("trip", "hub")} go={go as unknown as GoFn} label={label ?? conversationTitle(s)} showState={false} onMenu={onMenu ?? undefined} />;
}
function AgentRow({ s }: { s: Session }) {
  return <SessionRow s={s} k={`s:${s.machine_id}/${s.session_id}`} reg={() => () => {}} hover={() => {}} active={false} to={{ name: "session", mid: s.machine_id, sid: s.session_id }} go={go as unknown as GoFn} onMenu={() => {}} />;
}

const title = (text: string) => [...host.querySelectorAll("span")].find((e) => e.textContent === text && !e.children.length);
const field = () => host.querySelector<HTMLInputElement>("input");
const press = (pointerType: string) => window.dispatchEvent(Object.assign(new Event("pointerdown"), { pointerType }));
// a browser's double-click: two clicks (the second with detail 2), then dblclick
const doubleClick = (el: Element) => act(() => {
  for (const detail of [1, 2]) el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail }));
  el.dispatchEvent(new MouseEvent("dblclick", { bubbles: true, cancelable: true, button: 0, detail: 2 }));
});
const type = (value: string) => act(() => {
  const input = field()!;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, value);
  input.dispatchEvent(new Event("input", { bubbles: true }));
});
const key = (k: string) => act(() => field()!.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })));

beforeAll(async () => {
  await initI18n("en");
  hasFinePointer(); // starts watching the pointer, so a press below says which one it was
});
beforeEach(() => {
  reset();
  setToken("synthetic-owner-a");
  getState().assistant = { machine_id: "hub", main: "main", background_supervisor: "bg", conversations: [chat()] } as NonNullable<ReturnType<typeof getState>["assistant"]>;
  upsertSession(chat());
  refuse = false;
  fetcher = vi.fn(async (url: string, init?: RequestInit) => {
    if (init?.method === "POST" && url.endsWith("/rename")) return refuse ? new Response(JSON.stringify({ error: "The computer is offline" }), { status: 409 }) : new Response("{}");
    if (url.includes("/assistant")) return new Response(JSON.stringify(getState().assistant));
    return new Response("{}");
  });
  vi.stubGlobal("fetch", fetcher);
  go = vi.fn((_to: Route) => (e: React.MouseEvent) => e.preventDefault());
  press("mouse");
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
});

describe("a Persona chat's row", () => {
  it("turns its title into a field with the title selected, opened once, and is no link while it is one", async () => {
    act(() => root.render(<ChatRow />));
    expect(host.querySelector("time")).not.toBeNull();
    await doubleClick(title("Trip planning")!);
    const input = field()!;
    expect(input.value).toBe("Trip planning");
    expect(input.getAttribute("aria-label")).toBe(t("chat-chatview.rename_title"));
    expect(document.activeElement).toBe(input);
    expect([input.selectionStart, input.selectionEnd]).toEqual([0, "Trip planning".length]);
    // the first click opened it; the second did not open it again
    expect(go).toHaveBeenCalledTimes(1);
    expect(host.querySelector("a")).toBeNull();
    // the field has the row's room up to its ⋯: what follows the title (its time here) steps aside until it is done
    expect(host.querySelector('button[aria-haspopup="menu"]')).not.toBeNull();
    expect(host.querySelector("time")).toBeNull();
    await key("Escape");
    expect(host.querySelector("time")).not.toBeNull();
  });

  it("saves on Enter through the session's rename call, the new title drawn at once", async () => {
    act(() => root.render(<ChatRow />));
    await doubleClick(title("Trip planning")!);
    await type("Paris in May");
    await key("Enter");
    expect(field()).toBeNull();
    expect(title("Paris in May")).toBeDefined();
    expect(host.querySelector("a")).not.toBeNull();
    await flush();
    expect(renames()).toHaveLength(1);
    expect(String(renames()[0][0])).toContain("/sessions/hub/trip/rename");
    expect(JSON.parse(String(renames()[0][1].body))).toEqual({ title: "Paris in May" });
  });

  it("saves when the field is left, as the top bar's does", async () => {
    act(() => root.render(<ChatRow />));
    await doubleClick(title("Trip planning")!);
    await type("Paris in May");
    await act(() => field()!.blur());
    await flush();
    expect(field()).toBeNull();
    expect(renames()).toHaveLength(1);
  });

  it("puts the title back on Esc without a rename", async () => {
    act(() => root.render(<ChatRow />));
    await doubleClick(title("Trip planning")!);
    await type("Paris in May");
    await key("Escape");
    await flush();
    expect(field()).toBeNull();
    expect(title("Trip planning")).toBeDefined();
    expect(renames()).toHaveLength(0);
  });

  it("saves nothing for an empty or unchanged title", async () => {
    act(() => root.render(<ChatRow />));
    for (const text of ["   ", "Trip planning"]) {
      await doubleClick(title("Trip planning")!);
      await type(text);
      await key("Enter");
    }
    await flush();
    expect(renames()).toHaveLength(0);
    expect(title("Trip planning")).toBeDefined();
  });

  it("puts the old title back and says why when the save fails", async () => {
    refuse = true;
    act(() => root.render(<><ChatRow /><Toasts /></>));
    await doubleClick(title("Trip planning")!);
    await type("Paris in May");
    await key("Enter");
    await flush();
    expect(renames()).toHaveLength(1);
    expect(title("Trip planning")).toBeDefined();
    expect(title("Paris in May")).toBeUndefined();
    expect(document.body.textContent).toContain("The computer is offline");
  });

  it("opens on a single click, with no field", async () => {
    act(() => root.render(<ChatRow />));
    await act(() => title("Trip planning")!.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, button: 0, detail: 1 })));
    expect(go).toHaveBeenCalledTimes(1);
    expect(field()).toBeNull();
  });

  it("keeps the field's keys from the rows around it (a direction's row folds on ← and →)", async () => {
    const around = vi.fn();
    act(() => root.render(<div onKeyDown={around}><ChatRow /></div>));
    await doubleClick(title("Trip planning")!);
    await key("ArrowLeft");
    expect(around).not.toHaveBeenCalled();
    expect(field()).not.toBeNull();
  });

  it.each<{ name: string; set: () => void; label?: string; menu?: null }>([
    { name: "the main chat", set: () => { getState().assistant!.main = "trip"; } },
    { name: "the background supervisor", set: () => { getState().assistant!.background_supervisor = "trip"; } },
    { name: "a read-only browser session", set: () => { getState().readOnlySession = true; } },
    { name: "a chat its computer will not rename", set: () => upsertSession(chat({ capabilities: { rename: false } })) },
    { name: "a direction's own name", set: () => {}, label: "Europe" },
    { name: "a row without a menu", set: () => {}, menu: null },
    { name: "a touch screen's double tap", set: () => press("touch") },
  ])("does not edit $name", async ({ set, label, menu }) => {
    set();
    act(() => root.render(<ChatRow label={label} onMenu={menu} />));
    await doubleClick(title(label ?? "Trip planning")!);
    expect(field()).toBeNull();
    // the second click does what it did before
    expect(go).toHaveBeenCalledTimes(2);
  });
});

describe("an Agent's row", () => {
  it("renames its title and its herdr tab in one name, as the Rename dialog does", async () => {
    const s = agent({ space_kind: "herdr", space_id: "w1", slot_id: "t1", slot_name: "#1", pane_id: "p1" });
    upsertSession(s);
    act(() => root.render(<AgentRow s={s} />));
    await doubleClick(title("Build docs")!);
    expect(field()!.value).toBe("Build docs");
    await type("Release notes");
    await key("Enter");
    await flush();
    expect(String(renames()[0][0])).toContain("/sessions/mac/a1/rename");
    expect(JSON.parse(String(renames()[0][1].body))).toEqual({ tab_name: "Release notes", title: "Release notes" });
  });

  it.each<{ name: string; s: Session; shown: string }>([
    { name: "its computer will not rename", s: agent({ capabilities: { rename: false } }), shown: "Build docs" },
    { name: "it shows its herdr tab's name", s: agent({ title: "", space_kind: "herdr", slot_id: "t1", slot_name: "Docs tab" }), shown: "Docs tab" },
  ])("does not edit where $name", async ({ s, shown }) => {
    upsertSession(s);
    act(() => root.render(<AgentRow s={s} />));
    await doubleClick(title(shown)!);
    expect(field()).toBeNull();
  });
});
