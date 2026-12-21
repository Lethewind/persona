// @vitest-environment jsdom
// Slice 1B (#35437): verifies Manager shared display_placement & settings_target projection across
// Labs, settled Appearance/Agents advanced settings, 3-state preservation, Modified-only filter,
// Settings search deduplication, and What's New unified destination resolution.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = (() => ({
    matches: false,
    media: "",
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import { t } from "../../i18n";
import { MANAGER_HEADER, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster } from "../../lib/managers";
import { getState, reset as resetStore } from "../../lib/store";
import type { FeatureDecision } from "../../lib/types";
import { SIDEBAR_KEEP_PLACE_KEY } from "../../lib/labs-sidebar-keep-place";
import { AgentsPage } from "../settings-v2/AgentsPage";
import { AppearancePage } from "../settings-v2/AppearancePage";
import { detectModifiedCategories, searchV2Settings } from "../settings-v2/registry";
import { FEATURE_CHANNELS } from "./FeatureChannel";
import { SettledFeatureSetting } from "./SettledFeatureSetting";
import { settingsPath, type Changelog } from "./hub-changelog";
import { LabsSettings } from "./Labs";
import { searchSettings } from "./search";
import WhatsNewDialog from "./WhatsNewDialog";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const settle = async () => {
  for (let i = 0; i < 6; i++) await act(async () => {});
};

const decision = (
  id: string,
  overrides: Partial<FeatureDecision> = {},
): FeatureDecision => ({
  id,
  stage: "beta",
  effective: false,
  source: "channel",
  cost: "none",
  ...overrides,
});

const LABS_WINDOW_OPEN: FeatureDecision[] = [
  decision("sidebar_keep_place", { display_placement: "labs", settings_target: "appearance.sidebar-keep-place" }),
  decision("agents_highlights", { display_placement: "labs", settings_target: "agents.highlights" }),
];

const LABS_WINDOW_SETTLED: FeatureDecision[] = [
  decision("sidebar_keep_place", { display_placement: "advanced", settings_target: "appearance.sidebar-keep-place" }),
  decision("agents_highlights", { display_placement: "advanced", settings_target: "agents.highlights" }),
];

