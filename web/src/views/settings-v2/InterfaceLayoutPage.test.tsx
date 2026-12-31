// @vitest-environment jsdom
// Official Settings v2 › Interface Layout Workbench tests (#28869 Phase 2-a2):
// - Composition-root reconciliation against WEB_UI_PLACEMENT_REGISTRY and canonical Settings v2 categories
// - Pure model helpers (Option A scopes, anchored reorder ops, reset ops, adopt ops, copy-to-scope batch)
// - Zero side effects on preview mount across Chat / Files / Inbox and Desktop / Phone
// - Pre-scale logical width folding parity (54% zoom vs 100% zoom) using real ChatHeaderActions
// - Option A per-client default scopes (web:regular / web:compact), explicit scope switching, and Copy to scope
// - Legacy Hub (!ui_placements_v1), offline carrier (503), and 409 Conflict handling
// - Adoptable recommendation ("New" badge), keyboard ArrowUp/ArrowDown reorder, and real sidebar-pages.ts grouped nav (zero double write)
// - Non-fullscreen Feed, fullscreen Figma portal + 340px inspector toggle + Escape exit, Notion 36px FloatBar + named management return banner
import { act, Suspense } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";

vi.hoisted(() => {
  window.matchMedia = ((query: string) => ({
    matches: false,
    media: query,
    onchange: null,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
    dispatchEvent: () => false,
  })) as typeof window.matchMedia;
});

import * as sidebarParts from "../SidebarParts";
import { initI18n, t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import { UI_PLACEMENTS_FEATURE } from "../../lib/early-contract";
import { loadPages } from "../../lib/lazy-page";
import { chooseManager, resetManagerChoice, setRosterDefault } from "../../lib/manager-choice";
import { resetRoster, setRoster, type Manager } from "../../lib/managers";
import { adoptOverview, getOverviewPrefs, onOverviewSaved, type OverviewEntry } from "../../lib/overview-cards";
import { resetSavedPrompts } from "../../lib/saved-prompts";
import { SETTINGS_CATEGORY_GROUPS } from "../../lib/settings/compat-routes";
import { resetHiddenNavPages, setNavPageHidden } from "../../lib/sidebar-display";
import { adoptSidebarPrefs, getSidebarPrefs, resetSidebarPrefs } from "../../lib/sidebar-pages";
import { connect, reset as resetStore } from "../../lib/store";
import {
  publicPlacementsSnapshot,
  type PublicPlacements,
} from "../../lib/ui-placements-client";
import { scopePlacementEdit, type WebPlacementOp } from "../../lib/ui-placements-edits";
import {
  WEB_UI_PLACEMENT_REGISTRY,
  type WebUIPlacementRegion,
} from "../../lib/ui-placements-registry";
import {
  uIPlacementEntryVariantID,
  uIPlacementID,
  uIPlacementManagerID,
  uIPlacementRegionID,
  uIPlacementRevision,
  uIPlacementScope,
  UIPLACEMENT_TEMPLATES,
  uIPlacementSlotID,
  uIPlacementVariantID,
  type UIPlacementBucket,
  type UIPlacementID,
  type UIPlacementOwnerRef,
  type UIPlacementPatch,
  type UIPlacementPlan,
  type UIPlacementVisibility,
} from "../../lib/ui-placements-wire";
import {
  COMPOSER_SAVED_PROMPTS_REGION,
  savedPromptPlacementID,
} from "../chat/composer-saved-prompt-placements";
import { CONVERSATION_CHAT_WIDTH, CONVERSATION_TASKS } from "../chat/conversation-header-placements";
import {
  SIDEBAR_PAGE_MANAGEMENT,
  WORKBENCH_REGIONS,
} from "./interface-layout-catalog";
import {
  buildAdoptAndReorderOps,
  buildAdoptEntryOps,
  buildCopyScopeBatch,
  buildReorderOps,
  buildResetRegionOps,
  buildSetVariantOp,
  resolveEffectiveScope,
  resolvePrivateSavedPromptsRegion,
  resolveWorkbenchRegion,
} from "./interface-layout-model";
import { layoutHistoryStore } from "./interface-layout-history";
import { InterfaceLayoutPage } from "./InterfaceLayoutPage";
import { SettingsV2Shell } from "./SettingsV2Shell";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

class FakeSocket {
  static OPEN = 1;
  static last: FakeSocket;
  readyState = FakeSocket.OPEN;
  onopen?: () => void;
  onmessage?: (event: { data: string }) => void;
  sent: string[] = [];
  constructor() {
    FakeSocket.last = this;
  }
  send(message: string) {
    this.sent.push(message);
  }
  close() {
    this.readyState = 3;
  }
  push(message: Record<string, unknown>) {
    this.onmessage?.({ data: JSON.stringify(message) });
  }
}

const OWNER: UIPlacementOwnerRef = {
  kind: "hub_public",
  hub_scope: "hub-test",
  manager_id: uIPlacementManagerID("m-owner"),
};

const PLACEMENTS_PATH = "/api/v1/navigation/placements";

const TASKS_ID = uIPlacementID(CONVERSATION_TASKS);
const HEADER_VARIANTS = ["default", "compact", "status"];

function makeSnapshot(opts?: {
  revision?: string;
  headerRegularOverrides?: PublicPlacements["layout"]["overrides"];
  withSecondEntry?: boolean;
  withAdoptableShare?: boolean;
  variantChoices?: string[];
  headerLimit?: number | null;
}): PublicPlacements {
  const rev = opts?.revision ?? "rev-1";
  const baselineVariant = opts?.variantChoices?.includes("default") ? { variant: uIPlacementVariantID("default") } : {};
  const limitField = opts?.headerLimit === null ? {} : { limit: opts?.headerLimit ?? 4 };
  const headerRegularEntries = [
    { id: TASKS_ID, visibility: "pinned" as const, binding: { hosts: ["web"] as ("web")[] } },
    ...(opts?.withSecondEntry
      ? [{ id: uIPlacementID("core/conversation.files"), visibility: "pinned" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];
  const headerCompactEntries = [
    { id: TASKS_ID, visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } },
    ...(opts?.withSecondEntry
      ? [{ id: uIPlacementID("core/conversation.files"), visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];
  const recRegularEntries = [
    ...headerRegularEntries,
    ...(opts?.withAdoptableShare
      ? [{ id: uIPlacementID("core/conversation.share"), visibility: "more" as const, binding: { hosts: ["web"] as ("web")[] } }]
      : []),
  ];

  return {
    layout: {
      owner: OWNER,
      revision: uIPlacementRevision(rev),
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          entries: headerRegularEntries,
          ...limitField,
          ...baselineVariant,
        },
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("compact"),
          entries: headerCompactEntries,
          ...limitField,
        },
      ],
      overrides: opts?.headerRegularOverrides ?? [],
    },
    recommendation: {
      digest: "digest-1",
      baseline: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("global"),
          entries: recRegularEntries,
          ...limitField,
          ...baselineVariant,
        },
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("compact"),
          entries: headerCompactEntries,
          ...limitField,
        },
      ],
      ...(opts?.variantChoices
        ? {
            variant_choices: [
              {
                region_id: uIPlacementRegionID("core/conversation.header"),
                scope: uIPlacementScope("global"),
                variants: opts.variantChoices.map(uIPlacementVariantID),
              },
            ],
          }
        : {}),
    },
  };
}

function installObservers(width = 1080, height = 760) {
  class FakeResizeObserver {
    private cb: ResizeObserverCallback;
    constructor(cb: ResizeObserverCallback) {
      this.cb = cb;
    }
    observe(target: Element) {
      Object.defineProperty(target, "clientWidth", { configurable: true, value: width });
      Object.defineProperty(target, "clientHeight", { configurable: true, value: height });
      this.cb(
        [{ contentRect: { width, height } } as ResizeObserverEntry],
        {} as ResizeObserver,
      );
    }
    unobserve() {}
    disconnect() {}
  }
  class FakeIntersectionObserver {
    observe() {}
    unobserve() {}
    disconnect() {}
  }
  vi.stubGlobal("ResizeObserver", FakeResizeObserver);
  vi.stubGlobal("IntersectionObserver", FakeIntersectionObserver);
}

