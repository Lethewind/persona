// @vitest-environment jsdom
// The sidebar's switcher (docs/assistant/managers.md "Clients"): the current assistant in the sidebar's head, the roster it
// opens (status, where each runs, what waits there, the default tagged, the current one checked), switching, New
// assistant and Manage assistants…, an installing one's install commands, and the earlier product row without a roster.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {}, addListener() {}, removeListener() {}, dispatchEvent: () => false })) as typeof window.matchMedia;
});

const hub = vi.hoisted(() => ({ calls: [] as { path: string; method: string; json?: unknown }[], roster: null as unknown, error: null as unknown }));
vi.mock("../lib/api", async (orig) => ({
  ...(await orig<typeof import("../lib/api")>()),
  api: (path: string, init?: { method?: string; json?: unknown }) => {
    const method = init?.method ?? "GET";
    hub.calls.push({ path, method, json: init?.json });
    if (path === "/managers" && method === "POST") return Promise.resolve({ manager: { id: "m-new", name: (init?.json as { name: string }).name, online: false, installing: soon(10) }, code: "mi_new", expires_at: soon(10), commands: { service: "curl -fsSL <hub address>/i/mi_new | sh" } });
    if (path === "/managers") return hub.error ? Promise.reject(hub.error) : Promise.resolve(hub.roster);
    if (path === "/managers/m-3/code") return Promise.resolve({ code: "mi_again", expires_at: soon(10) });
    return Promise.resolve({});
  },
}));
const toast = vi.fn();
vi.mock("../ui/atoms", async (original) => ({ ...(await original<typeof import("../ui/atoms")>()), toast: (...args: unknown[]) => toast(...args) }));
const navigate = vi.fn();
vi.mock("../lib/router", async (original) => ({ ...(await original<typeof import("../lib/router")>()), navigate: (...args: unknown[]) => navigate(...args) }));

import { ApiError } from "../lib/api";
import { chooseManager, noteShownIdentity, pickedName, resetManagerChoice, shownManager } from "../lib/manager-choice";
import { loadRoster, resetRoster, setRoster, type ManagerList } from "../lib/managers";
import { connect, flushPushes, getState, reset } from "../lib/store";
import type { Interaction, Session } from "../lib/types";
import { loadPages } from "../lib/lazy-page";
import { AssistantSwitcher } from "./AssistantSwitcher";
import type { NavPage } from "./shell/navigation/Sidebar";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
// New assistant and the install code are lazy dialogs: their chunk is loaded before the clicks that open them
beforeAll(() => loadPages(), 60_000);

function soon(min: number) {
  return new Date(Date.now() + min * 60_000).toISOString();
}
const ROSTER: ManagerList = {
  default: "assistant",
  managers: [
    { id: "assistant", name: "助手", online: true, default: true, builtin: true, host: "server", inbox_needs_you: 1 },
    { id: "m-1", name: "工作", online: true, host: "MacBook", inbox_needs_you: 2 },
    { id: "m-2", name: "家里", online: false, host: "NAS", last_seen: new Date(Date.now() - 3 * 3600_000).toISOString() },
    { id: "m-3", name: "测试", online: false, installing: soon(7.2) },
  ],
};

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = 0;
  onopen: (() => void) | null = null;
  onmessage: ((ev: { data: string }) => void) | null = null;
  onclose: ((ev: { code: number }) => void) | null = null;
  constructor() {
    FakeSocket.last = this;
  }
  send() {}
  close() {
    this.readyState = 3;
  }
}

