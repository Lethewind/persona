// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { COMPOSITION_TAIL_MS } from "../../lib/ime";
import { loadPages } from "../../lib/lazy-page";
import { apiOp } from "../../lib/ops";
import { getState, reset } from "../../lib/store";
import type { Interaction, Session } from "../../lib/types";
import { resetChatTapGuardForTest } from "./card-tap-guard";
import { InteractionCard } from "./Interactions";
import { focusOpenedPermission } from "./permission-action-keys";

vi.hoisted(() => {
  window.matchMedia ??= ((media: string) => ({ media, matches: false, addEventListener() {}, removeEventListener() {} })) as unknown as typeof window.matchMedia;
});
const calls = vi.hoisted(() => [] as unknown[]);
vi.mock("../../lib/ops", async (original) => ({
  ...await original<typeof import("../../lib/ops")>(),
  apiOp: vi.fn(async (_: string, init: { json: unknown }) => { calls.push(init.json); return {}; }),
}));
await loadPages();
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
beforeEach(() => {
  calls.length = 0;
  resetChatTapGuardForTest();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => { act(() => root.unmount()); host.remove(); reset(); });

type PanelMount = "panel" | "earlier" | "later" | "menu-inside";

function show(overrides: Partial<Interaction> = {}, panel?: PanelMount) {
  const ix: Interaction = { id: "p_keys", machine_id: "m", session_id: "s", kind: "permission", no_hand_back: true,
    tool_name: "Read", tool_input: { file_path: "/project/notes.txt" }, always_honored: true, ...overrides };
  Object.assign(getState(), { interactions: [ix], answered: {}, sessions: { m: [{ machine_id: "m", session_id: "s" } as Session] } });
  act(() => root.render(panel ? (
    <>
      {panel === "earlier" && <div role="dialog" aria-modal="true" aria-label="Sidebar" />}
      <aside data-side-panel role="dialog" aria-modal="true" aria-label="Agent">
        <InteractionCard ix={ix} />
        {panel === "menu-inside" && <div role="menu" />}
      </aside>
      {panel === "later" && <div role="dialog" aria-modal="true" aria-label="Confirm" />}
    </>
  ) : <InteractionCard ix={ix} />));
  const card = host.querySelector<HTMLElement>("[data-card-keys]")!;
  act(() => card.focus());
  return card;
}
async function press(key: string, repeat = false) {
  const event = new KeyboardEvent("keydown", { key, repeat, bubbles: true, cancelable: true });
  await act(async () => { document.activeElement!.dispatchEvent(event); });
  return event.defaultPrevented;
}

it.each(["ready", "left", "changed", "blocked"])("waits only for the explicitly opened permission (%s)", async (state) => {
  const pane = document.createElement("section");
  host.append(pane);
  const stop = focusOpenedPermission(pane, document.body, card => card.dataset.card === "opened");
  if (state === "left") {
    const outside = document.createElement("button");
    host.append(outside);
    outside.focus();
    outside.blur();
  }
  const card = document.createElement("div");
  card.tabIndex = -1;
  card.dataset.cardKeys = "";
  card.dataset.card = state === "changed" ? "replacement" : "opened";
  const allow = document.createElement("button");
  allow.dataset.permissionAction = "allow";
  allow.disabled = state === "blocked";
  card.append(allow);
  pane.append(card);
  await Promise.resolve();
  stop?.();
  expect(document.activeElement).toBe(state === "ready" ? card : document.body);
  expect(calls).toEqual([]);
});

it("keeps a single Enter on the card as Allow once and ignores a held Enter", async () => {
  show();
  await press("Enter", true);
  expect(calls).toEqual([]);
  await press("Enter");
  expect(calls).toEqual([{ allow: true }]);
});

it("hides the card's Enter hint while its approval is pending", async () => {
  const card = show();
  const allow = card.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
  expect(allow.querySelector("kbd")?.textContent).toBe("Enter");
  let finish!: () => void;
  const pending = new Promise<object>((resolve) => { finish = () => resolve({}); });
  vi.mocked(apiOp).mockClear().mockReturnValueOnce(pending);
  try {
    await press("Enter");
    expect(allow.matches(":disabled")).toBe(true);
    expect(allow.querySelector("kbd")).toBeNull();
    await press("Enter");
    expect(apiOp).toHaveBeenCalledTimes(1);
  } finally {
    await act(async () => { finish(); await pending; });
  }
});

it("cycles focus from Allow in both directions and leaves activation to the focused button", async () => {
  show();
  for (const [key, choice] of [["ArrowLeft", "always_allow"], ["ArrowUp", "deny"], ["ArrowLeft", "allow"], ["ArrowRight", "deny"], ["ArrowDown", "always_allow"]]) {
    await press(key);
    expect(document.activeElement).toBeInstanceOf(HTMLButtonElement);
    expect(document.activeElement?.textContent).toBe(t(`chat-interactions.${choice}`));
    expect(calls).toEqual([]);
  }
  expect(await press("Enter", true)).toBe(true);
  expect(await press("Enter")).toBe(false);
  expect(calls).toEqual([]);
  // jsdom omits the native click after an unhandled Enter.
  await act(async () => { (document.activeElement as HTMLButtonElement).click(); });
  expect(calls).toEqual([{ allow: true, always: true }]);
});

it("leaves text editing alone and cannot approve a missing required field", async () => {
  const card = show({ fields: [{ key: "note", label: "Note" }] });
  expect(card.querySelector('[data-permission-action="allow"] kbd')).toBeNull();
  await press("Enter");
  const input = card.querySelector("input")!;
  act(() => input.focus());
  expect(await press("ArrowRight")).toBe(false);
  expect(document.activeElement).toBe(input);
  expect(calls).toEqual([]);
});

it("keeps field focus through IME confirmation and blurs only on a later Enter", async () => {
  const card = show({ fields: [{ key: "note", label: "Note", optional: true }] });
  const input = card.querySelector("input")!;
  act(() => input.focus());
  const clock = vi.spyOn(performance, "now").mockReturnValue(1000);
  try {
    act(() => { input.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true })); });
    expect(await press("Enter")).toBe(false);
    expect(document.activeElement).toBe(input);
    act(() => { input.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true })); });
    clock.mockReturnValue(1000 + COMPOSITION_TAIL_MS - 1);
    expect(await press("Enter")).toBe(false);
    expect(document.activeElement).toBe(input);
    clock.mockReturnValue(1000 + COMPOSITION_TAIL_MS + 1);
    expect(await press("Enter")).toBe(true);
    expect(document.activeElement).not.toBe(input);
    expect(calls).toEqual([]);
  } finally {
    clock.mockRestore();
  }
});

