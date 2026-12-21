import { describe, expect, it } from "vitest";
import { ASSISTANT_LABS, COLLABORATION_WORKSPACE_LABS_ID, LABS_CATALOG, TERMINAL_LOCAL_OUTPUT_LABS_ID, UI_LABS, unseenLabs, visibleLabs } from "./labs-catalog";

const defaults = { webgl: true, localOutput: false };

describe("the Labs catalog", () => {
  it("retires hide_leader_view_bar and the leader-timeline lab without surfacing them (#35466)", () => {
    // The permanent top bar and its Labs switches graduated into the default fold model.
    expect(UI_LABS).not.toContain("hide_leader_view_bar");
    expect(LABS_CATALOG).not.toContain("hide_leader_view_bar");
    expect(LABS_CATALOG).not.toContain("leader_timeline");
    expect(ASSISTANT_LABS).not.toContain("leader_timeline");
    // A stored profile from an older build carrying the retired keys still decodes, and the unknown choices change
    // nothing: the visible list is identical to the same profile without the retired keys and contains no dead id.
    const live = { focused_directions: null, verify_drawer: true, timeline_highlights: false } as const;
    const withLegacy = { ...live, hide_leader_view_bar: true, leader_timeline: true };
    expect(visibleLabs(withLegacy)).toEqual(visibleLabs(live));
    expect(visibleLabs(withLegacy)).not.toContain("hide_leader_view_bar");
    expect(visibleLabs(withLegacy)).not.toContain("leader_timeline");
  });

  it("offers supported experiments and ignores retired flags even when false", () => {
    expect(visibleLabs({})).toEqual(["terminal", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    const profile = { focused_directions: null, task_detail_tabs: null, rpg_role_icons: null, main_context_menu: null, hide_leader_view_bar: null, todos_v2: false, tasks_kernel: false, integrations_v2: false, timeline_highlights: false, collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false, agents_highlights: false, settings_v2: false,
      todo_detail_layout: null, verify_drawer: true, review_report: false, sidebar_keep_place: null, code_projects: false, sidebar_derived_click_popover: null };
    expect(visibleLabs(profile)).toEqual(LABS_CATALOG);
    expect(visibleLabs(profile)).not.toContain("collaboration_roles");
    expect(visibleLabs(profile)).toContain(COLLABORATION_WORKSPACE_LABS_ID);
    expect(visibleLabs(profile)).not.toContain("todos_v2");
    expect(visibleLabs(profile)).not.toContain("tasks_kernel");
    expect(visibleLabs(profile)).not.toContain("integrations_v2");
    expect(visibleLabs(profile)).not.toContain("settings_v2");
    expect(unseenLabs(profile, { ...defaults, webgl: false }, [])).toEqual(LABS_CATALOG.filter((id) => id !== "verify_drawer"));
    const retiredOnly = { todos_v2: false, tasks_kernel: false, settings_v2: false, timeline_highlights: true };
    expect(unseenLabs(retiredOnly, defaults, [TERMINAL_LOCAL_OUTPUT_LABS_ID])).toEqual([]);
  });

  it("offers the combined card when any of its three switches is known", () => {
    for (const settings of [
      { collaboration_roles: false },
      { workspace_checkpoint_rewind: false },
      { worktree_build_cache: false },
    ]) {
      expect(visibleLabs(settings)).toContain(COLLABORATION_WORKSPACE_LABS_ID);
    }
    expect(visibleLabs({ collaboration_roles: undefined, workspace_checkpoint_rewind: undefined }))
      .not.toContain(COLLABORATION_WORKSPACE_LABS_ID);
  });

  it("counts the combined card once, and stops marking it new when any switch is on", () => {
    const allOff = { collaboration_roles: false, workspace_checkpoint_rewind: false, worktree_build_cache: false };
    expect(unseenLabs(allOff, defaults, []).filter((id) => id === COLLABORATION_WORKSPACE_LABS_ID)).toHaveLength(1);
    for (const on of [
      { collaboration_roles: true },
      { workspace_checkpoint_rewind: true },
      { worktree_build_cache: true },
    ]) {
      expect(unseenLabs({ ...allOff, ...on }, defaults, [])).not.toContain(COLLABORATION_WORKSPACE_LABS_ID);
    }
    expect(unseenLabs(allOff, defaults, [COLLABORATION_WORKSPACE_LABS_ID])).not.toContain(COLLABORATION_WORKSPACE_LABS_ID);
  });

  it("excludes enabled, seen and pending experiments", () => {
    const settings = { focused_directions: true, task_detail_tabs: true, timeline_highlights: false, agents_highlights: true };
    expect(unseenLabs(settings, defaults, ["todos_v2", "tasks_kernel", "retired_trial"])).toEqual(["timeline_highlights", TERMINAL_LOCAL_OUTPUT_LABS_ID]);
    expect(unseenLabs(settings, { webgl: false, localOutput: true }, ["terminal"], ["todos_v2", "tasks_kernel", "integrations_v2", "timeline_highlights"])).toEqual([]);
  });
});
