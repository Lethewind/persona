// @vitest-environment jsdom
import { expect, it, vi } from "vitest";
import fixture from "../../../spec/fixtures/navigation/sidebar-page-aliases.json";
import { adoptSidebarPrefs, arrangePages, getSidebarPrefs, onSidebarPrefsSaved, readPrefs } from "./sidebar-pages";
import { setPageOrder } from "./sidebar-page-more";

it("projects Harmony's saved sidebar aliases and saves an edit using shared page IDs", () => {
  const web = readPrefs(fixture.web);
  const saved = vi.fn();
  onSidebarPrefsSaved(saved);
  adoptSidebarPrefs({ ...fixture.web, ...fixture.harmonyAliases });
  const harmony = getSidebarPrefs();
  const pages = ["home", "kb", "routines"].map((k) => ({ k }));

  expect(harmony).toEqual(web);
  expect(arrangePages(pages, harmony)).toEqual({
    shown: [{ k: "routines" }, { k: "home" }],
    more: [{ k: "kb" }],
    keys: ["routines", "kb", "home"],
  });
  setPageOrder(["kb", "home", "routines"]);
  expect(saved).toHaveBeenCalledExactlyOnceWith({
    ...fixture.web, order: ["kb", "p:notes/index", "home", "routines"],
  }, expect.any(Function));
});

it("deduplicates mixed spellings and keeps the assignment under the shared page ID", () => {
  const web = fixture.web;
  expect(readPrefs({
    ...web, order: [...web.order, "schedules", "knowledge"], assign: { ...web.assign, knowledge: "" },
  })).toEqual(web);
});
