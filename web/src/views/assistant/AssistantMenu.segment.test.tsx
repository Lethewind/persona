// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { getState, reset } from "../../lib/store";
import type { Session } from "../../lib/types";
import type { MenuItem } from "../../ui/atoms";
import { useAssistantMenu } from "./AssistantChat";

const { api, toast } = vi.hoisted(() => ({ api: vi.fn(), toast: vi.fn() }));
vi.mock("../../lib/api", async (orig) => ({ ...(await orig<typeof import("../../lib/api")>()), api }));
vi.mock("../../ui/atoms", async (orig) => ({ ...(await orig<typeof import("../../ui/atoms")>()), toast }));

const direction = { session_id: "travel", machine_id: "home", assistant: true, status: "idle" } as Session;
let items: MenuItem[];
let segment: ReturnType<typeof useAssistantMenu>["newSegment"];
let root: Root;
function Probe({ session }: { session: Session }) {
  const menu = useAssistantMenu(session);
  items = menu.items;
  segment = menu.newSegment;
  return menu.dialogs;
}
const action = () => segment;
const dialog = () => document.querySelector('[role="dialog"]');
const submit = (mode = "summary") => {
  const label = mode === "summary" ? t("assistant-assistantchat.segment_summary")
    : mode === "none" ? t("assistant-assistantchat.segment_none") : t("personaassistant.retry");
  return Array.from(dialog()!.querySelectorAll("button")).find((button) => button.textContent === label)!;
};
const show = (session = direction) => act(() => root.render(<Probe session={session} />));
async function open() {
  await act(async () => { action()!.open(); await vi.dynamicImportSettled(); });
  await act(async () => { await vi.dynamicImportSettled(); });
}

beforeEach(() => {
  vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  reset();
  Object.assign(getState(), {
    features: ["assistant_compact", "assistant_new_segment", "assistant_segments", "assistant_main_new", "assistant_main_clear"],
    assistant: { main: "main", machine_id: "home", leaders: ["travel"], background_supervisor: "background" },
  });
  api.mockReset().mockImplementation(async (path: string) =>
    path.includes("/segments?") ? { enabled: true, epoch: 4 } : { phase: "active" });
  toast.mockClear();
  root = createRoot(document.createElement("div"));
  show();
});
afterEach(() => {
  act(() => root.unmount());
  reset();
  vi.unstubAllGlobals();
});

it("offers rotation for directions and side chats without changing main or old hub actions", () => {
  expect(action()?.disabled).toBe(false);
  show({ ...direction, session_id: "side" });
  expect(action()?.disabled).toBe(false);
  show({ ...direction, session_id: "main" });
  expect(action()).toBeUndefined();
  expect(items.map((i) => i.key)).toEqual(expect.arrayContaining(["clear", "newmain", "compact"]));
  for (const patch of [{ assistant: false }, { session_id: "background" }, { archived: true }]) {
    show({ ...direction, ...patch });
    expect(action()).toBeUndefined();
  }
  getState().features = ["assistant_compact", "assistant_segments"];
  show();
  expect(action()).toBeUndefined();
});

it("disables rotation during a turn or compaction", () => {
  show({ ...direction, status: "working" });
  expect(action()?.disabled).toBe(true);
  show({ ...direction, compaction: { state: "running", started_at: "2026-11-01T00:00:00Z" } });
  expect(action()?.disabled).toBe(true);
  expect(api).not.toHaveBeenCalled();
});

it.each(["reference", "summary", "none"])("confirms %s for the current epoch and waits for activation", async (mode) => {
  if (mode !== "summary") api.mockResolvedValueOnce({ enabled: true, epoch: 4, reference_carry: true });
  await open();
  expect(submit().disabled).toBe(false);
  expect(api).toHaveBeenCalledTimes(1);
  const button = submit(mode === "reference" ? "summary" : mode);
  await act(async () => { button.click(); button.click(); });
  const body = api.mock.calls[1][1].json;
  expect(body).toEqual({ machine_id: "home", expected_epoch: 4, operation_id: expect.any(String), carry: mode });
  expect(api.mock.calls.map(([path]) => path)).toEqual([
    "/assistant/conversations/travel/segments?machine_id=home",
    "/assistant/conversations/travel/new-segment",
    `/assistant/conversations/travel/switch/${body.operation_id}?machine_id=home`,
  ]);
  expect(toast).toHaveBeenCalledWith(t("assistant-assistantchat.segment_done"), "ok");
  expect(dialog()).toBeNull();
});

it("pins the same choice, operation and epoch for retry after an uncertain POST", async () => {
  await open();
  api.mockRejectedValueOnce(new Error("Lost response"));
  await act(async () => submit().click());
  expect(dialog()?.textContent).toContain("Lost response");
  expect(submit("none").disabled).toBe(true);
  await act(async () => submit("retry").click());
  expect(api.mock.calls[2][1].json).toEqual(api.mock.calls[1][1].json);
});

it("closes across A to B to A and ignores a late completion from the first opening", async () => {
  await open();
  let finish!: () => void;
  api.mockImplementationOnce(() => new Promise<void>((resolve) => { finish = resolve; }));
  act(() => submit("none").click());
  show({ ...direction, session_id: "other" });
  show();
  expect(dialog()).toBeNull();
  await open();
  await act(async () => finish());
  expect(submit().disabled).toBe(false);
  expect(submit("none").disabled).toBe(false);
  expect(toast).not.toHaveBeenCalled();
  expect(api).toHaveBeenCalledTimes(3);
});

it.each([{ enabled: false, epoch: 3 }, { enabled: true, epoch: 0 }, { enabled: true, epoch: 3, switch: { phase: "preparing" } }])(
  "refuses an unavailable or stale preflight without posting", async (state) => {
    api.mockResolvedValueOnce(state);
    await open();
    expect(submit().disabled).toBe(true);
    expect(dialog()?.querySelector('[role="alert"]')).not.toBeNull();
    expect(api).toHaveBeenCalledTimes(1);
  },
);
