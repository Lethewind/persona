// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { InboxTwinSettings } from "./InboxTwinSettings";

let root: Root;
let host: HTMLDivElement;
let fetcher: ReturnType<typeof vi.fn>;
const toggle = () => host.querySelector<HTMLButtonElement>('[role="switch"]');
const state = (enabled: boolean, writable = true) => Response.json({ enabled, writable });

beforeEach(async () => {
  await initI18n("en");
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  fetcher = vi.fn();
  vi.stubGlobal("fetch", fetcher);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

const render = () => act(async () => root.render(<InboxTwinSettings manager="example-manager" />));

it("shows the Hub's state and responds immediately while the scoped write is pending", async () => {
  let finish!: (response: Response) => void;
  const pending = new Promise<Response>((resolve) => { finish = resolve; });
  fetcher.mockResolvedValueOnce(state(false)).mockReturnValueOnce(pending).mockResolvedValueOnce(state(false));
  await render();
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(host.textContent).toContain("returns unfinished draft work to Needs you");

  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(toggle()?.disabled).toBe(true);
  await act(async () => finish(state(true)));
  expect(toggle()?.disabled).toBe(false);
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");

  const requests = fetcher.mock.calls.map(([url, init]) => ({
    url, manager: new Headers(init.headers).get("X-Persona-Manager"), patch: init.body && JSON.parse(init.body),
  }));
  expect(requests.map((r) => [r.url, r.manager])).toEqual(Array(3).fill(["/api/v1/settings/inbox-twin", "example-manager"]));
  expect(requests.slice(1).map((r) => r.patch)).toEqual([{ enabled: true }, { enabled: false }]);
});

it("keeps the switch editable and restores its last value after a failed save", async () => {
  fetcher.mockResolvedValueOnce(state(false)).mockResolvedValueOnce(Response.json({ error: "unavailable" }, { status: 503 }))
    .mockResolvedValueOnce(state(true));
  await render();
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(toggle()?.disabled).toBe(false);
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("Couldn’t save");
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(host.querySelector('[role="alert"]')).toBeNull();
});

it("shows a known read-only state and sends no write", async () => {
  fetcher.mockResolvedValueOnce(state(true, false));
  await render();
  expect(toggle()?.getAttribute("aria-checked")).toBe("true");
  expect(toggle()?.disabled).toBe(true);
  expect(host.textContent).toContain("can only show the current setting");
  await act(async () => toggle()!.click());
  expect(fetcher).toHaveBeenCalledTimes(1);
});

it("explains an older Hub without treating the unknown state as off", async () => {
  fetcher.mockResolvedValueOnce(Response.json({ error: "not found" }, { status: 404 }));
  await render();
  expect(toggle()).toBeNull();
  expect(host.textContent).toContain("Update your Persona server to see and change this setting.");
});

it("keeps the last known value if an older Hub only supports reading", async () => {
  fetcher.mockResolvedValueOnce(state(false)).mockResolvedValueOnce(Response.json({ error: "not found" }, { status: 405 }));
  await render();
  await act(async () => toggle()!.click());
  expect(toggle()?.getAttribute("aria-checked")).toBe("false");
  expect(toggle()?.disabled).toBe(true);
  expect(host.textContent).toContain("can only show the current setting");
});

const fullState = (enabled: boolean, auto_start_agent: boolean, auto_start_delay_minutes: number, writable = true) =>
  Response.json({ enabled, auto_start_agent, auto_start_delay_minutes, writable });

it("renders auto-start switch and wait time controls, supports 0 min immediate and custom 0-60 min values", async () => {
  fetcher
    .mockResolvedValueOnce(fullState(false, false, 5))
    .mockResolvedValueOnce(fullState(true, false, 5))
    .mockResolvedValueOnce(fullState(true, true, 5))
    .mockResolvedValueOnce(fullState(true, true, 0))
    .mockResolvedValueOnce(fullState(true, true, 12));
  await render();

  const switches = () => [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
  expect(switches()).toHaveLength(2);
  // Auto-start switch stays disabled while AI twin is off.
  expect(switches()[1].disabled).toBe(true);
  expect(host.querySelector("[data-auto-start-delay-select]")).toBeNull();

  // Turn on AI twin.
  await act(async () => switches()[0].click());
  expect(switches()[1].disabled).toBe(false);

  // Turn on Auto-start Agent -> reveals wait-time selector defaulted to 5 min.
  await act(async () => switches()[1].click());
  const select = () => host.querySelector<HTMLSelectElement>("[data-auto-start-delay-select]")!;
  expect(select().value).toBe("5");

  // Select 0 min (immediate).
  await act(async () => {
    select().value = "0";
    select().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(select().value).toBe("0");

  // Switch to custom and validate range before committing 12 min.
  await act(async () => {
    select().value = "custom";
    select().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const input = () => host.querySelector<HTMLInputElement>("[data-auto-start-delay-input]")!;
  const setInput = (value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(input(), value);
    input().dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => {
    setInput("61");
  });
  await act(async () => {
    input().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true }));
  });
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 60");
  expect(fetcher).toHaveBeenCalledTimes(4);

  await act(async () => {
    setInput("12");
  });
  await act(async () => {
    input().dispatchEvent(new FocusEvent("focusout", { bubbles: true }));
  });
  expect(host.querySelector('[role="alert"]')).toBeNull();

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { enabled: true },
    { auto_start_agent: true },
    { auto_start_delay_minutes: 0 },
    { auto_start_delay_minutes: 12 },
  ]);
});
