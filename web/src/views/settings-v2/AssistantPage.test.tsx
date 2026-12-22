// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const scope = vi.hoisted(() => ({
  machines: [] as { id: string; name: string; online: boolean; manager?: string; hub_id?: string; hub_name?: string }[],
}));

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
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
vi.mock("../../lib/store", () => ({
  useStore: (select: (state: { machines: typeof scope.machines }) => unknown) => select({ machines: scope.machines }),
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("../assistant/PersonaPicker", () => ({ PersonaPicker: () => null }));
vi.mock("../settings/ManagersSettings", () => ({ ManagersSettings: () => null }));
vi.mock("./QuickStartSetupSection", () => ({ QuickStartSetupSection: () => null }));

import { initI18n, t } from "../../i18n";
import { setToken } from "../../lib/api";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { AssistantPage } from "./AssistantPage";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

type Profile = { manager: string; machine_id: string; main: string; main_machine_id: string; cwd: string };
type RequestRecord = {
  method: string;
  path: string;
  manager: string;
  contentType: string;
  body?: unknown;
  signal?: AbortSignal;
};
type Deferred = { promise: Promise<Response>; resolve: (response: Response) => void };

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), {
  status,
  headers: { "Content-Type": "application/json" },
});
const deferred = (): Deferred => {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => { resolve = done; });
  return { promise, resolve };
};
const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) await act(async () => { await Promise.resolve(); });
};
const profile = (manager: string, machineId: string): Profile => ({
  manager,
  machine_id: machineId,
  main: "main",
  main_machine_id: machineId,
  cwd: "/workspace",
});
const computers = [
  { id: "office", name: "Office Mac", online: true },
  { id: "laptop", name: "Laptop", online: false },
  { id: "server", name: "Home Server", online: true },
];

let host: HTMLDivElement;
let root: Root;
let requests: RequestRecord[];
let profiles: Record<string, Profile>;
let putHandler: ((request: RequestRecord) => Response | Promise<Response>) | undefined;
let runtimeReads: string[];

beforeEach(async () => {
  localStorage.clear();
  resetManagerChoice();
  setRosterDefault("assistant");
  setToken("test-token");
  await initI18n("en");
  scope.machines = computers.map((computer) => ({ ...computer }));
  profiles = { assistant: profile("assistant", "office") };
  requests = [];
  runtimeReads = [];
  putHandler = undefined;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), "http://localhost");
    const method = (init?.method ?? "GET").toUpperCase();
    const headers = new Headers(init?.headers);
    const manager = headers.get(MANAGER_HEADER) ?? "assistant";
    const request: RequestRecord = {
      method,
      path: url.pathname.replace(/^\/api\/v1/, "") + url.search,
      manager,
      contentType: headers.get("Content-Type") ?? "",
      body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
      signal: init?.signal ?? undefined,
    };
    requests.push(request);
    if (request.path === "/assistant?view=main-runtime") {
      runtimeReads.push(manager);
      const current = profiles[manager];
      return json({ session_id: current.main, machine_id: current.machine_id, state: "running", source: "native", harness: "claude" });
    }
    if (request.path === "/assistant" && method === "GET") return json(profiles[manager]);
    if (request.path === "/assistant" && method === "PUT") {
      if (putHandler) return putHandler(request);
      const patch = request.body as { machine_id: string };
      profiles[manager] = { ...profiles[manager], machine_id: patch.machine_id, main_machine_id: patch.machine_id };
      return json(profiles[manager]);
    }
    return json({ error: "not found" }, 404);
  }));
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetManagerChoice();
  setToken("");
  localStorage.clear();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function render(manager = "assistant") {
  await act(async () => root.render(<AssistantPage manager={manager} onIntegrations={() => {}} />));
  await flush();
}
function select(): HTMLSelectElement {
  return host.querySelector<HTMLSelectElement>('[data-settings-row="runs-on-machine"] select')!;
}
async function choose(machineId: string) {
  const control = select();
  const setter = Object.getOwnPropertyDescriptor(HTMLSelectElement.prototype, "value")!.set!;
  await act(async () => {
    setter.call(control, machineId);
    control.dispatchEvent(new Event("change", { bubbles: true }));
    await Promise.resolve();
  });
}
function hero(): HTMLElement {
  return host.querySelector<HTMLElement>("[data-settings-assistant-hero]")!;
}