const flush = async (times = 8) => {
  for (let i = 0; i < times; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

let host: HTMLDivElement;
let root: Root;

/** A popover or dialog by its test ID. They are drawn beside the page, so looking there first spares searching the page. */
const overlay = (testId: string): HTMLElement | null => {
  const selector = `[data-testid="${testId}"]`;
  for (const el of document.body.children) {
    if (el === host) continue;
    const found = el.matches(selector) ? el : el.querySelector(selector);
    if (found) return found as HTMLElement;
  }
  return document.body.querySelector<HTMLElement>(selector);
};

beforeAll(async () => {
  await loadPages();
}, 60_000);

beforeEach(async () => {
  localStorage.clear();
  // The complete workbench. The default, with advanced options off, is in layout-workbench/advanced-options.test.tsx.
  localStorage.setItem("persona.ui-layout.advanced-options", "1");
  resetHiddenNavPages();
  resetSidebarPrefs();
  adoptOverview([]);
  resetRoster();
  resetManagerChoice();
  resetSavedPrompts();
  resetStore();
  await initI18n("en");
  installObservers(1080, 760);
  vi.stubGlobal("WebSocket", FakeSocket);
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(async () => {
  act(() => root.unmount());
  host.remove();
  resetHiddenNavPages();
  resetSidebarPrefs();
  adoptOverview([]);
  onOverviewSaved(() => {});
  resetRoster();
  resetManagerChoice();
  resetSavedPrompts();
  resetStore();
  localStorage.clear();
  history.replaceState(null, "", "/settings");
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  await initI18n("zh-Hans");
});

async function seedLivePlacements(
  initial: PublicPlacements,
  onPatch?: (patch: UIPlacementPatch) => Response | Promise<Response>,
  extraFeatures: readonly string[] = [],
  onPlan?: (url: URL) => Response | Promise<Response>,
) {
  const patches: UIPlacementPatch[] = [];
  let current = initial;
  setPairedToken("test-token");
  const fetcher = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = new URL(String(input), window.location.origin);
    const pathname = url.pathname;
    if (pathname === "/api/v1/navigation/placements/plan") {
      if (onPlan) return onPlan(url);
      return Response.json({ error: "unsupported" }, { status: 404 });
    }
    if (pathname !== PLACEMENTS_PATH) return Response.json({});
    if (init?.method === "PATCH") {
      const body = JSON.parse(String(init.body)) as UIPlacementPatch;
      patches.push(body);
      if (onPatch) {
        const res = await onPatch(body);
        return res;
      }
      current = {
        ...current,
        layout: {
          ...current.layout,
          revision: uIPlacementRevision(`rev-${patches.length + 1}`),
        },
      };
      return Response.json(current);
    }
    return Response.json(current);
  });
  vi.stubGlobal("fetch", fetcher);
  connect();
  const socket = FakeSocket.last;
  socket.onopen!();
  socket.push({
    type: "hello",
    features: [UI_PLACEMENTS_FEATURE, ...extraFeatures],
    ui_placements_owner: OWNER,
  });
  await vi.waitFor(() => expect(publicPlacementsSnapshot()?.layout.revision).toBe(initial.layout.revision));
  return { fetcher, patches, socket, setCurrent: (next: PublicPlacements) => { current = next; } };
}

/** Check the shared placement operations and the Web recovery operation against their wire contracts. */
function assertValidWireOp(op: WebPlacementOp) {
  if (op.op === "adopt_recommendation") {
    expect(op.confirmed.length).toBeGreaterThan(0);
    for (const c of op.confirmed) {
      expect(c.target.scope.length).toBeGreaterThan(0);
      expect(c.target.region_id.length).toBeGreaterThan(0);
      if (
        c.leaf === "binding" ||
        c.leaf === "visibility" ||
        c.leaf === "order" ||
        c.leaf === "slot" ||
        c.leaf === "entry_variant"
      ) {
        expect(c.target.id).toBeTruthy();
      } else {
        expect(c.target.id).toBeUndefined();
      }
    }
    return;
  }
  if (op.op === "undo_grouped_adoption" || op.op === "swap_custom") {
    expect(op.revision.length).toBeGreaterThan(0);
    return;
  }
  if (op.op === "switch_template") {
    expect(op.revision.length).toBeGreaterThan(0);
    expect(UIPLACEMENT_TEMPLATES).toContain(op.template);
    return;
  }
  if (op.op === "adopt_timeline_baseline") {
    expect(op.revision.length).toBeGreaterThan(0);
    expect(op.recommendation_digest.length).toBeGreaterThan(0);
    return;
  }
  if (op.op === "apply_plan") {
    expect(op.revision.length).toBeGreaterThan(0);
    expect(op.plan_digest.length).toBeGreaterThan(0);
    expect(op.selected.length).toBeGreaterThan(0);
    return;
  }
  if (op.op === "take_over_timeline") {
    expect(op.revision.length).toBeGreaterThan(0);
    expect(op.recommendation_digest.length).toBeGreaterThan(0);
    return;
  }
  if (op.op === "set_timeline_position" || op.op === "set_timeline_scene" || op.op === "clear_timeline_override") {
    expect(op.scope.length).toBeGreaterThan(0);
    return;
  }
  expect(op.target.scope.length).toBeGreaterThan(0);
  expect(op.target.region_id.length).toBeGreaterThan(0);
  switch (op.op) {
    case "set_visibility":
      expect(op.target.id).toBeTruthy();
      break;
    case "move_before":
      expect(op.target.id).toBeTruthy();
      expect(op.before_id).toBeTruthy();
      expect(op.before_id).not.toBe(op.target.id);
      break;
    case "set_limit":
    case "set_variant":
      expect(op.target.id).toBeUndefined();
      break;
    case "clear_override":
      expect(op.leaf).not.toBe("binding");
      if (op.leaf === "visibility" || op.leaf === "order" || op.leaf === "slot" || op.leaf === "entry_variant") {
        expect(op.target.id).toBeTruthy();
      } else {
        expect(op.target.id).toBeUndefined();
      }
      break;
  }
}

describe("InterfaceLayout composition-root reconciliation & pure model", () => {
  it("keeps every workbench region, editable entry ID, and named management route reconciled with WEB_UI_PLACEMENT_REGISTRY", () => {
    const allRegistryRegions = Object.values(WEB_UI_PLACEMENT_REGISTRY).flat();
    const registryRegions = new Map<string, WebUIPlacementRegion>(
      allRegistryRegions.map((r) => [r.id, r]),
    );
    const allRegistryEntryIds = new Set<string>(
      allRegistryRegions.flatMap((reg) =>
        "entries" in reg
          ? reg.entries.map((entry) => (typeof entry === "string" ? entry : entry.id))
          : [],
      ),
    );
    const validCategories = new Set(Object.values(SETTINGS_CATEGORY_GROUPS).flat());

    expect(WORKBENCH_REGIONS.length).toBe(70);
    for (const id of [
      "core/conversation.header-actions",
      "core/conversation.header-overflow",
      "core/settings.meeting-auto-join",
      "core/composer.attachment-preview-tools",
      "core/message.attachment-actions",
      "core/conversation.side-chat-actions",
      "core/conversation.search-topics-and-pins",
      "core/extensions.published-pages-toolbar",
      "core/knowledge.toolbar",
      "core/execution.pool-studio-actions",
      "core/devices.screen-sharing-toolbar",
      "core/shell.desktop-and-spatial-chrome",
      "core/agents.launch-bar",
      "core/composer.trailing-actions",
      "core/composer.draft-tools",
      "core/composer.attachments-menu",
      "core/conversation.checkpoint-fork",
      "core/conversation.background-drawer",
      "core/conversation.queue-wait",
      "core/conversation.rewind",
      "core/conversation.compact-window",
      "core/model.agy-accounts",
      "core/shell.side-workspace",
      "core/schedules.attention",
      "core/usage.task-outcomes",
      "core/media.online-meetings",
      "core/media.health-starter",
      "core/tasks.direction-okr",
      "core/navigation.sidebar-hover-card",
      "core/navigation.sidebar-agents",
      "core/navigation.sidebar-footer",
      "core/usage.popover",
      "core/conversation.chrome",
      "core/conversation.task-tray",
      "core/message.process-blocks",
      "core/message.more",
      "core/composer.status-bar",
      "core/files.browser-toolbar",
      "core/files.workspace-tabs",
      "core/terminal.history-and-pane-actions",
      "core/inbox.detail-toolbar",
      "core/overview.header",
      "core/tasks.board-toolbar",
      "core/tasks.detail-toolbar",
      "core/schedules.automation-toolbar",
      "core/devices.actions",
      "core/projects.spaces-actions",
      "core/messages.workspace-toolbar",
      "core/web-and-document-preview.toolbar",
    ]) {
      expect(WORKBENCH_REGIONS.some((r) => r.id === id), `workbench includes ${id}`).toBe(true);
    }
    for (const region of WORKBENCH_REGIONS) {
      const reg = registryRegions.get(region.id);
      expect(reg, `region ${region.id} must exist in WEB_UI_PLACEMENT_REGISTRY`).toBeDefined();

      for (const item of region.items) {
        if (!item.hostProtected) {
          expect(
            allRegistryEntryIds.has(item.id),
            `editable item ${item.id} must be registered in WEB_UI_PLACEMENT_REGISTRY`,
          ).toBe(true);
        }
        if (item.management) {
          expect(validCategories.has(item.management.route.category)).toBe(true);
        }
      }
    }

    for (const link of Object.values(SIDEBAR_PAGE_MANAGEMENT)) {
      expect(validCategories.has(link.route.category)).toBe(true);
    }

    // Phase 4-C1: verify all 10 new conversation.header entries and 7 new message.footer entries are cataloged with exact defaults.
    const headerRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const headerDefaults = Object.fromEntries(headerRegion.items.filter((i) => !i.hostProtected).map((i) => [i.id, i.defaultVisibility]));
    expect(headerDefaults).toMatchObject({
      "core/conversation.terminal": "more",
      "core/conversation.compact": "more",
      "core/conversation.clear": "more",
      "core/conversation.new-main": "more",
      "core/conversation.pin": "more",
      "core/conversation.mute": "more",
      "core/conversation.git": "more",
      "core/conversation.review-changes": "more",
      "core/conversation.copy-session-id": "more",
      "core/conversation.delete": "more",
    });
    const detailRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/tasks.detail-toolbar")!;
    expect(Object.fromEntries(detailRegion.items.filter((i) => !i.hostProtected).map((i) => [i.id, i.defaultVisibility]))).toMatchObject({
      "core/tasks.role-pipeline": "hidden",
      "core/tasks.story-diagram": "hidden",
      "core/tasks.story-claim-link": "hidden",
      "core/tasks.agent-steps": "hidden",
      "core/tasks.watch-info": "pinned",
    });
    const footerRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/message.footer")!;
    const footerDefaults = Object.fromEntries(footerRegion.items.filter((i) => !i.hostProtected).map((i) => [i.id, i.defaultVisibility]));
    expect(footerDefaults).toMatchObject({
      "core/message.edit": "pinned",
      "core/message.select-text": "more",
      "core/message.scroll-to-top": "pinned",
      "core/message.use-as-context": "more",
      "core/message.rewind-conversation": "more",
      "core/message.rewind-code": "more",
      "core/message.delete": "more",
    });
    const convRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-conversations")!;
    const convDefaults = Object.fromEntries(convRegion.items.filter((i) => !i.hostProtected).map((i) => [i.id, i.defaultVisibility]));
    expect(convDefaults).toMatchObject({
      "core/navigation.conversation-status-counts": "hidden",
      "core/navigation.conversation-hover-card": "pinned",
      "core/navigation.conversation-view-all": "pinned",
      "core/navigation.conversation-pinned-section": "pinned",
      "core/navigation.conversation-tag-groups": "pinned",
      "core/navigation.conversation-waiting-section": "pinned",
      "core/navigation.conversation-recent-section": "pinned",
      "core/navigation.conversation-direction-todos": "pinned",
      "core/navigation.conversation-direction-details": "pinned",
      "core/navigation.conversation-row-todo-tag": "pinned",
      "core/navigation.conversation-row-machine": "hidden",
      "core/navigation.conversation-row-origin": "hidden",
      "core/navigation.conversation-row-timestamp": "pinned",
      "core/navigation.conversation-row-secondary-hints": "pinned",
      "core/navigation.conversation-row-direction-badge": "hidden",
      "core/navigation.conversation-create-direction": "hidden",
    });
    const hoverCardRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-hover-card")!;
    expect(hoverCardRegion.items.filter((i) => !i.hostProtected).map((i) => [i.id, i.defaultVisibility])).toEqual([
      ["core/navigation.hover-preview", "pinned"],
      ["core/navigation.hover-chips", "pinned"],
      ["core/navigation.hover-activity", "hidden"],
      ["core/navigation.hover-machine", "pinned"],
      ["core/navigation.hover-workspace", "pinned"],
      ["core/navigation.hover-branch", "pinned"],
      ["core/navigation.hover-source", "pinned"],
      ["core/navigation.hover-todo", "pinned"],
    ]);
    const usagePopoverRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/usage.popover")!;
    expect(usagePopoverRegion.items.map((i) => [i.id, i.defaultVisibility])).toEqual([
      ["core/usage.refresh", "pinned"],
      ["core/usage.view-toggle", "pinned"],
      ["core/usage.scale-toggle", "pinned"],
      ["core/usage.pinned-bar", "pinned"],
      ["core/usage.reset-timeline", "pinned"],
      ["core/usage.unconnected", "pinned"],
    ]);
    const sidebarAgentsRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-agents")!;
    expect(sidebarAgentsRegion.items.map((i) => [i.id, i.defaultVisibility])).toEqual([
      ["core/navigation.sidebar-agents-section", "pinned"],
      ["core/navigation.sidebar-agents-counts", "pinned"],
      ["core/navigation.sidebar-agents-pinned-chip", "hidden"],
      ["core/navigation.sidebar-agents-display", "pinned"],
      ["core/navigation.sidebar-agents-add", "pinned"],
      ["core/navigation.sidebar-history", "hidden"],
      ["core/navigation.sidebar-terminal", "pinned"],
      ["core/navigation.sidebar-agents-archives", "hidden"],
      ["core/navigation.sidebar-agents-mark-all-seen", "hidden"],
      ["core/navigation.sidebar-agents-snoozed", "hidden"],
      ["core/navigation.sidebar-agents-hidden", "hidden"],
    ]);
    const sidebarFooterRegion = WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-footer")!;
    expect(sidebarFooterRegion.items.map((i) => [i.id, i.defaultVisibility])).toEqual([
      ["core/navigation.sidebar-spaces", "pinned"],
      ["core/navigation.sidebar-usage", "pinned"],
    ]);
  });

  it("adopts only the edited item or the bindings needed for a drop, even among other recommendations", () => {
    const snapshot = makeSnapshot();
    const region = uIPlacementRegionID("core/conversation.header");
    const files = uIPlacementID("core/conversation.files");
    const share = uIPlacementID("core/conversation.share");
    const find = uIPlacementID("core/conversation.find");
    const order = [TASKS_ID, share, find, files];
    const pending = [share, find];
    const move = (id: UIPlacementID, before_id: UIPlacementID) => ({
      op: "move_before", target: { region_id: region, id }, before_id,
    });
    expect(buildAdoptAndReorderOps(snapshot, region, order, pending, share, TASKS_ID)).toEqual([
      ...buildAdoptEntryOps(snapshot, region, share), move(share, TASKS_ID),
    ]);
    expect(buildAdoptAndReorderOps(snapshot, region, order, pending, TASKS_ID, share, "after")).toEqual([
      ...buildAdoptEntryOps(snapshot, region, share), move(share, TASKS_ID),
    ]);
    expect(buildAdoptAndReorderOps(snapshot, region, order, pending, share, files, "after")).toEqual([
      ...buildAdoptEntryOps(snapshot, region, share), move(files, share), move(TASKS_ID, files),
    ]);
    expect(buildAdoptAndReorderOps(snapshot, region, order, pending, files, TASKS_ID)).toEqual([move(files, TASKS_ID)]);
    expect(buildAdoptAndReorderOps(snapshot, region, order, pending, share, TASKS_ID, "after")).toEqual([]);
  });

  it("ignores cleared visibility stubs without hiding real region overrides or private edits", () => {
    const scope = uIPlacementScope("web:regular");
    const region = WORKBENCH_REGIONS.find((item) => item.id === "core/conversation.header")!;
    const stub = { id: TASKS_ID, future: "preserved" };
    const bucket: UIPlacementBucket = { region_id: uIPlacementRegionID(region.id), scope, entries: [stub] };
    const snapshot = makeSnapshot({ headerRegularOverrides: [bucket] });
    const resolve = () => resolveWorkbenchRegion(region, snapshot, scope, "regular");
    expect(resolve().modified).toBe(false);
    expect(resolve().items.find(({ item }) => item.id === TASKS_ID)?.overridden).toBe(false);
    expect(buildResetRegionOps(bucket.region_id, snapshot, scope, new Set([TASKS_ID]))).toEqual([]);
    for (const leaf of [{ order: [TASKS_ID] }, { limit: 0 }, { variant: uIPlacementVariantID("default") }]) {
      snapshot.layout.overrides = [{ ...bucket, ...leaf }];
      expect(resolve().modified).toBe(true);
    }
    const id = savedPromptPlacementID("example");
    const manager = uIPlacementManagerID("assistant-a");
    const prompt = { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope };
    const baseline = [{ ...prompt, entries: [{ id, visibility: "more" as const, binding: { hosts: ["web"] } }] }];
    snapshot.layout.owner = { ...OWNER, kind: "assistant_private", manager_id: manager };
    snapshot.layout.baseline = baseline;
    snapshot.recommendation.baseline = baseline;
    snapshot.layout.overrides = [{ ...prompt, entries: [{ id }] }];
    const resolvePrivate = () => resolvePrivateSavedPromptsRegion(snapshot, scope, { manager, rows: [] }, manager);
    expect(resolvePrivate()).toMatchObject({ modified: false, items: [{ id, overridden: false }] });
    snapshot.layout.overrides = [{ ...prompt, entries: [{ id, visibility: "hidden" }] }];
    expect(resolvePrivate()).toMatchObject({ modified: true, items: [{ id, overridden: true }] });
  });

  it("resolves Option A scopes, anchored reorder ops, recognized reset ops, adoption ops, and copy batches", () => {
    expect(resolveEffectiveScope("regular", "client")).toBe("web:regular");
    expect(resolveEffectiveScope("compact", "client")).toBe("web:compact");
    expect(resolveEffectiveScope("regular", "regular")).toBe("regular");
    expect(resolveEffectiveScope("regular", "compact")).toBe("compact");
    expect(resolveEffectiveScope("compact", "global")).toBe("global");

    const regionId = uIPlacementRegionID("core/conversation.header");
    const a = uIPlacementID("core/conversation.tasks");
    const b = uIPlacementID("core/conversation.files");
    const c = uIPlacementID("core/conversation.share");
    const ops = buildReorderOps(regionId, [a, b, c], c, a, "before");
    expect(ops).toEqual([
      { op: "move_before", target: { region_id: regionId, id: c }, before_id: a },
    ]);

    const snapshot = makeSnapshot({
      withSecondEntry: true,
      withAdoptableShare: true,
      variantChoices: HEADER_VARIANTS,
      headerRegularOverrides: [
        {
          region_id: regionId,
          scope: uIPlacementScope("web:regular"),
          entries: [
            { id: TASKS_ID, visibility: "hidden" },
            { id: b, visibility: "glance" as UIPlacementVisibility },
            { id: uIPlacementID("module/unknown/extra"), visibility: "pinned" },
          ],
          order: [
            b,
            TASKS_ID,
            b,
            uIPlacementID("module/unknown/extra"),
            uIPlacementID("core/conversation.retired"),
          ],
          limit: 3,
          variant: uIPlacementVariantID("compact"),
        },
      ],
    });
    const resetOps = buildResetRegionOps(
      regionId,
      snapshot,
      uIPlacementScope("web:regular"),
      new Set([CONVERSATION_TASKS, "core/conversation.files", "core/conversation.retired"]),
    );
    expect(resetOps).toEqual([
      { op: "clear_override", target: { region_id: regionId, id: CONVERSATION_TASKS }, leaf: "visibility" },
      { op: "clear_override", target: { region_id: regionId, id: b }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId, id: TASKS_ID }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId }, leaf: "limit" },
      { op: "clear_override", target: { region_id: regionId }, leaf: "variant" },
    ]);
    for (const op of resetOps) {
      assertValidWireOp(scopePlacementEdit(op, uIPlacementScope("web:regular")));
    }

    // An unknown/unregistered variant override is skipped rather than failing clearLeaf on the server.
    const unknownVariantSnap = makeSnapshot({
      withSecondEntry: true,
      variantChoices: HEADER_VARIANTS,
      headerRegularOverrides: [
        {
          region_id: regionId,
          scope: uIPlacementScope("web:regular"),
          order: [b, TASKS_ID],
          variant: uIPlacementVariantID("future-variant"),
        },
      ],
    });
    expect(
      buildResetRegionOps(
        regionId,
        unknownVariantSnap,
        uIPlacementScope("web:regular"),
        new Set([CONVERSATION_TASKS, "core/conversation.files"]),
      ),
    ).toEqual([
      { op: "clear_override", target: { region_id: regionId, id: b }, leaf: "order" },
      { op: "clear_override", target: { region_id: regionId, id: TASKS_ID }, leaf: "order" },
    ]);

    const adoptOps = buildAdoptEntryOps(snapshot, regionId, c, "pinned");
    expect(adoptOps).toEqual([
      {
        op: "adopt_recommendation",
        revision: snapshot.layout.revision,
        recommendation_digest: "digest-1",
        confirmed: [{ target: { region_id: regionId, id: c }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id: regionId, id: c }, visibility: "pinned" },
    ]);
    for (const op of [...ops, ...adoptOps, buildSetVariantOp(regionId, "compact")]) {
      assertValidWireOp(scopePlacementEdit(op, uIPlacementScope("web:regular")));
    }

    const headerDef = WORKBENCH_REGIONS.find((r) => r.id === "core/conversation.header")!;
    const resolved = resolveWorkbenchRegion(headerDef, snapshot, uIPlacementScope("web:regular"), "regular");
    const copyBatch = buildCopyScopeBatch(
      snapshot,
      [resolved],
      uIPlacementScope("web:regular"),
      uIPlacementScope("web:compact"),
    );
    expect(copyBatch.scope).toBe("web:compact");
    expect(copyBatch.operations.length).toBeGreaterThan(0);
    for (const op of copyBatch.operations) {
      assertValidWireOp(scopePlacementEdit(op, copyBatch.scope));
    }
  });
});

describe("InterfaceLayoutPage runtime behavior", () => {
  it("mounts the 1:1 preview across all scenes & form factors with zero network, storage, or pseudo-switch side effects", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    const setItemSpy = vi.spyOn(Storage.prototype, "setItem");
    vi.stubGlobal("fetch", fetchSpy);

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const pickScene = async (scene: string) => {
      await act(async () => {
        host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!.click();
      });
      await act(async () => {
        host.querySelector<HTMLButtonElement>(`[data-scene-btn="${scene}"]`)!.click();
      });
      await flush();
    };

    // Switch through every scene and form factor + Ghost X-Ray + in-canvas menus
    await pickScene("files");
    expect(host.querySelector('[data-testid="uil-real-file-sidepanel"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-sidebar"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-chat-header"]')).not.toBeNull();

    await pickScene("terminal");
    expect(host.querySelector('[data-testid="uil-preview-terminal"]')).not.toBeNull();

    await pickScene("inbox");
    expect(host.querySelector('[data-testid="uil-preview-inbox"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/inbox.detail-toolbar"]')).not.toBeNull();

    await pickScene("overview");
    expect(host.querySelector('[data-testid="uil-preview-overview"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/overview.header"]')).not.toBeNull();
    expect(host.querySelectorAll("[data-overview-preview-card]")).toHaveLength(4);

    await pickScene("tasks");
    expect(host.querySelector('[data-testid="uil-preview-tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/tasks.board-toolbar"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/tasks.detail-toolbar"]')).not.toBeNull();

    await pickScene("agents");
    expect(host.querySelector('[data-testid="uil-preview-agents"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.directory-actions"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.row-menu"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.history-actions"]')).not.toBeNull();

    await pickScene("new_agent");
    expect(host.querySelector('[data-testid="uil-preview-new-agent"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.launch-bar"]')).not.toBeNull();

    await pickScene("workspace_board");
    expect(host.querySelector('[data-testid="uil-preview-workspace-board"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.workspace-board-toolbar"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.worktree-actions"]')).not.toBeNull();

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click();
    });
    await pickScene("chat");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-show-hidden-toggle"]')!.click();
    });
    await flush();

    // Zero network requests, zero localStorage writes, zero pseudo module power switches!
    expect(fetchSpy).not.toHaveBeenCalled();
    expect(setItemSpy).not.toHaveBeenCalled();
    expect(host.querySelectorAll('[role="switch"]:not([data-testid="uil-advanced-toggle"])')).toHaveLength(0);
  });

  it("keeps identical header folding (ChatHeaderActions + overflow) at 54% zoom and 100% zoom via pre-scale logical width", async () => {
    await seedLivePlacements(makeSnapshot({ withSecondEntry: true }));
    installObservers(730, 760);

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const headerBefore = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    const canvas = host.querySelector<HTMLElement>('[data-testid="uil-canvas"]')!;
    expect(Number(canvas.dataset.zoom)).toBeLessThanOrEqual(74);
    const logicalBefore = headerBefore.dataset.logicalWidth;
    const exposedBefore = headerBefore.dataset.headerExposedIds;
    const overflowBefore = headerBefore.dataset.headerOverflowIds;
    expect(exposedBefore).toContain(CONVERSATION_TASKS);
    expect(host.querySelector(`[data-ui-placement="${CONVERSATION_TASKS}"]`)).not.toBeNull();

    // Zoom all the way up past 100% to the 200% ceiling (MAX_SCALE = 2.0)
    const zoomIn = host.querySelector<HTMLButtonElement>('[data-testid="uil-zoom-in"]')!;
    for (let i = 0; i < 20 && !zoomIn.disabled; i++) {
      await act(async () => zoomIn.click());
    }
    await flush();
    expect(canvas.dataset.zoom).toBe("200");
    expect(zoomIn.disabled).toBe(true);

    const headerAfter = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    expect(headerAfter.dataset.logicalWidth).toBe(logicalBefore);
    expect(headerAfter.dataset.headerExposedIds).toBe(exposedBefore);
    expect(headerAfter.dataset.headerOverflowIds).toBe(overflowBefore);
  });

  it("writes Option A per-client default scopes (web:regular / web:compact), supports explicit scope switch and Copy to scope", async () => {
    const { patches } = await seedLivePlacements(makeSnapshot({ withSecondEntry: true, variantChoices: HEADER_VARIANTS }));

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const scopeBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!;
    expect(scopeBtn.dataset.activeScope).toBe("web:regular");

    // 1. Default edit on Desktop writes to web:regular
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "set_visibility",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        visibility: "more",
      },
    ]);

    // 2. Switch preview viewport to Phone via Preview-Only section -> editingScope stays web:regular until user clicks explicit switch (#28869 Phase 12-4)
    await act(async () => scopeBtn.click());
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click();
    });
    await flush();
    expect(scopeBtn.dataset.activeScope).toBe("web:regular");
    const switchBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-switch-editing-scope-btn"]')!;
    expect(switchBtn.dataset.suggestedScope).toBe("web:compact");
    await act(async () => {
      switchBtn.click();
    });
    await flush();
    expect(scopeBtn.dataset.activeScope).toBe("web:compact");
    await act(async () => scopeBtn.click());
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:hidden"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations[0]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "web:compact", id: CONVERSATION_TASKS },
      visibility: "hidden",
    });

    // 3. Explicit scope switch to "global" writes scope: "global"
    await act(async () => scopeBtn.click());
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-option="global"]')!.click();
    });
    await flush();
    expect(scopeBtn.dataset.activeScope).toBe("global");

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:pinned"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(3);
    expect(patches[2].operations[0]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "global", id: CONVERSATION_TASKS },
      visibility: "pinned",
    });

    // 4. Copy to another scope ("web:compact") opens diff confirmation dialog before firing atomic PATCH (#28869 Phase 12-5)
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-copy-scope-trigger"]')!.click();
    });
    expect([...host.querySelectorAll<HTMLElement>("[data-copy-target]")].map((item) => item.dataset.copyTarget).sort()).toEqual([
      "android:compact", "android:regular", "compact", "harmony:compact", "harmony:regular", "ios:compact", "ios:regular",
      "regular", "web:compact", "web:regular",
    ]);
    expect(host.querySelector('[data-copy-target="android:regular"]')?.textContent).toBe("Android · All Large Screens");
    expect(host.querySelector('[data-copy-target="harmony:regular"]')?.textContent).toBe("HarmonyOS · All Large Screens");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-copy-target="web:compact"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(3);
    const confirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="uil-copy-diff-confirm"]')!;
    expect(confirmBtn).not.toBeNull();
    await act(async () => {
      confirmBtn.click();
    });
    await flush();
    expect(patches).toHaveLength(4);
    expect(patches[3].operations.length).toBeGreaterThan(0);
    for (const op of patches[3].operations) {
      if ("target" in op) expect(op.target.scope).toBe("web:compact");
    }
  });

  it("recovers without a reload when the assistant connects after the page, and says so while it is away", async () => {
    const reads = vi.fn();
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      if (!String(input).includes(PLACEMENTS_PATH)) return Response.json({});
      reads();
      return Response.json(makeSnapshot({ revision: "rev-1" }));
    }));
    setPairedToken("late-assistant");
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [], ui_placements_owner: OWNER });
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush();
    const banner = () => host.querySelector<HTMLElement>('[data-testid="uil-readonly-banner"]');
    const locked = () => host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)?.disabled;
    expect(banner()?.dataset.reason).toBe("owner_unavailable");
    expect(banner()?.textContent).toContain("Editing resumes by itself"); // first: the notice is one cut line
    expect(locked()).toBe(true);
    expect(reads).not.toHaveBeenCalled();

    await act(async () => { FakeSocket.last.push({ type: "features_changed", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER }); });
    await flush();
    expect(banner()).toBeNull();
    expect(locked()).toBe(false);
    expect(reads).toHaveBeenCalledTimes(1);

    await act(async () => { FakeSocket.last.push({ type: "features_changed", features: [], ui_placements_owner: OWNER }); });
    expect(banner()?.dataset.reason).toBe("owner_unavailable");
    expect(locked()).toBe(true);
  });

  it("handles legacy Hub (!ui_placements_v1), offline carrier (503), and 409 conflict without fake writes", async () => {
    // Legacy Hub without ui_placements_v1
    const legacyFetch = vi.fn((_input: RequestInfo | URL, _init?: RequestInit) => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", legacyFetch);
    setPairedToken("legacy-token");
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [] });
    await flush();

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const unsupportedBanner = host.querySelector<HTMLElement>('[data-testid="uil-readonly-banner"]');
    expect(unsupportedBanner?.dataset.reason).toBe("unsupported");
    expect(host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)?.disabled).toBe(true);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click();
    });
    expect(host.querySelector<HTMLButtonElement>('[data-testid="uil-copy-scope-trigger"]')?.disabled).toBe(true);
    expect(
      legacyFetch.mock.calls.filter(([u, init]) => String(u).includes(PLACEMENTS_PATH) || (init?.method && init.method !== "GET")),
    ).toHaveLength(0);

    // Carrier offline (503)
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        if (String(input).includes(PLACEMENTS_PATH)) {
          return Response.json({ code: "assistant_offline" }, { status: 503 });
        }
        return Response.json({});
      }),
    );
    setPairedToken("offline-token");
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await flush();

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();
    expect(host.querySelector<HTMLElement>('[data-testid="uil-readonly-banner"]')?.dataset.reason).toBe("owner_unavailable");

    // 409 Conflict refreshes latest state and displays conflict notice
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    const initial = makeSnapshot({ revision: "rev-1" });
    const latest = makeSnapshot({
      revision: "rev-9",
      headerRegularOverrides: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: uIPlacementScope("web:regular"),
          entries: [{ id: TASKS_ID, visibility: "hidden" }],
        },
      ],
    });
    const seeded = await seedLivePlacements(initial, () => {
      seeded.setCurrent(latest);
      return Response.json({ code: "revision_conflict" }, { status: 409 });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-vis-btn="${CONVERSATION_TASKS}:more"]`)!.click();
    });
    await flush();

    expect(host.querySelector('[data-testid="uil-conflict-banner"]')).not.toBeNull();
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("rev-9");
  });

  it.each([
    ["core/message.more", "core/message.publish-review", "more"],
    ["core/message.more", "core/message.send-to-parent", "pinned"],
    ["core/navigation.sidebar-agents", "core/navigation.sidebar-agents-mark-all-seen", "pinned"],
    ["core/tasks.detail-toolbar", "core/tasks.add-gate", "more"],
    ["core/tasks.detail-toolbar", "core/tasks.split", "more"],
    ["core/schedules.automation-toolbar", "core/schedules.usage-task-outcomes", "hidden"],
  ])("adopts only the selected action in %s and can reset %s", async (regionId, itemId, position) => {
    const id = uIPlacementID(itemId);
    const target = { scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID(regionId) };
    const bucket: UIPlacementBucket = {
      ...target, scope: uIPlacementScope("global"), entries: [{ id, visibility: "hidden", binding: { hosts: ["web"] } }],
    };
    const initial = makeSnapshot();
    initial.recommendation.baseline.push(bucket);
    const saved = makeSnapshot({ revision: "rev-2", headerRegularOverrides: [{ ...target, entries: [{ id, visibility: "hidden" }] }] });
    saved.recommendation = initial.recommendation;
    saved.layout.baseline.push({ ...bucket, scope: target.scope });
    const seeded = await seedLivePlacements(initial, () => {
      seeded.setCurrent(saved);
      return Response.json(saved);
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    const button = (mode: string) => host.querySelector<HTMLButtonElement>(`[data-vis-btn="${id}:${mode}"]`);
    expect(button(position)?.getAttribute("aria-pressed")).toBe("true");
    if (itemId === "core/message.publish-review") expect(button("pinned")).toBeNull();
    if (itemId === "core/message.send-to-parent") expect(button("more")).not.toBeNull();
    expect(seeded.patches).toHaveLength(0);
    await act(async () => button("hidden")!.click());
    await flush();
    expect(seeded.patches[0].operations).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { ...target, id }, leaf: "binding" }] },
      { op: "set_visibility", target: { ...target, id }, visibility: "hidden" },
    ]);
    expect(button("hidden")?.getAttribute("aria-pressed")).toBe("true");
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-feed-reset="${regionId}"]`)!.click());
    await flush();
    expect(seeded.patches[1].operations).toMatchObject([
      { op: "clear_override", target: { ...target, id }, leaf: "visibility" },
    ]);
  });

  it("adopts chat width only on regular Web and previews the saved header action", async () => {
    const initial = makeSnapshot({ headerLimit: null });
    const id = uIPlacementID(CONVERSATION_CHAT_WIDTH);
    const region = { scope: uIPlacementScope("web:regular"), region_id: uIPlacementRegionID("core/conversation.header") };
    const bucket: UIPlacementBucket = { ...region, entries: [{ id, visibility: "hidden", binding: { hosts: ["web"] } }] };
    initial.recommendation.baseline.push(bucket);
    const saved = makeSnapshot({
      revision: "rev-2",
      headerLimit: null,
      headerRegularOverrides: [{ ...region, entries: [{ id, visibility: "pinned" }] }],
    });
    saved.recommendation = initial.recommendation;
    saved.layout.baseline.push(bucket);
    const seeded = await seedLivePlacements(initial, () => {
      seeded.setCurrent(saved);
      return Response.json(saved);
    });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    const row = `[data-deck-row="${id}"]`;
    const preview = `[data-testid="uil-preview-chat-header"] [data-ui-placement="${id}"]:not([data-ui-ghost]) button`;
    expect(host.querySelector(row)?.getAttribute("data-entry-source")).toBe("adoptable");
    expect(host.querySelector(`[data-vis-btn="${id}:hidden"]`)?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector(preview)).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-vis-btn="${id}:pinned"]`)!.click());
    await flush();
    expect(seeded.patches[0].operations).toMatchObject([
      { op: "adopt_recommendation", confirmed: [{ target: { ...region, id }, leaf: "binding" }] },
      { op: "set_visibility", target: { ...region, id }, visibility: "pinned" },
    ]);
    expect(host.querySelector(preview)?.getAttribute("aria-label")).toBe("Chat width");
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click());
    await flush();
    expect(host.querySelector(preview)).toBeNull();
    expect(host.querySelector(row)).toBeNull();

    // When a limit of 4 is configured on regular Web (which already has 5 pinned defaults ahead of it),
    // the pinned Chat width action spills into More and remains reachable from the header More menu.
    const limitedSaved = makeSnapshot({
      revision: "rev-3",
      headerLimit: 4,
      headerRegularOverrides: [{ ...region, entries: [{ id, visibility: "pinned" }] }],
    });
    limitedSaved.recommendation.baseline.push(bucket);
    limitedSaved.layout.baseline.push(bucket);
    act(() => root.unmount());
    resetStore();
    root = createRoot(host);
    await seedLivePlacements(limitedSaved);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    const limitedHeader = host.querySelector<HTMLElement>('[data-testid="uil-preview-chat-header"]')!;
    expect(host.querySelector(preview)).toBeNull();
    expect(limitedHeader.dataset.headerOverflowIds?.split(",")).toContain(CONVERSATION_CHAT_WIDTH);
    const moreBtn = limitedHeader.querySelector<HTMLButtonElement>('[data-ui-placement="protected/header.more"] button')!;
    await act(async () => moreBtn.click());
    const moreLabels = [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].map((el) => el.textContent);
    expect(moreLabels).toContain("Chat width");
  });

  it("manages fixed header actions and overflow items from the layout page", async () => {
    const actionId = uIPlacementID("core/conversation.team");
    const overflowId = uIPlacementID("core/conversation.mark-read");
    const actionRegion = {
      scope: uIPlacementScope("web:regular"),
      region_id: uIPlacementRegionID("core/conversation.header-actions"),
    };
    const overflowRegion = {
      scope: uIPlacementScope("web:regular"),
      region_id: uIPlacementRegionID("core/conversation.header-overflow"),
    };
    const initial = makeSnapshot();
    initial.recommendation.baseline.push(
      { ...actionRegion, entries: [{ id: actionId, visibility: "hidden", binding: { hosts: ["web"] } }] },
      { ...overflowRegion, entries: [{ id: overflowId, visibility: "more", binding: { hosts: ["web"] } }] },
    );
    const seeded = await seedLivePlacements(initial);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();

    const actionRow = host.querySelector<HTMLElement>(`[data-deck-row="${actionId}"]`);
    const overflowRow = host.querySelector<HTMLElement>(`[data-deck-row="${overflowId}"]`);
    expect(actionRow).not.toBeNull();
    expect(overflowRow).not.toBeNull();
    expect(actionRow?.getAttribute("data-entry-source")).toBe("adoptable");
    expect(overflowRow?.getAttribute("data-entry-source")).toBe("adoptable");

    await act(async () => host.querySelector<HTMLButtonElement>(`[data-vis-btn="${actionId}:pinned"]`)!.click());
    await flush();
    expect(seeded.patches[0]?.operations).toMatchObject([
      { op: "adopt_recommendation", confirmed: expect.any(Array) },
      { op: "set_visibility", target: { ...actionRegion, id: actionId }, visibility: "pinned" },
    ]);

    await act(async () => host.querySelector<HTMLButtonElement>(`[data-vis-btn="${overflowId}:hidden"]`)!.click());
    await flush();
    expect(seeded.patches.at(-1)?.operations).toContainEqual({
      op: "set_visibility",
      target: { ...overflowRegion, id: overflowId },
      visibility: "hidden",
    });
  });

  it("supports adoptable recommendations, keyboard ArrowDown reorder, and real sidebar-pages.ts grouped nav with zero double write", async () => {
    const { patches } = await seedLivePlacements(makeSnapshot({ withSecondEntry: true, withAdoptableShare: true }));

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    // Adoptable entry with visible recommendation keeps real runtime visibility (not falsely tagged default-hidden)
    // and emits adopt_recommendation + set_visibility in one atomic PATCH on first edit.
    const shareRow = host.querySelector<HTMLElement>('[data-deck-row="core/conversation.share"]')!;
    expect(shareRow.dataset.entrySource).toBe("adoptable");
    expect(host.querySelector('[data-default-hidden-badge="core/conversation.share"]')).toBeNull();
    expect(
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/conversation.share:more"]')?.getAttribute("aria-pressed"),
    ).toBe("true");
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-vis-btn="core/conversation.share:pinned"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations[0]).toMatchObject({
      op: "adopt_recommendation",
      recommendation_digest: "digest-1",
    });
    expect(patches[0].operations[1]).toEqual({
      op: "set_visibility",
      target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.share" },
      visibility: "pinned",
    });

    // Keyboard ArrowDown on drag handle emits anchored move_before
    const tasksRow = host.querySelector<HTMLElement>(`[data-deck-row="${CONVERSATION_TASKS}"]`)!;
    const dragHandle = tasksRow.querySelector<HTMLButtonElement>(".uil-drag-handle")!;
    expect(dragHandle.disabled).toBe(false);
    await act(async () => {
      dragHandle.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations).toEqual([
      {
        op: "move_before",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.files" },
        before_id: CONVERSATION_TASKS,
      },
    ]);

    // Real sidebar-pages.ts grouped navigation: create group, move page, delete group -> zero PATCHes to /navigation/placements
    const patchCountBeforeNav = patches.length;
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-new-group-btn"]')!.click();
    });
    await flush();
    const input = host.querySelector<HTMLInputElement>('[data-testid="uil-new-group-input"]')!;
    const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
    await act(async () => {
      setter.call(input, "Reading");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      host.querySelector<HTMLFormElement>('[data-testid="uil-new-group-form"]')!.dispatchEvent(
        new Event("submit", { bubbles: true, cancelable: true }),
      );
    });
    await flush();

    const createdGroups = getSidebarPrefs().groups ?? [];
    expect(createdGroups.some((g) => g.title === "Reading")).toBe(true);
    const createdId = createdGroups.find((g) => g.title === "Reading")!.id;

    // Move "kb" page into newly created group via dropdown
    const kbSelect = host.querySelector<HTMLSelectElement>('[data-group-select="kb"]')!;
    await act(async () => {
      kbSelect.value = createdId;
      kbSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(getSidebarPrefs().assign?.kb).toBe(createdId);

    // Delete custom group -> returns "kb" to default
    await act(async () => {
      host.querySelector<HTMLButtonElement>(`[data-delete-group="${createdId}"]`)!.click();
    });
    await flush();
    expect(getSidebarPrefs().groups?.some((g) => g.id === createdId)).toBeFalsy();
    expect(getSidebarPrefs().assign?.kb).toBeUndefined();
    expect(patches).toHaveLength(patchCountBeforeNav);
  });

  it("supports non-fullscreen Feed filters, fullscreen Figma portal + 340px inspector + Escape, FloatBar portal, and SettingsV2Shell return banner", async () => {
    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify(["home", "inbox", "kb", "settings"]));
    setRoster({
      default: "m-owner",
      managers: [{ id: "m-owner", name: "Nova", online: true, builtin: true } as Manager],
    });
    setRosterDefault("m-owner");
    chooseManager(null);

    await seedLivePlacements(makeSnapshot({ withSecondEntry: true }));
    const navigated: Array<{ category: string; sourceLabel?: string }> = [];

    await act(async () => {
      root.render(
        <InterfaceLayoutPage
          onNavigate={(route, opts) => {
            navigated.push({ category: route.category, sourceLabel: opts?.returnToLayout?.sourceLabel });
          }}
        />,
      );
    });
    await flush();

    // Non-fullscreen Feed shows all enabled public regions + 1 assistant-private Saved Prompts region;
    // the 4 module-only regions (online-meetings/recording, health-starter/health,
    // direction-okr/task-workspace, meeting-auto-join/lark) stay hidden when their modules are not registered/enabled.
    // composer.trailing-actions stays visible because the quota ring has no module dependency.
    // Filter to "agents" narrows to 6 regions, and "workspace" narrows to 22 enabled regions.
    expect(host.querySelectorAll("[data-feed-slot]")).toHaveLength(WORKBENCH_REGIONS.length - 4 + 1);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="agents"]')!.click();
    });
    await flush();
    expect(host.querySelectorAll("[data-feed-slot]")).toHaveLength(6);
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-feed-filter="workspace"]')!.click();
    });
    await flush();
    expect(host.querySelectorAll("[data-feed-slot]")).toHaveLength(23);

    // Expand "More" (collapsed by default to match real Sidebar 1:1), then click nav:kb -> opens Notion 36px FloatBar portaled to document.body
    const moreToggle1 = host.querySelector<HTMLButtonElement>('[data-preview-more-toggle="true"]');
    if (moreToggle1) {
      await act(async () => moreToggle1.click());
      await flush();
    }
    const kbNavBtn = host.querySelector<HTMLButtonElement>('[data-ui-placement="nav:kb"]')!;
    await act(async () => kbNavBtn.click());
    await flush();
    const floatBar = document.body.querySelector<HTMLElement>('[data-uil-float-bar="true"]');
    expect(floatBar).not.toBeNull();
    const jumpBtn = floatBar!.querySelector<HTMLButtonElement>('[data-testid="uil-popover-jump"]')!;
    expect(jumpBtn.textContent).toContain("Nova");
    await act(async () => jumpBtn.click());
    await flush();
    expect(navigated).toEqual([
      expect.objectContaining({ category: "knowledge" }),
    ]);

    // Enter Fullscreen Figma workbench -> portaled to document.body with 340px inspector, toggle inspector, Escape exits
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-uil-fullscreen="true"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="uil-control-deck"]')).not.toBeNull();

    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="uil-inspector-toggle"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-control-deck"]')).toBeNull();

    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.body.querySelector('[data-uil-fullscreen="true"]')).toBeNull();

    // Verify SettingsV2Shell renders return-to-layout banner when jumping to a named management setting
    act(() => root.unmount());
    root = createRoot(host);
    history.replaceState(null, "", "/settings?tab=interface-layout");
    await act(async () => {
      root.render(
        <Suspense fallback={null}>
          <SettingsV2Shell onToggleSidebar={() => {}} />
        </Suspense>,
      );
    });
    await act(async () => vi.dynamicImportSettled());
    await flush();

    const knowledgeJump = host.querySelector<HTMLButtonElement>('[data-jump-setting="knowledge"]')!;
    await act(async () => knowledgeJump.click());
    await flush();
    const returnBanner = host.querySelector<HTMLElement>("[data-layout-return-banner]");
    expect(returnBanner).not.toBeNull();
    await act(async () => {
      returnBanner!.querySelector("button")!.click();
    });
    await flush();
    expect(location.search).toBe("?tab=interface-layout");
  });

  it("emits valid per-entry order clear_override ops when resetting a reordered region from the UI", async () => {
    const regionId = uIPlacementRegionID("core/conversation.header");
    const filesId = uIPlacementID("core/conversation.files");
    const { patches } = await seedLivePlacements(
      makeSnapshot({
        withSecondEntry: true,
        variantChoices: HEADER_VARIANTS,
        headerRegularOverrides: [
          {
            region_id: regionId,
            scope: uIPlacementScope("web:regular"),
            entries: [{ id: TASKS_ID, visibility: "more" }],
            order: [filesId, TASKS_ID],
            limit: 2,
            variant: uIPlacementVariantID("compact"),
          },
        ],
      }),
    );

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const resetBtn = host.querySelector<HTMLButtonElement>('[data-feed-reset="core/conversation.header"]')!;
    expect(resetBtn.disabled).toBe(false);
    await act(async () => resetBtn.click());
    await flush();

    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        leaf: "visibility",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.files" },
        leaf: "order",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        leaf: "order",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        leaf: "limit",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        leaf: "variant",
      },
    ]);
    for (const op of patches[0].operations) {
      assertValidWireOp(op);
    }
  });

  it("manages assistant-private Saved Prompt placements with clear private ownership, same-transaction adoption, per-entry order reset, assistant isolation, and named Saved Prompts jump", async () => {
    setRosterDefault("m-alpha");
    setRoster({
      default: "m-alpha",
      managers: [
        { id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true } as Manager,
        { id: "m-beta", name: "Atlas", online: true, ui_placements_v1: true } as Manager,
      ],
    });
    setPairedToken("private-workbench-token");

    const sp1 = savedPromptPlacementID("sp1");
    const sp2 = savedPromptPlacementID("sp2");
    const spB = savedPromptPlacementID("spb");

    let alphaState: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-rev-1"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "priv-digest-alpha",
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [
              { id: sp1, binding: { hosts: ["web"] }, visibility: "more" },
              { id: sp2, binding: { hosts: ["web"] }, visibility: "more" },
            ],
          },
        ],
      },
    };
    const betaState: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-beta") },
        revision: uIPlacementRevision("priv-beta-1"),
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: spB, binding: { hosts: ["web"] }, visibility: "more" }],
          },
        ],
        overrides: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("web:regular"),
            entries: [{ id: spB, visibility: "pinned" }],
          },
        ],
      },
      recommendation: {
        digest: "priv-digest-beta",
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: spB, binding: { hosts: ["web"] }, visibility: "more" }],
          },
        ],
      },
    };

    const publicPatches: UIPlacementPatch[] = [];
    const privatePatches: { path: string; body: UIPlacementPatch }[] = [];
    const publicSnap = makeSnapshot();

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname === "/api/v1/managers") {
          return Response.json({
            default: "m-alpha",
            managers: [
              { id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true },
              { id: "m-beta", name: "Atlas", online: true, ui_placements_v1: true },
            ],
          });
        }
        if (pathname === PLACEMENTS_PATH) {
          if (init?.method === "PATCH") {
            publicPatches.push(JSON.parse(String(init.body)) as UIPlacementPatch);
          }
          return Response.json(publicSnap);
        }
        if (pathname === "/api/v1/managers/m-alpha/navigation/placements") {
          if (init?.method === "PATCH") {
            const body = JSON.parse(String(init.body)) as UIPlacementPatch;
            privatePatches.push({ path: pathname, body });
            alphaState = {
              ...alphaState,
              layout: {
                ...alphaState.layout,
                revision: uIPlacementRevision(`priv-rev-${privatePatches.length + 1}`),
                baseline: alphaState.recommendation.baseline,
                overrides: body.operations.some((o) => o.op === "clear_override")
                  ? []
                  : [
                      {
                        region_id: COMPOSER_SAVED_PROMPTS_REGION,
                        scope: uIPlacementScope("web:regular"),
                        entries: [{ id: sp1, visibility: "pinned" }],
                        order: [sp2, sp1],
                      },
                    ],
              },
            };
            return Response.json({ layout: alphaState.layout });
          }
          return Response.json(alphaState);
        }
        if (pathname === "/api/v1/managers/m-beta/navigation/placements") {
          return Response.json(betaState);
        }
        if (pathname === "/api/v1/assistant/saved-prompts") {
          const mgr = new Headers(init?.headers).get("X-Persona-Manager") || "m-alpha";
          return Response.json({
            prompts:
              mgr === "m-beta"
                ? [{ id: "spb", name: "atlas-notes", text: "Summarize Atlas notes." }]
                : [
                    { id: "sp1", name: "review", text: "Review diff carefully." },
                    { id: "sp2", name: "standup", text: "Draft daily standup." },
                  ],
          });
        }
        return Response.json({});
      }),
    );

    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await flush(10);

    const navigated: { category: string; anchor?: string; sourceLabel?: string }[] = [];
    await act(async () => {
      root.render(
        <InterfaceLayoutPage
          onNavigate={(route, opts) => {
            navigated.push({ category: route.category, anchor: route.anchor, sourceLabel: opts?.returnToLayout?.sourceLabel });
          }}
        />,
      );
    });
    await flush(14);

    // Clearly labeled as Nova's private layout with zero pseudo switches
    const section = host.querySelector<HTMLElement>('[data-testid="uil-private-saved-prompts-section"]');
    expect(section).not.toBeNull();
    expect(section!.querySelector('[data-owner-kind="assistant_private"]')).not.toBeNull();
    expect(section!.querySelector('[data-testid="uil-private-owner-badge"]')?.textContent).toContain("Nova");
    expect(section!.querySelectorAll('[role="switch"]')).toHaveLength(0);
    expect(section!.textContent).toContain("/review");
    expect(section!.textContent).toContain("/standup");

    // Named management link navigates to Skills -> saved-prompts
    const manageBtn = section!.querySelector<HTMLButtonElement>('[data-testid="uil-manage-saved-prompts"]')!;
    expect(manageBtn.textContent).toContain("Nova");
    await act(async () => manageBtn.click());
    await flush();
    expect(navigated).toEqual([
      expect.objectContaining({ category: "skills", anchor: "saved-prompts" }),
    ]);

    // First edit on unadopted prompt sends adopt_recommendation + set_visibility in ONE private PATCH (Option A web:regular)
    const pinBtn = section!.querySelector<HTMLButtonElement>(`[data-vis-btn="${sp1}:pinned"]`)!;
    await act(async () => pinBtn.click());
    await flush(10);
    expect(publicPatches).toHaveLength(0);
    expect(privatePatches).toHaveLength(1);
    expect(privatePatches[0].path).toBe("/api/v1/managers/m-alpha/navigation/placements");
    expect(privatePatches[0].body.owner.kind).toBe("assistant_private");
    expect(privatePatches[0].body.operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: "priv-rev-1",
        recommendation_digest: "priv-digest-alpha",
        confirmed: [{ target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "binding" }],
      },
      { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, visibility: "pinned" },
    ]);
    for (const op of privatePatches[0].body.operations) assertValidWireOp(op);

    // Preview reflects pinned Saved Prompt chip; clicking the strip opens Region Quick-Edit Popover for private Saved Prompts
    const promptStrip = host.querySelector<HTMLElement>('[data-testid="uil-preview-saved-prompts"]')!;
    expect(promptStrip.textContent).toContain("review");
    await act(async () => promptStrip.click());
    await flush();
    const privatePop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(privatePop).not.toBeNull();
    expect(privatePop.dataset.popoverRegion).toBe(COMPOSER_SAVED_PROMPTS_REGION);
    expect(privatePop.querySelector<HTMLButtonElement>('[data-testid="uil-region-popover-reset"]')?.disabled).toBe(false);
    await act(async () => {
      privatePop.querySelector<HTMLButtonElement>(`[data-rpop-vis="${sp1}:hidden"]`)!.click();
    });
    await flush(10);
    expect(publicPatches).toHaveLength(0);
    expect(privatePatches).toHaveLength(2);
    expect(privatePatches[1].body.operations).toEqual([
      { op: "set_visibility", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, visibility: "hidden" },
    ]);

    // Reset clears both visibility and per-entry order overrides directly from the popover Reset button
    await act(async () => {
      privatePop.querySelector<HTMLButtonElement>('[data-testid="uil-region-popover-reset"]')!.click();
    });
    await flush(10);
    expect(privatePatches).toHaveLength(3);
    expect(privatePatches[2].body.operations).toEqual([
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "visibility" },
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp2 }, leaf: "order" },
      { op: "clear_override", target: { region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: "web:regular", id: sp1 }, leaf: "order" },
    ]);
    for (const op of privatePatches[2].body.operations) assertValidWireOp(op);

    // Switching active assistant to Atlas updates the private section cleanly with zero Nova bleed
    await act(async () => { chooseManager("m-beta"); });
    await flush(14);
    expect(section!.querySelector('[data-testid="uil-private-owner-badge"]')?.textContent).toContain("Atlas");
    expect(section!.textContent).toContain("/atlas-notes");
    expect(section!.textContent).not.toContain("/review");
  });

  it("handles private 503 offline, 409 conflict banner, and skips lazy saved-prompts fetch when assistant has zero prompts", async () => {
    setRosterDefault("m-alpha");
    setPairedToken("private-degrade-token");
    const requested: string[] = [];
    const sp1 = savedPromptPlacementID("sp1");
    const emptyPrivate: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-empty-1"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "priv-empty-digest",
        baseline: [{ region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: uIPlacementScope("global"), entries: [] }],
      },
    };
    let mode: "empty" | "offline" | "conflict" = "empty";
    const populatedPrivate: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-pop-1"),
        baseline: [{
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [{ id: sp1, binding: { hosts: ["web"] }, visibility: "more" }],
        }],
        overrides: [],
      },
      recommendation: {
        digest: "priv-pop-digest",
        baseline: [{
          region_id: COMPOSER_SAVED_PROMPTS_REGION,
          scope: uIPlacementScope("global"),
          entries: [{ id: sp1, binding: { hosts: ["web"] }, visibility: "more" }],
        }],
      },
    };

    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const pathname = new URL(String(input), window.location.origin).pathname;
      requested.push(`${init?.method ?? "GET"} ${pathname}`);
      if (pathname === "/api/v1/managers") {
        return Response.json({ default: "m-alpha", managers: [{ id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true }] });
      }
      if (pathname === PLACEMENTS_PATH) return Response.json(makeSnapshot());
      if (pathname === "/api/v1/managers/m-alpha/navigation/placements") {
        if (mode === "offline") return Response.json({ code: "assistant_offline" }, { status: 503 });
        if (mode === "conflict") {
          if (init?.method === "PATCH") return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
          return Response.json({
            ...populatedPrivate,
            layout: {
              ...populatedPrivate.layout,
              revision: uIPlacementRevision("priv-pop-2"),
              overrides: [{ region_id: COMPOSER_SAVED_PROMPTS_REGION, scope: uIPlacementScope("web:regular"), entries: [{ id: sp1, visibility: "hidden" }] }],
            },
          });
        }
        return Response.json(emptyPrivate);
      }
      if (pathname === "/api/v1/assistant/saved-prompts") {
        return Response.json({ prompts: [{ id: "sp1", name: "review", text: "Review diff." }] });
      }
      return Response.json({});
    }));

    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush(12);

    // 0 saved prompts -> empty state rendered and `/assistant/saved-prompts` never fetched
    expect(host.querySelector('[data-testid="uil-private-saved-prompts-empty"]')).not.toBeNull();
    expect(requested.some((r) => r.includes("/assistant/saved-prompts"))).toBe(false);

    // 503 offline -> private read-only banner shown
    mode = "offline";
    await act(async () => {
      FakeSocket.last.push({
        type: "ui_placements_changed",
        manager: "m-alpha",
        owner: emptyPrivate.layout.owner,
        revision: "priv-offline",
        scopes: ["web:regular"],
      });
    });
    await flush(12);
    expect(host.querySelector<HTMLElement>('[data-testid="uil-private-readonly-banner"]')?.dataset.reason).toBe("owner_unavailable");

    // Reconnect with populated state, trigger 409 conflict on visibility edit -> conflict banner shown
    mode = "conflict";
    act(() => root.unmount());
    root = createRoot(host);
    resetStore();
    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush(14);
    const pinBtn = host.querySelector<HTMLButtonElement>(`[data-vis-btn="${sp1}:pinned"]`)!;
    expect(pinBtn).not.toBeNull();
    await act(async () => pinBtn.click());
    await flush(12);
    expect(host.querySelector('[data-testid="uil-private-conflict-banner"]')).not.toBeNull();
  });

  it("edits Overview built-in cards exclusively through overview-cards.ts with zero ui_placements double writes and preserves unedited entries", async () => {
    const savedHistory: OverviewEntry[][] = [];
    onOverviewSaved((next) => savedHistory.push(next));

    const { patches } = await seedLivePlacements(makeSnapshot({ withSecondEntry: true }));
    // Pre-seed unedited extension card (with custom full span) and a future unknown section under the active sign-in scope.
    adoptOverview([
      { extension: "ext-alpha", id: "summary", span: "full" },
      { section: "computers" },
      { section: "tokens" },
      { section: "knowledge" },
      { section: "persona" },
      { section: "future_widget" },
    ]);
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const overviewCard = host.querySelector<HTMLElement>('[data-feed-slot="core/overview.cards-and-sections"]')!;
    expect(overviewCard).not.toBeNull();

    // Hide Tokens card -> writes ONLY to overview-cards.ts, zero ui_placements PATCHes, preserves extension card & unknown section.
    await act(async () => {
      overviewCard.querySelector<HTMLButtonElement>('[data-vis-btn="core/overview.tokens:hidden"]')!.click();
    });
    await flush();

    expect(patches).toHaveLength(0);
    expect(savedHistory).toHaveLength(1);
    expect(getOverviewPrefs()).toEqual([
      { extension: "ext-alpha", id: "summary", span: "full" },
      { section: "computers" },
      { section: "tokens", hidden: true },
      { section: "knowledge" },
      { section: "persona" },
      { section: "future_widget" },
    ]);

    // Preview switches to Overview scene automatically and hides Tokens while keeping 3 visible cards.
    expect(host.querySelector('[data-testid="uil-preview-overview"]')).not.toBeNull();
    expect([...host.querySelectorAll<HTMLElement>("[data-overview-preview-card]")].map((el) => el.dataset.overviewPreviewCard)).toEqual([
      "core/overview.computers",
      "core/overview.knowledge",
      "core/overview.persona",
    ]);

    // Keyboard ArrowUp on Persona moves it ahead of Knowledge with zero ui_placements writes.
    const personaRow = overviewCard.querySelector<HTMLElement>('[data-deck-row="core/overview.persona"]')!;
    const dragBtn = personaRow.querySelector<HTMLButtonElement>(".uil-drag-handle")!;
    await act(async () => {
      dragBtn.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowUp", bubbles: true }));
    });
    await flush();

    expect(patches).toHaveLength(0);
    expect(savedHistory).toHaveLength(2);
    // `overview-edit.ts` keeps unknown entries anchored right after the entry they followed (`persona`).
    expect(getOverviewPrefs()).toEqual([
      { extension: "ext-alpha", id: "summary", span: "full" },
      { section: "computers" },
      { section: "tokens", hidden: true },
      { section: "persona" },
      { section: "future_widget" },
      { section: "knowledge" },
    ]);
    expect([...host.querySelectorAll<HTMLElement>("[data-overview-preview-card]")].map((el) => el.dataset.overviewPreviewCard)).toEqual([
      "core/overview.computers",
      "core/overview.persona",
      "core/overview.knowledge",
    ]);

    // Copy to scope must NEVER write `core/overview.cards-and-sections` into ui_placements.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-copy-scope-trigger"]')!.click();
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-copy-target="web:compact"]')!.click();
    });
    await flush();
    const copyConfirmBtn = document.querySelector<HTMLButtonElement>('[data-testid="uil-copy-diff-confirm"]');
    if (copyConfirmBtn && !copyConfirmBtn.disabled) {
      await act(async () => copyConfirmBtn.click());
      await flush();
    } else {
      const cancelBtn = document.querySelector<HTMLButtonElement>('[data-testid="uil-copy-diff-cancel"]');
      if (cancelBtn) await act(async () => cancelBtn.click());
      await flush();
    }
    for (const patch of patches) {
      for (const op of patch.operations) {
        if ("target" in op) {
          expect(op.target.region_id).not.toBe("core/overview.cards-and-sections");
        }
      }
    }

    // Reset Overview Cards restores all 4 built-in cards to default order & visible while keeping unedited entries.
    const patchesBeforeReset = patches.length;
    const resetBtn = overviewCard.querySelector<HTMLButtonElement>('[data-feed-reset="core/overview.cards-and-sections"]')!;
    expect(resetBtn.disabled).toBe(false);
    await act(async () => resetBtn.click());
    await flush();

    expect(patches).toHaveLength(patchesBeforeReset);
    expect(getOverviewPrefs()).toEqual([
      { extension: "ext-alpha", id: "summary", span: "full" },
      { section: "future_widget" },
    ]);
    expect([...host.querySelectorAll<HTMLElement>("[data-overview-preview-card]")].map((el) => el.dataset.overviewPreviewCard)).toEqual([
      "core/overview.computers",
      "core/overview.tokens",
      "core/overview.knowledge",
      "core/overview.persona",
    ]);
  });

  it("lists, previews, and edits core/navigation.sidebar-conversation-menu live in Settings v2", async () => {
    const base = makeSnapshot({ withSecondEntry: true });
    const convMenuRegion = uIPlacementRegionID("core/navigation.sidebar-conversation-menu");
    const convMenuEntries = [
      "core/navigation.conversation-group",
      "core/navigation.conversation-mark-read",
      "core/navigation.conversation-compact",
      "core/navigation.conversation-clear",
      "core/navigation.conversation-new-main",
      "core/navigation.conversation-move-direction",
      "core/navigation.conversation-rename",
      "core/navigation.conversation-archive",
      "core/navigation.conversation-copy-id",
      "core/navigation.conversation-delete",
    ].map((id) => ({
      id: uIPlacementID(id),
      visibility: "more" as const,
      binding: { hosts: ["web"] as ("web")[] },
    }));
    const snap: PublicPlacements = {
      layout: {
        ...base.layout,
        baseline: [
          ...base.layout.baseline,
          { region_id: convMenuRegion, scope: uIPlacementScope("global"), entries: convMenuEntries },
        ],
      },
      recommendation: {
        ...base.recommendation,
        baseline: [
          ...base.recommendation.baseline,
          { region_id: convMenuRegion, scope: uIPlacementScope("global"), entries: convMenuEntries },
        ],
      },
    };

    const { patches } = await seedLivePlacements(snap);
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const menuCard = host.querySelector<HTMLElement>('[data-feed-slot="core/navigation.sidebar-conversation-menu"]')!;
    expect(menuCard).not.toBeNull();
    expect(menuCard.querySelectorAll("[data-deck-row]")).toHaveLength(10);

    // Clicking Locate opens the live sidebar conversation menu overlay inside the 1:1 preview.
    await act(async () => {
      menuCard.querySelector<HTMLButtonElement>('[data-feed-locate="core/navigation.sidebar-conversation-menu"]')!.click();
    });
    await flush();
    expect(host.querySelector('[data-testid="uil-preview-conv-menu"]')).not.toBeNull();

    // Hiding Archive sends a valid set_visibility PATCH scoped to web:regular.
    await act(async () => {
      menuCard.querySelector<HTMLButtonElement>('[data-vis-btn="core/navigation.conversation-archive:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "set_visibility",
        target: {
          region_id: "core/navigation.sidebar-conversation-menu",
          scope: "web:regular",
          id: "core/navigation.conversation-archive",
        },
        visibility: "hidden",
      },
    ]);
    assertValidWireOp(patches[0].operations[0]!);
  });

  it("shows automatic placement for a bundled header with no accepted actions or limit", async () => {
    const snapshot = makeSnapshot();
    snapshot.layout.baseline = [];
    await seedLivePlacements(snapshot);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    const card = host.querySelector<HTMLElement>('[data-feed-slot="core/conversation.header"]')!;
    expect(card.querySelector("[data-limit-value]")?.textContent).toBe("Automatic");
    expect(card.querySelector("[data-limit-step]:enabled")).toBeNull();
  });

  const headerRegion = "core/conversation.header";
  const sidebarRegion = "core/navigation.sidebar-conversations";
  const tabsRegion = "core/navigation.mobile-tab-bar";
  const footerRegion = "core/message.footer";
  const composerStatusRegion = "core/composer.status-bar";
  it.each([
    [footerRegion, undefined, "Unlimited", 19, undefined],
    [footerRegion, 19, "19", 18, "unlimited"],
    [footerRegion, 0, "All → More (0)", undefined, 1],
    [composerStatusRegion, undefined, "Unlimited", 3, undefined],
    [composerStatusRegion, 3, "3", 2, "unlimited"],
    [composerStatusRegion, 0, "0", undefined, 1],
  ] as const)(
    "steps newly configured %s from limit %s including clear-to-unlimited", async (region, limit, label, lower, higher) => {
      const snapshot = makeSnapshot({ withSecondEntry: true });
      const bucket: UIPlacementBucket = {
        region_id: uIPlacementRegionID(region), scope: uIPlacementScope("web:regular"), limit,
        entries: [
          { id: uIPlacementID(region === footerRegion ? "core/message.copy" : "core/composer.status-source"), visibility: "pinned", binding: { hosts: ["web"] } },
        ],
      };
      snapshot.layout.baseline.push(bucket);
      snapshot.recommendation.baseline.push(bucket);
      const { patches } = await seedLivePlacements(snapshot);
      await act(async () => root.render(<InterfaceLayoutPage />));
      await flush();
      const card = host.querySelector<HTMLElement>(`[data-feed-slot="${region}"]`)
        ?? host.querySelector<HTMLElement>('[data-feed-slot="core/composer.actions"]')!;
      const value = card.querySelector<HTMLElement>(`[data-limit-region="${region}"]`);
      expect(value?.textContent).toBe(label);
      const stepperRoot = value!.closest<HTMLElement>(".uil-stepper")!;
      for (const [step, expected] of [["inc", higher], ["dec", lower]] as const) {
        const button = stepperRoot.querySelector<HTMLButtonElement>(`[data-limit-step="${step}"]`);
        expect(button?.disabled).toBe(expected === undefined);
        if (expected === undefined) continue;
        await act(async () => button!.click());
        await flush();
        expect(patches.at(-1)?.operations).toEqual([
          expected === "unlimited"
            ? { op: "clear_override", target: { region_id: region, scope: "web:regular" }, leaf: "limit" }
            : { op: "set_limit", target: { region_id: region, scope: "web:regular" }, limit: expected },
        ]);
      }
    },
  );

  it.each([
    [sidebarRegion, 3, "3", undefined, 5],
    [sidebarRegion, 10, "10", 8, 12],
    [sidebarRegion, 12, "12", 8, 0],
    [sidebarRegion, 20, "20", 12, 0],
    [sidebarRegion, 0, "All", 12, undefined],
    [headerRegion, 0, "All → More (0)", undefined, 2],
    [headerRegion, 1, "1", 0, 2],
    [headerRegion, 3, "3", 2, 4],
    [headerRegion, 6, "6", 5, undefined],
    [headerRegion, 9, "9", 6, undefined],
    [headerRegion, undefined, "Unlimited", 6, undefined],
    [tabsRegion, 0, "Unlimited", 5, undefined],
  ] as const)(
    "steps through %s from limit %s in catalog order in both editors", async (region, limit, label, lower, higher) => {
      const snapshot = makeSnapshot({ withSecondEntry: true });
      if (region === headerRegion) {
        snapshot.layout.baseline[0]!.limit = limit;
      } else {
        const bucket: UIPlacementBucket = region === sidebarRegion ? sidebarConversationBucket(limit) : {
          region_id: uIPlacementRegionID(region), scope: uIPlacementScope("compact"), limit,
          entries: [{ id: uIPlacementID("core/navigation.phone-messages"), visibility: "pinned", binding: { hosts: ["web"] } }],
        };
        snapshot.layout.baseline.push(bucket);
        snapshot.recommendation.baseline.push(bucket);
      }
      const { patches } = await seedLivePlacements(snapshot);
      await act(async () => root.render(<InterfaceLayoutPage />));
      await flush();
      if (region === tabsRegion) {
        await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click());
        await act(async () => host.querySelector<HTMLButtonElement>('[data-form-btn="compact"]')!.click());
        await flush();
        await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-switch-editing-scope-btn"]')!.click());
        await flush();
      }
      const card = host.querySelector<HTMLElement>(`[data-feed-slot="${region}"]`)!;
      expect(card.querySelector("[data-limit-value]")?.textContent).toBe(label);
      await act(async () => host.querySelector<HTMLElement>(`[data-uil-slot="${region}"]`)!.click());
      await flush();
      expect(document.querySelector("[data-rpop-limit-value]")?.textContent).toBe(label);
      for (const [step, expected] of [["inc", higher], ["dec", lower]] as const) {
        const button = document.querySelector<HTMLButtonElement>(`[data-rpop-limit-step="${step}"]`)!;
        expect(button.disabled).toBe(expected === undefined);
        expect(card.querySelector<HTMLButtonElement>(`[data-limit-step="${step}"]`)!.disabled).toBe(button.disabled);
        if (expected === undefined) continue;
        await act(async () => button.click());
        await flush();
        expect(patches.at(-1)?.operations).toEqual([
          { op: "set_limit", target: { region_id: region, scope: region === tabsRegion ? "web:compact" : "web:regular" }, limit: expected },
        ]);
      }
    },
  );

  it("keeps chat chrome visibility editable without offering cross-host moves", async () => {
    const snapshot = makeSnapshot();
    const region_id = uIPlacementRegionID("core/conversation.chrome");
    const rail = uIPlacementID("core/conversation.nav-rail");
    const topics = uIPlacementID("core/conversation.topics-bar");
    const goal = uIPlacementID("core/conversation.goal-bar");
    const bucket: UIPlacementBucket = {
      region_id, scope: uIPlacementScope("global"),
      entries: [rail, topics].map((id) => ({ id, visibility: "pinned", binding: { hosts: ["web"] } })),
    };
    snapshot.layout.baseline.push(bucket);
    snapshot.layout.overrides.push({ region_id, scope: uIPlacementScope("web:regular"), order: [topics, rail] });
    snapshot.recommendation.baseline.push({ ...bucket, entries: [
      ...bucket.entries!, { id: goal, visibility: "pinned", binding: { hosts: ["web"] } },
    ] });
    const chrome = WORKBENCH_REGIONS.find((region) => region.id === region_id)!;
    const resolved = resolveWorkbenchRegion(chrome, snapshot, uIPlacementScope("web:regular"), "regular");
    expect(resolved.region.containerKind).toBe("content_surface");
    const { patches } = await seedLivePlacements(snapshot);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush();
    const card = host.querySelector<HTMLElement>(`[data-feed-slot="${region_id}"]`)!;
    expect(card.querySelector('[draggable="true"], .uil-drag-handle')).toBeNull();
    expect(card.querySelector<HTMLElement>("[data-deck-row]")?.dataset.deckRow).toBe(rail);
    expect(buildReorderOps(region_id, [rail, topics], topics, rail)).toEqual([]);
    expect(buildAdoptAndReorderOps(snapshot, region_id, [rail, topics, goal], [goal], goal, rail)).toEqual([]);
    await act(async () => host.querySelector<HTMLElement>(`[data-uil-slot="${region_id}"]`)!.click());
    await flush();
    const popover = document.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(popover.querySelector('[draggable="true"], [data-rpop-move], .uil-rpop-grip')).toBeNull();
    await act(async () => popover.querySelector<HTMLButtonElement>(`[data-rpop-vis="${rail}:hidden"]`)!.click());
    await flush();
    expect(patches[0]?.operations).toEqual([expect.objectContaining({ op: "set_visibility", visibility: "hidden" })]);
  });

  function sidebarConversationBucket(limit: number): UIPlacementBucket {
    return {
      region_id: uIPlacementRegionID("core/navigation.sidebar-conversations"),
      scope: uIPlacementScope("global"),
      limit,
      entries: [
        { id: uIPlacementID("core/navigation.conversation-display"), visibility: "pinned", binding: { hosts: ["web"] } },
        { id: uIPlacementID("core/navigation.conversation-create"), visibility: "pinned", binding: { hosts: ["web"] } },
      ],
    };
  }

  async function openHeaderQuickEdit(variants = HEADER_VARIANTS, currentVariant?: string) {
    const snap = makeSnapshot({
      withSecondEntry: true,
      variantChoices: variants.length ? variants : undefined,
      headerRegularOverrides: [{
        region_id: uIPlacementRegionID("core/conversation.header"),
        scope: uIPlacementScope("web:regular"),
        entries: [{ id: TASKS_ID, visibility: "more" }],
        ...(currentVariant ? { variant: uIPlacementVariantID(currentVariant) } : {}),
      }],
    });
    const sidebar = sidebarConversationBucket(5);
    snap.layout.baseline.push(sidebar);
    snap.recommendation.baseline.push(sidebar);

    const { patches } = await seedLivePlacements(snap);
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const headerFeedCard = host.querySelector<HTMLElement>('[data-feed-slot="core/conversation.header"]')!;
    const scrollSpy = vi.fn();
    headerFeedCard.scrollIntoView = scrollSpy;
    const headerZone = host.querySelector<HTMLElement>('[data-uil-slot="core/conversation.header"]')!;
    await act(async () => headerZone.click());
    await flush();
    expect(scrollSpy).not.toHaveBeenCalled();
    const popover = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(popover).not.toBeNull();
    return { patches, headerZone, headerFeedCard, scrollSpy, popover };
  }

  it.each([{ variants: [] }, { variants: ["default", "future"] }])(
    "hides region styles without a usable alternative ($variants)", async ({ variants }) => {
      const { popover } = await openHeaderQuickEdit(variants);
      expect(host.querySelector('[data-testid^="uil-variants-"]')).toBeNull();
      expect(popover.querySelector('[data-testid="uil-rpop-variants"]')).toBeNull();
      await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click());
      await flush();
      expect(document.querySelector('[data-testid="uil-limit-control"]')).not.toBeNull();
      expect(document.querySelector('[data-testid="uil-variants-section"]')).toBeNull();
    },
  );

  it("shows only default and offered region styles in the Feed, Quick-Edit and Inspector", async () => {
    const { headerFeedCard, popover, patches } = await openHeaderQuickEdit(["compact"]);
    const expected = ["default", "compact"];
    expect(Array.from(headerFeedCard.querySelectorAll<HTMLButtonElement>("[data-variant-card]"),
      (button) => button.dataset.variantCard)).toEqual(expected);
    expect(Array.from(popover.querySelectorAll<HTMLButtonElement>("[data-rpop-variant]"),
      (button) => button.dataset.rpopVariant)).toEqual(expected);
    expect(document.querySelector("[data-variant-card]:disabled, [data-rpop-variant]:disabled")).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click());
    await flush();
    const inspector = document.querySelector<HTMLElement>('[data-testid="uil-variants-section"]')!;
    expect(Array.from(inspector.querySelectorAll<HTMLButtonElement>("[data-variant-card]"),
      (button) => button.dataset.variantCard)).toEqual(expected);
    await act(async () => inspector.querySelector<HTMLButtonElement>('[data-variant-card="compact"]')!.click());
    await flush();
    expect(patches[0].operations).toEqual([{
      op: "set_variant", target: { region_id: "core/conversation.header", scope: "web:regular" }, variant: "compact",
    }]);
  });

  it("keeps the effective style visible without allowing an unoffered write", async () => {
    const { headerFeedCard, popover } = await openHeaderQuickEdit(["compact"], "status");
    expect(headerFeedCard.querySelector('[data-variant-card="status"][data-selected="true"]:disabled')).not.toBeNull();
    expect(popover.querySelector('[data-rpop-variant="status"][aria-pressed="true"]:disabled')).not.toBeNull();
  });

  it("disables all cached region styles when the Hub becomes read-only", async () => {
    const { headerFeedCard, popover, patches } = await openHeaderQuickEdit();
    await act(async () => FakeSocket.last.push({ type: "hello", features: [], ui_placements_owner: OWNER }));
    await flush();
    expect(headerFeedCard.querySelectorAll("[data-variant-card]:disabled")).toHaveLength(HEADER_VARIANTS.length);
    expect(popover.querySelectorAll("[data-rpop-variant]:disabled")).toHaveLength(HEADER_VARIANTS.length);
    await act(async () => popover.querySelector<HTMLButtonElement>('[data-rpop-variant="compact"]')!.click());
    expect(patches).toHaveLength(0);
  });

  it("opens Region Quick-Edit without scrolling the Feed and patches the header limit and variant", async () => {
    const { patches, popover } = await openHeaderQuickEdit();
    expect(popover.dataset.popoverRegion).toBe("core/conversation.header");
    expect(document.body.querySelector('[data-testid="uil-quick-popover"]')).toBeNull();

    // High-frequency limit stepper & server-offered variant controls appear and emit real PATCHes
    expect(popover.querySelector('[data-testid="uil-rpop-limit"]')).not.toBeNull();
    expect(Array.from(popover.querySelectorAll<HTMLButtonElement>("[data-rpop-variant]:enabled"),
      (button) => button.dataset.rpopVariant)).toEqual(HEADER_VARIANTS);

    await act(async () => {
      popover.querySelector<HTMLButtonElement>('[data-rpop-limit-step="dec"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "set_limit",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        limit: 3,
      },
    ]);

    await act(async () => {
      popover.querySelector<HTMLButtonElement>('[data-rpop-variant="compact"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations).toEqual([
      {
        op: "set_variant",
        target: { region_id: "core/conversation.header", scope: "web:regular" },
        variant: "compact",
      },
    ]);
  });

  it("edits and resets visibility in Region Quick-Edit and keeps the single-control popover mutually exclusive", async () => {
    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify(["home", "inbox", "kb", "settings"]));
    adoptSidebarPrefs({ order: ["home", "inbox", "kb", "settings"], shown: ["home"], hidden: [] });
    const { patches, popover } = await openHeaderQuickEdit();
    await act(async () => {
      popover.querySelector<HTMLButtonElement>(`[data-rpop-vis="${CONVERSATION_TASKS}:hidden"]`)!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "set_visibility",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
        visibility: "hidden",
      },
    ]);
    const protectedRow = popover.querySelector<HTMLElement>('[data-rpop-row="protected/header.more"]')!;
    expect(protectedRow.querySelector(".uil-lock-pill")).not.toBeNull();
    expect(protectedRow.querySelectorAll("[data-rpop-vis]")).toHaveLength(0);

    // Region Reset inside popover is enabled for modified region and sends clear_override
    const resetBtn = popover.querySelector<HTMLButtonElement>('[data-testid="uil-region-popover-reset"]')!;
    expect(resetBtn.disabled).toBe(false);
    await act(async () => resetBtn.click());
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations[0]).toMatchObject({
      op: "clear_override",
      target: { region_id: "core/conversation.header", scope: "web:regular", id: CONVERSATION_TASKS },
      leaf: "visibility",
    });

    const moreToggle = host.querySelector<HTMLButtonElement>('[data-preview-more-toggle="true"]');
    if (moreToggle && !host.querySelector('[data-ui-placement="nav:kb"]')) {
      await act(async () => moreToggle.click());
      await flush();
    }
    const kbNavBtn = host.querySelector<HTMLButtonElement>('[data-ui-placement="nav:kb"]')!;
    await act(async () => kbNavBtn.click());
    await flush();
    expect(document.body.querySelector('[data-testid="uil-quick-popover"]')).not.toBeNull();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();

    // Clicking Sidebar Navigation zone replaces FloatBar with grouped_nav Region Popover (delegates to sidebar-pages.ts, zero placement PATCHes)
    const navZone = host.querySelector<HTMLElement>('[data-uil-slot="core/navigation.sidebar-pages"]')!;
    const navFeedCard = host.querySelector<HTMLElement>('[data-feed-slot="core/navigation.sidebar-pages"]')!;
    const navScrollSpy = vi.fn();
    navFeedCard.scrollIntoView = navScrollSpy;
    await act(async () => navZone.click());
    await flush();
    expect(navScrollSpy).not.toHaveBeenCalled();
    expect(document.body.querySelector('[data-testid="uil-quick-popover"]')).toBeNull();
    const navPopover = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(navPopover.dataset.popoverRegion).toBe("core/navigation.sidebar-pages");

    const patchesBeforeNav = patches.length;
    const homeGroupSelect = navPopover.querySelector<HTMLSelectElement>('[data-rpop-group-select="home"]')!;
    await act(async () => {
      homeGroupSelect.value = "more";
      homeGroupSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    expect(getSidebarPrefs().hidden).toContain("home");
    expect(patches).toHaveLength(patchesBeforeNav);

    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();
  });

  it("dismisses Region Quick-Edit on outside click or Escape and scrolls only on Full settings", async () => {
    const { headerZone, scrollSpy } = await openHeaderQuickEdit();
    await act(async () => {
      document.body.dispatchEvent(new Event("pointerdown", { bubbles: true }));
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();

    await act(async () => headerZone.click());
    await flush();
    expect(scrollSpy).not.toHaveBeenCalled();
    const fullBtn = document.body.querySelector<HTMLButtonElement>('[data-testid="uil-region-popover-full"]')!;
    await act(async () => fullBtn.click());
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();
    await vi.waitFor(() => expect(scrollSpy).toHaveBeenCalledTimes(1));

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click();
    });
    await flush();
    const fsHeaderZone = document.body.querySelector<HTMLElement>('[data-uil-fullscreen="true"] [data-uil-slot="core/conversation.header"]')!;
    await act(async () => fsHeaderZone.click());
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();

    // Collapse right inspector -> clicking zone now opens Region Popover; Escape closes popover without exiting fullscreen
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="uil-inspector-toggle"]')!.click();
    });
    await flush();
    await act(async () => fsHeaderZone.click());
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).not.toBeNull();

    await act(async () => {
      window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true }));
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();
    expect(document.body.querySelector('[data-uil-fullscreen="true"]')).not.toBeNull();

    // Re-open in collapsed fullscreen and click "Open inspector" -> closes popover and expands inspector
    await act(async () => fsHeaderZone.click());
    await flush();
    await act(async () => {
      document.body.querySelector<HTMLButtonElement>('[data-testid="uil-region-popover-full"]')!.click();
    });
    await flush();
    expect(document.body.querySelector('[data-testid="uil-region-popover"]')).toBeNull();
    expect(document.body.querySelector('[data-testid="uil-control-deck"]')).not.toBeNull();
  });

  it("aligns adoptable unadopted Phase 5 regions with Web runtime preview visibility & hidden counts while preserving single-PATCH adoption", async () => {
    // Simulate a pre-Phase-5 user whose layout.baseline only has core/conversation.header,
    // while recommendation.baseline carries Agents (5 regions), Files preview-toolbar, Sidebar Header, and Mobile Tab Bar.
    const base = makeSnapshot({ withSecondEntry: true });
    const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] as ("web")[] },
    });
    const agentsDirEntries = [
      webEntry("core/agents.directory-search", "pinned"),
      webEntry("core/agents.directory-filters", "pinned"),
      webEntry("core/agents.directory-grouping", "pinned"),
      webEntry("core/agents.directory-sort", "pinned"),
      webEntry("core/agents.directory-style", "more"),
      webEntry("core/agents.directory-new-agent", "pinned"),
      webEntry("core/agents.directory-new-terminal", "more"),
      webEntry("core/agents.directory-shell", "more"),
      webEntry("core/agents.directory-terminal-history", "pinned"),
      webEntry("core/agents.directory-new-in-group", "pinned"),
      webEntry("core/agents.directory-group-actions", "more"),
    ];
    const agentsRowEntries = [
      webEntry("core/agents.row-seen", "more"),
      webEntry("core/agents.row-promote-unread", "hidden"),
      webEntry("core/agents.row-attach", "more"),
      webEntry("core/agents.row-open-spatial", "more"),
      webEntry("core/agents.row-open-split", "more"),
      webEntry("core/agents.row-pin", "more"),
      webEntry("core/agents.row-select", "hidden"),
      webEntry("core/agents.row-snooze", "hidden"),
      ...[
        "core/agents.row-rename",
        "core/agents.row-mute",
        "core/agents.row-hand-off",
        "core/agents.row-link-todo",
        "core/agents.row-unlink-todo",
        "core/agents.row-move-direction",
        "core/agents.row-copy-folder",
        "core/agents.row-copy-resume",
        "core/agents.row-archive",
        "core/agents.row-close",
        "core/agents.row-delete",
      ].map((id) => webEntry(id, "more")),
    ];
    const agentsWorktreeEntries = [
      "core/agents.worktree-open",
      "core/agents.worktree-new-agent",
      "core/agents.worktree-new-child",
      "core/agents.worktree-rename",
      "core/agents.worktree-copy-name",
      "core/agents.worktree-copy-path",
      "core/agents.worktree-parent",
      "core/agents.worktree-close",
      "core/agents.worktree-delete",
      "core/agents.worktree-close-space",
    ].map((id) => webEntry(id, "more"));
    const agentsHistoryEntries = [
      webEntry("core/agents.history-filter", "pinned"),
      webEntry("core/agents.history-resume", "pinned"),
      webEntry("core/agents.history-refresh", "pinned"),
      webEntry("core/agents.history-restore", "pinned"),
      webEntry("core/agents.history-compare-runs", "more"),
    ];
    const agentsBoardEntries = [
      webEntry("core/agents.board-select", "pinned"),
      webEntry("core/agents.board-move", "more"),
      webEntry("core/agents.board-pin", "more"),
      webEntry("core/agents.board-rename", "more"),
      webEntry("core/agents.board-reorder", "more"),
    ];

    const upgradedSnap: PublicPlacements = {
      layout: {
        ...base.layout,
        // Pre-Phase-5 baseline: only conversation.header is adopted; Agents, Sidebar Header, Mobile Tab Bar, File Preview, Schedules are NOT adopted yet.
        baseline: base.layout.baseline,
      },
      recommendation: {
        digest: "digest-phase5",
        baseline: [
          ...base.recommendation.baseline,
          { region_id: uIPlacementRegionID("core/agents.directory-actions"), scope: uIPlacementScope("global"), entries: agentsDirEntries },
          { region_id: uIPlacementRegionID("core/agents.row-menu"), scope: uIPlacementScope("global"), entries: agentsRowEntries },
          { region_id: uIPlacementRegionID("core/agents.worktree-actions"), scope: uIPlacementScope("global"), entries: agentsWorktreeEntries },
          { region_id: uIPlacementRegionID("core/agents.history-actions"), scope: uIPlacementScope("global"), entries: agentsHistoryEntries },
          { region_id: uIPlacementRegionID("core/agents.workspace-board-toolbar"), scope: uIPlacementScope("global"), entries: agentsBoardEntries },
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-header"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/navigation.search-chats", "pinned"),
              webEntry("core/navigation.open-split", "pinned"),
              webEntry("core/navigation.theme", "pinned"),
              webEntry("core/navigation.fullscreen", "hidden"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/navigation.mobile-tab-bar"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/navigation.phone-messages", "hidden"),
              webEntry("core/navigation.phone-external-chats", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/files.preview-toolbar"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/files.view-mode", "pinned"),
              webEntry("core/files.edit", "pinned"),
              webEntry("core/files.review-comments", "pinned"),
              webEntry("core/files.publish-review", "more"),
              webEntry("core/files.preview-reload", "more"),
              webEntry("core/files.preview-history", "more"),
              webEntry("core/files.preview-port", "pinned"),
              webEntry("core/files.archive-entry-download", "pinned"),
              webEntry("core/files.archive-filter", "pinned"),
            ],
          },
        ],
      },
    };

    // Pure model verification:
    // - Unadopted Agents Directory resolves all 11 items as visible (pinned/more) with source: "adoptable"
    const dirDef = WORKBENCH_REGIONS.find((r) => r.id === "core/agents.directory-actions")!;
    const dirResolved = resolveWorkbenchRegion(dirDef, upgradedSnap, uIPlacementScope("web:regular"), "regular");
    expect(dirResolved.items.every((e) => e.source === "adoptable")).toBe(true);
    expect(dirResolved.items.filter((e) => e.visibility === "hidden")).toHaveLength(0);

    // - Unadopted default-hidden controls stay hidden (fullscreen, phone-messages, file preview reload/history)
    const sidebarHeaderDef = WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-header")!;
    const sidebarHeaderResolved = resolveWorkbenchRegion(sidebarHeaderDef, upgradedSnap, uIPlacementScope("web:regular"), "regular");
    expect(sidebarHeaderResolved.items.find((e) => e.item.id === "core/navigation.fullscreen")).toMatchObject({
      source: "adoptable",
      visibility: "hidden",
    });
    expect(sidebarHeaderResolved.items.find((e) => e.item.id === "core/navigation.search-chats")).toMatchObject({
      source: "adoptable",
      visibility: "pinned",
    });

    const filePreviewDef = WORKBENCH_REGIONS.find((r) => r.id === "core/files.preview-toolbar")!;
    const filePreviewResolved = resolveWorkbenchRegion(filePreviewDef, upgradedSnap, uIPlacementScope("web:regular"), "regular");
    expect(filePreviewResolved.items.find((e) => e.item.id === "core/files.publish-review")?.visibility).toBe("pinned");
    expect(filePreviewResolved.items.find((e) => e.item.id === "core/files.preview-reload")?.visibility).toBe("hidden");
    expect(filePreviewResolved.items.find((e) => e.item.id === "core/files.preview-history")?.visibility).toBe("hidden");
    expect(filePreviewResolved.items.find((e) => e.item.id === "core/files.view-mode")?.visibility).toBe("pinned");
    expect(filePreviewResolved.items.find((e) => e.item.id === "core/files.preview-port")?.visibility).toBe("pinned");
    const taskOutcomesDef = WORKBENCH_REGIONS.find((r) => r.id === "core/usage.task-outcomes")!;
    const taskOutcomesResolved = resolveWorkbenchRegion(taskOutcomesDef, upgradedSnap, uIPlacementScope("web:regular"), "regular");
    expect(taskOutcomesResolved.items).toHaveLength(16);
    expect(taskOutcomesResolved.items.every((e) => e.visibility === "hidden")).toBe(true);

    // Mount full page with upgraded pre-Phase-5 snapshot
    const { patches } = await seedLivePlacements(upgradedSnap);
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    const hiddenToggle = host.querySelector<HTMLButtonElement>('[data-testid="uil-show-hidden-toggle"]')!;
    // The leader timeline retirement (#35466) leaves 13 default-hidden controls; the
    // task outcomes settings row and core/message.background-activity (default hidden =
    // folded, #36137) each add one, core/message.add-to-outline (#38708) adds one,
    // core/files.touched-only, the chat header tag group, core/agents.row-select and draft preview each add one,
    // graduating core/agents.launch-bar (#40162) lowers its 3 secondary options to hidden by default,
    // and core/navigation.conversation-create-direction adds 1 opt-in hidden sidebar entry.
    // Fourteen opt-in Task Story evidence/history controls add fourteen more.
    // The rewind list and Rewind to here on messages nobody typed (#40310) each add one.
    // The two opt-in roundtable actions and the result links in Messages (#18605) add three.
    // The per-chat context window presets and apply-global button (#41052) add two.
    // The question outline pinned above conversations (core/conversation.question-outline, #38708) adds one.
    // Extension panels in a conversation's header (core/conversation.extension-panels) adds one.
    // Message reactions add one opt-in footer entry.
    // Unadopted core/usage.task-outcomes entries (7 existing and 9 review controls) ship hidden in WEB_UI_PLACEMENTS_RELEASED.
    // The Standard template (#44011) hides seventeen more on a wide window.
    // The editor includes the bundled project groups entry even when the older recommendation omits it (#43899).
    // Agent session snooze (core/agents.row-snooze + core/navigation.sidebar-agents-snoozed, #44352) adds two opt-in hidden entries.
    // Per-turn referenced memories capsule (core/message.turn-memory, #45551) adds one opt-in hidden entry.
    // Decision custom reply image picker button (core/conversation.decision-reply-images, #45841) adds one opt-in hidden entry.
    // The Steps section of task detail (core/tasks.agent-steps, #49376) adds one opt-in hidden entry.
    // A bot's other chats in the conversation header (core/conversation.bot-chats, #50239) starts hidden: 87 + 1 = 88.
    // The opt-in direction to-do tree (core/navigation.conversation-direction-todo-tree, #45815) starts hidden: 88 + 1 = 89.
    // The opt-in inline show-hidden-sessions toggle (core/navigation.sidebar-agents-hidden) starts hidden: 89 + 1 = 90.
    expect(hiddenToggle.querySelector('[data-testid="uil-hud-hidden-count"]')?.textContent).toBe("91");
    expect(host.querySelector('[data-vis-btn="core/agents.worktree-project-groups:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/conversation.new-segment:more"]')?.getAttribute("aria-pressed")).toBe("true");
    // Auto Rename, the row direction badge, the direction view switcher, inbox hand-off images, decision reply images, Keep in Unread, Select, and Snooze are all opt-in.
    expect(host.querySelector('[data-vis-btn="core/agents.row-promote-unread:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/agents.row-select:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/agents.row-snooze:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/inbox.handoff-images:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/conversation.decision-reply-images:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/conversation.auto-rename:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/navigation.conversation-row-machine:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/navigation.conversation-row-direction-badge:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/navigation.conversation-create-direction:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/navigation.conversation-direction-todo-tree:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/composer.follow-up-mode:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/composer.draft-preview:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-vis-btn="core/conversation.direction-handoff:hidden"]')?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector(`[data-vis-btn="${CONVERSATION_CHAT_WIDTH}:hidden"]`)?.getAttribute("aria-pressed")).toBe("true");
    expect(host.querySelector('[data-default-hidden-badge="core/navigation.fullscreen"]')).not.toBeNull();
    expect(host.querySelector('[data-default-hidden-badge="core/files.preview-reload"]')).not.toBeNull();
    expect(host.querySelector('[data-default-hidden-badge="core/agents.directory-search"]')).toBeNull();

    // Switch preview to Agents scene -> pure directory, row menu, and history regions render with pinned exposed and `more` tucked into overflow menus!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scene-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scene-btn="agents"]')!.click();
    });
    await flush();
    expect(host.querySelectorAll('[data-uil-slot="core/agents.directory-actions"] [data-ui-placement]')).toHaveLength(6);
    expect(host.querySelector('[data-testid="uil-agents-dir-more"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-uil-slot="core/agents.row-menu"] [data-ui-placement]')).toHaveLength(7);
    expect(host.querySelector('[data-testid="uil-agents-row-more-toggle"]')).not.toBeNull();
    expect(host.querySelectorAll('[data-uil-slot="core/agents.history-actions"] [data-ui-placement]')).toHaveLength(4);
    expect(host.querySelector('[data-testid="uil-agents-history-more"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.launch-bar"]')).toBeNull();
    expect(host.querySelector('[data-uil-slot="core/agents.workspace-board-toolbar"]')).toBeNull();

    // Expanding Directory overflow menu makes all 11 unadopted controls reachable (6 exposed + 5 in menu).
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-agents-dir-more"]')!.click();
    });
    expect(host.querySelectorAll('[data-uil-slot="core/agents.directory-actions"] [data-ui-placement]')).toHaveLength(11);

    // Click Agents Directory zone on canvas -> opens Region Quick-Edit Popover; hiding an unadopted entry emits single atomic [adopt_recommendation, set_visibility] PATCH!
    const agentsDirZone = host.querySelector<HTMLElement>('[data-uil-slot="core/agents.directory-actions"]')!;
    await act(async () => agentsDirZone.click());
    await flush();
    const agentsPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(agentsPop.dataset.popoverRegion).toBe("core/agents.directory-actions");
    await act(async () => {
      agentsPop.querySelector<HTMLButtonElement>('[data-rpop-vis="core/agents.directory-search:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: "rev-1",
        recommendation_digest: "digest-phase5",
        confirmed: [
          {
            target: {
              region_id: "core/agents.directory-actions",
              scope: "web:regular",
              id: "core/agents.directory-search",
            },
            leaf: "binding",
          },
        ],
      },
      {
        op: "set_visibility",
        target: {
          region_id: "core/agents.directory-actions",
          scope: "web:regular",
          id: "core/agents.directory-search",
        },
        visibility: "hidden",
      },
    ]);
    for (const op of patches[0].operations) assertValidWireOp(op);
  });

  it("offers unchosen Core candidates in the hidden editor on an older hub and only places them on request", async () => {
    const build = sidebarParts.buildSidebarPages;
    vi.spyOn(sidebarParts, "buildSidebarPages").mockImplementation((input) => [
      ...build(input), { k: "future", label: "Future", icon: "grid", to: { name: "home" } },
    ]);
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetchSpy);
    await act(async () => { root.render(<InterfaceLayoutPage />); });
    await flush();
    const restore = () => host.querySelector<HTMLButtonElement>('[data-restore-omitted-nav="future"]');
    expect(host.querySelector('[data-ui-placement="nav:future"]')).toBeNull();
    expect(restore()).not.toBeNull();
    expect(fetchSpy).not.toHaveBeenCalled();
    await act(async () => { restore()!.click(); });
    expect(getSidebarPrefs().shown).toContain("future");
    expect(host.querySelector('[data-ui-placement="nav:future"]')).not.toBeNull();
    await act(async () => { resetSidebarPrefs(); });
    expect(restore()).not.toBeNull();
    const select = host.querySelector<HTMLSelectElement>('[data-group-select="future"]')!;
    await act(async () => {
      select.value = "more";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(getSidebarPrefs().hidden).toContain("future");
    expect(restore()).toBeNull();
  });

  it("renders 1:1 sidebar navigation parity (useTodosSplit tasks, custom groups, hidden pages) with zero fetches", async () => {
    const fetchSpy = vi.fn(() => Promise.resolve(Response.json({})));
    vi.stubGlobal("fetch", fetchSpy);

    // Enable tasks split on roster + user custom group "Personal" + hide "review-center" (and attempt hiding protected "settings").
    setRoster({
      default: "m-owner",
      managers: [
        {
          id: "m-owner",
          name: "Persona",
          online: true,
          default: true,
          tasks_contracts_v1: true,
        } as Manager,
      ],
    });
    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify(["home", "inbox", "tasks", "settings", "kb", "routines", "machines"]));
    adoptSidebarPrefs({
      order: ["home", "inbox", "tasks", "settings", "kb", "routines", "machines"],
      groups: [{ id: "u:personal", title: "Personal" }],
      assign: { tasks: "", settings: "", kb: "u:personal" },
      hidden: ["routines", "machines"],
    });
    setNavPageHidden("review-center", true);
    // Clear any store-level setup calls (e.g. onDefaultManager listeners fired by setRoster above);
    // rendering InterfaceLayoutPage itself must trigger zero network fetches.
    fetchSpy.mockClear();

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    // Zero network requests on pure preview render!
    expect(fetchSpy).not.toHaveBeenCalled();

    // 1:1 nav parity: shows "tasks" instead of legacy "todos", preserves custom "Personal" group, hides "review-center", shows enabled "settings".
    expect(host.querySelector('[data-ui-placement="nav:tasks"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="nav:todos"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="nav:review-center"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="nav:settings"]')).not.toBeNull();
    const personalGroup = host.querySelector<HTMLElement>('[data-preview-nav-group="u:personal"]');
    expect(personalGroup).not.toBeNull();
    expect(personalGroup!.textContent).toContain("Personal");
    expect(personalGroup!.querySelector('[data-ui-placement="nav:kb"]')).not.toBeNull();

    // 1:1 sidebar chrome: protected Collapse button, conversation hover-card/view-all, Agents section + 2·6·3 + ... + + + Terminal (status counts, chip and History start hidden, #44011), Footer Spaces + Usage strip.
    expect(host.querySelector('[data-ui-placement="protected/sidebar.collapse"][data-ui-protected="true"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.conversation-status-counts"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.conversation-hover-card"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.conversation-view-all"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/navigation.sidebar-agents"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-agents-counts"]')?.textContent).toContain("2");
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-agents-pinned-chip"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-agents-display"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-agents-add"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-history"]')).toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-terminal"]')).not.toBeNull();
    expect(host.querySelector('[data-uil-slot="core/navigation.sidebar-footer"]')).not.toBeNull();
    expect(host.querySelector('[data-ui-placement="core/navigation.sidebar-spaces"]')).not.toBeNull();
    const usageStrip = host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.sidebar-usage"]');
    expect(usageStrip).not.toBeNull();
    expect(usageStrip!.textContent).toContain("Codex");
    expect(usageStrip!.textContent).toContain("Antigravity");
  });

  it("supports Phase 7-0 sidebar Agents/Footer inline popovers & atomic adoption", async () => {
    // Seed pre-Phase-7 baseline (sidebar-conversations has only 2 old entries; sidebar-agents & sidebar-footer absent in layout.baseline, present in recommendation.baseline).
    const base = makeSnapshot({ withSecondEntry: true });
    const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] as ("web")[] },
    });
    const phase7Snap: PublicPlacements = {
      layout: {
        ...base.layout,
        baseline: [
          ...base.layout.baseline,
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-conversations"),
            scope: uIPlacementScope("global"),
            limit: 5,
            entries: [
              webEntry("core/navigation.conversation-display", "pinned"),
              webEntry("core/navigation.conversation-create", "pinned"),
            ],
          },
        ],
      },
      recommendation: {
        digest: "digest-phase7",
        baseline: [
          ...base.recommendation.baseline,
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-conversations"),
            scope: uIPlacementScope("global"),
            limit: 5,
            entries: [
              webEntry("core/navigation.conversation-display", "pinned"),
              webEntry("core/navigation.conversation-create", "pinned"),
              webEntry("core/navigation.conversation-status-counts", "pinned"),
              webEntry("core/navigation.conversation-hover-card", "pinned"),
              webEntry("core/navigation.conversation-view-all", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-agents"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/navigation.sidebar-agents-section", "pinned"),
              webEntry("core/navigation.sidebar-agents-counts", "pinned"),
              webEntry("core/navigation.sidebar-agents-pinned-chip", "pinned"),
              webEntry("core/navigation.sidebar-agents-display", "pinned"),
              webEntry("core/navigation.sidebar-agents-add", "pinned"),
              webEntry("core/navigation.sidebar-history", "pinned"),
              webEntry("core/navigation.sidebar-terminal", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-footer"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/navigation.sidebar-spaces", "pinned"),
              webEntry("core/navigation.sidebar-usage", "pinned"),
            ],
          },
        ],
      },
    };

    // Unadopted Phase 7-0 entries resolve as released: the status counts hidden (#44011), the others on the page.
    const convRes = resolveWorkbenchRegion(
      WORKBENCH_REGIONS.find((r) => r.id === "core/navigation.sidebar-conversations")!,
      phase7Snap,
      uIPlacementScope("web:regular"),
      "regular",
    );
    expect(convRes.items.find((e) => e.item.id === "core/navigation.conversation-status-counts")).toMatchObject({
      source: "adoptable",
      visibility: "hidden",
    });
    expect(convRes.items.find((e) => e.item.id === "core/navigation.conversation-hover-card")).toMatchObject({
      source: "adoptable",
      visibility: "pinned",
    });
    expect(convRes.items.find((e) => e.item.id === "core/navigation.conversation-view-all")).toMatchObject({
      source: "adoptable",
      visibility: "pinned",
    });

    const { patches } = await seedLivePlacements(phase7Snap);
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush();

    // Clicking sidebar-agents zone opens Region Quick-Edit Popover in place (zero Feed scroll) & hiding History emits atomic [adopt_recommendation, set_visibility].
    const agentsFeedCard = host.querySelector<HTMLElement>('[data-feed-slot="core/navigation.sidebar-agents"]')!;
    const agentsScrollSpy = vi.fn();
    agentsFeedCard.scrollIntoView = agentsScrollSpy;

    const sidebarAgentsZone = host.querySelector<HTMLElement>('[data-uil-slot="core/navigation.sidebar-agents"]')!;
    await act(async () => sidebarAgentsZone.click());
    await flush();
    expect(agentsScrollSpy).not.toHaveBeenCalled();

    const agentsPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(agentsPop).not.toBeNull();
    expect(agentsPop.dataset.popoverRegion).toBe("core/navigation.sidebar-agents");
    expect(agentsPop.querySelectorAll("[data-rpop-row]")).toHaveLength(11); // with Snoozed (#44352) and Show hidden sessions

    await act(async () => {
      agentsPop.querySelector<HTMLButtonElement>('[data-rpop-vis="core/navigation.sidebar-history:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "adopt_recommendation",
        revision: "rev-1",
        recommendation_digest: "digest-phase7",
        confirmed: [
          {
            target: {
              region_id: "core/navigation.sidebar-agents",
              scope: "web:regular",
              id: "core/navigation.sidebar-history",
            },
            leaf: "binding",
          },
        ],
      },
      {
        op: "set_visibility",
        target: {
          region_id: "core/navigation.sidebar-agents",
          scope: "web:regular",
          id: "core/navigation.sidebar-history",
        },
        visibility: "hidden",
      },
    ]);
    for (const op of patches[0].operations) assertValidWireOp(op);

    // Clicking sidebar-footer zone opens Region Quick-Edit Popover in place & hiding Model Usage emits atomic [adopt_recommendation, set_visibility].
    const sidebarFooterZone = host.querySelector<HTMLElement>('[data-uil-slot="core/navigation.sidebar-footer"]')!;
    await act(async () => sidebarFooterZone.click());
    await flush();
    const footerPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(footerPop.dataset.popoverRegion).toBe("core/navigation.sidebar-footer");
    expect(footerPop.querySelectorAll("[data-rpop-row]")).toHaveLength(2);

    await act(async () => {
      footerPop.querySelector<HTMLButtonElement>('[data-rpop-vis="core/navigation.sidebar-usage:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations[0]).toMatchObject({
      op: "adopt_recommendation",
      confirmed: [
        {
          target: {
            region_id: "core/navigation.sidebar-footer",
            scope: "web:regular",
            id: "core/navigation.sidebar-usage",
          },
          leaf: "binding",
        },
      ],
    });
    expect(patches[1].operations[1]).toMatchObject({
      op: "set_visibility",
      target: {
        region_id: "core/navigation.sidebar-footer",
        scope: "web:regular",
        id: "core/navigation.sidebar-usage",
      },
      visibility: "hidden",
    });
    for (const op of patches[1].operations) assertValidWireOp(op);

    // Clicking conversation-hover-card directly on canvas opens single-control micro-bar and emits atomic [adopt_recommendation, set_visibility].
    const hoverChip = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/navigation.conversation-hover-card"]')!;
    await act(async () => hoverChip.click());
    await flush();
    const microBar = document.body.querySelector<HTMLElement>('[data-testid="uil-quick-popover"]')!;
    expect(microBar).not.toBeNull();
    await act(async () => {
      microBar.querySelector<HTMLButtonElement>('[data-popover-vis="hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(3);
    expect(patches[2].operations[1]).toMatchObject({
      op: "set_visibility",
      target: {
        region_id: "core/navigation.sidebar-conversations",
        scope: "web:regular",
        id: "core/navigation.conversation-hover-card",
      },
      visibility: "hidden",
    });
    for (const op of patches[2].operations) assertValidWireOp(op);
  });

  it("stops a history rollback when another device has edited the same leaf", async () => {
    const scope = uIPlacementScope("web:regular");
    const region_id = uIPlacementRegionID("core/conversation.header");
    const snapshot = (revision: string, visibility: UIPlacementVisibility) => makeSnapshot({
      revision, headerRegularOverrides: [{ region_id, scope, entries: [{ id: TASKS_ID, visibility }] }],
    });
    const hub = await seedLivePlacements(snapshot("original", "hidden"), () => {
      hub.setCurrent(snapshot("other-device", "more"));
      return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
    });
    layoutHistoryStore.captureBeforeAction(scope, { publicOverrides: [] }, "before_restore");
    const entry = layoutHistoryStore.getEntries(scope)[0]!;
    await act(async () => root.render(<InterfaceLayoutPage />));
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="uil-history-trigger"]')!.click());
    await act(async () => host.querySelector<HTMLButtonElement>(`[data-history-restore="${entry.id}"]`)!.click());
    await flush();
    expect(hub.patches).toHaveLength(1);
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("other-device");
    expect(host.querySelector('[data-testid="uil-conflict-banner"]')).not.toBeNull();
  });

  it("coalesces rapid edits into anti-churn history snapshots, isolates scopes, and rolls back atomically with conflict retry", async () => {
    const scope = uIPlacementScope("web:regular");
    const baseSnap = makeSnapshot({ withSecondEntry: true });
    let current = baseSnap;
    const patches: UIPlacementPatch[] = [];
    let forceNextConflict = false;
    setPairedToken("test-token");

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname !== PLACEMENTS_PATH) return Response.json({});
        if (init?.method === "PATCH") {
          const body = JSON.parse(String(init.body)) as UIPlacementPatch;
          patches.push(body);
          if (forceNextConflict) {
            forceNextConflict = false;
            current = {
              ...current,
              layout: {
                ...current.layout,
                revision: uIPlacementRevision("rev-stale-bumped"),
              },
            };
            return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
          }
          const nextOverrides = current.layout.overrides.map((b) => ({
            ...b,
            entries: b.entries ? [...b.entries] : undefined,
          }));
          for (const op of body.operations) {
            if (op.op === "set_visibility" && op.target.id) {
              let bucket = nextOverrides.find(
                (b) => b.region_id === op.target.region_id && b.scope === op.target.scope,
              );
              if (!bucket) {
                bucket = { region_id: op.target.region_id, scope: op.target.scope, entries: [] };
                nextOverrides.push(bucket);
              }
              bucket.entries = (bucket.entries ?? []).filter((e) => e.id !== op.target.id);
              bucket.entries.push({ id: op.target.id, visibility: op.visibility });
            } else if (op.op === "clear_override" && op.leaf === "visibility" && op.target.id) {
              const bucket = nextOverrides.find(
                (b) => b.region_id === op.target.region_id && b.scope === op.target.scope,
              );
              if (bucket?.entries) {
                bucket.entries = bucket.entries.filter((e) => e.id !== op.target.id);
              }
            }
          }
          current = {
            ...current,
            layout: {
              ...current.layout,
              revision: uIPlacementRevision(`rev-${patches.length + 1}`),
              overrides: nextOverrides.filter((b) => (b.entries?.length ?? 0) > 0),
            },
          };
          return Response.json({ layout: current.layout });
        }
        return Response.json(current);
      }),
    );

    connect();
    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    FakeSocket.last.push({
      type: "hello",
      features: [UI_PLACEMENTS_FEATURE],
      ui_placements_owner: OWNER,
      ui_placements_readable: true,
    });
    await flush(12);

    // Rapid consecutive edits in web:regular (hide tasks, then hide files) must produce ONLY 1 pre_edit baseline (no intermediate spam).
    const hideTasksBtn = host.querySelector<HTMLButtonElement>('[data-vis-btn="core/conversation.tasks:hidden"]')!;
    const hideFilesBtn = host.querySelector<HTMLButtonElement>('[data-vis-btn="core/conversation.files:hidden"]')!;
    await act(async () => hideTasksBtn.click());
    await flush(10);
    await act(async () => hideFilesBtn.click());
    await flush(10);

    expect(patches).toHaveLength(2);
    expect(layoutHistoryStore.getEntries(scope)).toHaveLength(1);
    expect(layoutHistoryStore.getEntries(scope)[0]?.reason).toBe("pre_edit");

    // Switching scope to global seals web:regular's settled layout (2 entries total) and keeps global history isolated (0 entries).
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click();
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-option="global"]')!.click();
    });
    await flush(8);

    expect(layoutHistoryStore.getEntries(scope)).toHaveLength(2);
    expect(layoutHistoryStore.getEntries(scope)[0]?.reason).toBe("settled");
    expect(layoutHistoryStore.getEntries(scope)[0]?.summary.publicOverrides).toBe(2);
    expect(layoutHistoryStore.getEntries("global")).toHaveLength(0);

    // Switch back to web:regular and open Layout History popover.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click();
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-option="client"]')!.click();
    });
    await flush(8);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-history-trigger"]')!.click();
    });
    await flush();

    const historyPopover = host.querySelector<HTMLElement>('[data-testid="uil-history-popover"]')!;
    expect(historyPopover).not.toBeNull();
    const items = historyPopover.querySelectorAll<HTMLElement>("[data-history-entry]");
    expect(items).toHaveLength(2);
    expect(items[0]?.dataset.current).toBe("true");
    expect(items[1]?.dataset.historyReason).toBe("pre_edit");

    // Trigger rollback to the pre_edit baseline with a simulated 409 stale revision conflict on first attempt.
    forceNextConflict = true;
    const baselineId = items[1]!.dataset.historyEntry!;
    await act(async () => {
      historyPopover.querySelector<HTMLButtonElement>(`[data-history-restore="${baselineId}"]`)!.click();
    });
    await flush(16);

    // Verify rollback succeeded after automatic stale-revision retry and cleared both visibility overrides.
    expect(patches).toHaveLength(4);
    const lastPatch = patches.at(-1)!;
    expect(lastPatch.revision).toBe("rev-stale-bumped");
    expect(lastPatch.operations).toEqual([
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.files" },
        leaf: "visibility",
      },
      {
        op: "clear_override",
        target: { region_id: "core/conversation.header", scope: "web:regular", id: "core/conversation.tasks" },
        leaf: "visibility",
      },
    ]);
    for (const op of lastPatch.operations) assertValidWireOp(op);

    // Current state before rollback was preserved (deduplicated against the identical already-latest settled snapshot).
    expect(layoutHistoryStore.getEntries(scope)).toHaveLength(2);

    // Open history popover again and test deleting an entry + clearing history.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-tools-trigger"]')!.click();
    });
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-history-trigger"]')!.click();
    });
    await flush();
    const reopened = host.querySelector<HTMLElement>('[data-testid="uil-history-popover"]')!;
    const firstDeleteBtn = reopened.querySelector<HTMLButtonElement>("[data-history-delete]")!;
    await act(async () => firstDeleteBtn.click());
    await flush();
    expect(layoutHistoryStore.getEntries(scope)).toHaveLength(1);

    await act(async () => {
      reopened.querySelector<HTMLButtonElement>('[data-testid="uil-history-clear"]')!.click();
    });
    await flush();
    await act(async () => {
      reopened.querySelector<HTMLButtonElement>('[data-testid="uil-history-clear-confirm"]')!.click();
    });
    await flush();
    expect(layoutHistoryStore.getEntries(scope)).toHaveLength(0);
    expect(reopened.querySelector('[data-testid="uil-history-empty"]')).not.toBeNull();
  });

  it("renders Phase 8-1 sidebar sections/metadata, Hover Card preview, and Usage Popover preview with atomic inline Quick-Edit PATCHes", async () => {
    const webEntry = (id: string, visibility: UIPlacementVisibility) => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] as ("web")[] },
    });
    const phase8Snap: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-p8-1"),
        baseline: [
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-conversations"),
            scope: uIPlacementScope("global"),
            limit: 5,
            entries: [
              webEntry("core/navigation.conversation-display", "pinned"),
              webEntry("core/navigation.conversation-create", "pinned"),
            ],
          },
        ],
        overrides: [],
      },
      recommendation: {
        digest: "digest-p8-1",
        baseline: [
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-conversations"),
            scope: uIPlacementScope("global"),
            limit: 5,
            entries: [
              webEntry("core/navigation.conversation-display", "pinned"),
              webEntry("core/navigation.conversation-create", "pinned"),
              webEntry("core/navigation.conversation-status-counts", "pinned"),
              webEntry("core/navigation.conversation-hover-card", "pinned"),
              webEntry("core/navigation.conversation-view-all", "pinned"),
              webEntry("core/navigation.conversation-pinned-section", "pinned"),
              webEntry("core/navigation.conversation-tag-groups", "pinned"),
              webEntry("core/navigation.conversation-waiting-section", "pinned"),
              webEntry("core/navigation.conversation-recent-section", "pinned"),
              webEntry("core/navigation.conversation-direction-todos", "pinned"),
              webEntry("core/navigation.conversation-direction-details", "pinned"),
              webEntry("core/navigation.conversation-row-todo-tag", "pinned"),
              webEntry("core/navigation.conversation-row-machine", "hidden"),
              webEntry("core/navigation.conversation-row-origin", "pinned"),
              webEntry("core/navigation.conversation-row-timestamp", "pinned"),
              webEntry("core/navigation.conversation-row-secondary-hints", "pinned"),
              webEntry("core/navigation.conversation-row-direction-badge", "pinned"),
              webEntry("core/navigation.conversation-create-direction", "hidden"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/navigation.sidebar-hover-card"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/navigation.hover-preview", "pinned"),
              webEntry("core/navigation.hover-chips", "pinned"),
              webEntry("core/navigation.hover-activity", "pinned"),
              webEntry("core/navigation.hover-machine", "pinned"),
              webEntry("core/navigation.hover-workspace", "pinned"),
              webEntry("core/navigation.hover-branch", "pinned"),
              webEntry("core/navigation.hover-source", "pinned"),
              webEntry("core/navigation.hover-todo", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/usage.popover"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/usage.refresh", "pinned"),
              webEntry("core/usage.view-toggle", "pinned"),
              webEntry("core/usage.scale-toggle", "pinned"),
              webEntry("core/usage.pinned-bar", "pinned"),
              webEntry("core/usage.reset-timeline", "pinned"),
              webEntry("core/usage.unconnected", "pinned"),
            ],
          },
        ],
      },
    };

    const patches: UIPlacementPatch[] = [];
    await seedLivePlacements(phase8Snap, (patch) => {
      patches.push(patch);
      return Response.json({
        layout: {
          ...phase8Snap.layout,
          revision: uIPlacementRevision(`rev-p8-${patches.length + 1}`),
        },
        recommendation: phase8Snap.recommendation,
      });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // 1. All 11 default-pinned sidebar-conversations elements render in the 1:1 sidebar preview.
    for (const id of [
      "core/navigation.conversation-pinned-section",
      "core/navigation.conversation-tag-groups",
      "core/navigation.conversation-waiting-section",
      "core/navigation.conversation-recent-section",
      "core/navigation.conversation-direction-todos",
      "core/navigation.conversation-direction-details",
      "core/navigation.conversation-row-todo-tag",
      "core/navigation.conversation-row-timestamp",
      "core/navigation.conversation-row-secondary-hints",
    ]) {
      expect(host.querySelector(`[data-ui-placement="${id}"]`), `preview renders ${id}`).not.toBeNull();
    }
    // Machine badge defaults hidden and stays absent from the 1:1 preview until Show hidden or explicit opt-in.
    expect(host.querySelector('[data-ui-placement="core/navigation.conversation-row-machine"]')).toBeNull();
    const showHiddenBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-show-hidden-toggle"]')!;
    expect(showHiddenBtn).not.toBeNull();
    await act(async () => showHiddenBtn.click());
    await flush();
    const ghostMachineBadge = host.querySelector<HTMLButtonElement>('[data-ui-placement="core/navigation.conversation-row-machine"]')!;
    expect(ghostMachineBadge).not.toBeNull();
    expect(ghostMachineBadge.dataset.uiGhost).toBe("true");
    await act(async () => ghostMachineBadge.click());
    await flush();
    expect(host.querySelector<HTMLElement>('[data-ui-placement="core/navigation.conversation-row-machine"]')?.dataset.uiFocused).toBe("true");
    await act(async () => showHiddenBtn.click());
    await flush();

    // 2. Clicking the Hover Card trigger reveals the 1:1 hover card preview and inline Quick-Edit popover,
    //    and hiding an unadopted entry emits atomic [adopt_recommendation, set_visibility].
    const hoverTrigger = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-hover-card-trigger"]')!;
    expect(hoverTrigger).not.toBeNull();
    await act(async () => hoverTrigger.click());
    await flush();
    expect(host.querySelector('[data-testid="uil-preview-hover-card"]')).not.toBeNull();
    const hoverPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(hoverPop.dataset.popoverRegion).toBe("core/navigation.sidebar-hover-card");
    await act(async () => {
      hoverPop.querySelector<HTMLButtonElement>('[data-rpop-vis="core/navigation.hover-branch:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations[0]).toMatchObject({
      op: "adopt_recommendation",
      confirmed: [{ target: { region_id: "core/navigation.sidebar-hover-card", id: "core/navigation.hover-branch" }, leaf: "binding" }],
    });
    expect(patches[0].operations[1]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/navigation.sidebar-hover-card", scope: "web:regular", id: "core/navigation.hover-branch" },
      visibility: "hidden",
    });
    for (const op of patches[0].operations) assertValidWireOp(op);

    // 3. Clicking the Usage Popover trigger reveals the 1:1 Usage Popover preview and inline Quick-Edit popover,
    //    and hiding an unadopted entry emits atomic [adopt_recommendation, set_visibility].
    const usageTrigger = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-usage-popover-trigger"]')!;
    expect(usageTrigger).not.toBeNull();
    await act(async () => usageTrigger.click());
    await flush();
    expect(host.querySelector('[data-testid="uil-preview-usage-popover"]')).not.toBeNull();
    const usagePop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(usagePop.dataset.popoverRegion).toBe("core/usage.popover");
    await act(async () => {
      usagePop.querySelector<HTMLButtonElement>('[data-rpop-vis="core/usage.reset-timeline:hidden"]')!.click();
    });
    await flush();
    expect(patches).toHaveLength(2);
    expect(patches[1].operations[0]).toMatchObject({
      op: "adopt_recommendation",
      confirmed: [{ target: { region_id: "core/usage.popover", id: "core/usage.reset-timeline" }, leaf: "binding" }],
    });
    expect(patches[1].operations[1]).toMatchObject({
      op: "set_visibility",
      target: { region_id: "core/usage.popover", scope: "web:regular", id: "core/usage.reset-timeline" },
      visibility: "hidden",
    });
    for (const op of patches[1].operations) assertValidWireOp(op);
  });

  it("renders Phase 8-2 Chat canvas 1:1 preview and locks answer-body visibility while allowing vertical reorder", async () => {
    const webEntry = (id: string, visibility: "pinned" | "more" | "hidden") => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] },
    });
    const phase82Snap: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-p8-2"),
        baseline: [],
        overrides: [],
      },
      recommendation: {
        digest: "digest-p8-2",
        baseline: [
          {
            region_id: uIPlacementRegionID("core/conversation.chrome"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/conversation.nav-rail", "pinned"),
              webEntry("core/conversation.relation-bar", "pinned"),
              webEntry("core/conversation.topics-bar", "pinned"),
              webEntry("core/conversation.pinned-anchor-bar", "pinned"),
              webEntry("core/conversation.goal-bar", "pinned"),
              webEntry("core/conversation.running-status-bar", "pinned"),
              webEntry("core/conversation.queue-strip", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/conversation.task-tray"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/conversation.task-tray-bar", "pinned"),
              webEntry("core/conversation.task-tray-needs", "pinned"),
              webEntry("core/conversation.task-tray-running", "pinned"),
              webEntry("core/conversation.task-tray-verify", "pinned"),
              webEntry("core/conversation.task-tray-parked", "pinned"),
              webEntry("core/conversation.task-tray-review", "pinned"),
              webEntry("core/conversation.task-tray-finished", "pinned"),
              webEntry("core/conversation.task-tray-wrapup", "pinned"),
              webEntry("core/conversation.task-tray-summary", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/composer.status-bar"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/composer.status-source", "pinned"),
              webEntry("core/composer.status-workspace", "pinned"),
              webEntry("core/composer.status-quota", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/message.process-blocks"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/message.thinking-block", "pinned"),
              webEntry("core/message.work-steps", "pinned"),
              webEntry("core/message.answer-body", "pinned"),
              webEntry("core/message.turn-sources", "pinned"),
              webEntry("core/message.turn-changes", "pinned"),
            ],
          },
          {
            region_id: uIPlacementRegionID("core/composer.actions"),
            scope: uIPlacementScope("global"),
            entries: [
              webEntry("core/composer.open-attachments", "pinned"),
              webEntry("core/composer.model", "pinned"),
              webEntry("module/voice/dictation", "pinned"),
              webEntry("core/composer.context-meter", "pinned"),
              webEntry("core/composer.permission-mode", "pinned"),
            ],
          },
        ],
      },
    };

    const patches: UIPlacementPatch[] = [];
    await seedLivePlacements(phase82Snap, (patch) => {
      patches.push(patch);
      return Response.json({
        layout: {
          ...phase82Snap.layout,
          revision: uIPlacementRevision(`rev-p82-${patches.length + 1}`),
        },
        recommendation: phase82Snap.recommendation,
      });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // 1. Verify 1:1 Chat canvas renders nav rail, top chrome, process blocks, task tray and permission picker. Standard has nothing in the status bar, so there is none.
    expect(host.querySelector('[data-testid="uil-preview-nav-rail"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-chat-chrome-top"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-process-blocks"]')?.getAttribute("data-process-block-order")).toBe(
      "core/message.thinking-block,core/message.work-steps,core/message.answer-body,core/message.turn-sources,core/message.turn-changes",
    );
    expect(host.querySelector('[data-testid="uil-preview-task-tray"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-permission-picker"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-preview-composer-status-bar"]')).toBeNull();

    // 2. Open inline Quick-Edit popover for core/message.process-blocks.
    const processZone = host.querySelector<HTMLElement>('[data-uil-slot="core/message.process-blocks"]')!;
    await act(async () => processZone.click());
    await flush();

    const pop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(pop.dataset.popoverRegion).toBe("core/message.process-blocks");

    // answer-body has NO hide button and is badged as locked/protected, yet its Move Up button is enabled!
    const answerRow = pop.querySelector<HTMLElement>('[data-rpop-row="core/message.answer-body"]')!;
    expect(answerRow.querySelector('[data-visibility-locked="true"]')).not.toBeNull();
    expect(answerRow.querySelector('[data-rpop-vis="core/message.answer-body:hidden"]')).toBeNull();
    const moveUpBtn = answerRow.querySelector<HTMLButtonElement>('[data-rpop-move="core/message.answer-body:up"]')!;
    expect(moveUpBtn.disabled).toBe(false);

    // Clicking Move Up on unadopted answer-body dispatches atomic [adopt_recommendation, move_before].
    await act(async () => moveUpBtn.click());
    await flush();
    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toMatchObject([
      { op: "adopt_recommendation", confirmed: [
        { target: { id: "core/message.work-steps" }, leaf: "binding" },
        { target: { id: "core/message.answer-body" }, leaf: "binding" },
      ] },
      { op: "move_before", target: { id: "core/message.answer-body" }, before_id: "core/message.work-steps" },
    ]);
    for (const op of patches[0].operations) assertValidWireOp(op);
  });

  it("previews single-region grouped updates, protects user customizations by default, commits atomically, and supports server-protected undo (#35732)", async () => {
    const headerRegion = uIPlacementRegionID("core/conversation.header");
    const footerRegion = uIPlacementRegionID("core/message.footer");
    const filesId = uIPlacementID("core/conversation.files");
    const shareId = uIPlacementID("core/conversation.share");
    const findId = uIPlacementID("core/conversation.find");
    const copyId = uIPlacementID("core/message.copy");
    const quoteId = uIPlacementID("core/message.quote");
    const webRegular = uIPlacementScope("web:regular");

    const preAdopt: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-base"),
        baseline: [
          {
            region_id: headerRegion,
            scope: uIPlacementScope("global"),
            limit: 3,
            entries: [
              { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: filesId, visibility: "more", binding: { hosts: ["web", "android"] } },
            ],
          },
          {
            region_id: footerRegion,
            scope: uIPlacementScope("global"),
            entries: [
              { id: copyId, visibility: "pinned", binding: { hosts: ["web", "android"] } },
            ],
          },
        ],
        overrides: [
          {
            region_id: headerRegion,
            scope: webRegular,
            entries: [{ id: TASKS_ID, visibility: "hidden" }],
          },
        ],
      },
      recommendation: {
        digest: "rec-digest-s2",
        baseline: [
          {
            region_id: headerRegion,
            scope: uIPlacementScope("global"),
            limit: 4,
            entries: [
              { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: filesId, visibility: "pinned", binding: { hosts: ["web", "android"] } },
              { id: shareId, visibility: "more", binding: { hosts: ["web", "android"] } },
              { id: findId, visibility: "more", binding: { hosts: ["web", "android"] } },
            ],
          },
          {
            region_id: footerRegion,
            scope: uIPlacementScope("global"),
            entries: [
              { id: copyId, visibility: "pinned", binding: { hosts: ["web", "android"] } },
              { id: quoteId, visibility: "pinned", binding: { hosts: ["web", "android"] } },
            ],
          },
        ],
      },
    };

    const postAdopt: PublicPlacements = {
      layout: {
        ...preAdopt.layout,
        revision: uIPlacementRevision("rev-adopted"),
        baseline: [
          {
            region_id: headerRegion,
            scope: uIPlacementScope("global"),
            limit: 4,
            entries: [
              { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: filesId, visibility: "pinned", binding: { hosts: ["web", "android"] } },
              { id: shareId, visibility: "more", binding: { hosts: ["web", "android"] } },
              { id: findId, visibility: "more", binding: { hosts: ["web", "android"] } },
            ],
          },
          preAdopt.layout.baseline[1]!,
        ],
      },
      recommendation: preAdopt.recommendation,
      protected_undo: {
        revision: uIPlacementRevision("rev-adopted"),
        scopes: [webRegular],
      },
    };

    const postUndo: PublicPlacements = {
      layout: {
        ...preAdopt.layout,
        revision: uIPlacementRevision("rev-undone"),
      },
      recommendation: preAdopt.recommendation,
    };

    const prePlan: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("rev-base"),
      scope: webRegular,
      source: { kind: "recommendation" },
      plan_digest: "plan-digest-s2",
      changes: [
        {
          key: `${headerRegion}:${TASKS_ID}:visibility`,
          region_id: headerRegion,
          id: TASKS_ID,
          leaf: "visibility",
          write_scope: webRegular,
          current: { visibility: "hidden" },
          target: { visibility: "pinned" },
          state: "overrides",
        },
        {
          key: `${headerRegion}:${filesId}:visibility`,
          region_id: headerRegion,
          id: filesId,
          leaf: "visibility",
          write_scope: webRegular,
          current: { visibility: "more" },
          target: { visibility: "pinned" },
          state: "update",
        },
        {
          key: `${headerRegion}:${shareId}:binding`,
          region_id: headerRegion,
          id: shareId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "more" },
          state: "new",
        },
        {
          key: `${headerRegion}:${findId}:binding`,
          region_id: headerRegion,
          id: findId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "more" },
          state: "new",
        },
        {
          key: `${headerRegion}::limit`,
          region_id: headerRegion,
          leaf: "limit",
          write_scope: webRegular,
          current: { limit: 3 },
          target: { limit: 4 },
          state: "update",
        },
        {
          key: `${footerRegion}:${quoteId}:binding`,
          region_id: footerRegion,
          id: quoteId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "pinned" },
          state: "new",
        },
      ],
    };

    let activePlan: UIPlacementPlan = prePlan;
    const patches: UIPlacementPatch[] = [];
    const { setCurrent } = await seedLivePlacements(
      preAdopt,
      (patch) => {
        patches.push(patch);
        if (patch.operations[0]?.op === "apply_plan") {
          setCurrent(postAdopt);
          activePlan = { ...prePlan, revision: postAdopt.layout.revision, changes: [] };
          return Response.json({ layout: postAdopt.layout, protected_undo: postAdopt.protected_undo });
        }
        if (patch.operations[0]?.op === "undo_grouped_adoption") {
          setCurrent(postUndo);
          activePlan = { ...prePlan, revision: postUndo.layout.revision };
          return Response.json({ layout: postUndo.layout });
        }
        return Response.json({ layout: preAdopt.layout });
      },
      ["ui_placements_plan_v1"],
      () => Response.json(activePlan),
    );

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // 1. Older/pre-adoption state has NO protected undo banner
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).toBeNull();

    // 2. Both native-bound regions (conversation header & message footer) surface recommendation update banners;
    //    regions with no recommendation diff render NO banner.
    const headerBanner = host.querySelector<HTMLElement>('[data-adopt-trigger="core/conversation.header"]');
    const footerBanner = host.querySelector<HTMLElement>('[data-adopt-trigger="core/message.footer"]');
    const composerBanner = host.querySelector<HTMLElement>('[data-adopt-trigger="core/composer.actions"]');
    expect(headerBanner).not.toBeNull();
    expect(footerBanner).not.toBeNull();
    expect(composerBanner).toBeNull();

    // 3. Open preview dialog for conversation header
    const reviewBtn = host.querySelector<HTMLButtonElement>('[data-adopt-trigger="core/conversation.header"]')!;
    await act(async () => reviewBtn.click());
    await flush(12);

    const dialog = document.body.querySelector<HTMLElement>('[data-testid="uil-adopt-dialog"]')!;
    expect(dialog).not.toBeNull();
    expect(dialog.dataset.adoptRegion).toBe("core/conversation.header");

    // 4. Verify safe vs customized grouping and default checkboxes (custom override is UNCHECKED by default!)
    const safeGroup = dialog.querySelector('[data-adopt-group="safe"]');
    const overrideGroup = dialog.querySelector('[data-adopt-group="override"]');
    expect(safeGroup).not.toBeNull();
    expect(overrideGroup).not.toBeNull();

    const tasksCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}:${TASKS_ID}:visibility"]`,
    )!;
    const filesCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}:${filesId}:visibility"]`,
    )!;
    const shareCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}:${shareId}:binding"]`,
    )!;
    const findCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}:${findId}:binding"]`,
    )!;
    const limitCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}::limit"]`,
    )!;

    expect(tasksCheck.checked).toBe(false);
    expect(filesCheck.checked).toBe(true);
    expect(shareCheck.checked).toBe(true);
    expect(findCheck.checked).toBe(true);
    expect(limitCheck.checked).toBe(true);
    expect(dialog.querySelector(`[data-adopt-custom-badge="${headerRegion}:${TASKS_ID}:visibility"]`)).not.toBeNull();
    expect(dialog.querySelector(`[data-adopt-diff="${headerRegion}:${shareId}:binding"]`)?.textContent).toContain("Not added");

    // 4b. Unchecking all safe items disables confirm; re-checking restores it; toggling custom item works too.
    const confirmBtn = dialog.querySelector<HTMLButtonElement>('[data-testid="uil-adopt-confirm"]')!;
    for (const cb of [filesCheck, shareCheck, findCheck, limitCheck]) {
      await act(async () => cb.click());
    }
    expect(confirmBtn.disabled).toBe(true);
    // Toggle custom item on then back off so user can opt in/out per item
    await act(async () => tasksCheck.click());
    expect(tasksCheck.checked).toBe(true);
    expect(confirmBtn.disabled).toBe(false);
    await act(async () => tasksCheck.click());
    expect(tasksCheck.checked).toBe(false);
    expect(confirmBtn.disabled).toBe(true);
    for (const cb of [filesCheck, shareCheck, findCheck, limitCheck]) {
      await act(async () => cb.click());
    }
    expect(confirmBtn.disabled).toBe(false);

    // 5. Confirm without checking the customized entry -> single atomic apply_plan preserving tasks override
    await act(async () => confirmBtn.click());
    await flush(16);

    expect(patches).toHaveLength(1);
    expect(patches[0].revision).toBe("rev-base");
    expect(patches[0].operations).toEqual([
      {
        op: "apply_plan",
        revision: "rev-base",
        plan_digest: "plan-digest-s2",
        scope: webRegular,
        source: { kind: "recommendation" },
        selected: [
          `${headerRegion}:${filesId}:visibility`,
          `${headerRegion}:${shareId}:binding`,
          `${headerRegion}:${findId}:binding`,
          `${headerRegion}::limit`,
        ],
      },
    ]);
    for (const op of patches[0].operations) assertValidWireOp(op);

    // 6. Dialog closes, canonical GET publishes protected_undo -> server-protected undo banner appears!
    expect(document.body.querySelector('[data-testid="uil-adopt-dialog"]')).toBeNull();
    const undoBanner = host.querySelector<HTMLElement>('[data-testid="uil-protected-undo-banner"]')!;
    expect(undoBanner).not.toBeNull();
    expect(undoBanner.dataset.protectedUndoRevision).toBe("rev-adopted");

    // 7. Click server-protected undo -> single atomic PATCH undo_grouped_adoption, restores pre-adoption state & hides banner
    const undoBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-protected-undo-btn"]')!;
    await act(async () => undoBtn.click());
    await flush(16);

    expect(patches).toHaveLength(2);
    expect(patches[1]).toEqual({
      owner: OWNER,
      revision: "rev-adopted",
      operations: [{ op: "undo_grouped_adoption", revision: "rev-adopted" }],
    });
    expect("target" in patches[1].operations[0]!).toBe(false);
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).toBeNull();
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("rev-undone");
  });

  it("handles protected_undo across reload, concurrent conflict reread, and older Hub degradation (#35732)", async () => {
    const webRegular = uIPlacementScope("web:regular");
    const withProtectedUndo: PublicPlacements = {
      ...makeSnapshot({ revision: "rev-from-other-client", withSecondEntry: true }),
      protected_undo: {
        revision: uIPlacementRevision("rev-from-other-client"),
        scopes: [webRegular],
      },
    };
    const concurrentLatest = makeSnapshot({
      revision: "rev-concurrent-edit",
      withSecondEntry: true,
      headerRegularOverrides: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: webRegular,
          entries: [{ id: TASKS_ID, visibility: "hidden" }],
        },
      ],
    });

    const patches: UIPlacementPatch[] = [];
    const { setCurrent } = await seedLivePlacements(withProtectedUndo, (patch) => {
      patches.push(patch);
      // Simulate another client/tab committing an edit first -> 409 revision_conflict with reread: true
      setCurrent(concurrentLatest);
      return Response.json({ code: "revision_conflict", reread: true }, { status: 409 });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // Server-backed undo banner is visible immediately on fresh mount (survives page reload / cross-client)
    const undoBanner = host.querySelector<HTMLElement>('[data-testid="uil-protected-undo-banner"]');
    expect(undoBanner).not.toBeNull();

    // Click undo -> receives 409 reread, syncs latest layout, hides stale undo banner, shows conflict notice
    const undoBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-protected-undo-btn"]')!;
    await act(async () => undoBtn.click());
    await flush(16);

    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      { op: "undo_grouped_adoption", revision: "rev-from-other-client" },
    ]);
    expect(publicPlacementsSnapshot()?.layout.revision).toBe("rev-concurrent-edit");
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).toBeNull();
    const conflictBanner = host.querySelector<HTMLElement>('[data-testid="uil-conflict-banner"]');
    expect(conflictBanner).not.toBeNull();
    expect(conflictBanner?.textContent).toContain("Newer changes were made elsewhere");
  });

  it("redirects the core/message.background-activity anchor in ChatScene straight to the Background & Timeline scene without firing a legacy PATCH (#37328 Slice 3)", async () => {
    const processRegion = uIPlacementRegionID("core/message.process-blocks");
    const bgId = uIPlacementID("core/message.background-activity");
    const globalScope = uIPlacementScope("global");
    const webRegular = uIPlacementScope("web:regular");
    const webEntry = (id: string, visibility: "pinned" | "more" | "hidden") => ({
      id: uIPlacementID(id),
      visibility,
      binding: { hosts: ["web"] },
    });
    const baseEntries = [
      webEntry(bgId, "hidden"),
      webEntry("core/message.thinking-block", "pinned"),
      webEntry("core/message.work-steps", "pinned"),
      webEntry("core/message.answer-body", "pinned"),
      webEntry("core/message.turn-sources", "pinned"),
      webEntry("core/message.turn-changes", "pinned"),
    ];
    const snap: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-bg-redirect"),
        baseline: [{ region_id: processRegion, scope: globalScope, entries: baseEntries }],
        overrides: [],
      },
      recommendation: {
        digest: "digest-bg-redirect",
        baseline: [{ region_id: processRegion, scope: globalScope, entries: baseEntries }],
        entry_choices: [{ scope: globalScope, region_id: processRegion, id: bgId, visibilities: ["hidden", "pinned"] }],
      },
      effective: [
        { region_id: processRegion, scope: globalScope, entries: baseEntries },
        { region_id: processRegion, scope: webRegular, entries: baseEntries },
      ],
    };

    const patches: UIPlacementPatch[] = [];
    await seedLivePlacements(snap, (patch) => {
      patches.push(patch);
      return Response.json({ layout: snap.layout, recommendation: snap.recommendation });
    });

    await act(async () => {
      root.render(<InterfaceLayoutPage />);
    });
    await flush(12);

    // 1. ChatScene renders the compatibility redirect anchor (no legacy expanded preview).
    const bgBtn = host.querySelector<HTMLButtonElement>('[data-testid="uil-preview-background-activity"]')!;
    expect(bgBtn).not.toBeNull();
    expect(bgBtn.dataset.bgActivityRedirect).toBe("true");
    expect(host.querySelector('[data-testid="uil-preview-background-activity-expanded"]')).toBeNull();

    // 2. RegionQuickPopover still exposes process-blocks region controls cleanly.
    const processZone = host.querySelector<HTMLElement>('[data-uil-slot="core/message.process-blocks"]')!;
    await act(async () => processZone.click());
    await flush();
    const pop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    const bgRow = pop.querySelector<HTMLElement>(`[data-rpop-row="${bgId}"]`)!;
    expect(bgRow).not.toBeNull();
    expect(bgRow.querySelector<HTMLButtonElement>(`[data-rpop-move="${bgId}:up"]`)?.disabled).toBe(true);
    expect(bgRow.querySelector<HTMLButtonElement>(`[data-rpop-move="${bgId}:down"]`)?.disabled).toBe(true);

    // 3. Clicking the redirect anchor switches directly to the independent Background & Timeline scene with 0 legacy PATCHes.
    await act(async () => bgBtn.click());
    await flush(14);
    expect(patches).toHaveLength(0);
    const sceneTrigger = host.querySelector<HTMLElement>('[data-testid="uil-scene-trigger"]')!;
    expect(sceneTrigger.dataset.activeScene).toBe("timeline");
    // Older Hub without recommendation.timeline degrades gracefully to read-only notice without crashing.
    expect(host.querySelector('[data-testid="uil-timeline-unsupported"]')).not.toBeNull();
  });

  it("single-region adoption appends clear_override in the same atomic PATCH when user explicitly opts into a custom override (#38412)", async () => {
    const headerRegion = uIPlacementRegionID("core/conversation.header");
    const shareId = uIPlacementID("core/conversation.share");
    const webRegular = uIPlacementScope("web:regular");
    const globalScope = uIPlacementScope("global");

    const preSnap: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-single-1"),
        baseline: [
          {
            region_id: headerRegion,
            scope: globalScope,
            entries: [{ id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
        ],
        overrides: [
          {
            region_id: headerRegion,
            scope: webRegular,
            entries: [{ id: TASKS_ID, visibility: "hidden" }],
          },
        ],
      },
      recommendation: {
        digest: "digest-single-optin",
        baseline: [
          {
            region_id: headerRegion,
            scope: globalScope,
            entries: [
              { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: shareId, visibility: "more", binding: { hosts: ["web"] } },
            ],
          },
        ],
      },
    };
    const postSnap: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-single-2"),
        baseline: preSnap.recommendation.baseline,
        overrides: [],
      },
      recommendation: preSnap.recommendation,
      protected_undo: { revision: uIPlacementRevision("rev-single-2"), scopes: [webRegular] },
    };

    const singlePlan: UIPlacementPlan = {
      owner: OWNER,
      revision: uIPlacementRevision("rev-single-1"),
      scope: webRegular,
      source: { kind: "recommendation" },
      plan_digest: "plan-single-1",
      changes: [
        {
          key: `${headerRegion}:${TASKS_ID}:visibility`,
          region_id: headerRegion,
          id: TASKS_ID,
          leaf: "visibility",
          write_scope: webRegular,
          current: { visibility: "hidden" },
          target: { visibility: "pinned" },
          state: "overrides",
        },
        {
          key: `${headerRegion}:${shareId}:binding`,
          region_id: headerRegion,
          id: shareId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "more" },
          state: "new",
        },
      ],
    };
    let activeSinglePlan: UIPlacementPlan = singlePlan;

    const patches: UIPlacementPatch[] = [];
    const { setCurrent } = await seedLivePlacements(
      preSnap,
      (patch) => {
        patches.push(patch);
        setCurrent(postSnap);
        activeSinglePlan = { ...singlePlan, revision: postSnap.layout.revision, changes: [] };
        return Response.json({ layout: postSnap.layout, protected_undo: postSnap.protected_undo });
      },
      ["ui_placements_plan_v1"],
      () => Response.json(activeSinglePlan),
    );

    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(12);

    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-adopt-trigger="core/conversation.header"]')!.click();
    });
    await flush(12);

    const dialog = document.body.querySelector<HTMLElement>('[data-testid="uil-adopt-dialog"]')!;
    const tasksCheck = dialog.querySelector<HTMLInputElement>(
      `[data-adopt-checkbox="${headerRegion}:${TASKS_ID}:visibility"]`,
    )!;
    expect(tasksCheck.checked).toBe(false);
    await act(async () => tasksCheck.click());
    expect(tasksCheck.checked).toBe(true);

    await act(async () => {
      dialog.querySelector<HTMLButtonElement>('[data-testid="uil-adopt-confirm"]')!.click();
    });
    await flush(16);

    expect(patches).toHaveLength(1);
    expect(patches[0].operations).toEqual([
      {
        op: "apply_plan",
        revision: "rev-single-1",
        plan_digest: "plan-single-1",
        scope: webRegular,
        source: { kind: "recommendation" },
        selected: [`${headerRegion}:${TASKS_ID}:visibility`, `${headerRegion}:${shareId}:binding`],
      },
    ]);
    for (const op of patches[0].operations) assertValidWireOp(op);
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).not.toBeNull();
  });

  it("surfaces overall layout recommendation banner, supports dismiss-by-digest resurfacing, lazy grouped preview, 409 reread without replay, override clear, and protected undo (#38412)", async () => {
    const headerRegion = uIPlacementRegionID("core/conversation.header");
    const footerRegion = uIPlacementRegionID("core/message.footer");
    const shareId = uIPlacementID("core/conversation.share");
    const copyId = uIPlacementID("core/message.copy");
    const editId = uIPlacementID("core/message.edit");
    const webRegular = uIPlacementScope("web:regular");
    const globalScope = uIPlacementScope("global");

    const preOverall: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-ov-1"),
        baseline: [
          {
            region_id: headerRegion,
            scope: globalScope,
            limit: 3,
            entries: [{ id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
          {
            region_id: footerRegion,
            scope: globalScope,
            entries: [{ id: copyId, visibility: "more", binding: { hosts: ["web"] } }],
          },
        ],
        overrides: [
          {
            region_id: headerRegion,
            scope: webRegular,
            entries: [{ id: TASKS_ID, visibility: "hidden" }],
          },
        ],
      },
      recommendation: {
        digest: "rec-digest-v1",
        baseline: [
          {
            region_id: headerRegion,
            scope: globalScope,
            limit: 4,
            entries: [
              { id: TASKS_ID, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: shareId, visibility: "more", binding: { hosts: ["web"] } },
            ],
          },
          {
            region_id: footerRegion,
            scope: globalScope,
            entries: [
              { id: copyId, visibility: "pinned", binding: { hosts: ["web"] } },
              { id: editId, visibility: "pinned", binding: { hosts: ["web"] } },
            ],
          },
        ],
      },
    };

    const refreshedAfterConflict: PublicPlacements = {
      ...preOverall,
      layout: {
        ...preOverall.layout,
        revision: uIPlacementRevision("rev-ov-2"),
      },
    };

    const postOverall: PublicPlacements = {
      layout: {
        owner: OWNER,
        revision: uIPlacementRevision("rev-ov-3"),
        baseline: preOverall.recommendation.baseline,
        overrides: [],
      },
      recommendation: preOverall.recommendation,
      protected_undo: {
        revision: uIPlacementRevision("rev-ov-3"),
        scopes: [webRegular],
      },
    };

    const postUndo: PublicPlacements = {
      ...preOverall,
      layout: {
        ...preOverall.layout,
        revision: uIPlacementRevision("rev-ov-4"),
      },
    };

    const newerDigestSnap: PublicPlacements = {
      ...postUndo,
      recommendation: {
        ...preOverall.recommendation,
        digest: "rec-digest-v2",
      },
    };

    const makeOverallPlan = (revision: typeof preOverall.layout.revision, digest: string): UIPlacementPlan => ({
      owner: OWNER,
      revision,
      scope: webRegular,
      source: { kind: "recommendation" },
      plan_digest: digest,
      changes: [
        {
          key: `${headerRegion}:${TASKS_ID}:visibility`,
          region_id: headerRegion,
          id: TASKS_ID,
          leaf: "visibility",
          write_scope: webRegular,
          current: { visibility: "hidden" },
          target: { visibility: "pinned" },
          state: "overrides",
        },
        {
          key: `${headerRegion}:${shareId}:binding`,
          region_id: headerRegion,
          id: shareId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "more" },
          state: "new",
        },
        {
          key: `${headerRegion}::limit`,
          region_id: headerRegion,
          leaf: "limit",
          write_scope: webRegular,
          current: { limit: 3 },
          target: { limit: 4 },
          state: "update",
        },
        {
          key: `${footerRegion}:${copyId}:visibility`,
          region_id: footerRegion,
          id: copyId,
          leaf: "visibility",
          write_scope: webRegular,
          current: { visibility: "more" },
          target: { visibility: "pinned" },
          state: "update",
        },
        {
          key: `${footerRegion}:${editId}:binding`,
          region_id: footerRegion,
          id: editId,
          leaf: "binding",
          write_scope: webRegular,
          target: { visibility: "pinned" },
          state: "new",
        },
      ],
    });
    let activeOverallPlan: UIPlacementPlan = makeOverallPlan(preOverall.layout.revision, "overall-plan-v1");

    let patchAttempt = 0;
    const patches: UIPlacementPatch[] = [];
    const { setCurrent, socket } = await seedLivePlacements(
      preOverall,
      (patch) => {
        patches.push(patch);
        patchAttempt += 1;
        if (patchAttempt === 1) {
          // First confirm hits 409 plan_conflict -> re-preview, NEVER auto-replays!
          setCurrent(refreshedAfterConflict);
          activeOverallPlan = makeOverallPlan(refreshedAfterConflict.layout.revision, "overall-plan-v2");
          return Response.json({ code: "plan_conflict", reread: true }, { status: 409 });
        }
        if (patch.operations[0]?.op === "apply_plan") {
          setCurrent(postOverall);
          activeOverallPlan = { ...activeOverallPlan, revision: postOverall.layout.revision, changes: [] };
          return Response.json({ layout: postOverall.layout, protected_undo: postOverall.protected_undo });
        }
        if (patch.operations[0]?.op === "undo_grouped_adoption") {
          setCurrent(postUndo);
          activeOverallPlan = makeOverallPlan(postUndo.layout.revision, "overall-plan-v3");
          return Response.json({ layout: postUndo.layout });
        }
        return Response.json({ layout: preOverall.layout });
      },
      ["ui_placements_plan_v1"],
      () => Response.json(activeOverallPlan),
    );

    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(12);

    // 1. Discovery banner appears with total change count (5 changes across 2 regions: 4 safe + 1 custom).
    const banner = host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')!;
    expect(banner).not.toBeNull();
    expect(banner.dataset.overallAdoptDigest).toBe("rec-digest-v1");
    expect(banner.dataset.overallAdoptTotal).toBe("5");

    // 2. Open lazy-loaded multi-region preview dialog.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-trigger"]')!.click();
    });
    await flush(12);

    const dialog = () => overlay("uil-overall-adopt-dialog");
    expect(dialog()).not.toBeNull();
    expect(dialog()!.querySelector('[data-overall-adopt-region="core/conversation.header"]')).not.toBeNull();
    expect(dialog()!.querySelector('[data-overall-adopt-region="core/message.footer"]')).not.toBeNull();

    // Safe items checked by default; custom override unchecked by default with explicit badge.
    const tasksCheck = () =>
      dialog()!.querySelector<HTMLInputElement>(`[data-overall-adopt-checkbox="${headerRegion}:${TASKS_ID}:visibility"]`)!;
    const shareCheck = () =>
      dialog()!.querySelector<HTMLInputElement>(`[data-overall-adopt-checkbox="${headerRegion}:${shareId}:binding"]`)!;
    expect(tasksCheck().checked).toBe(false);
    expect(shareCheck().checked).toBe(true);
    expect(dialog()!.querySelector(`[data-overall-adopt-custom-badge="${headerRegion}:${TASKS_ID}:visibility"]`)).not.toBeNull();
    expect(dialog()!.querySelector('[data-testid="uil-overall-adopt-selected-count"]')?.textContent).toContain("4");

    // Quick-select "Select all incl. custom" checks all 5 items and shows opt-in override warning.
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-select-all"]')!.click();
    });
    expect(tasksCheck().checked).toBe(true);
    expect(dialog()!.querySelector('[data-testid="uil-overall-adopt-override-note"]')).not.toBeNull();

    // Quick-select "Recommended defaults only" returns to 4 safe items; then re-select all 5 to confirm with override.
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-select-safe"]')!.click();
    });
    expect(tasksCheck().checked).toBe(false);
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-select-all"]')!.click();
    });
    expect(tasksCheck().checked).toBe(true);

    // 3. First confirm hits 409 -> dialog stays open, shows refreshed conflict notice, NO automatic replay.
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-confirm"]')!.click();
    });
    await flush(16);
    expect(patches).toHaveLength(1);
    expect(dialog()).not.toBeNull();
    expect(dialog()!.dataset.adoptRevision).toBe("rev-ov-2");
    expect(dialog()!.querySelector('[data-testid="uil-overall-adopt-conflict-notice"]')).not.toBeNull();

    // Re-select all after conflict reset (default resets to safe-only on revision change) and confirm cleanly.
    expect(tasksCheck().checked).toBe(false);
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-select-all"]')!.click();
    });
    await act(async () => {
      dialog()!.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-confirm"]')!.click();
    });
    await flush(16);

    expect(patches).toHaveLength(2);
    expect(patches[1].revision).toBe("rev-ov-2");
    expect(patches[1].operations).toEqual([
      {
        op: "apply_plan",
        revision: "rev-ov-2",
        plan_digest: "overall-plan-v2",
        scope: webRegular,
        source: { kind: "recommendation" },
        selected: [
          `${headerRegion}:${TASKS_ID}:visibility`,
          `${headerRegion}:${shareId}:binding`,
          `${headerRegion}::limit`,
          `${footerRegion}:${copyId}:visibility`,
          `${footerRegion}:${editId}:binding`,
        ],
      },
    ]);
    for (const op of patches[1].operations) assertValidWireOp(op);

    // 4. Dialog closes, overall banner disappears (zero remaining diffs), and server protected_undo banner appears!
    expect(dialog()).toBeNull();
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
    const undoBanner = host.querySelector<HTMLElement>('[data-testid="uil-protected-undo-banner"]')!;
    expect(undoBanner).not.toBeNull();

    // 5. One-step protected undo restores pre-adoption state (including cleared override), resurfacing the banner!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-protected-undo-btn"]')!.click();
    });
    await flush(16);
    expect(patches).toHaveLength(3);
    expect(patches[2].operations).toEqual([{ op: "undo_grouped_adoption", revision: "rev-ov-3" }]);
    expect(host.querySelector('[data-testid="uil-protected-undo-banner"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).not.toBeNull();

    // 6. Dismiss current digest -> hides banner locally for rec-digest-v1, resurfaces when server publishes rec-digest-v2!
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-overall-adopt-dismiss"]')!.click();
    });
    await flush(8);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();

    // Invalidate with a newer recommendation digest -> banner resurfaces automatically!
    setCurrent(newerDigestSnap);
    activeOverallPlan = makeOverallPlan(newerDigestSnap.layout.revision, "overall-plan-v4");
    await act(async () => {
      socket.push({ type: "ui_placements_changed", owner: OWNER });
    });
    await vi.waitFor(() =>
      expect(host.querySelector<HTMLElement>('[data-testid="uil-overall-adopt-banner"]')?.dataset.overallAdoptDigest).toBe(
        "rec-digest-v2",
      ),
    );
  });

  it("hides overall layout recommendation banner on legacy Hubs and when zero diffs exist (#38412)", async () => {
    // Legacy Hub (no ui_placements_v1 feature) -> no banner.
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(8);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();

    // Live Hub with ui_placements_plan_v1 and a zero-change server plan -> plan requested, no banner.
    const matched = makeSnapshot({ revision: "rev-zero-diff" });
    const planRequests: URL[] = [];
    const zeroDiffPlan: UIPlacementPlan = {
      owner: OWNER,
      revision: matched.layout.revision,
      scope: uIPlacementScope("web:regular"),
      source: { kind: "recommendation" },
      plan_digest: "zero-diff-plan-v1",
      changes: [],
    };
    await seedLivePlacements(matched, undefined, ["ui_placements_plan_v1"], (url) => {
      planRequests.push(url);
      return Response.json(zeroDiffPlan);
    });
    await vi.waitFor(() =>
      expect(
        planRequests.some(
          (url) =>
            url.searchParams.get("scope") === "web:regular" &&
            url.searchParams.get("source") === "recommendation",
        ),
      ).toBe(true),
    );
    await flush(12);
    expect(host.querySelector('[data-testid="uil-overall-adopt-banner"]')).toBeNull();
  });

  it("renders compact inspector cards with title, region, explicit description, and destination hints across regular, rich, protected, and nav controls", async () => {
    const composerRegion = uIPlacementRegionID("core/composer.actions");
    const modelId = uIPlacementID("core/composer.model");
    const attachId = uIPlacementID("core/composer.open-attachments");
    const globalScope = uIPlacementScope("global");
    const webRegular = uIPlacementScope("web:regular");

    const base = makeSnapshot({ revision: "rev-explain-1", withSecondEntry: true });
    let tasksVis: UIPlacementVisibility = "pinned";
    let modelVis: UIPlacementVisibility = "pinned";
    let modelSlot: string | undefined = "in-composer";

    const buildSnap = (rev: string): PublicPlacements => ({
      layout: {
        ...base.layout,
        revision: uIPlacementRevision(rev),
        baseline: [
          ...base.layout.baseline,
          {
            region_id: composerRegion,
            scope: globalScope,
            entries: [
              { id: attachId, visibility: "pinned", binding: { hosts: ["web"] as ("web")[] } },
              {
                id: modelId,
                visibility: "pinned",
                slot: uIPlacementSlotID("in-composer"),
                variant: uIPlacementEntryVariantID("full"),
                binding: { hosts: ["web"] as ("web")[] },
              },
            ],
          },
        ],
        overrides: [
          ...(tasksVis !== "pinned"
            ? [
                {
                  region_id: uIPlacementRegionID("core/conversation.header"),
                  scope: webRegular,
                  entries: [{ id: TASKS_ID, visibility: tasksVis }],
                },
              ]
            : []),
          ...(modelVis !== "pinned" || modelSlot !== "in-composer"
            ? [
                {
                  region_id: composerRegion,
                  scope: webRegular,
                  entries: [
                    {
                      id: modelId,
                      visibility: modelVis,
                      ...(modelSlot ? { slot: uIPlacementSlotID(modelSlot) } : {}),
                    },
                  ],
                },
              ]
            : []),
        ],
      },
      recommendation: {
        ...base.recommendation,
        baseline: [
          ...base.recommendation.baseline,
          {
            region_id: composerRegion,
            scope: globalScope,
            entries: [
              { id: attachId, visibility: "pinned", binding: { hosts: ["web"] as ("web")[] } },
              {
                id: modelId,
                visibility: "pinned",
                slot: uIPlacementSlotID("in-composer"),
                variant: uIPlacementEntryVariantID("full"),
                binding: { hosts: ["web"] as ("web")[] },
              },
            ],
          },
        ],
        entry_choices: [
          {
            region_id: composerRegion,
            scope: globalScope,
            id: modelId,
            slots: [uIPlacementSlotID("in-composer"), uIPlacementSlotID("bottom-bar")],
            visibilities: ["pinned", "more", "hidden"],
            variants: [uIPlacementEntryVariantID("full"), uIPlacementEntryVariantID("compact")],
          },
        ],
      },
      effective: [
        {
          region_id: uIPlacementRegionID("core/conversation.header"),
          scope: webRegular,
          entries: [
            { id: TASKS_ID, visibility: tasksVis, binding: { hosts: ["web"] as ("web")[] } },
            { id: uIPlacementID("core/conversation.files"), visibility: "pinned", binding: { hosts: ["web"] as ("web")[] } },
          ],
          limit: 4,
        },
        {
          region_id: composerRegion,
          scope: webRegular,
          entries: [
            { id: attachId, visibility: "pinned", binding: { hosts: ["web"] as ("web")[] } },
            {
              id: modelId,
              visibility: modelVis,
              ...(modelSlot ? { slot: uIPlacementSlotID(modelSlot) } : {}),
              variant: uIPlacementEntryVariantID("full"),
              binding: { hosts: ["web"] as ("web")[] },
            },
          ],
        },
      ],
    });

    let revNum = 1;
    const { setCurrent } = await seedLivePlacements(buildSnap("rev-explain-1"), (patch) => {
      for (const op of patch.operations) {
        if (op.op === "set_visibility" && op.target.id === TASKS_ID) tasksVis = op.visibility;
        if (op.op === "set_visibility" && op.target.id === modelId) modelVis = op.visibility;
        if (op.op === "set_slot" && op.target.id === modelId) modelSlot = op.slot;
      }
      revNum += 1;
      const next = buildSnap(`rev-explain-${revNum}`);
      setCurrent(next);
      return Response.json(next);
    }, ["ui_placements_entry_presentation_v1"]);

    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify(["home", "inbox", "kb", "settings"]));
    adoptSidebarPrefs({ order: ["home", "inbox", "kb", "settings"], shown: ["home"], hidden: [] });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(12);

    // 1. Regular control float card shows title, region, explicit description, and destination hints on More / Hide.
    const tasksBtn = host.querySelector<HTMLElement>(`[data-ui-placement="${CONVERSATION_TASKS}"]`)!;
    await act(async () => tasksBtn.click());
    await flush();

    const floatCard = () => overlay("uil-quick-popover")!;
    expect(floatCard()).not.toBeNull();
    expect(floatCard().querySelector('[data-testid="uil-float-title"]')?.textContent).toBe(
      t("settings-ui-layout.item_header_tasks"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-region"]')?.textContent).toBe(
      t("settings-ui-layout.slot_chat_header"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-desc"]')?.textContent).toBe(
      t("settings-ui-layout.item_header_tasks_desc"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-where-hint"]')).toBeNull();

    // Switch to More -> card stays open in place, renders More destination hint, and pulses header More trigger.
    await act(async () => {
      floatCard().querySelector<HTMLButtonElement>('[data-popover-vis="more"]')!.click();
    });
    await flush();
    const moreHint = floatCard().querySelector<HTMLElement>('[data-testid="uil-float-where-hint"]');
    expect(moreHint?.dataset.tone).toBe("more");
    expect(moreHint?.textContent).toBe(t("settings-ui-layout.float_where_more"));

    // Switch to Hidden -> card stays open in place and renders Hidden recovery hint.
    await act(async () => {
      floatCard().querySelector<HTMLButtonElement>('[data-popover-vis="hidden"]')!.click();
    });
    await flush();
    const hiddenHint = floatCard().querySelector<HTMLElement>('[data-testid="uil-float-where-hint"]');
    expect(hiddenHint?.dataset.tone).toBe("hidden");
    expect(hiddenHint?.textContent).toBe(t("settings-ui-layout.float_where_hidden"));

    // 2. Rich control float card (composer model) shows title, region, explicit description, and + menu destination hint.
    const modelBtn = host.querySelector<HTMLElement>('[data-ui-placement="core/composer.model"]')!;
    await act(async () => modelBtn.click());
    await flush();
    expect(floatCard().dataset.uilFloatRich).toBe("true");
    expect(floatCard().querySelector('[data-testid="uil-float-title"]')?.textContent).toBe(
      t("settings-ui-layout.item_composer_model"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-region"]')?.textContent).toBe(
      t("settings-ui-layout.slot_composer_unified"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-desc"]')?.textContent).toBe(
      t("settings-ui-layout.item_composer_model_desc"),
    );
    await act(async () => {
      floatCard().querySelector<HTMLButtonElement>('[data-popover-dest="more"]')!.click();
    });
    await flush();
    const plusHint = floatCard().querySelector<HTMLElement>('[data-testid="uil-float-where-hint"]');
    expect(plusHint?.dataset.tone).toBe("more");
    expect(plusHint?.textContent).toBe(t("settings-ui-layout.float_where_plus"));

    // 3. Protected control float card renders both functional description and protected reason.
    const sendProtected = host.querySelector<HTMLElement>('[data-ui-placement="protected/composer.send"]')!;
    await act(async () => sendProtected.click());
    await flush();
    expect(floatCard().querySelector('[data-testid="uil-float-title"]')?.textContent).toBe(
      t("settings-ui-layout.item_composer_send"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-desc"]')?.textContent).toBe(
      t("settings-ui-layout.item_composer_send_desc"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-protected-reason"]')?.textContent).toBe(
      t("settings-ui-layout.protected_send_reason"),
    );

    // 4. Sidebar navigation page float card shows title, Sidebar Navigation region, explicit nav description, and More hint.
    const homeNavBtn = host.querySelector<HTMLElement>('[data-ui-placement="nav:home"]')!;
    await act(async () => homeNavBtn.click());
    await flush();
    expect(floatCard().querySelector('[data-testid="uil-float-region"]')?.textContent).toBe(
      t("settings-ui-layout.slot_sidebar_nav"),
    );
    expect(floatCard().querySelector('[data-testid="uil-float-desc"]')?.textContent).toBe(
      t("settings-ui-layout.nav_page_desc_home"),
    );
    const groupSelect = floatCard().querySelector<HTMLSelectElement>('[data-testid="uil-float-group-select"]')!;
    await act(async () => {
      groupSelect.value = "more";
      groupSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });
    await flush();
    const navMoreHint = floatCard().querySelector<HTMLElement>('[data-testid="uil-float-where-hint"]');
    expect(navMoreHint?.dataset.tone).toBe("more");
    expect(navMoreHint?.textContent).toBe(t("settings-ui-layout.float_where_nav_more"));
  });

  it("renders explicit control descriptions in RegionQuickPopover, Feed RegionEditorBody, Fullscreen Inspector, and PrivateSavedPromptsEditor", async () => {
    setRoster({
      default: "m-alpha",
      managers: [{ id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true } as Manager],
    });
    setPairedToken("explain-private-token");

    const promptId = savedPromptPlacementID("prompt-daily");
    const snap = makeSnapshot({ revision: "rev-pop-desc-1", withSecondEntry: true });
    const privateSnap: PublicPlacements = {
      layout: {
        owner: { kind: "assistant_private", hub_scope: OWNER.hub_scope, manager_id: uIPlacementManagerID("m-alpha") },
        revision: uIPlacementRevision("priv-desc-1"),
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: promptId, visibility: "pinned", binding: { hosts: ["web"] } }],
          },
        ],
        overrides: [],
      },
      recommendation: {
        digest: "priv-desc-digest",
        baseline: [
          {
            region_id: COMPOSER_SAVED_PROMPTS_REGION,
            scope: uIPlacementScope("global"),
            entries: [{ id: promptId, visibility: "more", binding: { hosts: ["web"] } }],
          },
        ],
      },
    };

    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        const pathname = new URL(String(input), window.location.origin).pathname;
        if (pathname === "/api/v1/managers") {
          return Response.json({
            default: "m-alpha",
            managers: [{ id: "m-alpha", name: "Nova", online: true, ui_placements_v1: true }],
          });
        }
        if (pathname === PLACEMENTS_PATH) return Response.json(snap);
        if (pathname === "/api/v1/managers/m-alpha/navigation/placements") return Response.json(privateSnap);
        if (pathname === "/api/v1/assistant/saved-prompts") {
          return Response.json({
            prompts: [{ id: "prompt-daily", name: "daily", text: "Summarize today's highlights in three bullets." }],
          });
        }
        return Response.json({});
      }),
    );

    connect();
    FakeSocket.last.onopen!();
    FakeSocket.last.push({ type: "hello", features: [UI_PLACEMENTS_FEATURE], ui_placements_owner: OWNER });
    await flush(10);

    localStorage.setItem("persona.sidebar-enabled-pages", JSON.stringify(["home", "inbox", "kb", "settings"]));
    adoptSidebarPrefs({ order: ["home", "inbox", "kb", "settings"], shown: ["home"], hidden: [] });
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(14);

    // 1. Chat Header RegionQuickPopover renders explicit descKey text for rows (not hidden in title).
    const headerZone = host.querySelector<HTMLElement>('[data-uil-slot="core/conversation.header"]')!;
    await act(async () => headerZone.click());
    await flush();
    const headerPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    const tasksPopDesc = headerPop.querySelector<HTMLElement>(`[data-rpop-desc="${CONVERSATION_TASKS}"]`);
    expect(tasksPopDesc?.textContent).toBe(t("settings-ui-layout.item_header_tasks_desc"));

    // 2. Sidebar Navigation RegionQuickPopover renders explicit page descriptions.
    const navZone = host.querySelector<HTMLElement>('[data-uil-slot="core/navigation.sidebar-pages"]')!;
    await act(async () => navZone.click());
    await flush();
    const navPop = document.body.querySelector<HTMLElement>('[data-testid="uil-region-popover"]')!;
    expect(navPop.querySelector<HTMLElement>('[data-rpop-nav-desc="home"]')?.textContent).toBe(
      t("settings-ui-layout.nav_page_desc_home"),
    );

    // 3. Feed RegionEditorBody and PrivateSavedPromptsEditor render explicit descriptions.
    const feedTasksDesc = host.querySelector<HTMLElement>(`[data-feed-slot="core/conversation.header"] [data-deck-desc="${CONVERSATION_TASKS}"]`);
    expect(feedTasksDesc?.textContent).toBe(t("settings-ui-layout.item_header_tasks_desc"));
    const privateDesc = host.querySelector<HTMLElement>(`[data-private-prompt-row="prompt-daily"] [data-deck-desc="${promptId}"]`);
    expect(privateDesc?.textContent).toBe("Summarize today's highlights in three bullets.");

    // 4. Fullscreen Inspector (compact RegionEditorBody + WorkbenchInspector selected bar) also renders explicit descriptions.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-fullscreen-toggle"]')!.click();
    });
    await flush();
    const deck = document.body.querySelector<HTMLElement>('[data-testid="uil-control-deck"]')!;
    await act(async () => {
      document.body.querySelector<HTMLElement>('[data-uil-fullscreen="true"] [data-uil-slot="core/conversation.header"]')!.click();
    });
    await flush();
    expect(deck.querySelector<HTMLElement>(`[data-deck-desc="${CONVERSATION_TASKS}"]`)?.textContent).toBe(
      t("settings-ui-layout.item_header_tasks_desc"),
    );
    await act(async () => {
      deck.querySelector<HTMLElement>(`[data-deck-row="${CONVERSATION_TASKS}"]`)!.click();
    });
    await flush();
    const selectedBar = deck.querySelector<HTMLElement>('[data-testid="uil-inspector-selected-item"]')!;
    expect(selectedBar.textContent).toContain(t("settings-ui-layout.item_header_tasks_desc"));
  });

  it("hides limit controls on Web for surfaces without a More menu and on native scopes that ignore limits", async () => {
    const snapshot = makeSnapshot({ withSecondEntry: true });
    for (const regionId of [
      "core/conversation.task-tray",
      "core/inbox.list-toolbar",
      "core/tasks.board-toolbar",
      "core/overview.header",
    ]) {
      snapshot.layout.overrides.push({
        region_id: uIPlacementRegionID(regionId),
        scope: uIPlacementScope("web:regular"),
        limit: 1,
      });
    }
    const { patches } = await seedLivePlacements(snapshot);
    await act(async () => root.render(<InterfaceLayoutPage />));
    await flush(12);

    // Web scope: the four no-More regions show no limit stepper and never clear saved limits.
    for (const regionId of [
      "core/conversation.task-tray",
      "core/inbox.list-toolbar",
      "core/tasks.board-toolbar",
      "core/overview.header",
    ]) {
      expect(host.querySelector(`[data-testid="uil-limit-${regionId}"]`), `${regionId}@web:regular`).toBeNull();
    }
    expect(host.querySelector('[data-testid="uil-limit-core/agents.directory-actions"]')).not.toBeNull();
    expect(patches).toHaveLength(0);
    // Saved limit overrides remain intact in the snapshot and are not cleared or rewritten.
    expect(snapshot.layout.overrides.filter((b) => b.limit === 1)).toHaveLength(4);

    // Switch editing scope to HarmonyOS compact: only core/conversation.header enforces a numeric limit;
    // HarmonyOS secondary toolbars and sidebar-conversations ignore limits and hide the limit stepper.
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-testid="uil-scope-trigger"]')!.click();
    });
    await flush();
    await act(async () => {
      host.querySelector<HTMLButtonElement>('[data-scope-value="harmony:compact"]')!.click();
    });
    await flush(10);

    expect(host.querySelector('[data-testid="uil-limit-core/conversation.header"]')).not.toBeNull();
    expect(host.querySelector('[data-testid="uil-limit-core/navigation.sidebar-conversations"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-limit-core/inbox.list-toolbar"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-limit-core/tasks.board-toolbar"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-limit-core/conversation.task-tray"]')).toBeNull();
    expect(host.querySelector('[data-testid="uil-limit-core/overview.header"]')).toBeNull();
    expect(patches).toHaveLength(0);
  });

});
