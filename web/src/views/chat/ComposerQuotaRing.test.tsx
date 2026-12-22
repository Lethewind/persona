// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { SIDEBAR_USAGE_ALERT_KEY, usageAlertAt } from "../../lib/sidebar-usage";
import { HOVER_OPEN_MS } from "../../ui/useHoverPopover";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import * as usage from "../../lib/usage-windows";
import { ComposerQuotaRing } from "./ComposerQuotaRing";
import { LazyComposerQuotaRing } from "./LazyComposerQuotaRing";

function account(provider: string, name: string, short: number, weekly: number): usage.UsageAccount {
  const resets_at = new Date(Date.now() + 600_000).toISOString();
  return {
    id: name, provider, name, local: true, sampled_at: new Date().toISOString(),
    windows: [
      { label: "5h", window_minutes: 300, used_percent: 100 - short, resets_at },
      { label: "7d", window_minutes: 10080, used_percent: 100 - weekly, resets_at },
    ],
  };
}

let host: HTMLDivElement;
let root: Root;

function show(engine: string, provider = engine, model?: string) {
  act(() => root.render(<ComposerQuotaRing machineId="desktop" selection={{ engine, provider, model }} />));
}

function button() {
  const trigger = host.querySelector("button");
  expect(trigger).not.toBeNull();
  return trigger!;
}
const dialog = () => document.querySelector<HTMLElement>('[role="dialog"]');

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  vi.spyOn(usage, "useUsageWindows").mockReturnValue([account("claude", "Claude Pro", 58, 90), account("codex", "Codex Plus", 83, 8)]);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  localStorage.removeItem(SIDEBAR_USAGE_ALERT_KEY);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it("shows the selected account after the lazy composer ring loads", async () => {
  act(() => root.render(<LazyComposerQuotaRing machineId="desktop" selection={{ engine: "codex", provider: "codex" }} />));
  expect(host.querySelector("button")).toBeNull();
  expect(host.querySelector('[aria-hidden="true"]')).not.toBeNull();
  await act(async () => { await vi.dynamicImportSettled(); });
  expect(button().textContent).toBe("8%");
});

it("switches between selected accounts including two launchers on one machine", () => {
  const plus = account("codex", "Plus", 23, 60);
  const pro = account("codex", "Pro", 45, 80);
  plus.machine_launchers = { desktop: ["personal"] };
  pro.machine_launchers = { desktop: ["work"] };
  vi.mocked(usage.useUsageWindows).mockReturnValue([plus, pro]);
  show("codex", "personal");
  expect(button().textContent).toBe("23%");
  show("codex", "work");
  expect(button().textContent).toBe("45%");
});

it("takes the tighter window in either order regardless of protection thresholds", () => {
  show("claude");
  expect(button().textContent).toBe("58%");
  show("codex");
  expect(button().textContent).toBe("8%");
  const plan = account("codex", "Plus", 43, 50);
  plan.windows[1].protect_percent = 90;
  vi.mocked(usage.useUsageWindows).mockReturnValue([plan]);
  show("codex");
  expect(button().textContent).toBe("43%");
});

it("follows the Resources tone when the alert level changes, including protected windows", () => {
  const plan = account("codex", "Plus", 35, 60);
  plan.windows[0].protect_percent = 90;
  vi.mocked(usage.useUsageWindows).mockReturnValue([plan]);
  show("codex");
  act(() => button().click());

  for (const level of [25, 26, 65]) {
    act(() => {
      localStorage.setItem(SIDEBAR_USAGE_ALERT_KEY, String(level));
      window.dispatchEvent(new StorageEvent("storage", { key: SIDEBAR_USAGE_ALERT_KEY }));
    });
    const expected = usage.remainingTone(35, 10, usageAlertAt());
    expect(button().classList.contains("text-" + expected)).toBe(true);
    expect(button().querySelector("span")?.classList.contains("text-ink-2")).toBe(expected === "green");
    const bars = dialog()!.querySelectorAll(".bg-current");
    expect(bars[0].classList.contains("text-" + expected)).toBe(true);
    expect(bars[1].classList.contains("text-" + usage.remainingTone(60))).toBe(true);
  }

  for (const left of [usage.REMAINING_WARN_HEADROOM, usage.REMAINING_WARN_HEADROOM - 1, 0]) {
    vi.mocked(usage.useUsageWindows).mockReturnValue([account("codex", "Plus", left, 100)]);
    show("codex");
    expect(button().classList.contains("text-" + usage.remainingTone(left))).toBe(true);
  }
});

it("opens all accounts on hover and click with resets and current account highlighted", () => {
  vi.useFakeTimers();
  const claude = account("claude", "Claude Pro", 58, 90);
  vi.mocked(usage.useUsageWindows).mockReturnValue([claude, account("codex", "Codex Plus", 83, 8)]);
  show("claude");
  act(() => {
    button().dispatchEvent(new PointerEvent("pointerover", { bubbles: true, pointerType: "mouse" }));
    vi.advanceTimersByTime(HOVER_OPEN_MS);
  });
  const panel = dialog();
  expect(panel).not.toBeNull();
  expect(panel!.querySelector('[aria-current="true"]')?.textContent).toContain("Claude Pro");
  expect(panel!.textContent).toContain("Codex Plus");
  const labels = Array.from(panel!.querySelectorAll("span"), (node) => node.textContent);
  expect(labels.filter((text) => text === "7d")).toHaveLength(2);
  expect(labels.filter((text) => text === "5h")).toHaveLength(2);
  expect(labels).toContain("8%");
  expect(labels.filter((text) => text === usage.resetLabel(claude.windows[0].resets_at))).toHaveLength(4);
  act(() => button().click());
  act(() => { window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" })); });
  expect(dialog()).toBeNull();
  act(() => button().click());
  expect(dialog()?.textContent).toContain("Codex Plus");
});

it("hides for unmatched, ambiguous, empty and stale data", () => {
  show("unknown");
  expect(host.querySelector("button")).toBeNull();
  const plan = account("codex", "Plus", 15, 30);
  for (const accounts of [[], [plan, { ...plan, id: "other" }], [{ ...plan, stale: true }], [{ ...plan, windows: [] }]]) {
    vi.mocked(usage.useUsageWindows).mockReturnValue(accounts);
    show("codex");
    expect(host.querySelector("button")).toBeNull();
  }
});

it("tracks rapid model switches within a shared Google subscription synchronously", () => {
  const google = account("antigravity", "Google AI Pro", 97, 0);
  google.windows[0].model = "Claude";
  google.windows[1].model = "Gemini";
  vi.mocked(usage.useUsageWindows).mockReturnValue([google]);
  show("agy", "agy", "Gemini");
  for (const model of ["Claude", "Gemini", "Claude", "Gemini", "Claude"]) {
    show("agy", "agy", model);
    expect(button().textContent).toBe(model === "Claude" ? "97%" : "0%");
  }
});