let root: Root;
let host: HTMLDivElement;
const flush = async () => {
  for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); });
};
const render = async (route: Parameters<typeof AssistantSwitcher>[0]["route"] = { name: "persona" }) => {
  act(() => root.render(<AssistantSwitcher phase="online" online={2} total={3} route={route} />));
  await flush();
};
const head = () => host.querySelector<HTMLElement>("[data-assistant-switcher]")!;
const open = async () => {
  await act(async () => head().click());
  await flush();
};
const rows = () => [...document.body.querySelectorAll<HTMLElement>("[role=menuitemradio], [role=menuitem]")];
const menuHeader = () => document.body.querySelector<HTMLElement>("[role=menu]")?.firstElementChild?.textContent;
const expectDescribedStatus = (text: string) => {
  const id = head().getAttribute("aria-describedby");
  expect(id).toBeTruthy();
  const line = document.getElementById(id!);
  expect(line).not.toBeNull();
  expect(head().contains(line!)).toBe(true);
  expect(line!.textContent).toBe(text);
};
const row = (name: string) => rows().find((r) => r.textContent?.includes(name))!;
const radios = () => [...document.body.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
// One installed assistant: the head is still a menu, and its roster is that one row, checked and untagged.
const expectOneRowRoster = (name: string) => {
  expect(radios()).toHaveLength(1);
  expect(radios()[0].textContent).toContain(name);
  expect(radios()[0].getAttribute("aria-checked")).toBe("true");
  expect(radios()[0].textContent).not.toContain("默认");
  expect(rows().map((r) => r.textContent).filter((x) => x === "新建助手" || x === "管理助手…")).toEqual(["新建助手", "管理助手…"]);
};
const closeMenu = async () => {
  await open();
  expect(document.body.querySelector("[role=menu]")).toBeNull();
};
const choose = async (name: string) => {
  await act(async () => row(name).click());
  await flush();
};

beforeEach(() => {
  hub.calls = [];
  hub.roster = ROSTER;
  hub.error = null;
  toast.mockClear();
  navigate.mockClear();
  resetManagerChoice();
  setRoster(ROSTER);
  // one agent of 工作 waits (a card), none of the others
  Object.assign(getState(), {
    interactions: [{ id: "x1", manager: "m-1", machine_id: "mac", session_id: "s1", kind: "question" } as Interaction],
    sessions: { mac: [{ machine_id: "mac", session_id: "s1", manager: "m-1", state: "needs_you" } as Session] },
  });
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  document.body.innerHTML = "";
  reset();
  resetRoster();
  resetManagerChoice();
});

describe("the sidebar's assistant switcher", () => {
  it("shows the current assistant with its status, and a mark when another one has something waiting", async () => {
    await render();
    expect(head().textContent).toContain("助手");
    expect(head().textContent).toContain("在线 · server");
    // one mark on the face: the waiting mark takes the green online dot's place, "online" is in the line beside it
    expect(head().querySelector("[data-avatar-waiting]")).not.toBeNull();
    expect(head().querySelector("[data-avatar-status]")).toBeNull();
    expect(head().getAttribute("aria-label")).toContain("其他助手有事项等待你处理");
    expectDescribedStatus("在线 · server");
    // on 工作 itself: what waits is its own (its pages count it), and the default's one inbox item is another's
    act(() => chooseManager("m-1"));
    await flush();
    expect(head().textContent).toContain("工作");
    expect(head().textContent).toContain("在线 · MacBook");
    expect(head().querySelector("[data-avatar-waiting]")).not.toBeNull();
  });

  it("lists every assistant: status and where, the default tagged, the current checked, the others' counts", async () => {
    await render();
    await open();
    const radios = [...document.body.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
    expect(radios.map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false", "false"]);
    expect(radios[0].textContent).toContain("助手默认");
    expect(radios[0].textContent).toContain("在线 · server");
    // 工作: one agent waiting and two inbox items; the current one shows no count of its own
    const waitingBadge = radios[1].querySelector<HTMLElement>("[data-menu-badge]");
    expect(waitingBadge?.textContent).toBe("3");
    // waiting counts share the trigger dot's Needs-you blue, not the follow-up amber
    expect(waitingBadge?.className).toContain("text-status-needs-ink");
    expect(waitingBadge?.className).not.toContain("text-attention");
    expect(radios[0].querySelector("[data-menu-badge]")).toBeNull();
    expect(radios[2].textContent).toContain("离线 · 最后同步于");
    expect(row("测试").textContent).toContain("安装中 · 安装码 7 分钟后过期");
    expect(rows().map((r) => r.textContent).filter((x) => x === "新建助手" || x === "管理助手…")).toEqual(["新建助手", "管理助手…"]);
  });

  it("uses the Persona face for the default roster row and keeps the other assistants' initials", async () => {
    await render();
    await open();
    const avatar = (id: string) => document.querySelector(`[role="menu"] [data-assistant-avatar="${id}"]`)!;
    expect(avatar("assistant").querySelector('svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    // the 28 px row face carries no status dot: the row's line says the status, its count is the one mark
    expect(avatar("assistant").querySelector("[data-avatar-status]")).toBeNull();
    expect(avatar("m-1").textContent).toBe("工");
  });

  it("updates the current computer name and an open menu when paired machines change", async () => {
    vi.stubGlobal("WebSocket", FakeSocket);
    try {
      await render();
      await open();
      expectDescribedStatus("在线 · server");
      expect(radios()[0].textContent).toContain("在线 · server");
      act(() => connect());
      const pushMachines = (machines: unknown[]) => act(() => {
        FakeSocket.last.onmessage?.({ data: JSON.stringify({ type: "machines", machines }) });
        flushPushes();
      });
      const machine = { id: "hub-pairing", hostname: "SERVER", name: "Studio computer", online: true };
      pushMachines([machine]);
      expectDescribedStatus("在线 · Studio computer");
      expect(radios()[0].textContent).toContain("在线 · Studio computer");
      pushMachines([{ ...machine, name: "Office computer" }]);
      expectDescribedStatus("在线 · Office computer");
      expect(radios()[0].textContent).toContain("在线 · Office computer");
      pushMachines([]);
      expectDescribedStatus("在线 · server");
      expect(radios()[0].textContent).toContain("在线 · server");
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("colors page counts by what they count: Needs-you blue for waiting pages, neutral for starred", async () => {
    const pages: NavPage[] = [
      { k: "home", to: { name: "home" }, icon: "grid", label: "总览", badge: 2, badgeTone: "attention", badgeLabel: "2 个事项需要你处理" },
      { k: "starred", to: { name: "starred" }, icon: "star", label: "收藏", badge: 7, badgeLabel: "7 条收藏" },
    ];
    act(() => root.render(<AssistantSwitcher phase="online" online={2} total={3} route={{ name: "persona" }} pages={pages} />));
    await flush();
    await open();
    const homeBadge = row("总览").querySelector<HTMLElement>("[data-menu-badge]")!;
    expect(homeBadge.textContent).toBe("2");
    expect(homeBadge.className).toContain("text-status-needs-ink");
    expect(homeBadge.className).not.toContain("text-attention");
    const starredBadge = row("收藏").querySelector<HTMLElement>("[data-menu-badge]")!;
    expect(starredBadge.textContent).toBe("7");
    expect(starredBadge.className).toContain("text-ink-2");
    expect(starredBadge.className).not.toContain("text-status-needs-ink");
  });

  it("leaves out the built-in assistant while it is hidden, still counting it, and goes back to the default from it (#9055)", async () => {
    const hidden: ManagerList = {
      default: "m-1",
      managers: ROSTER.managers.map((m) =>
        m.id === "assistant" ? { ...m, default: false, hide: true, hidden: true } : m.id === "m-1" ? { ...m, default: true } : m,
      ),
    };
    act(() => chooseManager("assistant")); // picked before it was hidden
    hub.roster = hidden;
    act(() => setRoster(hidden));
    expect(shownManager()).toBe("m-1");
    await render();
    await open();
    const radios = [...document.body.querySelectorAll<HTMLElement>("[role=menuitemradio]")];
    expect(radios).toHaveLength(2);
    expect(radios.some((r) => r.textContent?.includes("助手"))).toBe(false);
    expect(radios[1].textContent).toContain("家里");
    // the hidden one still runs: the Default tag still goes by every installed assistant
    expect(radios[0].textContent).toContain("工作默认");
    expect(radios[0].getAttribute("aria-checked")).toBe("true");
  });

  it("switches the whole app to the one picked, and leaves another assistant's page for its own", async () => {
    await render({ name: "session", mid: "mac", sid: "s9" });
    await open();
    await choose("工作");
    expect(shownManager()).toBe("m-1");
    expect(navigate).toHaveBeenCalledWith({ name: "persona" });
    expect(toast).toHaveBeenCalledWith("已切换到 工作", "ok");
    expect(head().textContent).toContain("工作");
    // an offline one can be picked too: its pages show what was last read
    await open();
    await choose("家里");
    expect(shownManager()).toBe("m-2");
    expect(head().querySelector("[data-avatar-status=grey]")).not.toBeNull();
  });

  it("makes a new assistant from the list, and shows its install commands", async () => {
    await render();
    await open();
    await choose("新建助手");
    const input = document.body.querySelector<HTMLInputElement>("[role=dialog] input")!;
    await act(async () => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input, "书房");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => [...document.body.querySelectorAll<HTMLButtonElement>("[role=dialog] button")].find((b) => b.textContent === "创建")!.click());
    await flush();
    expect(hub.calls.find((c) => c.path === "/managers" && c.method === "POST")?.json).toEqual({ name: "书房" });
    expect(document.body.textContent).toContain("安装「书房」");
    expect(document.body.textContent).toContain("mi_new");
    expect(document.body.textContent).toContain("curl -fsSL <hub address>/i/mi_new | sh");
  });

  it("opens Settings › Assistants from Manage assistants…", async () => {
    await render();
    await open();
    await choose("管理助手…");
    expect(navigate).toHaveBeenCalledWith("/settings?tab=managers");
  });

  it("shows an installing assistant's install code instead of switching to it", async () => {
    await render();
    await open();
    await choose("测试");
    expect(shownManager()).toBe("assistant");
    expect(hub.calls.find((c) => c.path === "/managers/m-3/code")?.method).toBe("POST");
    expect(document.body.textContent).toContain("安装「测试」");
    expect(document.body.textContent).toContain("mi_again");
  });

  it("keeps the head a menu with one assistant: its one-row roster, then the pages, appearance and Disconnect", async () => {
    setRoster({ default: "assistant", managers: [ROSTER.managers[0]] });
    await render();
    expect(head().textContent).toContain("助手");
    expect(head().textContent).toContain("在线 · server");
    expect(host.querySelector("[data-assistant-title]")).toBeNull();
    expect(head().tagName).toBe("BUTTON");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    expect(head().getAttribute("aria-haspopup")).toBe("menu");
    expect(head().getAttribute("aria-expanded")).toBe("false");
    expect(head().getAttribute("aria-label")).toBe("助手，切换助手");
    // The default assistant's head is the look's face, not the first-letter disc (#6401).
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(head().querySelector("[data-avatar-status=green]")).not.toBeNull();
    expect(head().querySelector("[data-avatar-waiting]")).toBeNull();
    await open();
    expect(head().getAttribute("aria-expanded")).toBe("true");
    expect(menuHeader()).toBe("助手");
    expectOneRowRoster("助手");
    expect(rows().map((r) => r.textContent).slice(-5)).toEqual(["跟随系统", "浅色", "深色", "设置", "断开当前浏览器…"]);
    // picking the current one again changes nothing
    await choose("助手");
    expect(shownManager()).toBe("assistant");
    expect(toast).not.toHaveBeenCalled();
  });

  it("shows a renamed sole assistant's identity even when it is not built in and is offline", async () => {
    setRoster({ default: "m-only", managers: [{ id: "m-only", name: "Home helper", online: false }] });
    await render();
    expect(head().textContent).toContain("Home helper");
    expect(head().textContent).toContain("离线");
    expect(head().textContent).not.toContain("Persona");
    expect(head().getAttribute("data-assistant-switcher")).toBe("m-only");
    // It is the roster's default, so its head is the look's face even with a custom name (#6401).
    expect(head().querySelector('[data-assistant-avatar="m-only"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(head().querySelector("[data-avatar-status=grey]")).not.toBeNull();
    await open();
    expectOneRowRoster("Home helper");
  });

  it("counts one installed and one installing assistant as one: an untagged roster row plus the installing one", async () => {
    setRoster({ default: "assistant", managers: [ROSTER.managers[0], ROSTER.managers[3]] });
    await render();
    expect(head().textContent).toContain("助手");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(head().querySelector("[data-avatar-waiting]")).toBeNull();
    await open();
    expectOneRowRoster("助手");
    // the installing one is not a pick: its row shows its install code
    expect(row("测试").getAttribute("role")).toBe("menuitem");
    expect(row("测试").textContent).toContain("安装中");
  });

  it("moves a mounted head from no roster to one, two and one assistant without a reload", async () => {
    resetRoster();
    resetManagerChoice(); // the first read, or an old hub: there is no remembered head identity
    hub.roster = new Promise(() => {}); // keep the read out while the test supplies each fresh roster
    await render();
    expect(head().textContent).toContain("Persona");
    expect(head().querySelector("[data-assistant-avatar]")).toBeNull();

    const one = { default: "assistant", managers: [ROSTER.managers[0]] };
    act(() => setRoster(one));
    await flush();
    expect(head().textContent).toContain("助手");
    expect(head().textContent).not.toContain("Persona");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    await open();
    expectOneRowRoster("助手");
    await closeMenu();

    act(() => setRoster({ default: "assistant", managers: ROSTER.managers.slice(0, 2) }));
    await flush();
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    await open();
    expect(document.body.querySelectorAll("[role=menuitemradio]")).toHaveLength(2);
    await choose("工作");
    expect(shownManager()).toBe("m-1");
    expect(head().textContent).toContain("工作");

    act(() => setRoster(one));
    await flush();
    expect(shownManager()).toBe("assistant");
    expect(head().textContent).toContain("助手");
    expect(head().textContent).not.toContain("Persona");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    await open();
    expectOneRowRoster("助手");
  });

  it("uses the product head, width and appearance menu for a fresh empty roster", async () => {
    const empty = { default: "assistant", managers: [] };
    hub.roster = empty;
    setRoster(empty);
    await render();
    expect(head().textContent).toContain("Persona");
    expect(head().textContent).not.toContain("助手");
    expect(head().getAttribute("data-assistant-switcher")).toBe("");
    expect(head().querySelector("[data-assistant-avatar]")).toBeNull();
    await open();
    expect(document.body.querySelector<HTMLElement>("[role=menu]")!.style.width).toBe("220px");
    expect(menuHeader()).toBe("外观");
    expect(rows().map((r) => r.textContent)).toEqual(["跟随系统", "浅色", "深色", "设置", "断开当前浏览器…"]);
  });

  it("uses the same product form when the fresh roster has only an installing assistant", async () => {
    const installing = { default: "m-3", managers: [ROSTER.managers[3]] };
    hub.roster = installing;
    setRoster(installing);
    await render();
    expect(head().textContent).toContain("Persona");
    expect(head().textContent).not.toContain("测试");
    expect(head().getAttribute("data-assistant-switcher")).toBe("");
    expect(head().querySelector("[data-assistant-avatar]")).toBeNull();
    await open();
    expect(document.body.querySelector<HTMLElement>("[role=menu]")!.style.width).toBe("220px");
    expect(menuHeader()).toBe("外观");
    expect(rows().some((r) => r.textContent === "新建助手" || r.textContent === "管理助手…")).toBe(false);
  });

  it("keeps identity and a one-row roster when two assistants become one", async () => {
    setRoster({ default: "assistant", managers: [ROSTER.managers[0], ROSTER.managers[1]] });
    await render();
    expect(head().textContent).toContain("助手");
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    await open();
    expect(document.body.querySelectorAll("[role=menuitemradio]")).toHaveLength(2);
    await choose("工作");
    expect(shownManager()).toBe("m-1");
    expect(head().textContent).toContain("工作");
    act(() => setRoster({ default: "assistant", managers: [ROSTER.managers[0]] }));
    await flush();
    expect(shownManager()).toBe("assistant");
    expect(head().textContent).toContain("助手");
    expect(head().textContent).not.toContain("Persona");
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(head().querySelector("[data-avatar-waiting]")).toBeNull();
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    await open();
    expectOneRowRoster("助手");
  });

  it("keeps the row it had on a hub without a roster", async () => {
    resetRoster();
    resetManagerChoice(); // no roster has ever supplied an identity on this old hub
    hub.roster = new Promise(() => {});
    await render();
    expect(head().textContent).toContain("Persona");
    expect(head().textContent).toContain("2 / 3 台电脑在线");
    expect(head().getAttribute("data-assistant-switcher")).toBe("");
    expect(head().querySelector("[data-assistant-avatar]")).toBeNull();
    await open();
    expect(document.body.querySelector<HTMLElement>("[role=menu]")!.style.width).toBe("220px");
    expect(menuHeader()).toBe("外观");
    expect(rows().map((r) => r.textContent)).toEqual(["跟随系统", "浅色", "深色", "设置", "断开当前浏览器…"]);
    expect(rows().some((r) => r.textContent === "新建助手")).toBe(false);
  });

  it("fades only the avatar of an offline assistant, which can still be picked", async () => {
    await render();
    await open();
    expect(row("家里").className).not.toContain("opacity-55");
    expect(row("家里").className).toContain("text-ink-2");
    expect(row("家里").querySelector("[data-assistant-avatar]")?.className).toContain("opacity-55");
    expect(row("工作").querySelector("[data-assistant-avatar]")?.className).not.toContain("opacity-55");
    expect(row("测试").querySelector("[data-assistant-avatar]")?.className).not.toContain("opacity-55"); // installing: its own line says so
    await choose("家里");
    expect(shownManager()).toBe("m-2");
  });

  it("counts again when the hub pushes `managers` (an inbox count moved)", async () => {
    vi.stubGlobal("WebSocket", FakeSocket);
    await render();
    await open();
    const badge = () => row("工作").querySelector("[data-menu-badge]")?.textContent;
    expect(badge()).toBe("3");
    act(() => connect());
    act(() => {
      FakeSocket.last.readyState = 1;
      FakeSocket.last.onopen?.();
    });
    await flush();
    hub.roster = { ...ROSTER, managers: ROSTER.managers.map((m) => (m.id === "m-1" ? { ...m, inbox_needs_you: 5 } : m)) };
    const asked = hub.calls.filter((c) => c.path === "/managers").length;
    act(() => FakeSocket.last.onmessage?.({ data: JSON.stringify({ type: "managers" }) }));
    act(() => flushPushes());
    await flush();
    expect(hub.calls.filter((c) => c.path === "/managers").length).toBeGreaterThan(asked);
    // one agent waiting and now five inbox items, in the list as it was left open
    expect(badge()).toBe("6");
    vi.unstubAllGlobals();
  });

  it("keeps a remembered default through a temporary failure, and clears it for a hub without a roster", async () => {
    const one = { default: "assistant", managers: [ROSTER.managers[0]] };
    setRoster(one);
    resetRoster(); // a reload: the roster is gone, the default assistant's display identity is not
    hub.error = new ApiError(503, "unavailable", { error: "unavailable" });
    await render();
    expect(head().textContent).toContain("助手");
    expect(head().textContent).not.toContain("Persona");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");

    await act(async () => { await loadRoster(); });
    await flush();
    expect(head().textContent).toContain("助手");
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    // no roster was read: the remembered assistant's menu lists none to switch to, and keeps its own width and header
    await open();
    expect(menuHeader()).toBe("助手");
    expect(radios()).toHaveLength(0);
    expect(rows().some((r) => r.textContent === "新建助手")).toBe(false);
    await closeMenu();

    hub.error = new ApiError(404, "not found", { error: "not found" }); // no code: the roster endpoint is unsupported
    await act(async () => { await loadRoster(); });
    await flush();
    expect(head().textContent).toContain("Persona");
    expect(head().textContent).not.toContain("助手");
    expect(head().getAttribute("data-assistant-switcher")).toBe("");
    expect(head().querySelector("[data-assistant-avatar]")).toBeNull();
    await open();
    expect(document.body.querySelector<HTMLElement>("[role=menu]")!.style.width).toBe("220px");
    expect(menuHeader()).toBe("外观");
    expect(rows().some((r) => r.textContent === "新建助手" || r.textContent === "管理助手…")).toBe(false);
  });

  it("shows a kept pick by the name the roster last gave it until the roster is read again", async () => {
    act(() => chooseManager("m-1"));
    expect(pickedName()).toBe("工作");
    noteShownIdentity(null); // a pick from before the display identity cache existed still has its own name
    resetRoster(); // a reload: the pick and its name are kept, the roster not read yet
    await render();
    expect(head().textContent).toContain("工作");
    expect(head().textContent).not.toContain("Persona");
    expect(head().getAttribute("data-assistant-switcher")).toBe("m-1");
    act(() => setRoster(ROSTER));
    await flush();
    expect(head().textContent).toContain("在线 · MacBook");
    expect(head().getAttribute("data-assistant-switcher")).toBe("m-1");
  });

  it("says the hub is out of reach instead of the assistant's own status", async () => {
    act(() => root.render(<AssistantSwitcher phase="unreachable" online={0} total={3} route={{ name: "persona" }} />));
    await flush();
    expect(head().textContent).toContain("助手");
    expect(head().textContent).toContain("无法连接 Persona 服务器");
    expect(head().querySelector("[data-avatar-status]")).toBeNull();
    expectDescribedStatus("无法连接 Persona 服务器");
  });

  it("keeps the default face while the roster reloads, then lists every assistant in the same head", async () => {
    setRoster(ROSTER);
    resetRoster(); // simulate reload before /managers responds
    hub.roster = new Promise(() => {});
    await render();
    const initialHead = head();
    // Default assistant must never flash the green first-letter monogram circle while roster is null.
    expect(initialHead.querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(initialHead.textContent).toContain("助手");
    expect(initialHead.textContent).toContain("在线");
    expect(initialHead.textContent).not.toContain("2 / 3 台电脑在线");
    expect(initialHead.getAttribute("data-assistant-switcher")).toBe("assistant");

    // When the multi-manager roster arrives, the same head (no remount, no monogram flash) opens every assistant.
    act(() => setRoster(ROSTER));
    await flush();
    expect(head()).toBe(initialHead);
    expect(head().getAttribute("data-assistant-switcher")).toBe("assistant");
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    await open();
    expect(radios()).toHaveLength(3);
  });

  it("treats a legacy remembered identity without isDefault as the default face when no non-default manager was chosen", async () => {
    resetRoster();
    resetManagerChoice();
    noteShownIdentity({ id: "assistant", name: "助手" });
    hub.roster = new Promise(() => {});
    await render();
    expect(head().querySelector('[data-assistant-avatar="assistant"] svg[viewBox="0 0 1024 1024"]')).not.toBeNull();
    expect(head().textContent).toContain("助手");
  });
});
