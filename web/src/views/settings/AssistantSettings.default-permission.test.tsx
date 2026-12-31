// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
vi.hoisted(() => { window.matchMedia ??= ((query: string) => ({ matches: false, media: query, onchange: null, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia; });
vi.mock("../../ui/Markdown", () => ({ Markdown: () => null }));
vi.mock("./ModelProfiles", () => ({ ModelProfiles: () => null }));
vi.mock("../../lib/managers", () => ({
  useRoster: () => ({ default: "assistant", managers: [{ id: "assistant", name: "Personal" }, { id: "work", name: "Work" }] }),
  managerOrder: (r: { managers: unknown[] }) => r.managers,
  managerOf: () => null,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../lib/store", () => ({ useStore: () => [], getState: () => ({ assistant: null }), refreshAssistant: vi.fn(), onHubEvent: () => () => {} }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import { resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let modes: Record<string, string>;
let writes: { manager: string; body: Record<string, unknown> }[];
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const select = () => host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-assistantsettings.default_permissions")}"]`)!;
async function choose(value: string) {
  await act(async () => { const node = select(); node.value = value; node.dispatchEvent(new Event("change", { bubbles: true })); });
  await flush();
}
async function confirm() {
  await act(async () => {
    document.querySelector<HTMLButtonElement>('[data-testid="default-permission-confirm-submit"]')!.click();
  });
  await flush();
}

beforeEach(async () => {
  await initI18n("en");
  history.replaceState(null, "", "/settings?tab=assistant");
  resetManagerChoice(); setRosterDefault("assistant");
  modes = { assistant: "default" };
  writes = [];
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    const manager = new Headers(init?.headers).get("X-Persona-Manager")!;
    if (path.endsWith("/assistant")) {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        writes.push({ manager, body });
        if (typeof body.default_permission_mode === "string") modes[manager] = body.default_permission_mode;
      }
      return json({ manager, default_permission_mode: modes[manager], notes: manager });
    }
    if (path.endsWith("/tasks")) return json({ tasks: [] });
    if (path.endsWith("/memory")) return json({ files: [] });
    throw new Error(`Unexpected path: ${path}`);
  }));
});
afterEach(() => { act(() => root.unmount()); host.remove(); document.body.innerHTML = ""; vi.unstubAllGlobals(); resetManagerChoice(); });

async function render() { await act(async () => root.render(<AssistantSettings />)); await flush(); }

it("saves ordinary modes directly without a confirmation dialog", async () => {
  await render();
  await choose("acceptEdits");
  expect(document.querySelector("[data-default-permission-confirm-dialog]")).toBeNull();
  expect(writes).toEqual([{ manager: "assistant", body: { default_permission_mode: "acceptEdits" } }]);
  expect(select().value).toBe("acceptEdits");
});

it("asks for confirmation before a new full-access default and cancels without writing", async () => {
  await render();
  await choose("bypassPermissions");
  expect(document.querySelector("[data-default-permission-confirm-dialog]")).not.toBeNull();
  expect(writes).toEqual([]);
  const cancel = [...document.body.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("common.cancel"))!;
  await act(async () => cancel.click());
  await flush();
  expect(document.querySelector("[data-default-permission-confirm-dialog]")).toBeNull();
  expect(select().value).toBe("default");
  expect(writes).toEqual([]);
});

it("saves full access only after explicit confirmation, with the confirmation flag", async () => {
  await render();
  await choose("bypassPermissions");
  await confirm();
  expect(document.querySelector("[data-default-permission-confirm-dialog]")).toBeNull();
  expect(writes).toEqual([
    { manager: "assistant", body: { default_permission_mode: "bypassPermissions", confirm_autonomous: true } },
  ]);
  expect(select().value).toBe("bypassPermissions");
});
