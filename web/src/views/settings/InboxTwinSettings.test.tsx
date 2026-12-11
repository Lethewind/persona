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

const extendedState = (over: Record<string, unknown> = {}) =>
  Response.json({
    enabled: true,
    auto_start_agent: true,
    auto_start_delay_minutes: 5,
    auto_start_off_hours_only: false,
    auto_start_off_hours_delay_minutes: null,
    concurrency: 1,
    group_debounce_seconds: 0,
    writable: true,
    ...over,
  });

it("folds advanced timing & parallel options by default, summarizes non-default values, and persists changes", async () => {
  fetcher
    .mockResolvedValueOnce(extendedState())
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, auto_start_off_hours_delay_minutes: 1 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, auto_start_off_hours_delay_minutes: null }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3, group_debounce_seconds: 30 }))
    .mockResolvedValueOnce(extendedState({ auto_start_off_hours_only: true, concurrency: 3, group_debounce_seconds: 45 }));
  await render();

  const switches = () => [...host.querySelectorAll<HTMLButtonElement>('[role="switch"]')];
  expect(switches()).toHaveLength(3); // AI twin, Auto-start Agent, Off-hours only

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Advanced timing & parallel options start folded with default summary.
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("false");
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");
  expect(host.querySelector("[data-off-hours-delay-select]")).toBeNull();
  expect(host.querySelector("[data-concurrency-select]")).toBeNull();
  expect(host.querySelector("[data-group-debounce-select]")).toBeNull();

  // Toggle off-hours only ON from the primary section.
  await act(async () => switches()[2].click());

  // Expand the progressive disclosure section to configure off-hours wait, parallel tasks, and rapid group wait.
  await act(async () => advancedToggle().click());
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("true");
  expect(host.textContent).toContain("Parallel tasks");
  expect(host.textContent).toContain("Wait for rapid group messages");

  // Set off-hours wait time to 1 min, then back to same as normal (null).
  const offSelect = () => host.querySelector<HTMLSelectElement>("[data-off-hours-delay-select]")!;
  expect(offSelect().value).toBe("same");
  await act(async () => {
    offSelect().value = "1";
    offSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedToggle().textContent).toContain("Customized");
  expect(advancedSummary().textContent).toContain("Off-hours wait: 1 min");

  await act(async () => {
    offSelect().value = "same";
    offSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("Using defaults");

  // Set parallel tasks to 3.
  const concSelect = () => host.querySelector<HTMLSelectElement>("[data-concurrency-select]")!;
  expect(concSelect().value).toBe("1");
  await act(async () => {
    concSelect().value = "3";
    concSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toContain("3 at once");

  // Set rapid group message wait to recommended 30 s, then custom with invalid 121 and valid 45 s.
  const debSelect = () => host.querySelector<HTMLSelectElement>("[data-group-debounce-select]")!;
  expect(debSelect().value).toBe("0");
  await act(async () => {
    debSelect().value = "30";
    debSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 30 s");

  await act(async () => {
    debSelect().value = "custom";
    debSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const debInput = () => host.querySelector<HTMLInputElement>("[data-group-debounce-input]")!;
  const setDebInput = (value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(debInput(), value);
    debInput().dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setDebInput("121"));
  await act(async () => debInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 120");
  expect(fetcher).toHaveBeenCalledTimes(6);

  await act(async () => setDebInput("45"));
  await act(async () => debInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 45 s");

  // Folding keeps the live summary visible on the collapsed header.
  await act(async () => advancedToggle().click());
  expect(advancedToggle().getAttribute("aria-expanded")).toBe("false");
  expect(advancedToggle().textContent).toContain("Customized");
  expect(advancedSummary().textContent).toBe("3 at once · Group wait: 45 s");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { auto_start_off_hours_only: true },
    { auto_start_off_hours_delay_minutes: 1 },
    { auto_start_off_hours_delay_minutes: null },
    { concurrency: 3 },
    { group_debounce_seconds: 30 },
    { group_debounce_seconds: 45 },
  ]);
});

it("highlights non-default advanced values on the collapsed disclosure header on initial load", async () => {
  fetcher.mockResolvedValueOnce(
    extendedState({
      auto_start_off_hours_only: true,
      auto_start_off_hours_delay_minutes: 0,
      concurrency: 2,
      group_debounce_seconds: 30,
    }),
  );
  await render();

  const toggleBtn = host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const summary = host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;
  expect(toggleBtn.getAttribute("aria-expanded")).toBe("false");
  expect(toggleBtn.textContent).toContain("Customized");
  expect(summary.textContent).toBe("Off-hours wait: immediate · 2 at once · Group wait: 30 s");
});

const fullSecondsState = (over: Record<string, unknown> = {}) =>
  Response.json({
    enabled: true,
    auto_start_agent: true,
    auto_start_delay_minutes: 5,
    auto_start_delay_seconds: 300,
    auto_start_off_hours_only: false,
    auto_start_off_hours_delay_minutes: null,
    concurrency: 1,
    group_debounce_seconds: 0,
    dm_debounce_seconds: 0,
    active_chat_cooldown_seconds: 180,
    writable: true,
    ...over,
  });

it("supports second-level auto-start delay (30 s preset and custom 0-3600 s), DM debounce, and active chat cooldown", async () => {
  fetcher
    .mockResolvedValueOnce(fullSecondsState())
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 30 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15, active_chat_cooldown_seconds: 0 }))
    .mockResolvedValueOnce(fullSecondsState({ auto_start_delay_minutes: 0, auto_start_delay_seconds: 45, dm_debounce_seconds: 15, active_chat_cooldown_seconds: 240 }));
  await render();

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Default 180s active chat cooldown counts as default, not Customized.
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");

  // Select 30 s preset on second-level auto-start delay selector.
  const delaySelect = () => host.querySelector<HTMLSelectElement>("[data-auto-start-delay-select]")!;
  expect(delaySelect().value).toBe("300");
  await act(async () => {
    delaySelect().value = "30";
    delaySelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(delaySelect().value).toBe("30");

  // Custom second-level input rejects > 3600 and commits 45 s.
  await act(async () => {
    delaySelect().value = "custom";
    delaySelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const delayInput = () => host.querySelector<HTMLInputElement>("[data-auto-start-delay-input]")!;
  const setVal = (el: HTMLInputElement, value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setVal(delayInput(), "3601"));
  await act(async () => delayInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 3600");

  await act(async () => setVal(delayInput(), "45"));
  await act(async () => delayInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();

  // Expand Advanced to configure DM debounce (15 s) and active chat cooldown (0 s, then custom 240 s).
  await act(async () => advancedToggle().click());
  const dmSelect = () => host.querySelector<HTMLSelectElement>("[data-dm-debounce-select]")!;
  expect(dmSelect().value).toBe("0");
  await act(async () => {
    dmSelect().value = "15";
    dmSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("DM wait: 15 s");

  const cooldownSelect = () => host.querySelector<HTMLSelectElement>("[data-active-chat-cooldown-select]")!;
  expect(cooldownSelect().value).toBe("180");
  await act(async () => {
    cooldownSelect().value = "0";
    cooldownSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("DM wait: 15 s · Active cooldown: off");

  await act(async () => {
    cooldownSelect().value = "custom";
    cooldownSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const cooldownInput = () => host.querySelector<HTMLInputElement>("[data-active-chat-cooldown-input]")!;
  await act(async () => setVal(cooldownInput(), "1801"));
  await act(async () => cooldownInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 1800");

  await act(async () => setVal(cooldownInput(), "240"));
  await act(async () => cooldownInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("DM wait: 15 s · Active cooldown: 4 min");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { auto_start_delay_seconds: 30 },
    { auto_start_delay_seconds: 45 },
    { dm_debounce_seconds: 15 },
    { active_chat_cooldown_seconds: 0 },
    { active_chat_cooldown_seconds: 240 },
  ]);
});

it("configures same-chat context reuse window (presets, custom validation, and default summary)", async () => {
  fetcher
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 20 }))
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 0 }))
    .mockResolvedValueOnce(fullSecondsState({ session_reuse_window_minutes: 25 }));
  await render();

  const advancedToggle = () => host.querySelector<HTMLButtonElement>('[data-inbox-twin-advanced] button[aria-expanded]')!;
  const advancedSummary = () => host.querySelector<HTMLElement>("[data-inbox-twin-advanced-summary]")!;

  // Default 20 min counts as default, not Customized.
  expect(advancedSummary().textContent).toBe("Using defaults");
  expect(advancedToggle().textContent).not.toContain("Customized");

  await act(async () => advancedToggle().click());
  const reuseSelect = () => host.querySelector<HTMLSelectElement>("[data-session-reuse-select]")!;
  expect(reuseSelect().value).toBe("20");

  await act(async () => {
    reuseSelect().value = "0";
    reuseSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  expect(advancedSummary().textContent).toBe("Same-chat reuse: off");

  await act(async () => {
    reuseSelect().value = "custom";
    reuseSelect().dispatchEvent(new Event("change", { bubbles: true }));
  });
  const reuseInput = () => host.querySelector<HTMLInputElement>("[data-session-reuse-input]")!;
  const setVal = (el: HTMLInputElement, value: string) => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  };
  await act(async () => setVal(reuseInput(), "61"));
  await act(async () => reuseInput().dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", bubbles: true })));
  expect(host.querySelector('[role="alert"]')?.textContent).toContain("0 to 60");

  await act(async () => setVal(reuseInput(), "25"));
  await act(async () => reuseInput().dispatchEvent(new FocusEvent("focusout", { bubbles: true })));
  expect(host.querySelector('[role="alert"]')).toBeNull();
  expect(advancedSummary().textContent).toBe("Same-chat reuse: 25 min");

  const patches = fetcher.mock.calls.slice(1).map(([, init]) => JSON.parse(init.body));
  expect(patches).toEqual([
    { session_reuse_window_minutes: 0 },
    { session_reuse_window_minutes: 25 },
  ]);
});