it("keeps the menu trigger's own keys and the outward confirmation step", async () => {
  const card = show({ tool_name: "ext_update", decision_class: "outward", outward_write: true, message_preview: { body: "Update extension" }, always_honored: false,
    auto_allow_options: [{ scope: "conversation", duration: "conversation" }] });
  const menu = card.querySelector<HTMLButtonElement>("button[aria-haspopup=menu]")!;
  act(() => menu.focus());
  expect(await press("Enter")).toBe(false);
  expect(calls).toEqual([]);
  act(() => card.focus());
  await press("Enter");
  expect(card.textContent).toContain(t("approval-impact.confirm"));
  await press("Enter");
  expect(calls).toEqual([]);
});

it.each([
  ["allow", "Enter"],
  ["allow", " "],
  ["deny", "Enter"],
  ["deny", " "],
] as const)("activates a focused %s button with %s inside the narrow side panel dialog", async (action, key) => {
  const card = show({}, "panel");
  const button = card.querySelector<HTMLButtonElement>(`[data-permission-action="${action}"]`)!;
  act(() => button.focus());
  expect(await press(key)).toBe(false);
  await act(async () => { button.click(); });
  expect(calls).toHaveLength(1);
  expect(calls[0]).toMatchObject({ allow: action === "allow" });
});

it("activates Allow on Enter on the card root inside the narrow side panel dialog", async () => {
  show({}, "panel");
  await press("Enter");
  expect(calls).toEqual([{ allow: true }]);
});

it.each(["later", "menu-inside"] as const)("blocks card activation while an overlay above the panel is open (%s)", async (mount) => {
  const card = show({}, mount);
  const allow = card.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
  act(() => allow.focus());
  expect(await press("Enter")).toBe(true);
  expect(await press(" ")).toBe(true);
  act(() => card.focus());
  expect(await press("Enter")).toBe(true);
  expect(calls).toEqual([]);
});

it("ignores an earlier dialog behind the narrow side panel dialog", async () => {
  const card = show({}, "earlier");
  const allow = card.querySelector<HTMLButtonElement>('[data-permission-action="allow"]')!;
  act(() => allow.focus());
  expect(await press("Enter")).toBe(false);
  await act(async () => { allow.click(); });
  expect(calls).toEqual([{ allow: true }]);
});

it("focuses an opened permission inside the narrow panel dialog but waits while a dialog is above it", async () => {
  const panel = document.createElement("aside");
  panel.setAttribute("data-side-panel", "");
  panel.setAttribute("role", "dialog");
  panel.setAttribute("aria-modal", "true");
  panel.setAttribute("aria-label", "Agent");
  host.append(panel);
  const opener = document.createElement("button");
  opener.textContent = "Open";
  panel.append(opener);
  const makeCard = () => {
    const card = document.createElement("div");
    card.tabIndex = -1;
    card.dataset.cardKeys = "";
    const allow = document.createElement("button");
    allow.dataset.permissionAction = "allow";
    card.append(allow);
    return card;
  };
  act(() => opener.focus());
  const stop = focusOpenedPermission(panel, opener, () => true);
  const card = makeCard();
  panel.append(card);
  await Promise.resolve();
  stop?.();
  expect(document.activeElement).toBe(card);

  card.remove();
  const later = document.createElement("div");
  later.setAttribute("role", "dialog");
  later.setAttribute("aria-modal", "true");
  host.append(later);
  act(() => opener.focus());
  const stopBlocked = focusOpenedPermission(panel, opener, () => true);
  const card2 = makeCard();
  panel.append(card2);
  await Promise.resolve();
  stopBlocked?.();
  expect(document.activeElement).toBe(opener);
});
