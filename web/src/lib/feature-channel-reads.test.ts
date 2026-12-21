// @vitest-environment jsdom
// The Labs choices the manager stores follow its feature channel only where nobody chose (#35374,
// docs/architecture/feature-channels.md). On Stable every lab still in testing is off by the channel, so each read
// gives exactly what it gave before channels: the saved choice, else this browser's own, else off.
import { afterEach, describe, expect, it, vi } from "vitest";
import { api } from "./api";
import { parseDocument } from "./configuration/contract";
import { uiLabStorageKey } from "./labs-catalog";
import { mainContextMenuLabsSource } from "./labs-main-context-menu";
import { verifyDrawerLabsSource } from "./labs-verify-drawer";
import { getState, reset as resetStore } from "./store";
import type { FeatureDecision } from "./types";
import { uiLabPreference } from "./ui-lab-preferences";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
afterEach(() => {
  vi.resetAllMocks();
  resetStore();
  localStorage.clear();
});

const manager = "example";
const decision = (id: string, effective: boolean): FeatureDecision[] =>
  [{ id, stage: "beta", effective, source: "channel", cost: "none" }];
const SAVED = [undefined, null, true, false] as const;
const LOCAL = [null, true, false] as const;
const cases = SAVED.flatMap((saved) => LOCAL.map((local) => [saved, local] as const));
const setLocal = (id: Parameters<typeof uiLabStorageKey>[0], local: boolean | null) => {
  if (local !== null) localStorage.setItem(uiLabStorageKey(id), local ? "1" : "0");
};

describe("on Stable, a stored lab reads as it did before channels", () => {
  it.each(cases)("verify_drawer saved %s, this browser %s", (saved, local) => {
    setLocal("verify_drawer", local);
    const before = saved ?? local ?? false;
    for (const features of [undefined, decision("verify_drawer", false)]) {
      Object.assign(getState(), { assistant: { manager: undefined, machine_id: "m", conversations: [], verify_drawer: saved, ...(features && { features }) } });
      expect(uiLabPreference("verify_drawer").read()).toBe(before);
    }
  });

  it.each(cases)("the verify drawer's Labs form, saved %s, this browser %s", async (saved, local) => {
    setLocal("verify_drawer", local);
    for (const features of [undefined, decision("verify_drawer", false)]) {
      vi.mocked(api).mockResolvedValueOnce({ manager, verify_drawer: saved, ...(features && { features }) });
      const doc = parseDocument(await verifyDrawerLabsSource(manager).read()).doc;
      expect(doc.values.enabled).toBe(saved ?? local ?? false);
      expect(doc.revision).toBe(saved !== undefined ? `hub:${saved}` : String(saved ?? local ?? false));
    }
  });

  it.each([undefined, null, true, false] as const)("the context menu, saved %s", async (saved) => {
    for (const features of [undefined, decision("main_context_menu", false)]) {
      vi.mocked(api).mockResolvedValueOnce({ manager, main_context_menu: saved, ...(features && { features }) });
      const doc = parseDocument(await mainContextMenuLabsSource(manager).read()).doc;
      expect(doc.values.main_context_menu).toBe(saved === true);
      expect(doc.revision).toBe(String(saved));
    }
  });
});

describe("a channel that turns a lab on", () => {
  it.each(cases)("verify_drawer saved %s, this browser %s: a choice still wins", (saved, local) => {
    setLocal("verify_drawer", local);
    Object.assign(getState(), { assistant: { manager: undefined, machine_id: "m", conversations: [], verify_drawer: saved, features: decision("verify_drawer", true) } });
    expect(uiLabPreference("verify_drawer").read()).toBe(saved ?? local ?? true);
  });

  it("shows the form on, and a write compares against the stored choice alone", async () => {
    const request = vi.mocked(api);
    request.mockResolvedValueOnce({ manager, verify_drawer: null, features: decision("verify_drawer", true) });
    const source = verifyDrawerLabsSource(manager);
    const doc = parseDocument(await source.read()).doc;
    expect(doc.values.enabled).toBe(true);
    expect(doc.revision).toBe("hub:null+channel");
    request.mockResolvedValueOnce({ manager, verify_drawer: false, features: [{ ...decision("verify_drawer", false)[0], source: "override" }] });
    const saved = parseDocument(await source.update({ ...doc, changes: { enabled: false } })).doc;
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      method: "PUT", json: { verify_drawer: false, expected_ui_labs: { verify_drawer: null } },
    }));
    expect(saved.values.enabled).toBe(false);
  });

  it("turns the context menu on and keeps its own Labs write", async () => {
    const request = vi.mocked(api);
    request.mockResolvedValueOnce({ manager, main_context_menu: null, features: decision("main_context_menu", true) });
    const source = mainContextMenuLabsSource(manager);
    const doc = parseDocument(await source.read()).doc;
    expect(doc.values.main_context_menu).toBe(true);
    request.mockResolvedValueOnce({ manager, main_context_menu: false });
    await source.update({ ...doc, changes: { main_context_menu: false } });
    expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
      method: "PUT", json: { main_context_menu: false, expected_ui_labs: { main_context_menu: null } },
    }));
  });
});
