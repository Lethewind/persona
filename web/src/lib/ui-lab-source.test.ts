// @vitest-environment jsdom
import { afterEach, expect, it, vi } from "vitest";
import { codeProjectsLabsSource } from "./labs-code-projects";
import { reviewReportLabsSource } from "./labs-review-report";
import { sidebarKeepPlaceLabsSource } from "./labs-sidebar-keep-place";
import { verifyDrawerLabsSource } from "./labs-verify-drawer";
import { uiLabStorageKey } from "./labs-catalog";
import { api } from "./api";
import { parseDocument } from "./configuration/contract";
import { MANAGER_HEADER } from "./manager-choice";
import { uiLabSource } from "./ui-lab-source";

vi.mock("./api", async (original) => ({ ...await original<typeof import("./api")>(), api: vi.fn() }));
afterEach(() => {
  vi.resetAllMocks();
  localStorage.clear();
});

const manager = "example";
const labs = [
  ...(["focused_directions", "task_detail_tabs", "rpg_role_icons"] as const).map((id) => [id, id, () => uiLabSource(manager, id)] as const),
  ["verify_drawer", "enabled", verifyDrawerLabsSource],
  ["review_report", "review_report", reviewReportLabsSource],
  ["sidebar_keep_place", "keep_place", sidebarKeepPlaceLabsSource],
  ["code_projects", "enabled", codeProjectsLabsSource],
] as const;


it.each(labs)("saves an unset %s and honors explicit opt-out", async (id, field, sourceFor) => {
  const source = sourceFor(manager);
  const request = vi.mocked(api);
  request.mockResolvedValueOnce({ manager, [id]: null });
  const doc = parseDocument(await source.read()).doc;
  expect(doc.values[field]).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: true });
  const saved = parseDocument(await source.update({ ...doc, changes: { [field]: true } })).doc;
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    headers: { [MANAGER_HEADER]: manager }, json: { [id]: true, expected_ui_labs: { [id]: null } },
  }));
  expect(saved.values[field]).toBe(true);
  expect(localStorage.length).toBe(0);
  localStorage.setItem(uiLabStorageKey(id), "1");
  request.mockResolvedValueOnce({ manager, [id]: false });
  expect(parseDocument(await source.update({ ...saved, reset: [field] })).doc.values[field]).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { [id]: false, expected_ui_labs: { [id]: true } },
  }));
});

it.each(labs)("keeps %s local on older managers and refuses a stale fallback after upgrade", async (id, field, sourceFor) => {
  const source = sourceFor(manager);
  const request = vi.mocked(api).mockResolvedValue({ manager });
  const doc = parseDocument(await source.read()).doc;
  await source.update({ ...doc, changes: { [field]: true } });
  const saved = parseDocument(await source.read()).doc;
  expect(saved.values[field]).toBe(true);
  expect(localStorage.getItem(uiLabStorageKey(id))).toBe("1");
  expect(request.mock.calls.some(([, init]) => init?.method === "PUT")).toBe(false);
  request.mockResolvedValueOnce({ manager, [id]: null });
  await expect(source.update({ ...saved, reset: [field] })).rejects.toMatchObject({ code: "configuration_conflict" });
});

it.each(labs)("preserves a local opt-in for %s only until the hub saves a choice", async (id, field, sourceFor) => {
  const source = sourceFor(manager);
  localStorage.setItem(uiLabStorageKey(id), "1");
  const request = vi.mocked(api).mockResolvedValueOnce({ manager, [id]: null });
  const doc = parseDocument(await source.read()).doc;
  expect(doc.values[field]).toBe(true);
  request.mockResolvedValueOnce({ manager, [id]: false });
  const saved = parseDocument(await source.update({ ...doc, changes: { [field]: false } })).doc;
  expect(saved.values[field]).toBe(false);
  expect(request).toHaveBeenLastCalledWith("/assistant", expect.objectContaining({
    json: { [id]: false, expected_ui_labs: { [id]: null } },
  }));
  expect(localStorage.getItem(uiLabStorageKey(id))).toBe("1");
});