beforeEach(() => {
  localStorage.clear();
  vi.stubGlobal("matchMedia", () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  history.replaceState(null, "", "/");
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  resetStore();
  resetRoster();
  resetManagerChoice();
  localStorage.clear();
});

function seedStore(assistantPatch: Record<string, unknown>, capabilities: string[] = [FEATURE_CHANNELS]) {
  setRosterDefault("assistant");
  Object.assign(getState(), {
    features: capabilities,
    labsSeen: undefined,
    assistant: {
      machine_id: "m1",
      manager: "assistant",
      conversations: [],
      feature_channel: "stable",
      feature_channel_changes: {},
      ...assistantPatch,
    },
  });
}

describe("Labs discovery window display placement on Web (#35437)", () => {
  it("keeps sidebar_keep_place and agents_highlights in Labs with declared settings_target while placement is labs", async () => {
    const view = {
      manager: "assistant",
      feature_channel: "stable",
      features: LABS_WINDOW_OPEN,
      feature_channel_changes: {},
      sidebar_keep_place: null,
      agents_highlights: false,
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json(view));
    seedStore(view);

    act(() => root.render(<LabsSettings />));
    await settle();

    const sidebarCard = host.querySelector<HTMLElement>('[data-settings-target="appearance.sidebar-keep-place"]');
    const highlightsCard = host.querySelector<HTMLElement>('[data-settings-target="agents.highlights"]');
    expect(sidebarCard).not.toBeNull();
    expect(highlightsCard).not.toBeNull();

    // Details disclose the owning settings destination for each windowed Labs card.
    act(() => sidebarCard!.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    act(() => highlightsCard!.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    expect(sidebarCard!.querySelector('[data-feature-settings-target="appearance.sidebar-keep-place"]')?.textContent)
      .toContain(t("settings-v2.cat_appearance"));
    expect(highlightsCard!.querySelector('[data-feature-settings-target="agents.highlights"]')?.textContent)
      .toContain(t("settings-v2.cat_agents"));

    // While in Labs, neither advanced Settings page hosts the settled control.
    act(() => root.render(<AppearancePage />));
    await settle();
    expect(host.querySelector('[data-settings-target="appearance.sidebar-keep-place"]')).toBeNull();

    act(() => root.render(<AgentsPage section={null} />));
    await settle();
    expect(host.querySelector('[data-settings-target="agents.highlights"]')).toBeNull();
  });

  it("removes settled features from Labs and hosts them in Appearance and Agents while preserving 3-state and stage", async () => {
    let sidebarChoice: boolean | null = null;
    let highlightsEnabled = false;
    let highlightsSource: FeatureDecision["source"] = "channel";
    let sidebarSource: FeatureDecision["source"] = "channel";
    const puts: Record<string, unknown>[] = [];

    const currentView = () => ({
      manager: "assistant",
      feature_channel: "stable" as const,
      features: [
        decision("sidebar_keep_place", {
          stage: "beta",
          effective: sidebarChoice === true,
          source: sidebarSource,
          display_placement: "advanced",
          settings_target: "appearance.sidebar-keep-place",
        }),
        decision("agents_highlights", {
          stage: "beta",
          effective: highlightsEnabled,
          source: highlightsSource,
          display_placement: "advanced",
          settings_target: "agents.highlights",
        }),
      ],
      feature_channel_changes: {},
      sidebar_keep_place: sidebarChoice,
      agents_highlights: highlightsEnabled,
    });

    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as Record<string, unknown>;
        puts.push({ ...body, manager: new Headers(init.headers).get(MANAGER_HEADER) });
        if ("sidebar_keep_place" in body) {
          sidebarChoice = body.sidebar_keep_place as boolean | null;
          sidebarSource = sidebarChoice === null ? "channel" : "override";
        }
        if ("agents_highlights" in body) {
          highlightsEnabled = body.agents_highlights === true;
          highlightsSource = "override";
        }
        if (body.feature_overrides && typeof body.feature_overrides === "object") {
          const overrides = body.feature_overrides as Record<string, boolean | null>;
          if ("sidebar_keep_place" in overrides) {
            sidebarChoice = overrides.sidebar_keep_place;
            sidebarSource = sidebarChoice === null ? "channel" : "override";
          }
          if ("agents_highlights" in overrides) {
            highlightsEnabled = overrides.agents_highlights === true;
            highlightsSource = overrides.agents_highlights === null ? "channel" : "override";
          }
        }
        return Response.json(currentView());
      }
      if (url.endsWith("/api/v1/assistant")) return Response.json(currentView());
      return Response.json({ manager: "assistant" });
    });

    seedStore(currentView());

    // 1. Neither settled feature occupies Labs.
    act(() => root.render(<LabsSettings />));
    await settle();
    expect(host.querySelector('[data-configuration="sidebar-keep-place"]')).toBeNull();
    expect(host.querySelector('[data-configuration="assistant-agents-highlights"]')).toBeNull();

    // 2. sidebar_keep_place settles into Appearance › appearance.sidebar-keep-place with stage + 3-state intact.
    act(() => root.render(<AppearancePage />));
    await settle();
    const sidebarHost = host.querySelector<HTMLElement>('[data-settings-row="sidebar-keep-place"][data-settings-target="appearance.sidebar-keep-place"]')!;
    expect(sidebarHost).not.toBeNull();
    expect(sidebarHost.querySelector("[data-feature-stage]")?.textContent).toBe(t("settings-labs.channel_beta"));
    const sidebarSwitch = sidebarHost.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(sidebarSwitch.getAttribute("aria-checked")).toBe("false");

    // unset (null) -> explicit on (true) -> explicit off (false) -> Back to default (null)
    act(() => sidebarSwitch.click());
    await settle();
    expect(sidebarChoice).toBe(true);
    expect(sidebarHost.querySelector("[data-feature-own]")).not.toBeNull();

    act(() => sidebarSwitch.click());
    await settle();
    expect(sidebarChoice).toBe(false);

    act(() => sidebarHost.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    act(() => sidebarHost.querySelector<HTMLButtonElement>('[data-testid="feature-default"]')!.click());
    await settle();
    expect(sidebarChoice).toBeNull();

    // 3. agents_highlights settles into Agents › agents.highlights with stage + optimistic-lock + reset intact.
    act(() => root.render(<AgentsPage section={null} />));
    await settle();
    const highlightsHost = host.querySelector<HTMLElement>('[data-settings-row="highlights"][data-settings-target="agents.highlights"]')!;
    expect(highlightsHost).not.toBeNull();
    expect(highlightsHost.querySelector("[data-feature-stage]")?.textContent).toBe(t("settings-labs.channel_beta"));
    const highlightsSwitch = highlightsHost.querySelector<HTMLButtonElement>('[role="switch"]')!;
    expect(highlightsSwitch.getAttribute("aria-checked")).toBe("false");

    act(() => highlightsSwitch.click());
    await settle();
    expect(highlightsEnabled).toBe(true);
    expect(highlightsHost.querySelector("[data-feature-own]")).not.toBeNull();

    act(() => highlightsSwitch.click());
    await settle();
    expect(highlightsEnabled).toBe(false);

    act(() => highlightsHost.querySelector<HTMLButtonElement>("[data-configuration-details] button")!.click());
    act(() => highlightsHost.querySelector<HTMLButtonElement>('[data-testid="feature-default"]')!.click());
    await settle();
    expect(highlightsSource).toBe("channel");

    expect(puts).toEqual([
      { sidebar_keep_place: true, expected_ui_labs: { sidebar_keep_place: null }, manager: "assistant" },
      { sidebar_keep_place: false, expected_ui_labs: { sidebar_keep_place: true }, manager: "assistant" },
      { feature_overrides: { sidebar_keep_place: null }, expected_feature_overrides: { sidebar_keep_place: false }, manager: "assistant" },
      { agents_highlights: true, expected_agents_highlights: false, manager: "assistant" },
      { agents_highlights: false, expected_agents_highlights: true, manager: "assistant" },
      { feature_overrides: { agents_highlights: null }, expected_feature_overrides: { agents_highlights: false }, manager: "assistant" },
    ]);
  });

  it("gracefully falls back to Labs when an older hub omits display fields or sends unknown placement/target", async () => {
    const legacy = {
      manager: "assistant",
      sidebar_keep_place: null,
      agents_highlights: false,
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(async () => Response.json(legacy));
    seedStore(legacy, []);

    act(() => root.render(<LabsSettings />));
    await settle();
    expect(host.querySelector('[data-configuration="sidebar-keep-place"]')).not.toBeNull();
    expect(host.querySelector('[data-configuration="assistant-agents-highlights"]')).not.toBeNull();

    // Unknown placement + unregistered target stay in Labs too.
    seedStore({
      manager: "assistant",
      feature_channel: "stable",
      features: [
        decision("sidebar_keep_place", {
          display_placement: "future_surface" as unknown as FeatureDecision["display_placement"],
          settings_target: "appearance.sidebar-keep-place",
        }),
        decision("agents_highlights", {
          display_placement: "advanced",
          settings_target: "agents.unregistered",
        }),
      ],
      sidebar_keep_place: null,
      agents_highlights: false,
    });
    act(() => root.render(<LabsSettings />));
    await settle();
    expect(host.querySelector('[data-configuration="sidebar-keep-place"]')).not.toBeNull();
    expect(host.querySelector('[data-configuration="assistant-agents-highlights"]')).not.toBeNull();
  });

  it("tracks Modified-only categories accurately before and after expiry while preserving 3-state (on/off/unset)", () => {
    // Unset (channel default): neither Labs nor advanced destination is marked modified.
    expect([...detectModifiedCategories({
      sidebar_keep_place: null,
      agents_highlights: false,
      features: LABS_WINDOW_OPEN,
    })]).toEqual([]);
    expect([...detectModifiedCategories({
      sidebar_keep_place: null,
      agents_highlights: true,
      features: [
        decision("sidebar_keep_place", { effective: true, source: "channel", display_placement: "advanced", settings_target: "appearance.sidebar-keep-place" }),
        decision("agents_highlights", { effective: true, source: "channel", display_placement: "advanced", settings_target: "agents.highlights" }),
      ],
    })]).toEqual([]);

    // Explicit ON and explicit OFF before expiry -> Labs.
    for (const choice of [true, false]) {
      expect(detectModifiedCategories({
        sidebar_keep_place: choice,
        features: [decision("sidebar_keep_place", { effective: choice, source: "override", display_placement: "labs", settings_target: "appearance.sidebar-keep-place" })],
      })).toEqual(new Set(["labs"]));

      expect(detectModifiedCategories({
        agents_highlights: choice,
        features: [decision("agents_highlights", { effective: choice, source: "override", display_placement: "labs", settings_target: "agents.highlights" })],
      })).toEqual(new Set(["labs"]));
    }

    // Explicit ON and explicit OFF after expiry -> owning advanced category (Appearance / Agents), NOT Labs.
    for (const choice of [true, false]) {
      expect(detectModifiedCategories({
        sidebar_keep_place: choice,
        features: [decision("sidebar_keep_place", { effective: choice, source: "override", display_placement: "advanced", settings_target: "appearance.sidebar-keep-place" })],
      })).toEqual(new Set(["appearance"]));

      expect(detectModifiedCategories({
        agents_highlights: choice,
        features: [decision("agents_highlights", { effective: choice, source: "override", display_placement: "advanced", settings_target: "agents.highlights" })],
      })).toEqual(new Set(["agents"]));
    }

    // Legacy hub (no features array): localStorage or boolean fields map to Labs.
    expect(detectModifiedCategories({ agents_highlights: true })).toEqual(new Set(["labs"]));
    expect(detectModifiedCategories({ agents_highlights: false })).toEqual(new Set());
    localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, "0");
    expect(detectModifiedCategories({})).toEqual(new Set(["labs"]));
    localStorage.removeItem(SIDEBAR_KEEP_PLACE_KEY);
    expect(detectModifiedCategories({})).toEqual(new Set());
  });

  it("counts a pre-upgrade local sidebar choice when the upgraded hub projects null plus a decision", () => {
    const settledDecision = decision("sidebar_keep_place", {
      source: "channel",
      display_placement: "advanced",
      settings_target: "appearance.sidebar-keep-place",
    });
    const labsDecision = decision("sidebar_keep_place", {
      source: "channel",
      display_placement: "labs",
      settings_target: "appearance.sidebar-keep-place",
    });

    // The review scenario: hub field null, a decision is present, and the browser keeps an old local opt-in/out.
    // ui-lab-source resolves raw ?? local ?? channel, so the local choice is effective and Modified-only must
    // surface the advanced category the feature settled into.
    for (const local of ["1", "0"]) {
      localStorage.setItem(SIDEBAR_KEEP_PLACE_KEY, local);
      expect(detectModifiedCategories({ sidebar_keep_place: null, features: [settledDecision] }))
        .toEqual(new Set(["appearance"]));
      // Before the window ends the same effective local choice maps to Labs.
      expect(detectModifiedCategories({ sidebar_keep_place: null, features: [labsDecision] }))
        .toEqual(new Set(["labs"]));
    }

    // A null hub field without a decision projection still honors the local choice (raw ?? local).
    expect(detectModifiedCategories({ sidebar_keep_place: null })).toEqual(new Set(["labs"]));

    localStorage.removeItem(SIDEBAR_KEEP_PLACE_KEY);
    // No local choice and a channel decision: nothing is modified.
    expect(detectModifiedCategories({ sidebar_keep_place: null, features: [settledDecision] })).toEqual(new Set());
    expect(detectModifiedCategories({ sidebar_keep_place: null, features: [labsDecision] })).toEqual(new Set());
  });

  it("renders the settled control for a linked manager whose decisions live outside the global store", async () => {
    const workView = {
      manager: "work",
      feature_channel: "stable",
      features: LABS_WINDOW_SETTLED,
      feature_channel_changes: {},
      sidebar_keep_place: null,
      agents_highlights: true,
    };
    const defaultView = {
      manager: "assistant",
      feature_channel: "stable",
      features: LABS_WINDOW_OPEN,
      feature_channel_changes: {},
      sidebar_keep_place: null,
      agents_highlights: false,
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      const manager = new Headers(init?.headers).get(MANAGER_HEADER);
      if (url.endsWith("/api/v1/assistant")) {
        return Response.json(manager === "work" ? workView : defaultView);
      }
      return Response.json({ manager: "assistant" });
    });
    // The global store holds the default assistant, not the linked `work` manager.
    seedStore(defaultView);

    act(() => root.render(<SettledFeatureSetting target="agents.highlights" manager="work" />));
    await settle();

    const hostRow = host.querySelector<HTMLElement>('[data-settings-target="agents.highlights"]');
    expect(hostRow).not.toBeNull();
    expect(hostRow!.querySelector('[role="switch"]')).not.toBeNull();

    // The same projection drives the marks, so the settled beta stage is shown for the linked manager.
    expect(hostRow!.querySelector("[data-feature-stage]")?.textContent).toBe(t("settings-labs.channel_beta"));
  });

  it("does not write settled experiments into the Labs seen-remnant receipt", async () => {
    const seenPuts: unknown[][] = [];
    const view = {
      manager: "assistant",
      feature_channel: "stable",
      features: LABS_WINDOW_SETTLED,
      feature_channel_changes: {},
      // A broad available catalog so the visit still has other labs to mark.
      timeline_highlights: false,
      collaboration_roles: false,
      workspace_checkpoint_rewind: false,
      agents_highlights: false,
      sidebar_keep_place: null,
      todo_detail_layout: null,
      verify_drawer: true,
      review_report: false,
      code_projects: false,
      focused_directions: null,
      task_detail_tabs: null,
      rpg_role_icons: null,
      main_context_menu: null,
      hide_leader_view_bar: null,
    };
    vi.spyOn(globalThis, "fetch").mockImplementation(async (input, init) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
      if (url.endsWith("/api/v1/assistant") && init?.method === "PUT") {
        const body = JSON.parse(String(init.body)) as { labs_seen?: unknown[] };
        if (Array.isArray(body.labs_seen)) seenPuts.push(body.labs_seen);
        return Response.json({ manager: "assistant", ...(body.labs_seen ? { labs_seen: body.labs_seen } : {}) });
      }
      if (url.endsWith("/api/v1/assistant")) return Response.json(view);
      return Response.json({ manager: "assistant" });
    });
    seedStore(view);
    Object.assign(getState(), { labsSeen: [] });

    act(() => root.render(<LabsSettings />));
    await settle();

    const receipt = seenPuts.flat();
    expect(receipt.length).toBeGreaterThan(0);
    expect(receipt).not.toContain("sidebar_keep_place");
    expect(receipt).not.toContain("agents_highlights");
  });

  it("resolves Settings search uniquely with zero duplicates before and after expiry", () => {
    const sidebarQuery = t("settings-labs.sidebar_keep_place_title");
    const highlightsQuery = t("settings-labs.agents_highlights_title");

    // Before expiry (and legacy hub with undefined features): single entry in Labs.
    for (const features of [undefined, LABS_WINDOW_OPEN]) {
      const sidebarShared = searchSettings(sidebarQuery, false, false, features).groups;
      expect(sidebarShared).toHaveLength(1);
      expect(sidebarShared[0]).toMatchObject({
        tab: "labs",
        anchor: "configuration-sidebar-keep-place-keep_place",
        target: "appearance.sidebar-keep-place",
      });

      const sidebarV2 = searchV2Settings(sidebarQuery, false, false, false, features).items;
      expect(sidebarV2).toHaveLength(1);
      expect(sidebarV2[0]).toMatchObject({
        category: "labs",
        anchor: "configuration-sidebar-keep-place-keep_place",
        target: "appearance.sidebar-keep-place",
      });

      const highlightsShared = searchSettings(highlightsQuery, false, false, features).groups;
      expect(highlightsShared).toHaveLength(1);
      expect(highlightsShared[0]).toMatchObject({
        tab: "labs",
        anchor: "configuration-assistant-agents-highlights-agents_highlights",
        target: "agents.highlights",
      });

      const highlightsV2 = searchV2Settings(highlightsQuery, false, false, false, features).items;
      expect(highlightsV2).toHaveLength(1);
      expect(highlightsV2[0]).toMatchObject({
        category: "labs",
        anchor: "configuration-assistant-agents-highlights-agents_highlights",
        target: "agents.highlights",
      });
    }

    // After expiry: single entry in Appearance / Agents, zero Labs duplicates.
    const sidebarSettled = searchV2Settings(sidebarQuery, false, false, false, LABS_WINDOW_SETTLED).items;
    expect(sidebarSettled).toHaveLength(1);
    expect(sidebarSettled[0]).toMatchObject({
      category: "appearance",
      anchor: "sidebar-keep-place",
      target: "appearance.sidebar-keep-place",
    });

    const highlightsSettled = searchV2Settings(highlightsQuery, false, false, false, LABS_WINDOW_SETTLED).items;
    expect(highlightsSettled).toHaveLength(1);
    expect(highlightsSettled[0]).toMatchObject({
      category: "agents",
      anchor: "highlights",
      target: "agents.highlights",
    });
  });

  it("resolves What's New open_settings links through the same named target before and after expiry", async () => {
    const sidebarAction = {
      action: "open_settings" as const,
      setting_key: "appearance.sidebar-keep-place",
      settings_path: "/settings/appearance#sidebar-keep-place",
    };
    const highlightsAction = {
      action: "open_settings" as const,
      setting_key: "agents.highlights",
      settings_path: "/settings/agents#highlights",
    };
    const unsafeAction = {
      action: "open_settings" as const,
      setting_key: "agents.highlights",
      settings_path: "https://example.com/settings",
    };

    // Pure helper checks across legacy hub, open window, settled window, and unsafe URLs.
    expect(settingsPath(sidebarAction, undefined)).toBe("/settings/labs#configuration-sidebar-keep-place-keep_place");
    expect(settingsPath(sidebarAction, LABS_WINDOW_OPEN)).toBe("/settings/labs#configuration-sidebar-keep-place-keep_place");
    expect(settingsPath(sidebarAction, LABS_WINDOW_SETTLED)).toBe("/settings/appearance#sidebar-keep-place");

    expect(settingsPath(highlightsAction, undefined)).toBe("/settings/labs#configuration-assistant-agents-highlights-agents_highlights");
    expect(settingsPath(highlightsAction, LABS_WINDOW_OPEN)).toBe("/settings/labs#configuration-assistant-agents-highlights-agents_highlights");
    expect(settingsPath(highlightsAction, LABS_WINDOW_SETTLED)).toBe("/settings/agents#highlights");

    expect(settingsPath(unsafeAction, LABS_WINDOW_SETTLED)).toBeUndefined();

    // End-to-end click inside WhatsNewDialog: follows live store projection.
    const changelog: Changelog = {
      head_sha: "b".repeat(40),
      since_sha: "a".repeat(40),
      locale: "en",
      has_user_facing_changes: true,
      summary_status: "cached",
      summary_pending: false,
      truncated: false,
      auto_popup_enabled: false,
      changes: [],
      highlights: [
        {
          title: "Agents Highlights",
          description: "Focus on Agents that need you.",
          try_it: highlightsAction,
        },
      ],
    };

    const dismiss = vi.fn();
    seedStore({ features: LABS_WINDOW_OPEN });
    act(() => root.render(
      <WhatsNewDialog open request={{ initial: changelog, since: changelog.since_sha, lang: "en", onDismiss: dismiss }} onDismiss={dismiss} />,
    ));
    await settle();
    const openBtn1 = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
      .find((b) => b.textContent?.trim() === t("whats-new.open_settings"))!;
    act(() => openBtn1.click());
    expect(location.pathname + location.hash).toBe("/settings/labs#configuration-assistant-agents-highlights-agents_highlights");

    // Once settled, the exact same What's New highlight navigates directly to /settings/agents#highlights.
    history.replaceState(null, "", "/");
    seedStore({ features: LABS_WINDOW_SETTLED });
    act(() => root.render(
      <WhatsNewDialog open request={{ initial: changelog, since: changelog.since_sha, lang: "en", onDismiss: dismiss }} onDismiss={dismiss} />,
    ));
    await settle();
    const openBtn2 = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
      .find((b) => b.textContent?.trim() === t("whats-new.open_settings"))!;
    act(() => openBtn2.click());
    expect(location.pathname + location.hash).toBe("/settings/agents#highlights");
  });
});