describe("AssistantPage default computer", () => {
  it("saves the chosen computer with the manager scope, prevents repeats, and refreshes the hero and runtime", async () => {
    const pending = deferred();
    putHandler = () => pending.promise;
    profiles.work = profile("work", "office");
    scope.machines = computers.map((computer) => ({ ...computer, manager: "work" }));
    await render("work");
    expect(select().value).toBe("office");
    expect(select().getAttribute("aria-label")).toBe("Machine");
    expect(select().textContent).toContain("Laptop · Offline");

    await choose("laptop");
    expect(select().value).toBe("laptop");
    expect(select().disabled).toBe(true);
    expect(select().getAttribute("aria-busy")).toBe("true");
    expect(hero().textContent).toContain("Laptop");
    expect(hero().textContent).toContain("Offline");
    await choose("office");
    expect(requests.filter((request) => request.method === "PUT")).toHaveLength(1);

    profiles.work = { ...profiles.work, machine_id: "laptop", main_machine_id: "laptop" };
    const saved = profiles.work;
    await act(async () => { pending.resolve(json(saved)); await Promise.resolve(); });
    await flush();

    const write = requests.find((request) => request.method === "PUT")!;
    expect(write.path).toBe("/assistant");
    expect(write.manager).toBe("work");
    expect(write.contentType).toBe("application/json");
    expect(write.body).toEqual({ machine_id: "laptop" });
    expect(select().disabled).toBe(false);
    expect(hero().textContent).toContain("Runs on Laptop");
    expect(runtimeReads).toEqual(["work", "work"]);
  });

  it.each([400, 500])("rolls back and exposes an alert when the hub refuses with HTTP %i", async (status) => {
    putHandler = () => json({ error: status === 400 ? "unknown machine" : "save failed" }, status);
    await render();
    await choose("laptop");
    await flush();

    expect(select().value).toBe("office");
    expect(select().disabled).toBe(false);
    expect(hero().textContent).toContain("Runs on Office Mac");
    expect(hero().textContent).toContain("Online");
    const alert = host.querySelector('[role="alert"]');
    expect(alert?.textContent).toContain("Couldn't save");
    expect(alert?.textContent).toContain(status === 400 ? "unknown machine" : "save failed");
    expect(runtimeReads).toEqual(["assistant"]);
  });

  it("rolls back when the hub response does not confirm the requested computer", async () => {
    putHandler = () => json(profile("assistant", "office"));
    await render();
    await choose("laptop");
    await flush();

    expect(select().value).toBe("office");
    expect(host.querySelector('[role="alert"]')?.textContent).toContain(t("settings-assistantsettings.machine_unconfirmed"));
  });

  it("keeps a single offline current computer selected without writing", async () => {
    profiles.assistant = profile("assistant", "laptop");
    scope.machines = [computers[1]];
    await render();

    expect(select().value).toBe("laptop");
    expect(select().querySelectorAll("option")).toHaveLength(1);
    expect(hero().textContent).toContain("Runs on Laptop");
    expect(hero().textContent).toContain("Offline");
    expect(requests.filter((request) => request.method === "PUT")).toHaveLength(0);
  });

  it("keeps a saved computer that is no longer in the roster", async () => {
    profiles.assistant = profile("assistant", "removed");
    scope.machines = [computers[0]];
    await render();

    expect(select().value).toBe("removed");
    const retained = select().querySelector<HTMLOptionElement>('option[value="removed"]');
    expect(retained?.disabled).toBe(true);
    expect(retained?.textContent).toBe("removed");
    expect(requests.filter((request) => request.method === "PUT")).toHaveLength(0);
  });

  it("keeps an explicit empty placeholder when no computer is chosen", async () => {
    profiles.assistant = profile("assistant", "");
    scope.machines = [computers[0]];
    await render();

    expect(select().value).toBe("");
    expect(select().querySelector('option[value=""]')?.textContent).toBe("Not chosen yet");
    const hint = host.querySelector('[data-settings-row="runs-on-machine"] [data-row-hint]');
    expect(hint?.textContent).toContain(t("settings-assistantsettings.runs_on_none"));
    expect(hint?.textContent).toContain(t("settings-assistantsettings.machine_hint"));
  });

  it("keeps the original read-only empty state when no computers are registered", async () => {
    profiles.assistant = profile("assistant", "");
    scope.machines = [];
    await render();

    expect(host.querySelector('[data-settings-row="runs-on-machine"] select')).toBeNull();
    expect(host.querySelector('[data-settings-row="runs-on-machine"]')?.textContent).toContain("Not chosen yet");
    expect(host.querySelector('[data-settings-row="runs-on-machine"] [data-row-hint]')?.textContent).toBe(t("settings-assistantsettings.runs_on_none"));
  });

  it("aborts and ignores an old assistant's save after the manager changes", async () => {
    const pending = deferred();
    putHandler = () => pending.promise;
    profiles.one = profile("one", "office");
    profiles.two = profile("two", "server");
    scope.machines = [
      ...computers.slice(0, 2).map((computer) => ({ ...computer, manager: "one" })),
      { ...computers[2], manager: "two" },
    ];
    await render("one");
    await choose("laptop");
    const oldWrite = requests.find((request) => request.method === "PUT")!;

    await render("two");
    expect(hero().textContent).toContain("Runs on Home Server");
    expect(select().textContent).not.toContain("Laptop");
    expect(oldWrite.signal?.aborted).toBe(true);
    await act(async () => { pending.resolve(json(profile("one", "laptop"))); await Promise.resolve(); });
    await flush();

    expect(hero().textContent).toContain("Runs on Home Server");
    expect(hero().textContent).not.toContain("Laptop");
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(requests.filter((request) => request.method === "PUT")).toHaveLength(1);
  });

  it.each(["en", "zh-Hans", "ja"])("shows localized guidance and machine state in %s", async (language) => {
    await initI18n(language);
    scope.machines = [computers[0]];
    await render();

    expect(host.querySelector('[data-settings-row="runs-on-machine"] [data-row-hint]')?.textContent).toBe(t("settings-assistantsettings.machine_hint"));
    expect(select().textContent).toContain(t("settings-assistantsettings.online"));
  });
});
