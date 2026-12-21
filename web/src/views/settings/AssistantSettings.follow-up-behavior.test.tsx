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
// AutomationPage reads UI placements at module scope; this follow-up setting test
// does not exercise the hidden task-outcomes row, so present the unloaded snapshot.
vi.mock("../../lib/ui-placements-client", () => ({
  usePublicUIPlacements: () => undefined,
}));
vi.mock("../assistant/Persona", () => ({ usePersona: () => ({ name: "Persona" }), PersonaAvatar: () => null }));
vi.mock("./Skills", () => ({ SkillsGroup: () => null }));
vi.mock("../../ui/atoms", async (original) => ({ ...await original<typeof import("../../ui/atoms")>(), toast: vi.fn() }));
import { initI18n, t } from "../../i18n";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { getState, reset } from "../../lib/store";
import { toast } from "../../ui/atoms";
import { AutomationPage } from "../settings-v2/AutomationPage";
import { AssistantSettings } from "./AssistantSettings";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let root: Root;
let host: HTMLDivElement;
let stored: Record<string, boolean | undefined>;
let writes: { manager: string; body: Record<string, unknown> }[];
let answer: ((manager: string, body: Record<string, unknown>) => Response | Promise<Response>) | undefined;
const json = (value: unknown, status = 200) => new Response(JSON.stringify(value), { status });
const flush = async () => { for (let i = 0; i < 8; i++) await act(async () => { await Promise.resolve(); }); };
const selector = () => host.querySelector<HTMLSelectElement>(`select[aria-label="${t("settings-assistantsettings.follow_up_behavior")}"]`);
const state = (manager: string) => ({ manager, machine_id: "hub", conversations: [], notes: "", ...(stored[manager] === undefined ? {} : { interject_background: stored[manager] }) });

async function choose(value: "queue" | "immediate") {
  await act(async () => {
    const node = selector()!;
    node.value = value;
    node.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await flush();
}

beforeEach(async () => {
  await initI18n("en");
  history.replaceState(null, "", "/settings?tab=persona");
  resetManagerChoice();
  setRosterDefault("assistant");
  vi.mocked(toast).mockClear();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  stored = { assistant: false, work: true };
  writes = [];
  answer = undefined;
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const path = String(input).split("?")[0];
    const manager = new Headers(init?.headers).get("X-Persona-Manager") ?? "assistant";
    if (path.endsWith("/assistant")) {
      if (init?.method === "PUT") {
        const body = JSON.parse(String(init.body));
        writes.push({ manager, body });
        if (answer) return answer(manager, body);
        if (typeof body.interject_background !== "boolean") return json({ error: "interject_background must be boolean" }, 400);
        stored[manager] = body.interject_background;
      }
      return json(state(manager));
    }
    if (path.endsWith("/tasks")) return json({ tasks: [] });
    if (path.endsWith("/memory")) return json({ files: [] });
    throw new Error(`Unexpected path: ${path}`);
  }));
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  reset();
  vi.unstubAllGlobals();
  resetManagerChoice();
});

async function render(v2 = false) {
  await act(async () => root.render(v2 ? <AutomationPage onTriageModel={() => {}} /> : <AssistantSettings />));
  await flush();
}

it.each([false, true])("shows Queue by default and refreshes the global assistant after either save (Settings v2: %s)", async (v2) => {
  await render(v2);
  const node = selector()!;
  expect(node).not.toBeNull();
  expect(node.value).toBe("queue");
  expect(node.className).toContain("pointer-coarse:min-h-11");
  expect(node.classList.contains("text-meta")).toBe(true);
  expect([...node.options].map((o) => [o.value, o.textContent])).toEqual([
    ["queue", t("settings-assistantsettings.follow_up_behavior_queue")],
    ["immediate", t("settings-assistantsettings.follow_up_behavior_immediate")],
  ]);
  expect(host.textContent).toContain(t("settings-assistantsettings.follow_up_behavior_footer"));

  await choose("immediate");
  expect(writes).toEqual([{ manager: "assistant", body: { interject_background: true } }]);
  expect(selector()!.value).toBe("immediate");
  expect(getState().assistant).toMatchObject({ manager: "assistant", interject_background: true });

  await choose("queue");
  expect(writes).toEqual([
    { manager: "assistant", body: { interject_background: true } },
    { manager: "assistant", body: { interject_background: false } },
  ]);
  expect(selector()!.value).toBe("queue");
  expect(getState().assistant).toMatchObject({ manager: "assistant", interject_background: false });
  expect(toast).not.toHaveBeenCalled();

  await act(async () => chooseManager("work"));
  await flush();
  expect(selector()!.value).toBe("immediate");
});

it("rolls back and notifies on HTTP refusal, unconfirmed value, or mismatched manager", async () => {
  answer = () => json({ error: "Denied" }, 403);
  await render();
  await choose("immediate");
  expect(toast).toHaveBeenCalledWith(expect.stringContaining("Denied"), "error");
  expect(selector()!.value).toBe("queue");

  vi.mocked(toast).mockClear();
  answer = (manager) => json({ manager, interject_background: false });
  await choose("immediate");
  expect(toast).toHaveBeenCalledWith(
    t("settings-assistantsettings.save_failed", { error: t("settings-assistantsettings.follow_up_behavior_unconfirmed") }),
    "error",
  );
  expect(selector()!.value).toBe("queue");

  vi.mocked(toast).mockClear();
  answer = () => json({ manager: "other", interject_background: true });
  await choose("immediate");
  expect(toast).toHaveBeenCalledWith(
    t("settings-assistantsettings.save_failed", { error: t("settings-assistantsettings.follow_up_behavior_unconfirmed") }),
    "error",
  );
  expect(selector()!.value).toBe("queue");
});

it("hides the row when talking to an older hub that omits interject_background", async () => {
  stored = { assistant: undefined, work: undefined };
  await render();
  expect(selector()).toBeNull();
});

it.each([
  ["en", "Assistant", "Agents"],
  ["zh-Hans", "助手", "Agent"],
  ["ja", "アシスタント", "エージェント"],
] as const)("explains unified Assistant and Agents follow-up behavior in %s across legacy and v2 settings", async (lang, assistantWord, agentWord) => {
  await initI18n(lang);
  for (const v2 of [false, true]) {
    await render(v2);
    const footer = t("settings-assistantsettings.follow_up_behavior_footer");
    expect(footer).toContain(assistantWord);
    expect(footer).toContain(agentWord);
    expect(host.textContent).toContain(footer);
  }
});
